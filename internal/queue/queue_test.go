package queue

import (
	"fmt"
	"sync"
	"testing"

	"github.com/ojas/musicli/internal/player"
)

func track(id string) player.Track {
	return player.Track{VideoID: id, Title: "Song " + id}
}

func ids(tracks []player.Track) []string {
	out := make([]string, len(tracks))
	for i, t := range tracks {
		out[i] = t.VideoID
	}
	return out
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestAddSnapshotLen(t *testing.T) {
	q := New()
	if q.Len() != 0 || q.CurrentIndex() != -1 {
		t.Fatalf("empty queue: len=%d idx=%d, want 0/-1", q.Len(), q.CurrentIndex())
	}
	if _, ok := q.Current(); ok {
		t.Fatal("empty Current() = ok")
	}
	q.Add(track("a"), track("b"))
	q.Add(track("c"))
	if q.Len() != 3 {
		t.Fatalf("Len = %d, want 3", q.Len())
	}
	// Adding never moves the playhead (playback starts via Next).
	if q.CurrentIndex() != -1 {
		t.Fatalf("CurrentIndex = %d after Add, want -1", q.CurrentIndex())
	}
	got := ids(q.Snapshot())
	if !equalStrings(got, []string{"a", "b", "c"}) {
		t.Fatalf("Snapshot = %v, want [a b c]", got)
	}
	// Snapshot must be a copy: mutating it must not touch the queue.
	s := q.Snapshot()
	s[0] = track("zzz")
	if ids(q.Snapshot())[0] != "a" {
		t.Fatal("Snapshot aliases internal storage")
	}
}

func TestNextAdvancesAndEnds(t *testing.T) {
	q := New()
	q.Add(track("a"), track("b"))

	cur, ok := q.Next() // starts playback at the first item
	if !ok || cur.VideoID != "a" || q.CurrentIndex() != 0 {
		t.Fatalf("first Next = %v %v idx %d, want a/true/0", cur, ok, q.CurrentIndex())
	}
	cur, ok = q.Next()
	if !ok || cur.VideoID != "b" || q.CurrentIndex() != 1 {
		t.Fatalf("second Next = %v %v, want b/true", cur, ok)
	}
	// RepeatOff at the end: false, playhead stays put.
	if cur, ok := q.Next(); ok || cur.VideoID != "" {
		t.Fatalf("Next at end (RepeatOff) = %v %v, want false", cur, ok)
	}
	if q.CurrentIndex() != 1 {
		t.Fatalf("playhead moved to %d on failed Next, want 1", q.CurrentIndex())
	}
	// The finished track must be in history for radio dedupe.
	if !q.HasPlayed("b") {
		t.Fatal("HasPlayed(b) = false after it finished")
	}
}

func TestRepeatAllWraps(t *testing.T) {
	q := New()
	q.SetRepeat(RepeatAll)
	q.Add(track("a"), track("b"))
	q.Next()
	q.Next() // at "b"
	cur, ok := q.Next()
	if !ok || cur.VideoID != "a" || q.CurrentIndex() != 0 {
		t.Fatalf("RepeatAll wrap = %v %v idx %d, want a/true/0", cur, ok, q.CurrentIndex())
	}
	// Prev also wraps backwards under RepeatAll.
	cur, ok = q.Prev()
	if !ok || cur.VideoID != "b" || q.CurrentIndex() != 1 {
		t.Fatalf("RepeatAll Prev wrap = %v %v, want b/true", cur, ok)
	}
}

// TestRepeatOneNextAdvances documents the Track C decision: Queue.Next
// always advances, even under RepeatOne — reloading the same track is the
// Conductor's job on EndOfFile (see conductor_test.go).
func TestRepeatOneNextAdvances(t *testing.T) {
	q := New()
	q.SetRepeat(RepeatOne)
	q.Add(track("a"), track("b"))
	q.Next() // current = a
	cur, ok := q.Next()
	if !ok || cur.VideoID != "b" {
		t.Fatalf("Next under RepeatOne = %v %v, want b/true (advance, not reload)", cur, ok)
	}
	if q.CurrentIndex() != 1 {
		t.Fatalf("playhead = %d, want 1", q.CurrentIndex())
	}
}

func TestPrev(t *testing.T) {
	q := New()
	q.Add(track("a"), track("b"))
	if _, ok := q.Prev(); ok {
		t.Fatal("Prev with no current = ok")
	}
	q.Next() // at a
	if _, ok := q.Prev(); ok {
		t.Fatal("Prev at start (RepeatOff) = ok")
	}
	q.Next() // b
	cur, ok := q.Prev()
	if !ok || cur.VideoID != "a" {
		t.Fatalf("Prev = %v %v, want a/true", cur, ok)
	}
}

func TestInsertNext(t *testing.T) {
	q := New()
	q.Add(track("a"), track("b"))
	q.Next() // current = a
	q.InsertNext(track("x"), track("y"))
	got := ids(q.Snapshot())
	if !equalStrings(got, []string{"a", "x", "y", "b"}) {
		t.Fatalf("after InsertNext = %v, want [a x y b]", got)
	}
	if q.CurrentIndex() != 0 {
		t.Fatalf("playhead = %d, want 0 (InsertNext must not move it)", q.CurrentIndex())
	}
	// With no current track, InsertNext goes to the front.
	q2 := New()
	q2.Add(track("b"))
	q2.InsertNext(track("a"))
	if !equalStrings(ids(q2.Snapshot()), []string{"a", "b"}) {
		t.Fatalf("idle InsertNext = %v, want [a b]", ids(q2.Snapshot()))
	}
}

func TestRemoveAt(t *testing.T) {
	q := New()
	q.Add(track("a"), track("b"), track("c"))
	q.Next() // current = a (0)
	if err := q.RemoveAt(5); err != ErrIndexOutOfRange {
		t.Fatalf("RemoveAt(5) = %v, want ErrIndexOutOfRange", err)
	}
	// Removing before the current shifts the playhead left.
	if err := q.RemoveAt(0); err != nil {
		t.Fatalf("RemoveAt(0): %v", err)
	}
	if !equalStrings(ids(q.Snapshot()), []string{"b", "c"}) || q.CurrentIndex() != 0 {
		t.Fatalf("after removing current: %v idx %d, want [b c]/0", ids(q.Snapshot()), q.CurrentIndex())
	}
	// Removing the current at the tail clamps to the new last item.
	q.Next() // c (1)
	if err := q.RemoveAt(1); err != nil {
		t.Fatalf("RemoveAt(1): %v", err)
	}
	if q.CurrentIndex() != 0 {
		t.Fatalf("tail removal idx = %d, want 0", q.CurrentIndex())
	}
	// Removing the last item empties the playhead.
	if err := q.RemoveAt(0); err != nil {
		t.Fatalf("RemoveAt(0): %v", err)
	}
	if q.Len() != 0 || q.CurrentIndex() != -1 {
		t.Fatalf("empty: len=%d idx=%d, want 0/-1", q.Len(), q.CurrentIndex())
	}
}

func TestMove(t *testing.T) {
	q := New()
	q.Add(track("a"), track("b"), track("c"), track("d"))
	q.Next() // current = a (0)
	if err := q.Move(0, 3); err != nil {
		t.Fatalf("Move: %v", err)
	}
	if !equalStrings(ids(q.Snapshot()), []string{"b", "c", "d", "a"}) {
		t.Fatalf("after Move = %v, want [b c d a]", ids(q.Snapshot()))
	}
	if q.CurrentIndex() != 3 {
		t.Fatalf("playhead followed current to %d, want 3", q.CurrentIndex())
	}
	// Moving another item around the current keeps it glued.
	if err := q.Move(3, 0); err != nil {
		t.Fatalf("Move: %v", err)
	}
	if !equalStrings(ids(q.Snapshot()), []string{"a", "b", "c", "d"}) || q.CurrentIndex() != 0 {
		t.Fatalf("after Move = %v idx %d, want [a b c d]/0", ids(q.Snapshot()), q.CurrentIndex())
	}
	if err := q.Move(-1, 0); err != ErrIndexOutOfRange {
		t.Fatalf("Move(-1,0) = %v, want ErrIndexOutOfRange", err)
	}
}

func TestClear(t *testing.T) {
	q := New()
	q.SetRepeat(RepeatAll)
	q.Add(track("a"), track("b"))
	q.Next()
	q.Clear()
	if q.Len() != 0 || q.CurrentIndex() != -1 {
		t.Fatalf("after Clear: len=%d idx=%d", q.Len(), q.CurrentIndex())
	}
	if q.RepeatMode() != RepeatAll {
		t.Fatal("Clear must keep user repeat preference")
	}
	// Queue is immediately reusable.
	q.Add(track("c"))
	if cur, ok := q.Next(); !ok || cur.VideoID != "c" {
		t.Fatalf("Next after Clear = %v %v", cur, ok)
	}
}

func TestShuffleKeepsCurrentFirstAndRestores(t *testing.T) {
	q := New()
	q.Add(track("a"), track("b"), track("c"), track("d"), track("e"))
	for i := 0; i < 3; i++ {
		q.Next() // current = c (index 2)
	}

	q.SetShuffle(true)
	if !q.Shuffle() {
		t.Fatal("Shuffle() = false after SetShuffle(true)")
	}
	snap := ids(q.Snapshot())
	if snap[0] != "c" || q.CurrentIndex() != 0 {
		t.Fatalf("shuffled: %v idx %d, want current c first/idx 0", snap, q.CurrentIndex())
	}
	if len(snap) != 5 {
		t.Fatalf("shuffle lost tracks: %v", snap)
	}

	q.SetShuffle(false)
	if q.Shuffle() {
		t.Fatal("Shuffle() = true after SetShuffle(false)")
	}
	// Original insertion order restored, playhead still on c.
	if !equalStrings(ids(q.Snapshot()), []string{"a", "b", "c", "d", "e"}) {
		t.Fatalf("unshuffled = %v, want [a b c d e]", ids(q.Snapshot()))
	}
	if q.CurrentIndex() != 2 {
		t.Fatalf("playhead after unshuffle = %d, want 2 (still on c)", q.CurrentIndex())
	}

	// Toggling twice in a row is a no-op.
	q.SetShuffle(false)
	if !equalStrings(ids(q.Snapshot()), []string{"a", "b", "c", "d", "e"}) {
		t.Fatal("redundant SetShuffle(false) reordered the queue")
	}
}

func TestHistoryCapAndDedupe(t *testing.T) {
	q := New()
	// One more track than the cap, walked to the end under RepeatAll.
	n := MaxHistory + 100
	tracks := make([]player.Track, n)
	for i := range tracks {
		tracks[i] = track(fmt.Sprintf("v%04d", i))
	}
	q.Add(tracks...)
	q.SetRepeat(RepeatAll)
	for i := 0; i < n; i++ {
		if _, ok := q.Next(); !ok {
			t.Fatalf("Next %d failed", i)
		}
	}
	if got := len(q.History()); got != MaxHistory {
		t.Fatalf("History len = %d, want cap %d", got, MaxHistory)
	}
	// The oldest tracks fell off the log; recent ones remain.
	if q.HasPlayed("v0000") {
		t.Fatal("oldest track still in capped history")
	}
	if !q.HasPlayed("v0099") {
		t.Fatal("recent track missing from history")
	}
	if q.HasPlayed("") {
		t.Fatal("empty VideoID reported as played")
	}
}

func TestContainsAndRadioDedupeHelpers(t *testing.T) {
	q := New()
	q.Add(track("a"), track("b"))
	if !q.Contains("a") || q.Contains("z") {
		t.Fatal("Contains mismatch")
	}
	q.Next() // a → current; then advance so a enters history
	q.Next() // b
	q.Next() // end (RepeatOff): b recorded
	if !q.HasPlayed("b") {
		t.Fatal("HasPlayed(b) = false")
	}
	if q.Contains("") {
		t.Fatal("empty id reported as contained")
	}
	// History returns a copy.
	h := q.History()
	h[0] = track("mutated")
	if q.History()[0].VideoID == "mutated" {
		t.Fatal("History aliases internal storage")
	}
}

// TestConcurrentAccess exercises the mutex from several goroutines; run
// with -race in CI to catch any unguarded field.
func TestConcurrentAccess(t *testing.T) {
	q := New()
	q.Add(track("a"), track("b"), track("c"))
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				_ = q.Snapshot()
				_ = q.CurrentIndex()
				_ = q.Len()
				_, _ = q.Next()
				q.SetShuffle(j%2 == 0)
				q.SetRepeat(RepeatAll)
				_ = q.HasPlayed("a")
			}
		}()
	}
	wg.Wait()
}
