package queue

// conductor_test.go drives the Conductor against a scripted fake Player
// and the real Queue: no mpv, and Handle is synchronous so tests are
// deterministic (Run is exercised separately with one event).

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/ojas/musicli/internal/player"
)

// fakePlayer records Load calls and lets tests inject per-call errors.
type fakePlayer struct {
	mu       sync.Mutex
	loaded   []player.Track
	loadErrs []error // consumed one per Load (nil entry = success)
	events   chan player.Event
	closed   bool
}

func newFakePlayer() *fakePlayer {
	return &fakePlayer{events: make(chan player.Event, 32)}
}

func (f *fakePlayer) Load(ctx context.Context, t player.Track) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.loaded = append(f.loaded, t)
	if len(f.loadErrs) > 0 {
		err := f.loadErrs[0]
		f.loadErrs = f.loadErrs[1:]
		return err
	}
	return nil
}

func (f *fakePlayer) loadedIDs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return ids(f.loaded)
}

func (f *fakePlayer) Pause() error         { return nil }
func (f *fakePlayer) Resume() error        { return nil }
func (f *fakePlayer) Toggle() error        { return nil }
func (f *fakePlayer) SeekBy(float64) error { return nil }
func (f *fakePlayer) SetVolume(int) error  { return nil }
func (f *fakePlayer) Stop() error          { return nil }
func (f *fakePlayer) Snapshot() player.Snapshot {
	return player.Snapshot{State: player.StateIdle}
}
func (f *fakePlayer) Events() <-chan player.Event { return f.events }

func (f *fakePlayer) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.closed {
		f.closed = true
		close(f.events)
	}
	return nil
}

// eof drives one EndOfFile through the conductor.
func eof(c *Conductor) {
	c.Handle(context.Background(), player.Event{Kind: player.EventEndOfFile})
}

func TestConductorNaturalEndAdvances(t *testing.T) {
	q := New()
	q.Add(track("a"), track("b"))
	q.Next() // current = a
	fp := newFakePlayer()
	c := NewConductor(fp, q, nil, nil)

	eof(c)
	if got := fp.loadedIDs(); !equalStrings(got, []string{"b"}) {
		t.Fatalf("loaded = %v, want [b]", got)
	}
	if q.CurrentIndex() != 1 {
		t.Fatalf("playhead = %d, want 1", q.CurrentIndex())
	}
}

func TestConductorRepeatAllWraps(t *testing.T) {
	q := New()
	q.SetRepeat(RepeatAll)
	q.Add(track("a"), track("b"))
	q.Next()
	q.Next() // current = b (last)
	fp := newFakePlayer()
	c := NewConductor(fp, q, nil, nil)

	eof(c)
	if got := fp.loadedIDs(); !equalStrings(got, []string{"a"}) {
		t.Fatalf("loaded = %v, want [a] (wrap)", got)
	}
}

// TestConductorRadioContinuation: empty queue + NextFunc → the fetched
// tracks are queued and the first one loads.
func TestConductorRadioContinuation(t *testing.T) {
	q := New()
	fp := newFakePlayer()
	var gotCurrent player.Track
	var calls int
	next := func(ctx context.Context, current player.Track) ([]player.Track, error) {
		calls++
		gotCurrent = current
		return []player.Track{track("r1"), track("r2"), track("r3")}, nil
	}
	c := NewConductor(fp, q, next, nil)

	eof(c)
	if calls != 1 {
		t.Fatalf("NextFunc calls = %d, want 1", calls)
	}
	if gotCurrent.VideoID != "" {
		t.Fatalf("NextFunc current = %q, want empty (nothing was playing)", gotCurrent.VideoID)
	}
	if got := fp.loadedIDs(); !equalStrings(got, []string{"r1"}) {
		t.Fatalf("loaded = %v, want [r1]", got)
	}
	if q.Len() != 3 || q.CurrentIndex() != 0 {
		t.Fatalf("queue len=%d idx=%d, want 3/0", q.Len(), q.CurrentIndex())
	}
}

