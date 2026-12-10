package playback

import (
	"context"
	"errors"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ojas/musicli/internal/ctlsocket"
	"github.com/ojas/musicli/internal/player"
	"github.com/ojas/musicli/internal/queue"
)

// fakePlayer records every call so tests can assert the socket command
// reached the player, not just that a response came back.
type fakePlayer struct {
	mu      sync.Mutex
	snap    player.Snapshot
	loads   []player.Track
	seeks   []float64
	vols    []int
	resumes int
	pauses  int
	toggles int
	stops   int
	loadErr error
	events  chan player.Event
}

func newFakePlayer() *fakePlayer {
	return &fakePlayer{events: make(chan player.Event, 8)}
}

func (f *fakePlayer) Load(_ context.Context, track player.Track) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.loadErr != nil {
		return f.loadErr
	}
	f.loads = append(f.loads, track)
	f.snap.Track = track
	f.snap.State = player.StatePlaying
	return nil
}

func (f *fakePlayer) Pause() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pauses++
	f.snap.State = player.StatePaused
	return nil
}

func (f *fakePlayer) Resume() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.resumes++
	f.snap.State = player.StatePlaying
	return nil
}

func (f *fakePlayer) Toggle() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.toggles++
	return nil
}

func (f *fakePlayer) SeekBy(delta float64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seeks = append(f.seeks, delta)
	f.snap.Position += delta
	return nil
}

func (f *fakePlayer) SetVolume(pct int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.vols = append(f.vols, pct)
	f.snap.Volume = pct
	return nil
}

func (f *fakePlayer) Stop() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stops++
	f.snap.State = player.StateIdle
	return nil
}

func (f *fakePlayer) Snapshot() player.Snapshot {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.snap
}

func (f *fakePlayer) Events() <-chan player.Event { return f.events }
func (f *fakePlayer) Close() error                { return nil }

// startControl serves the Control router on a socket under t.TempDir().
func startControl(t *testing.T, c *Control) (string, func()) {
	t.Helper()
	path := filepath.Join(t.TempDir(), ctlsocket.SocketName)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- ctlsocket.NewServer(path).Serve(ctx, c.Router().HandleFunc) }()

	deadline := time.Now().Add(5 * time.Second)
	for {
		if conn, err := net.DialTimeout("unix", path, 100*time.Millisecond); err == nil {
			_ = conn.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("control server never bound %s", path)
		}
		time.Sleep(10 * time.Millisecond)
	}
	return path, func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Serve: %v", err)
		}
	}
}

func seedQueue(tracks ...player.Track) *queue.Queue {
	q := queue.New()
	q.Add(tracks...)
	return q
}

func testTracks() []player.Track {
	return []player.Track{
		{VideoID: "v1", Title: "First", Artist: "Alpha", DurationS: 61},
		{VideoID: "v2", Title: "Second", Artist: "Beta", DurationS: 122},
		{VideoID: "v3", Title: "Third", Artist: "Gamma", DurationS: 183},
	}
}

