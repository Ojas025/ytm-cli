package queue

// conductor.go glues the Player's event stream to the Queue: it consumes
// backend events, advances the queue and loads the next track, with radio
// continuation via NextFunc when the queue runs dry.
//
// It lives in package queue, not internal/player, because queue already
// imports player for Track — the reverse import would be a cycle. The
// trade-off is deliberate: the Conductor is app orchestration, not backend.

import (
	"context"
	"log"
	"sync"
	"time"

	"github.com/ojas/musicli/internal/player"
)

// Radio/auto-advance limits. Both are named so tests and the TUI can cite
// them instead of magic numbers.
const (
	// MaxRadioFetch caps how many tracks one NextFunc response may queue,
	// keeping a runaway radio response from flooding the queue panel.
	MaxRadioFetch = 25
	// MaxConsecutiveLoadFailures stops the auto-skip loop: three bad loads
	// in a row mean the backend/session is broken, not one bad track.
	MaxConsecutiveLoadFailures = 3
)

// NextFunc fetches up-next/radio tracks for the track that just ended
// (Track B's `next` endpoint gets wired here during integration). It may
// be nil when radio is unavailable.
type NextFunc func(ctx context.Context, current player.Track) ([]player.Track, error)

// Conductor turns EventEndOfFile into Load calls: advance the queue, or
// fetch radio tracks when the queue is exhausted. It is the single
// consumer of Player.Events (the contract allows only one).
type Conductor struct {
	player   player.Player
	queue    *Queue
	nextFunc NextFunc
	onState  func() // TUI invalidation hook; may be nil

	// prefetch, when set, resolves the upcoming track in the background on
	// every file-loaded event (C4). The result goes into the prefetcher's
	// own cache, which MPVPlayer.Load peeks — every load path benefits from
	// one warm entry.
	prefetch player.Prefetcher

	// Logger is optional and read after construction; nil → silent.
	Logger *log.Logger

	mu       sync.Mutex
	lastErr  error // surfaced in Snapshot display (LastError)
	loadFail int   // consecutive Load failures; reset on EventFileLoaded
}

// NewConductor wires the three collaborators. onState (may be nil) is
// invoked whenever visible state changed, so the TUI can invalidate.
func NewConductor(p player.Player, q *Queue, next NextFunc, onState func()) *Conductor {
	return &Conductor{player: p, queue: q, nextFunc: next, onState: onState}
}

// SetPrefetcher enables C4: background resolution of the queue's upcoming
// track, primed on every file-loaded event. Call it before Run/Handle; nil
// (the default) keeps the pre-C4 behaviour of resolving only at Load time.
func (c *Conductor) SetPrefetcher(p player.Prefetcher) {
	c.prefetch = p
}

// Run consumes the player's event stream until it closes or ctx is done.
// Callers run it as its own goroutine: Handle blocks on Load.
func (c *Conductor) Run(ctx context.Context) {
	events := c.player.Events()
	for {
		select {
		case ev, ok := <-events:
			if !ok {
				return // backend closed its stream
			}
			c.Handle(ctx, ev)
		case <-ctx.Done():
			return
		}
	}
}

// Handle processes one backend event synchronously — exported so tests can
// drive it deterministically without goroutines.
func (c *Conductor) Handle(ctx context.Context, ev player.Event) {
	switch ev.Kind {
	case player.EventEndOfFile:
		c.onEndOfFile(ctx)
	case player.EventError:
		c.setLastError(ev.Err)
		c.notify()
	case player.EventFileLoaded:
		// Playback really started: clear the failure streak and any stale
		// error so the TUI stops showing a resolved problem.
		c.mu.Lock()
		c.loadFail = 0
		c.lastErr = nil
		c.mu.Unlock()
		c.primePrefetch(ctx)
		c.notify()
	case player.EventPause:
		c.notify()
	case player.EventTimePos:
		// Deliberately no notify: ~15 Hz invalidations would thrash the TUI,
		// which polls Snapshot on its own tick for the progress bar.
	}
}

// prefetchResolveTimeout caps one background resolve so a hung backend can
// never pin the goroutine; the resolver applies its own tighter per-call
// timeout on top.
const prefetchResolveTimeout = 45 * time.Second