// TestConductorRadioExtendsLastTrack: when RepeatOff exhausts a non-empty
// queue, NextFunc receives the track that just ended as the radio seed.
func TestConductorRadioExtendsLastTrack(t *testing.T) {
	q := New()
	q.Add(track("a"), track("b"))
	q.Next()
	q.Next() // current = b (the seed)
	fp := newFakePlayer()
	var gotCurrent player.Track
	next := func(ctx context.Context, current player.Track) ([]player.Track, error) {
		gotCurrent = current
		return []player.Track{track("r1")}, nil
	}
	c := NewConductor(fp, q, next, nil)

	eof(c)
	if gotCurrent.VideoID != "b" {
		t.Fatalf("radio seed = %q, want b", gotCurrent.VideoID)
	}
	if got := fp.loadedIDs(); !equalStrings(got, []string{"r1"}) {
		t.Fatalf("loaded = %v, want [r1]", got)
	}
}

// TestConductorRadioDedupes: tracks already played or already queued are
// dropped, and at most MaxRadioFetch new tracks enter the queue per fetch.
func TestConductorRadioDedupes(t *testing.T) {
	q := New()
	q.Add(track("a"), track("b"))
	q.Next()
	q.Next() // current = b; history gains a on the way, b on end-file
	fp := newFakePlayer()

	fetched := []player.Track{
		track("a"), // already played → dropped
		track("b"), // still queued → dropped
	}
	for i := 0; i < MaxRadioFetch+5; i++ {
		fetched = append(fetched, track(fmt.Sprintf("f%03d", i)))
	}
	next := func(ctx context.Context, current player.Track) ([]player.Track, error) {
		return fetched, nil
	}
	c := NewConductor(fp, q, next, nil)

	eof(c)
	// 2 seed tracks + MaxRadioFetch fresh ones (the extra 5 are capped out).
	if got, want := q.Len(), 2+MaxRadioFetch; got != want {
		t.Fatalf("queue len = %d, want %d", got, want)
	}
	if countID(q.Snapshot(), "b") != 1 {
		t.Fatal("radio duplicated a queued track")
	}
	// "a" stays exactly once — the original entry; radio must not add a copy.
	if countID(q.Snapshot(), "a") != 1 {
		t.Fatal("radio re-queued an already-played track")
	}
	// Only the first fetched track loads; the rest sit in the queue.
	if got := fp.loadedIDs(); !equalStrings(got, []string{"f000"}) {
		t.Fatalf("loaded = %v, want [f000]", got)
	}
}

// countID counts occurrences of a VideoID in a snapshot (dedupe assertions).
func countID(tracks []player.Track, id string) int {
	n := 0
	for _, tr := range tracks {
		if tr.VideoID == id {
			n++
		}
	}
	return n
}

// TestConductorNilNextFunc: radio absent → idle, no panic, OnState fired.
func TestConductorNilNextFunc(t *testing.T) {
	q := New()
	fp := newFakePlayer()
	var notified int
	c := NewConductor(fp, q, nil, func() { notified++ })

	eof(c) // empty queue, nil NextFunc
	if got := fp.loadedIDs(); len(got) != 0 {
		t.Fatalf("loaded = %v, want none", got)
	}
	if notified == 0 {
		t.Fatal("OnState not called on idle transition")
	}
	if c.LastError() != nil {
		t.Fatalf("LastError = %v, want nil", c.LastError())
	}
}

func TestConductorNextFuncError(t *testing.T) {
	q := New()
	fp := newFakePlayer()
	sentinel := errors.New("radio boom")
	next := func(ctx context.Context, current player.Track) ([]player.Track, error) {
		return nil, sentinel
	}
	var notified int
	c := NewConductor(fp, q, next, func() { notified++ })

	eof(c)
	if !errors.Is(c.LastError(), sentinel) {
		t.Fatalf("LastError = %v, want sentinel", c.LastError())
	}
	if notified == 0 {
		t.Fatal("OnState not called after radio failure")
	}
	if len(fp.loadedIDs()) != 0 {
		t.Fatal("radio failure must not load anything")
	}
}

// TestConductorLoadFailureSkips: a failing load is skipped, the next track
// loads, and the failure is visible via LastError/OnState until FileLoaded
// clears it.
func TestConductorLoadFailureSkips(t *testing.T) {
	q := New()
	q.Add(track("cur"), track("bad"), track("good"))
	q.Next() // current = cur (playing before the end-file)
	fp := newFakePlayer()
	fp.loadErrs = []error{errors.New("403 forbidden")} // first conductor load ("bad") fails
	var notified int
	c := NewConductor(fp, q, nil, func() { notified++ })

	eof(c)
	if got := fp.loadedIDs(); !equalStrings(got, []string{"bad", "good"}) {
		t.Fatalf("attempts = %v, want [bad good]", got)
	}
	if q.CurrentIndex() != 2 {
		t.Fatalf("playhead = %d, want 2 (skipped to good)", q.CurrentIndex())
	}
	if c.LastError() == nil {
		t.Fatal("LastError not recorded for the failed load")
	}
	if notified == 0 {
		t.Fatal("OnState not called")
	}

	// The successful load's FileLoaded event clears the error streak.
	c.Handle(context.Background(), player.Event{Kind: player.EventFileLoaded})
	if c.LastError() != nil {
		t.Fatalf("LastError after FileLoaded = %v, want nil", c.LastError())
	}
}

