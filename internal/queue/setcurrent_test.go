package queue

import (
	"errors"
	"testing"

	"github.com/ojas/musicli/internal/player"
)

// TestSetCurrent pins the pure-playhead contract the TUI's SetContext/
// PlayAt adapter relies on: move without recording history or loading,
// reject out-of-range indices, allow -1 to clear the playhead.
func TestSetCurrent(t *testing.T) {
	q := New()

	// Empty queue: only -1 is valid.
	if err := q.SetCurrent(-1); err != nil {
		t.Fatalf("SetCurrent(-1) on empty: %v", err)
	}
	if err := q.SetCurrent(0); !errors.Is(err, ErrIndexOutOfRange) {
		t.Fatalf("SetCurrent(0) on empty = %v, want ErrIndexOutOfRange", err)
	}

	q.Add(
		player.Track{VideoID: "a"},
		player.Track{VideoID: "b"},
		player.Track{VideoID: "c"},
	)
	if err := q.SetCurrent(2); err != nil {
		t.Fatalf("SetCurrent(2): %v", err)
	}
	if q.CurrentIndex() != 2 {
		t.Fatalf("CurrentIndex = %d, want 2", q.CurrentIndex())
	}
	if cur, ok := q.Current(); !ok || cur.VideoID != "c" {
		t.Fatalf("Current = %+v ok=%v, want c", cur, ok)
	}
	// History must stay untouched: SetCurrent is display-only positioning.
	if h := q.History(); len(h) != 0 {
		t.Fatalf("history recorded by SetCurrent: %+v", h)
	}

	if err := q.SetCurrent(3); !errors.Is(err, ErrIndexOutOfRange) {
		t.Fatalf("SetCurrent(3) = %v, want ErrIndexOutOfRange", err)
	}
	if err := q.SetCurrent(-2); !errors.Is(err, ErrIndexOutOfRange) {
		t.Fatalf("SetCurrent(-2) = %v, want ErrIndexOutOfRange", err)
	}
	if err := q.SetCurrent(-1); err != nil {
		t.Fatalf("SetCurrent(-1): %v", err)
	}
	if q.CurrentIndex() != -1 {
		t.Fatalf("after clear CurrentIndex = %d, want -1", q.CurrentIndex())
	}
}
