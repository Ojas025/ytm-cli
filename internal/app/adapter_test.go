package app

import (
	"errors"
	"testing"

	"github.com/ojas/musicli/internal/player"
	"github.com/ojas/musicli/internal/queue"
	"github.com/ojas/musicli/internal/tui"
)

// tracks is a three-row fixture used across the adapter tests.
func tracks() []player.Track {
	return []player.Track{
		{VideoID: "aaa", Title: "One"},
		{VideoID: "bbb", Title: "Two"},
		{VideoID: "ccc", Title: "Three"},
	}
}

// TestAdapterSetContext proves `enter` semantics: replace contents, park
// the playhead on the chosen index, keep display order identical to the
// caller's slice (even with shuffle on — Clear+Add restore insertion order).
func TestAdapterSetContext(t *testing.T) {
	a := &queueAdapter{q: queue.New()}
	ts := tracks()

	if err := a.SetContext(ts, 1); err != nil {
		t.Fatalf("SetContext: %v", err)
	}
	if got := a.CurrentIndex(); got != 1 {
		t.Fatalf("CurrentIndex = %d, want 1", got)
	}
	if got := a.Snapshot()[a.CurrentIndex()].VideoID; got != "bbb" {
		t.Fatalf("playhead on %q, want bbb", got)
	}
	if a.Len() != 3 {
		t.Fatalf("Len = %d, want 3", a.Len())
	}

	// Out-of-range index must fail without mutating the queue.
	if err := a.SetContext(ts, 3); !errors.Is(err, queue.ErrIndexOutOfRange) {
		t.Fatalf("SetContext(3) err = %v, want ErrIndexOutOfRange", err)
	}
	if a.Len() != 3 {
		t.Fatalf("failed SetContext mutated queue: len %d", a.Len())
	}

	// Empty slice clears.
	if err := a.SetContext(nil, 0); err != nil {
		t.Fatalf("SetContext(nil): %v", err)
	}
	if a.Len() != 0 || a.CurrentIndex() != -1 {
		t.Fatalf("clear failed: len=%d idx=%d", a.Len(), a.CurrentIndex())
	}
}

// TestAdapterSetContextShuffleOn: with shuffle enabled beforehand the
// playhead must still land on the caller's index — display order follows
// the input slice, not the old permutation.
func TestAdapterSetContextShuffleOn(t *testing.T) {
	a := &queueAdapter{q: queue.New()}
	if err := a.ToggleShuffle(); err != nil {
		t.Fatalf("ToggleShuffle: %v", err)
	}
	if err := a.SetContext(tracks(), 2); err != nil {
		t.Fatalf("SetContext: %v", err)
	}
	if got := a.Snapshot()[a.CurrentIndex()].VideoID; got != "ccc" {
		t.Fatalf("playhead on %q under shuffle, want ccc", got)
	}
}

// TestAdapterNextPrevBoundaries: at the ends the adapter must return the
// user-facing errors the TUI toasts, never silently reload the same track.
func TestAdapterNextPrevBoundaries(t *testing.T) {
	a := &queueAdapter{q: queue.New()}
	if err := a.Next(); !errors.Is(err, errAtEnd) {
		t.Fatalf("Next on empty = %v, want errAtEnd", err)
	}
	if err := a.Prev(); !errors.Is(err, errAtStart) {
		t.Fatalf("Prev on empty = %v, want errAtStart", err)
	}

	_ = a.SetContext(tracks(), 0)
	if err := a.Prev(); !errors.Is(err, errAtStart) {
		t.Fatalf("Prev at first = %v, want errAtStart", err)
	}
	if err := a.Next(); err != nil {
		t.Fatalf("Next from first: %v", err)
	}
	if a.CurrentIndex() != 1 {
		t.Fatalf("after Next idx = %d, want 1", a.CurrentIndex())
	}
	// Walk to the end; the move onto the last track succeeds, the one
	// beyond it fails.
	if err := a.Next(); err != nil {
		t.Fatalf("Next onto last: %v", err)
	}
	if err := a.Next(); !errors.Is(err, errAtEnd) {
		t.Fatalf("Next past last = %v, want errAtEnd", err)
	}
}

// TestAdapterQueueEditorOps covers the remaining QueueEditor surface the
// TUI's `a`/`A`/`d`/queue-jump keys drive.
func TestAdapterQueueEditorOps(t *testing.T) {
	a := &queueAdapter{q: queue.New()}
	ts := tracks()

	if err := a.Enqueue(ts[0], ts[1]); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	if err := a.PlayNext(ts[2]); err != nil {
		t.Fatalf("PlayNext: %v", err)
	}
	// PlayNext with no current goes to the front: c, a, b.
	want := []string{"ccc", "aaa", "bbb"}
	got := a.Snapshot()
	if len(got) != 3 {
		t.Fatalf("len = %d, want 3", len(got))
	}
	for i, id := range want {
		if got[i].VideoID != id {
			t.Fatalf("order[%d] = %s, want %s (full: %+v)", i, got[i].VideoID, id, got)
		}
	}

	if err := a.PlayAt(1); err != nil {
		t.Fatalf("PlayAt: %v", err)
	}
	if a.CurrentIndex() != 1 {
		t.Fatalf("PlayAt idx = %d, want 1", a.CurrentIndex())
	}
	if err := a.Remove(1); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if a.Len() != 2 {
		t.Fatalf("len after Remove = %d, want 2", a.Len())
	}
	// Removing the current track promotes the item that followed it:
	// [c,a,b] minus a → playhead stays on b at index 1.
	if a.CurrentIndex() != 1 {
		t.Fatalf("playhead after removing current = %d, want 1", a.CurrentIndex())
	}
	if cur, _ := a.Snapshot()[a.CurrentIndex()], 0; cur.VideoID != "bbb" {
		t.Fatalf("playhead on %q, want bbb", cur.VideoID)
	}
}

// TestAdapterQueueSettings pins the indicator strings and the cycle order
// the help overlay documents (off → all → one → off).
func TestAdapterQueueSettings(t *testing.T) {
	a := &queueAdapter{q: queue.New()}
	if a.Repeat() != "off" || a.Shuffle() {
		t.Fatalf("initial state: repeat=%s shuffle=%v", a.Repeat(), a.Shuffle())
	}
	for _, want := range []string{"all", "one", "off"} {
		if err := a.CycleRepeat(); err != nil {
			t.Fatalf("CycleRepeat: %v", err)
		}
		if got := a.Repeat(); got != want {
			t.Fatalf("Repeat = %s, want %s", got, want)
		}
	}
	if err := a.ToggleShuffle(); err != nil {
		t.Fatalf("ToggleShuffle: %v", err)
	}
	if !a.Shuffle() {
		t.Fatal("shuffle did not toggle on")
	}
}

// TestAdapterSatisfiesTUIContracts re-states the compile-time assertions
// as a test so a future refactor that drops one of them fails loudly even
// if deps.go's assertions are removed by mistake.
func TestAdapterSatisfiesTUIContracts(t *testing.T) {
	var v any = &queueAdapter{q: queue.New()}
	if _, ok := v.(tui.QueueView); !ok {
		t.Error("adapter does not satisfy tui.QueueView")
	}
	if _, ok := v.(tui.QueueEditor); !ok {
		t.Error("adapter does not satisfy tui.QueueEditor")
	}
	if _, ok := v.(tui.QueueSettings); !ok {
		t.Error("adapter does not satisfy tui.QueueSettings")
	}
}
