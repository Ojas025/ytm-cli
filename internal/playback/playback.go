// Package playback binds the ctlsocket command surface to a running
// player and queue. It exists so neither the TUI nor the protocol package
// has to know the other's shape: the TUI constructs a Control with its
// live player/queue, ctlsocket stays generic.
package playback

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/ojas/musicli/internal/ctlsocket"
	"github.com/ojas/musicli/internal/player"
	"github.com/ojas/musicli/internal/queue"
)

// Command names on the wire. Named constants keep the protocol surface
// greppable from both sides of the socket.
const (
	CmdNow    = "now"
	CmdPlay   = "play"
	CmdPause  = "pause"
	CmdToggle = "toggle"
	CmdNext   = "next"
	CmdPrev   = "prev"
	CmdStop   = "stop"
	CmdSeek   = "seek"
	CmdVol    = "vol"
	CmdQueue  = "queue"
	CmdLike   = "like"
)

// Usage/limit messages are constants so server answers and tests agree
// byte-for-byte.
const (
	usageSeek      = "usage: seek <delta seconds>"
	usageVol       = "usage: vol <0-100>"
	errNoNext      = "no next track in queue"
	errNoPrev      = "no previous track in queue"
	errNothingLike = "nothing to like: pass a video id or start playback"
	errLikeUnwired = "like is not available: no handler wired into this instance"
)

// Control is the command surface a running instance exposes over the
// control socket. Player and Queue are the same live objects the TUI
// drives, so socket commands and TUI keybindings can never disagree.
type Control struct {
	player player.Player
	queue  *queue.Queue
	// like rate-tracks a video id; nil means the command is registered
	// but honestly reports "unavailable" instead of pretending to work.
	like func(ctx context.Context, videoID string) error
}

// New wires a Control to the live player and queue. like may be nil when
// the host process has no mutation client (e.g. tests, read-only mode).
func New(p player.Player, q *queue.Queue, like func(ctx context.Context, videoID string) error) *Control {
	return &Control{player: p, queue: q, like: like}
}

// NowResult is the `now` payload: the player snapshot plus enough queue
// context (index + rows) for a client to render "what is playing and
// what's around it" in one round trip.
type NowResult struct {
	// State is the snapshot state as a stable string: idle|playing|paused.
	// The wire format avoids bare ints so scripts do not depend on Go's
	// enum ordering.
	State    string         `json:"state"`
	Track    player.Track   `json:"track"`
	Position float64        `json:"position"`
	Volume   int            `json:"volume"`
	Index    int            `json:"index"`  // current queue row, -1 when none
	Tracks   []player.Track `json:"tracks"` // full queue snapshot
}

// QueueResult is the `queue` payload: every row plus the current index.
type QueueResult struct {
	Index  int            `json:"index"`
	Tracks []player.Track `json:"tracks"`
}

// Router registers every protocol command against the live player/queue.
// Handlers run on per-connection goroutines; player and queue are both
// internally synchronized (see internal/queue's concurrency contract).
func (c *Control) Router() *ctlsocket.Router {
	r := ctlsocket.NewRouter()
	r.Handle(CmdNow, c.now)
	r.Handle(CmdPlay, c.play)
	r.Handle(CmdPause, c.pause)
	r.Handle(CmdToggle, c.toggle)
	r.Handle(CmdNext, c.next)
	r.Handle(CmdPrev, c.prev)
	r.Handle(CmdStop, c.stop)
	r.Handle(CmdSeek, c.seek)
	r.Handle(CmdVol, c.vol)
	r.Handle(CmdQueue, c.queueRows)
	r.Handle(CmdLike, c.likeCmd)
	return r
}

// now answers with the current snapshot — no side effects, so it is safe
// to poll (the TUI itself never blocks on network, and this doesn't either).
func (c *Control) now(_ context.Context, _ ctlsocket.Request) (any, error) {
	snap := c.player.Snapshot()
	return NowResult{
		State:    stateName(snap.State),
		Track:    snap.Track,
		Position: snap.Position,
		Volume:   snap.Volume,
		Index:    c.queue.CurrentIndex(),
		Tracks:   c.queue.Snapshot(),
	}, nil
}

