package queue

// conductor_prefetch_test.go covers C4: NextTrack's read-only lookahead and
// the conductor priming the upcoming track's stream URL on file-loaded.

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/ojas/musicli/internal/player"
)

// fakePrefetcher records primed tracks and can be scripted to fail.
type fakePrefetcher struct {
	mu   sync.Mutex
	got  []player.Track
	err  error
	done chan struct{} // closed on first Prefetch call
}

func (f *fakePrefetcher) Prefetch(_ context.Context, t player.Track) (player.Track, error) {
	f.mu.Lock()
	f.got = append(f.got, t)
	f.mu.Unlock()
	select {
	case <-f.done:
	default:
		close(f.done)
	}
	if f.err != nil {
		return player.Track{}, f.err
	}
	return player.Track{VideoID: t.VideoID, URL: "https://resolved.invalid/" + t.VideoID}, nil
}

func (f *fakePrefetcher) primedIDs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return ids(f.got)
}

func TestNextTrackMirrorsNextWithoutSideEffects(t *testing.T) {
	q := New()
	q.Add(track("a"), track("b"))

	// From -1: the first item, exactly like Next — but the playhead must not
	// move and no history may be recorded.
	if got, ok := q.NextTrack(); !ok || got.VideoID != "a" {
		t.Fatalf("NextTrack from -1 = %v %v, want a/true", got, ok)
	}
	if q.CurrentIndex() != -1 {
		t.Fatalf("CurrentIndex after NextTrack = %d, want -1 (no side effects)", q.CurrentIndex())
	}

	q.Next() // current = a
	if got, ok := q.NextTrack(); !ok || got.VideoID != "b" {
		t.Fatalf("NextTrack mid = %v %v, want b/true", got, ok)
	}
	q.Next() // current = b (end)

	// RepeatOff at the end reports the current track — what radio extends
	// from — instead of Next()'s false.
	if got, ok := q.NextTrack(); !ok || got.VideoID != "b" {
		t.Fatalf("NextTrack at end (RepeatOff) = %v %v, want b/true (radio base)", got, ok)
	}

	q.SetRepeat(RepeatAll)
	if got, ok := q.NextTrack(); !ok || got.VideoID != "a" {
		t.Fatalf("NextTrack at end (RepeatAll) = %v %v, want a/true", got, ok)
	}
	q.SetRepeat(RepeatOne)
	if got, ok := q.NextTrack(); !ok || got.VideoID != "b" {
		t.Fatalf("NextTrack at end (RepeatOne) = %v %v, want b/true", got, ok)
	}

	if _, ok := New().NextTrack(); ok {
		t.Fatal("NextTrack on empty queue = true, want false")
	}
}

func TestConductorPrimesNextTrackOnFileLoaded(t *testing.T) {
	q := New()
	q.Add(track("a"), track("b"))
	q.Next() // current = a → prime must target b

	pf := &fakePrefetcher{done: make(chan struct{})}
	c := NewConductor(newFakePlayer(), q, nil, nil)
	c.SetPrefetcher(pf)

	c.Handle(context.Background(), player.Event{Kind: player.EventFileLoaded})

	select {
	case <-pf.done:
	case <-time.After(2 * time.Second):
		t.Fatal("prefetch was never primed after file-loaded")
	}
	if got := pf.primedIDs(); len(got) != 1 || got[0] != "b" {
		t.Fatalf("primed = %v, want [b]", got)
	}
	// Priming is read-only: the playhead must not advance.
	if q.CurrentIndex() != 0 {
		t.Fatalf("CurrentIndex after prime = %d, want 0", q.CurrentIndex())
	}
}

func TestConductorPrimesNothingWithoutPrefetcher(t *testing.T) {
	q := New()
	q.Add(track("a"))
	q.Next()
	c := NewConductor(newFakePlayer(), q, nil, nil)
	// Must not panic or spawn anything.
	c.Handle(context.Background(), player.Event{Kind: player.EventFileLoaded})
}

func TestConductorPrimeFailureIsSwallowed(t *testing.T) {
	q := New()
	q.Add(track("a"), track("b"))
	q.Next()

	pf := &fakePrefetcher{err: errors.New("resolve failed"), done: make(chan struct{})}
	c := NewConductor(newFakePlayer(), q, nil, nil)
	c.SetPrefetcher(pf)

	// A failing prefetch must not panic or surface as a playback error:
	// Load's lazy path remains the fallback.
	c.Handle(context.Background(), player.Event{Kind: player.EventFileLoaded})
	select {
	case <-pf.done:
	case <-time.After(2 * time.Second):
		t.Fatal("prefetch was never attempted")
	}
}