// TestConductorStopsAfterMaxFailures: every load fails → exactly
// MaxConsecutiveLoadFailures attempts, then the conductor stops skipping.
func TestConductorStopsAfterMaxFailures(t *testing.T) {
	q := New()
	q.Add(track("a"), track("b"), track("c"), track("d"), track("e"))
	q.Next()
	fp := newFakePlayer()
	fp.loadErrs = []error{
		errors.New("1"), errors.New("2"), errors.New("3"), errors.New("4"), errors.New("5"),
	}
	c := NewConductor(fp, q, nil, nil)

	eof(c)
	if got := len(fp.loadedIDs()); got != MaxConsecutiveLoadFailures {
		t.Fatalf("attempted %d loads, want %d then stop", got, MaxConsecutiveLoadFailures)
	}
	if c.LastError() == nil {
		t.Fatal("LastError not set")
	}
}

// TestConductorRepeatOneReloads: under RepeatOne the same track is reloaded
// and the playhead does not advance — the decision lives here, not in Queue.
func TestConductorRepeatOneReloads(t *testing.T) {
	q := New()
	q.SetRepeat(RepeatOne)
	q.Add(track("a"), track("b"))
	q.Next() // current = a
	fp := newFakePlayer()
	c := NewConductor(fp, q, nil, nil)

	eof(c)
	eof(c)
	if got := fp.loadedIDs(); !equalStrings(got, []string{"a", "a"}) {
		t.Fatalf("loaded = %v, want [a a]", got)
	}
	if q.CurrentIndex() != 0 {
		t.Fatalf("playhead = %d, want 0 (RepeatOne must not advance)", q.CurrentIndex())
	}
}

func TestConductorErrorEventSurfaces(t *testing.T) {
	q := New()
	fp := newFakePlayer()
	sentinel := errors.New("stream died")
	var notified int
	c := NewConductor(fp, q, nil, func() { notified++ })

	c.Handle(context.Background(), player.Event{Kind: player.EventError, Err: sentinel})
	if !errors.Is(c.LastError(), sentinel) {
		t.Fatalf("LastError = %v, want sentinel", c.LastError())
	}
	if notified == 0 {
		t.Fatal("OnState not called on EventError")
	}
}

// TestConductorPauseNotifies: the TUI must redraw on pause, but not on the
// 15 Hz time-pos stream (documented in Handle).
func TestConductorPauseNotifies(t *testing.T) {
	q := New()
	fp := newFakePlayer()
	var notified int
	c := NewConductor(fp, q, nil, func() { notified++ })

	c.Handle(context.Background(), player.Event{Kind: player.EventTimePos, Position: 1})
	if notified != 0 {
		t.Fatalf("OnState called %d times for time-pos, want 0", notified)
	}
	c.Handle(context.Background(), player.Event{Kind: player.EventPause, Paused: true})
	if notified != 1 {
		t.Fatalf("OnState called %d times for pause, want 1", notified)
	}
}

// TestConductorRunConsumesEvents: Run forwards events while the backend
// stream is alive and returns when the backend closes it.
func TestConductorRunConsumesEvents(t *testing.T) {
	q := New()
	q.Add(track("a"), track("b"))
	q.Next()
	fp := newFakePlayer()
	c := NewConductor(fp, q, nil, nil)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		c.Run(ctx)
		close(done)
	}()

	fp.events <- player.Event{Kind: player.EventEndOfFile}
	waitFor(t, func() bool {
		fp.mu.Lock()
		defer fp.mu.Unlock()
		return len(fp.loaded) == 1
	})

	if err := fp.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return after events channel closed")
	}
}

// waitFor polls cond until true; bounded so a regression fails fast
// instead of hanging the test binary.
func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition never became true")
		}
		time.Sleep(time.Millisecond)
	}
}
