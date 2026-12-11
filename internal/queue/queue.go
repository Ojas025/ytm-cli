// Package queue owns the app-side playback queue: ordering, shuffle,
// repeat, playhead and played-history. It is pure in-memory logic with a
// single mutex, safe for concurrent use because three goroutines touch it:
// the TUI (main), the Conductor (event loop) and control-socket commands.
package queue

import (
	"cmp"
	"errors"
	"math/rand/v2"
	"slices"
	"sync"

	"github.com/ojas/musicli/internal/player"
)

// MaxHistory bounds the played-track log used to dedupe radio fetches:
// 500 entries keep memory negligible while covering long listening
// sessions, and it is the cap Track C's radio continuation relies on.
const MaxHistory = 500

// ErrIndexOutOfRange is returned by RemoveAt/Move for invalid indices —
// callers in the TUI surface it as "nothing happened" rather than crash.
var ErrIndexOutOfRange = errors.New("queue: index out of range")

// RepeatMode selects end-of-track behaviour. RepeatOne is a conductor
// concern: Queue.Next always advances (see its docstring) so the "reload
// the same track" decision stays in one place (Conductor).
type RepeatMode int

const (
	RepeatOff RepeatMode = iota
	RepeatAll
	RepeatOne
)

// String renders the mode for the TUI status line.
func (m RepeatMode) String() string {
	switch m {
	case RepeatAll:
		return "all"
	case RepeatOne:
		return "one"
	default:
		return "off"
	}
}

// entry pairs a track with its insertion order. Keeping the original index
// lets SetShuffle(false) restore the listing the user assembled without a
// second slice that every mutation would have to keep in sync.
type entry struct {
	track player.Track
	orig  int
}

// Queue is the app-owned play queue. The playhead (-1 = nothing current)
// indexes into items; with shuffle on, items are physically permuted so
// display order and playback order never diverge.
type Queue struct {
	mu       sync.Mutex
	items    []entry
	playhead int // -1 = no current track
	nextOrig int // monotonic insertion counter for un-shuffle
	shuffled bool
	repeat   RepeatMode
	history  []player.Track // played log, capped at MaxHistory
}

// New returns an empty queue with playhead -1 and repeat off.
func New() *Queue {
	return &Queue{playhead: -1}
}

// Add appends tracks to the end of the queue (and of the shuffle
// permutation). It never moves the playhead: adding while idle leaves
// Current() empty until the caller (or Conductor) calls Next().
func (q *Queue) Add(tracks ...player.Track) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, t := range tracks {
		q.items = append(q.items, entry{track: t, orig: q.nextOrig})
		q.nextOrig++
	}
}

// InsertNext queues tracks immediately after the current item — the
// "play next" action. With no current track they go to the front, so they
// are what Next() would pick up.
func (q *Queue) InsertNext(tracks ...player.Track) {
	q.mu.Lock()
	defer q.mu.Unlock()
	pos := q.playhead + 1 // playhead -1 → 0
	entries := make([]entry, len(tracks))
	for i, t := range tracks {
		entries[i] = entry{track: t, orig: q.nextOrig}
		q.nextOrig++
	}
	// entries is freshly allocated with len==cap, so this splice cannot
	// alias q.items' backing array.
	q.items = append(q.items[:pos], append(entries, q.items[pos:]...)...)
}

// RemoveAt drops the item at i. Removing the current track promotes the
// item that followed it; removing the tail clamps the playhead to the new
// last item; an empty queue resets the playhead to -1.
func (q *Queue) RemoveAt(i int) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if i < 0 || i >= len(q.items) {
		return ErrIndexOutOfRange
	}
	q.items = append(q.items[:i], q.items[i+1:]...)
	switch {
	case q.playhead > i:
		q.playhead--
	case q.playhead == i:
		if len(q.items) == 0 {
			q.playhead = -1
		} else if q.playhead >= len(q.items) {
			q.playhead = len(q.items) - 1
		}
	}
	return nil
}