func (c *Control) play(_ context.Context, _ ctlsocket.Request) (any, error) {
	return nil, c.player.Resume()
}

func (c *Control) pause(_ context.Context, _ ctlsocket.Request) (any, error) {
	return nil, c.player.Pause()
}

func (c *Control) toggle(_ context.Context, _ ctlsocket.Request) (any, error) {
	return nil, c.player.Toggle()
}

func (c *Control) stop(_ context.Context, _ ctlsocket.Request) (any, error) {
	return nil, c.player.Stop()
}

// next advances the queue and loads the new head. An empty queue (or the
// end with repeat off) is a client-visible error, not a silent no-op, so
// scripts notice immediately.
func (c *Control) next(ctx context.Context, _ ctlsocket.Request) (any, error) {
	track, ok := c.queue.Next()
	if !ok {
		return nil, errors.New(errNoNext)
	}
	if err := c.player.Load(ctx, track); err != nil {
		return nil, fmt.Errorf("load next: %w", err)
	}
	return nil, nil
}

// prev steps back the queue and reloads that row.
func (c *Control) prev(ctx context.Context, _ ctlsocket.Request) (any, error) {
	track, ok := c.queue.Prev()
	if !ok {
		return nil, errors.New(errNoPrev)
	}
	if err := c.player.Load(ctx, track); err != nil {
		return nil, fmt.Errorf("load previous: %w", err)
	}
	return nil, nil
}

// seek takes a relative delta in seconds (negative rewinds).
func (c *Control) seek(_ context.Context, req ctlsocket.Request) (any, error) {
	delta, err := singleFloatArg(req.Args, usageSeek)
	if err != nil {
		return nil, err
	}
	return nil, c.player.SeekBy(delta)
}

// vol takes an absolute volume percentage, validated before it reaches the
// player so a typo cannot push mpv into a weird state.
func (c *Control) vol(_ context.Context, req ctlsocket.Request) (any, error) {
	pct, err := singleIntArg(req.Args, usageVol)
	if err != nil {
		return nil, err
	}
	if pct < 0 || pct > 100 {
		return nil, fmt.Errorf("volume must be between 0 and 100 (got %d)", pct)
	}
	return nil, c.player.SetVolume(pct)
}

func (c *Control) queueRows(_ context.Context, _ ctlsocket.Request) (any, error) {
	return QueueResult{Index: c.queue.CurrentIndex(), Tracks: c.queue.Snapshot()}, nil
}

// likeCmd rate-tracks an explicit video id, or the current track when no
// arg is given — the behaviour `like` should have had in a player.
func (c *Control) likeCmd(ctx context.Context, req ctlsocket.Request) (any, error) {
	videoID := ""
	if len(req.Args) > 0 {
		videoID = req.Args[0]
	} else if track, ok := c.queue.Current(); ok {
		videoID = track.VideoID
	}
	if videoID == "" {
		return nil, errors.New(errNothingLike)
	}
	if c.like == nil {
		return nil, errors.New(errLikeUnwired)
	}
	return nil, c.like(ctx, videoID)
}

// stateName maps player.State onto the stable wire strings.
func stateName(s player.State) string {
	switch s {
	case player.StatePlaying:
		return "playing"
	case player.StatePaused:
		return "paused"
	default:
		return "idle"
	}
}

// singleFloatArg validates a command that takes exactly one numeric arg;
// the shared usage string keeps the error identical across commands.
func singleFloatArg(args []string, usage string) (float64, error) {
	if len(args) != 1 {
		return 0, errors.New(usage)
	}
	value, err := strconv.ParseFloat(args[0], 64)
	if err != nil {
		return 0, fmt.Errorf("%s (invalid number %q)", usage, args[0])
	}
	return value, nil
}

// singleIntArg is singleFloatArg for whole numbers (volume percent).
func singleIntArg(args []string, usage string) (int, error) {
	if len(args) != 1 {
		return 0, errors.New(usage)
	}
	value, err := strconv.Atoi(args[0])
	if err != nil {
		return 0, fmt.Errorf("%s (invalid number %q)", usage, args[0])
	}
	return value, nil
}
