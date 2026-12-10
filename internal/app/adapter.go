package app

import (
	"errors"

	"github.com/ojas/musicli/internal/player"
	"github.com/ojas/musicli/internal/queue"
	"github.com/ojas/musicli/internal/tui"
)

// Adapter-facing errors. The TUI toasts these verbatim, so they read as
// user-facing messages, not sentinels from queue.
var (
	errAtEnd   = errors.New("end of queue")
	errAtStart = errors.New("beginning of queue")
)

// queueAdapter presents the app-owned *queue.Queue through the TUI's
// consumer-side contracts (QueueView + QueueEditor + QueueSettings).
//
// queue.Queue's own API is playback-agnostic — Next returns (track, ok),
// the mutation is RemoveAt, repeat is an enum — while the TUI wants pure
// mutations with error returns and string repeat modes. Translating here
// (instead of reshaping queue) keeps Track C's semantics — shuffle
// pinning, history recording, RepeatOne acting only on EOF — behind one
// seam, and keeps internal/tui free of an internal/queue import.
type queueAdapter struct {
	q *queue.Queue
}

// Compile-time proof the adapter satisfies every queue capability the TUI
// type-asserts for at runtime (model.go does deps.Queue.(QueueEditor) etc.).
var (
	_ tui.QueueView     = (*queueAdapter)(nil)
	_ tui.QueueEditor   = (*queueAdapter)(nil)
	_ tui.QueueSettings = (*queueAdapter)(nil)
)

// --- QueueView (read-only) -------------------------------------------------

func (a *queueAdapter) Snapshot() []player.Track { return a.q.Snapshot() }
func (a *queueAdapter) CurrentIndex() int        { return a.q.CurrentIndex() }
func (a *queueAdapter) Len() int                 { return a.q.Len() }

// --- QueueEditor (pure mutations; the TUI loads through Loader) ------------

func (a *queueAdapter) Enqueue(tracks ...player.Track) error {
	a.q.Add(tracks...)
	return nil
}

func (a *queueAdapter) PlayNext(track player.Track) error {
	a.q.InsertNext(track)
	return nil
}

func (a *queueAdapter) Remove(index int) error { return a.q.RemoveAt(index) }

// Next/Prev translate queue's (track, ok) into the TUI's error contract:
// "nowhere to go" must toast instead of silently reloading the current
// track. RepeatOne deliberately advances here — a manual skip beats repeat
// (queue.Queue documents this; the conductor handles EOF-repeat itself).
func (a *queueAdapter) Next() error {
	if _, ok := a.q.Next(); !ok {
		return errAtEnd
	}
	return nil
}

func (a *queueAdapter) Prev() error {
	if _, ok := a.q.Prev(); !ok {
		return errAtStart
	}
	return nil
}

// SetContext replaces the queue with tracks and parks the playhead on
// index — what `enter` in the Songs panel means by "replaces queue with
// list context". Clear+Add restore insertion order even when shuffle is
// on (shuffle permutes only inside SetShuffle), so index still refers to
// the caller's slice; SetCurrent is the pure playhead move added for this.
func (a *queueAdapter) SetContext(tracks []player.Track, index int) error {
	if len(tracks) == 0 {
		a.q.Clear()
		return nil
	}
	if index < 0 || index >= len(tracks) {
		return queue.ErrIndexOutOfRange
	}
	a.q.Clear()
	a.q.Add(tracks...)
	return a.q.SetCurrent(index)
}

// PlayAt jumps the playhead inside the existing queue (Queue-panel enter);
// playback follows through the TUI's explicit Load.
func (a *queueAdapter) PlayAt(index int) error { return a.q.SetCurrent(index) }

// --- QueueSettings (shuffle/repeat indicators) -----------------------------

func (a *queueAdapter) Shuffle() bool { return a.q.Shuffle() }

func (a *queueAdapter) Repeat() string {
	switch a.q.RepeatMode() {
	case queue.RepeatAll:
		return "all"
	case queue.RepeatOne:
		return "one"
	default:
		return "off"
	}
}

func (a *queueAdapter) ToggleShuffle() error {
	a.q.SetShuffle(!a.q.Shuffle())
	return nil
}

// CycleRepeat walks off → all → one → off, the order the TUI's `r` key
// documents in the help overlay.
func (a *queueAdapter) CycleRepeat() error {
	switch a.q.RepeatMode() {
	case queue.RepeatOff:
		a.q.SetRepeat(queue.RepeatAll)
	case queue.RepeatAll:
		a.q.SetRepeat(queue.RepeatOne)
	default:
		a.q.SetRepeat(queue.RepeatOff)
	}
	return nil
}