// TestControlCommandsOverSocket is the end-to-end path: CLI client → unix
// socket → router → live player/queue → response.
func TestControlCommandsOverSocket(t *testing.T) {
	fake := newFakePlayer()
	q := seedQueue(testTracks()...)
	var liked string
	like := func(_ context.Context, videoID string) error {
		liked = videoID
		return nil
	}
	path, stop := startControl(t, New(fake, q, like))
	defer stop()
	client := ctlsocket.NewClient(path)
	ctx := context.Background()

	// now reports snapshot + queue rows + current index.
	result, err := client.Do(ctx, CmdNow)
	if err != nil {
		t.Fatalf("now: %v", err)
	}
	var now NowResult
	if err := result.Decode(&now); err != nil {
		t.Fatalf("decode now: %v", err)
	}
	if now.State != "idle" || now.Index != -1 || len(now.Tracks) != 3 {
		t.Errorf("now = %+v, want idle/-1/3 tracks", now)
	}

	// queue reports rows without the snapshot extras.
	result, err = client.Do(ctx, CmdQueue)
	if err != nil {
		t.Fatalf("queue: %v", err)
	}
	var rows QueueResult
	if err := result.Decode(&rows); err != nil {
		t.Fatalf("decode queue: %v", err)
	}
	if rows.Index != -1 || len(rows.Tracks) != 3 {
		t.Errorf("queue = %+v, want -1/3", rows)
	}

	// play/pause/toggle/stop reach the player.
	for _, cmd := range []string{CmdPlay, CmdPause, CmdToggle, CmdStop} {
		if _, err := client.Do(ctx, cmd); err != nil {
			t.Fatalf("%s: %v", cmd, err)
		}
	}
	fake.mu.Lock()
	resumes, pauses, toggles, stops := fake.resumes, fake.pauses, fake.toggles, fake.stops
	fake.mu.Unlock()
	if resumes != 1 || pauses != 1 || toggles != 1 || stops != 1 {
		t.Errorf("player calls = r%d p%d t%d s%d, want 1 each", resumes, pauses, toggles, stops)
	}

	// next loads the following queue row into the player.
	if _, err := client.Do(ctx, CmdNext); err != nil {
		t.Fatalf("next: %v", err)
	}
	fake.mu.Lock()
	loaded := append([]player.Track(nil), fake.loads...)
	fake.mu.Unlock()
	if len(loaded) != 1 || loaded[0].VideoID != "v1" {
		t.Errorf("loads = %v, want [v1]", loaded)
	}

	// seek and vol pass their parsed values through.
	if _, err := client.Do(ctx, CmdSeek, "-12.5"); err != nil {
		t.Fatalf("seek: %v", err)
	}
	if _, err := client.Do(ctx, CmdVol, "55"); err != nil {
		t.Fatalf("vol: %v", err)
	}
	fake.mu.Lock()
	seeks, vols := append([]float64(nil), fake.seeks...), append([]int(nil), fake.vols...)
	fake.mu.Unlock()
	if len(seeks) != 1 || seeks[0] != -12.5 {
		t.Errorf("seeks = %v, want [-12.5]", seeks)
	}
	if len(vols) != 1 || vols[0] != 55 {
		t.Errorf("vols = %v, want [55]", vols)
	}

	// like with no arg targets the current track; with an arg, that id.
	if _, err := client.Do(ctx, CmdNext); err != nil { // now on v2
		t.Fatalf("next: %v", err)
	}
	if _, err := client.Do(ctx, CmdLike); err != nil {
		t.Fatalf("like: %v", err)
	}
	if liked != "v2" {
		t.Errorf("liked %q, want current track v2", liked)
	}
	if _, err := client.Do(ctx, CmdLike, "v9"); err != nil {
		t.Fatalf("like arg: %v", err)
	}
	if liked != "v9" {
		t.Errorf("liked %q, want explicit v9", liked)
	}
}

// TestControlCommandErrors pins the client-visible error strings for
// misuse cases: table-driven because the shape (usage error vs state
// error) is what scripts key on.
func TestControlCommandErrors(t *testing.T) {
	fake := newFakePlayer()
	q := seedQueue() // empty queue
	path, stop := startControl(t, New(fake, q, nil))
	defer stop()
	client := ctlsocket.NewClient(path)

	tests := []struct {
		name    string
		cmd     string
		args    []string
		wantErr string
	}{
		{name: "seek missing arg", cmd: CmdSeek, wantErr: usageSeek},
		{name: "seek bad number", cmd: CmdSeek, args: []string{"sideways"}, wantErr: "invalid number"},
		{name: "vol missing arg", cmd: CmdVol, wantErr: usageVol},
		{name: "vol too high", cmd: CmdVol, args: []string{"101"}, wantErr: "between 0 and 100"},
		{name: "vol negative", cmd: CmdVol, args: []string{"-1"}, wantErr: "between 0 and 100"},
		{name: "next on empty queue", cmd: CmdNext, wantErr: errNoNext},
		{name: "prev on empty queue", cmd: CmdPrev, wantErr: errNoPrev},
		{name: "like nothing playing", cmd: CmdLike, wantErr: errNothingLike},
		{name: "like without handler", cmd: CmdLike, args: []string{"v1"}, wantErr: errLikeUnwired},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := client.Do(context.Background(), tc.cmd, tc.args...)
			if err == nil {
				t.Fatalf("%s(%v) succeeded, want error", tc.cmd, tc.args)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("error = %q, want it to contain %q", err, tc.wantErr)
			}
			var remote *ctlsocket.RemoteError
			if !errors.As(err, &remote) {
				t.Errorf("error type = %T, want *ctlsocket.RemoteError", err)
			}
		})
	}
}

// TestLoadFailurePropagates pins that a player failure surfaces as the
// failed request, not a fake success.
func TestLoadFailurePropagates(t *testing.T) {
	fake := newFakePlayer()
	fake.loadErr = errors.New("mpv exploded")
	q := seedQueue(testTracks()...)
	path, stop := startControl(t, New(fake, q, nil))
	defer stop()

	_, err := ctlsocket.NewClient(path).Do(context.Background(), CmdNext)
	if err == nil || !strings.Contains(err.Error(), "mpv exploded") {
		t.Fatalf("Do = %v, want the load failure", err)
	}
}