// Move relocates the item at from to index to (final position), keeping
// the playhead glued to the current track.
func (q *Queue) Move(from, to int) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	n := len(q.items)
	if from < 0 || from >= n || to < 0 || to >= n {
		return ErrIndexOutOfRange
	}
	if from == to {
		return nil
	}
	e := q.items[from]
	q.items = append(q.items[:from], q.items[from+1:]...)

	movedCurrent := q.playhead == from
	if !movedCurrent && q.playhead > from {
		q.playhead--
	}
	q.items = append(q.items[:to], append([]entry{e}, q.items[to:]...)...)
	switch {
	case movedCurrent:
		q.playhead = to
	case q.playhead >= to:
		q.playhead++
	}
	return nil
}

// Clear empties the queue and resets the playhead. Shuffle/repeat settings
// and the played history survive: they are user preferences and radio
// dedupe state, not queue contents.
func (q *Queue) Clear() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.items = nil
	q.playhead = -1
	q.nextOrig = 0
}

// Current returns the track under the playhead.
func (q *Queue) Current() (player.Track, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.playhead < 0 || q.playhead >= len(q.items) {
		return player.Track{}, false
	}
	return q.items[q.playhead].track, true
}

// Next advances the playhead and returns the new current track.
//
// Semantics: from -1 it picks the first item (how playback starts). At the
// end, RepeatAll wraps to the front, RepeatOff returns false and leaves the
// playhead on the last item. RepeatOne does NOT make Next return the same
// track: Next always advances (including for a manual "next" keypress) and
// the Conductor, which sees EndOfFile first, reloads Current() itself when
// RepeatOne is set — that keeps the reload decision in exactly one place.
// A successful move records the track being left in History().
func (q *Queue) Next() (player.Track, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.items) == 0 {
		return player.Track{}, false
	}
	if q.playhead < 0 {
		q.playhead = 0
		return q.items[0].track, true
	}
	target := q.playhead + 1
	if target >= len(q.items) {
		// The track just finished is "played" even when nothing follows,
		// so radio dedupe sees it; record before reporting exhaustion.
		q.recordHistoryLocked(q.items[q.playhead].track)
		if q.repeat != RepeatAll {
			return player.Track{}, false
		}
		q.playhead = 0
		return q.items[0].track, true
	}
	q.recordHistoryLocked(q.items[q.playhead].track)
	q.playhead = target
	return q.items[q.playhead].track, true
}

// NextTrack reports the track Next() would move to, without moving the
// playhead or recording history — the read-only twin the conductor needs to
// prefetch the upcoming track. Semantics mirror Next exactly: first item
// from -1, wrap under RepeatAll, and at the end (RepeatOff/RepeatOne) the
// current track, which is what radio extends from.
func (q *Queue) NextTrack() (player.Track, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.items) == 0 {
		return player.Track{}, false
	}
	if q.playhead < 0 {
		return q.items[0].track, true
	}
	target := q.playhead + 1
	if target >= len(q.items) {
		if q.repeat == RepeatAll {
			return q.items[0].track, true
		}
		return q.items[q.playhead].track, true
	}
	return q.items[target].track, true
}

// Prev steps the playhead backwards, wrapping to the end under RepeatAll
// and returning false at the start otherwise. Symmetric with Next.
func (q *Queue) Prev() (player.Track, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.items) == 0 || q.playhead < 0 {
		return player.Track{}, false
	}
	target := q.playhead - 1
	if target < 0 {
		if q.repeat != RepeatAll {
			return player.Track{}, false
		}
		target = len(q.items) - 1
	}
	q.recordHistoryLocked(q.items[q.playhead].track)
	q.playhead = target
	return q.items[q.playhead].track, true
}

// SetCurrent moves the playhead to absolute index i as pure state: no
// history is recorded and nothing is loaded. It backs SetContext/PlayAt in
// the TUI's queue adapter, where playback is always driven explicitly
// through Loader afterwards — the same "queue methods are pure" rule that
// Next/Prev follow for manual skips. -1 clears the playhead.
func (q *Queue) SetCurrent(i int) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if i < -1 || i >= len(q.items) {
		return ErrIndexOutOfRange
	}
	q.playhead = i
	return nil
}