// primePrefetch resolves the queue's upcoming track while the current one
// plays (C4), so the next track change skips yt-dlp's ~3.4s wait. The result
// is stored by the prefetcher itself; a failure is dropped silently because
// Load's lazy path — the pre-C4 behaviour — remains the fallback. One
// goroutine per started track, bounded by prefetchResolveTimeout and the
// caller's ctx.
func (c *Conductor) primePrefetch(ctx context.Context) {
	if c.prefetch == nil {
		return
	}
	next, ok := c.queue.NextTrack()
	if !ok || next.VideoID == "" {
		return
	}
	p, track := c.prefetch, next
	go func() {
		cctx, cancel := context.WithTimeout(ctx, prefetchResolveTimeout)
		defer cancel()
		_, _ = p.Prefetch(cctx, track) // best effort: cache fill only
	}()
}

// onEndOfFile implements auto-advance + radio continuation. Order matters:
// RepeatOne first (reload current without touching the playhead), then the
// queue, then NextFunc, then idle.
func (c *Conductor) onEndOfFile(ctx context.Context) {
	if c.queue.RepeatMode() == RepeatOne {
		if cur, ok := c.queue.Current(); ok {
			c.load(ctx, cur)
			return
		}
		// Empty queue: fall through to the radio path below.
	}
	if next, ok := c.queue.Next(); ok {
		c.load(ctx, next)
		return
	}
	// Queue exhausted. Under RepeatOff Next() left the playhead on the last
	// item, so Current() is exactly the track radio should extend from.
	if c.nextFunc == nil {
		c.notify() // nothing to play: idle
		return
	}
	current, _ := c.queue.Current()
	tracks, err := c.nextFunc(ctx, current)
	if err != nil {
		c.setLastError(err)
		c.notify()
		return
	}
	tracks = c.filterNew(tracks)
	if len(tracks) == 0 {
		c.notify() // no usable new tracks: idle
		return
	}
	c.queue.Add(tracks...)
	if next, ok := c.queue.Next(); ok {
		c.load(ctx, next)
		return
	}
	c.notify()
}

// filterNew drops tracks already played or already queued and enforces
// MaxRadioFetch, so a radio response can neither loop nor flood the queue.
func (c *Conductor) filterNew(tracks []player.Track) []player.Track {
	out := make([]player.Track, 0, min(len(tracks), MaxRadioFetch))
	for _, t := range tracks {
		if len(out) >= MaxRadioFetch {
			break
		}
		if t.VideoID != "" && (c.queue.HasPlayed(t.VideoID) || c.queue.Contains(t.VideoID)) {
			continue
		}
		out = append(out, t)
	}
	return out
}

// load calls Player.Load; on failure it logs, counts, and skips forward —
// never panics. After MaxConsecutiveLoadFailures in a row it stops, because
// repeated failures indicate a broken backend rather than one bad track.
func (c *Conductor) load(ctx context.Context, t player.Track) {
	err := c.player.Load(ctx, t)
	if err == nil {
		c.notify()
		return
	}
	c.mu.Lock()
	c.loadFail++
	fails := c.loadFail
	c.lastErr = err
	c.mu.Unlock()
	c.logf("conductor: load failed (%d/%d) %q: %v", fails, MaxConsecutiveLoadFailures, t.Title, err)
	c.notify()

	if fails >= MaxConsecutiveLoadFailures {
		return // stop skipping; the backend/session needs attention
	}
	if next, ok := c.queue.Next(); ok {
		c.load(ctx, next) // bounded: every recursion burns one failure slot
	}
}

// setLastError stores the error surfaced by LastError (Snapshot display).
func (c *Conductor) setLastError(err error) {
	c.mu.Lock()
	c.lastErr = err
	c.mu.Unlock()
}

// LastError returns the most recent load/radio/backend error, or nil.
func (c *Conductor) LastError() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lastErr
}

// notify invokes the TUI invalidation hook, if any.
func (c *Conductor) notify() {
	if c.onState != nil {
		c.onState()
	}
}

// logf writes to the optional Logger without ever panicking on nil.
func (c *Conductor) logf(format string, args ...any) {
	if c.Logger != nil {
		c.Logger.Printf(format, args...)
	}
}