// SetShuffle toggles shuffle. On: the current track is pinned first and
// everything else is randomly permuted (a fresh permutation each time).
// Off: the original insertion order is restored and the playhead follows
// the current track to wherever it lands.
func (q *Queue) SetShuffle(on bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.shuffled == on {
		return
	}
	q.shuffled = on
	if len(q.items) < 2 {
		return
	}
	if on {
		var head *entry
		rest := q.items
		if q.playhead >= 0 {
			h := q.items[q.playhead]
			head = &h
			rest = make([]entry, 0, len(q.items)-1)
			rest = append(rest, q.items[:q.playhead]...)
			rest = append(rest, q.items[q.playhead+1:]...)
		}
		rand.Shuffle(len(rest), func(i, j int) { rest[i], rest[j] = rest[j], rest[i] })
		if head != nil {
			q.items = append([]entry{*head}, rest...)
			q.playhead = 0
		} else {
			q.items = rest
		}
		return
	}
	// Un-shuffle: stable-sort by insertion order, then re-locate current.
	curOrig := 0
	hasCur := q.playhead >= 0
	if hasCur {
		curOrig = q.items[q.playhead].orig
	}
	slices.SortStableFunc(q.items, func(a, b entry) int { return cmp.Compare(a.orig, b.orig) })
	if hasCur {
		for i, e := range q.items {
			if e.orig == curOrig {
				q.playhead = i
				break
			}
		}
	}
}

// Shuffle reports whether shuffle is active (Conductor/TUI display).
func (q *Queue) Shuffle() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.shuffled
}

// SetRepeat changes the repeat mode.
func (q *Queue) SetRepeat(m RepeatMode) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.repeat = m
}

// RepeatMode reports the current repeat mode (Conductor reads it on
// EndOfFile to decide between advancing and reloading).
func (q *Queue) RepeatMode() RepeatMode {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.repeat
}

// Snapshot returns the queue in display/playback order for one-shot
// rendering; a fresh slice so callers can retain it safely.
func (q *Queue) Snapshot() []player.Track {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := make([]player.Track, len(q.items))
	for i, e := range q.items {
		out[i] = e.track
	}
	return out
}

// CurrentIndex returns the playhead, or -1 when nothing is current.
func (q *Queue) CurrentIndex() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.playhead
}

// Len returns the number of queued tracks.
func (q *Queue) Len() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.items)
}

// History returns a copy of the played-track log (most recent last),
// used by radio continuation to avoid re-queueing what already played.
func (q *Queue) History() []player.Track {
	q.mu.Lock()
	defer q.mu.Unlock()
	return append([]player.Track(nil), q.history...)
}

// HasPlayed reports whether a VideoID is in the played history; empty IDs
// are never "played" (they cannot identify anything).
func (q *Queue) HasPlayed(videoID string) bool {
	if videoID == "" {
		return false
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, t := range q.history {
		if t.VideoID == videoID {
			return true
		}
	}
	return false
}

// Contains reports whether a VideoID is already queued — radio fetches
// dedupe against both the queue and the history.
func (q *Queue) Contains(videoID string) bool {
	if videoID == "" {
		return false
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, e := range q.items {
		if e.track.VideoID == videoID {
			return true
		}
	}
	return false
}

// recordHistoryLocked appends to the played log, capping it at MaxHistory.
// Callers must hold q.mu. Consecutive duplicates (an exhausted queue being
// re-probed) are skipped so the log stays a clean played-sequence.
func (q *Queue) recordHistoryLocked(t player.Track) {
	if t.VideoID != "" && len(q.history) > 0 && q.history[len(q.history)-1].VideoID == t.VideoID {
		return
	}
	q.history = append(q.history, t)
	if len(q.history) > MaxHistory {
		// Overlapping copy keeps the newest MaxHistory entries in place.
		q.history = append(q.history[:0], q.history[len(q.history)-MaxHistory:]...)
	}
}
