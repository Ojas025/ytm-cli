package player

// fake_mpv_test.go is the IPC test double for MPVPlayer: a scripted,
// line-JSON Unix-socket server that mimics mpv's observable behaviour
// (request_id replies, the idle-event race, property dumps, end-file) so
// unit tests never need a real mpv binary on CI.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// fakeMPVOptions scripts the fake's behaviour per test.
type fakeMPVOptions struct {
	// interleaveIdle emits {"event":"idle"} before every reply — the exact
	// race the T03 spike saw — to prove request_id correlation survives it.
	interleaveIdle bool
	// emitStartEvents sends file-loaded, pause and time-pos after loadfile.
	emitStartEvents bool
	// endFileAfter delays an end-file event after loadfile (0 = never).
	endFileAfter time.Duration
	// endFileReason overrides the default "eof" reason.
	endFileReason string
}

// fakeCmd is one recorded client command.
type fakeCmd struct {
	Command   []any
	RequestID *int
}

// fakeMPV is the scripted server: it accepts a single connection, replies
// to commands with their request_id, and emits events on script.
type fakeMPV struct {
	ln   net.Listener
	opts fakeMPVOptions

	writeMu sync.Mutex
	conn    net.Conn

	mu       sync.Mutex
	cmds     []fakeCmd
	connDone chan struct{} // closed when the client connection drops
}

// startFakeMPV listens on a fresh socket in a temp dir and serves one
// connection; everything is torn down via t.Cleanup.
func startFakeMPV(t *testing.T, opts fakeMPVOptions) (string, *fakeMPV) {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "mpv.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("fake mpv: listen: %v", err)
	}
	f := &fakeMPV{ln: ln, opts: opts, connDone: make(chan struct{})}
	go f.serve()
	t.Cleanup(func() { _ = ln.Close() })
	return sock, f
}

func (f *fakeMPV) serve() {
	conn, err := f.ln.Accept()
	if err != nil {
		return // listener closed by cleanup
	}
	f.conn = conn
	defer func() {
		_ = conn.Close()
		close(f.connDone)
	}()

	// The startup idle event races ahead of any reply (T03 spike §1).
	if f.opts.interleaveIdle {
		f.write(map[string]any{"event": "idle"})
	}

	scanner := bufio.NewScanner(conn)
	for scanner.Scan() {
		var msg struct {
			Command   []any `json:"command"`
			RequestID *int  `json:"request_id"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &msg); err != nil || len(msg.Command) == 0 {
			continue
		}
		f.mu.Lock()
		f.cmds = append(f.cmds, fakeCmd{Command: msg.Command, RequestID: msg.RequestID})
		f.mu.Unlock()

		name, _ := msg.Command[0].(string)
		if name == "quit" {
			f.reply(msg.RequestID, "success", nil)
			return
		}
		if f.opts.interleaveIdle {
			f.write(map[string]any{"event": "idle"})
		}
		switch name {
		case "loadfile":
			f.reply(msg.RequestID, "success", map[string]any{"playlist_entry_id": 1})
			if f.opts.emitStartEvents {
				f.emitStartEvents()
			}
			if f.opts.endFileAfter > 0 {
				reason := f.opts.endFileReason
				if reason == "" {
					reason = "eof"
				}
				time.AfterFunc(f.opts.endFileAfter, func() { f.write(endFileMsg(reason)) })
			}
		case "get_property":
			prop, _ := msg.Command[1].(string)
			if prop == "pause" {
				// Report "not paused" so Toggle's flip is deterministic.
				f.reply(msg.RequestID, "success", false)
			} else {
				f.reply(msg.RequestID, "success", nil)
			}
		default:
			f.reply(msg.RequestID, "success", nil)
		}
	}
}

// emitStartEvents replays the post-loadfile event sequence in order, with
// small gaps so the client's reader must handle interleaving over time.
func (f *fakeMPV) emitStartEvents() {
	f.write(map[string]any{"event": "file-loaded"})
	time.Sleep(5 * time.Millisecond)
	f.write(map[string]any{"event": "property-change", "id": propPause, "name": "pause", "data": false})
	time.Sleep(5 * time.Millisecond)
	f.write(map[string]any{"event": "property-change", "id": propTimePos, "name": "time-pos", "data": 0.5})
}

func endFileMsg(reason string) map[string]any {
	m := map[string]any{"event": "end-file", "reason": reason}
	if reason == "error" {
		m["file_error"] = "unrecognized"
	}
	return m
}

// reply writes a correlated command result, echoing request_id like mpv does.
func (f *fakeMPV) reply(id *int, errStr string, data any) {
	msg := map[string]any{"error": errStr}
	if id != nil {
		msg["request_id"] = *id
	}
	if data != nil {
		msg["data"] = data
	}
	f.write(msg)
}

func (f *fakeMPV) write(msg map[string]any) {
	b, err := json.Marshal(msg)
	if err != nil {
		return
	}
	f.writeMu.Lock()
	defer f.writeMu.Unlock()
	if f.conn == nil {
		return
	}
	_, _ = f.conn.Write(append(b, '\n'))
}

// commands returns a copy of the recorded command log for assertions.
func (f *fakeMPV) commands() []fakeCmd {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeCmd(nil), f.cmds...)
}

// newTestPlayer attaches an MPVPlayer to a fake server (dial-only mode:
// no process is spawned, so CI needs no mpv binary).
func newTestPlayer(t *testing.T, sock string) *MPVPlayer {
	t.Helper()
	p, err := NewMPVPlayer(MPVOptions{SocketPath: sock, dialOnly: true})
	if err != nil {
		t.Fatalf("NewMPVPlayer: %v", err)
	}
	t.Cleanup(func() { _ = p.Close() })
	return p
}

// collectEvents drains events until `stop` arrives or the timeout expires.
func collectEvents(t *testing.T, ch <-chan Event, stop EventKind, timeout time.Duration) []Event {
	t.Helper()
	deadline := time.After(timeout)
	var got []Event
	for {
		select {
		case ev, ok := <-ch:
			if !ok {
				t.Fatalf("events channel closed before %v (got %v)", stop, kinds(got))
			}
			got = append(got, ev)
			if ev.Kind == stop {
				return got
			}
		case <-deadline:
			t.Fatalf("timeout waiting for %v (got %v)", stop, kinds(got))
		}
	}
}

func kinds(evs []Event) []EventKind {
	out := make([]EventKind, len(evs))
	for i, e := range evs {
		out[i] = e.Kind
	}
	return out
}

// TestMPVLoadEventsAndCorrelation drives the full happy path against the
// fake: loadfile is sent with the URL, the interleaved idle event does not
// break request_id correlation, and events surface in script order.
func TestMPVLoadEventsAndCorrelation(t *testing.T) {
	sock, fake := startFakeMPV(t, fakeMPVOptions{
		interleaveIdle:  true, // every reply is preceded by an idle event
		emitStartEvents: true,
		endFileAfter:    30 * time.Millisecond,
	})
	p := newTestPlayer(t, sock)
	ctx := context.Background()

	tr := Track{VideoID: "vid1234567", Title: "Song", URL: "https://cdn.example/stream.m3u8"}
	if err := p.Load(ctx, tr); err != nil {
		t.Fatalf("Load: %v", err)
	}

	// Load must have sent loadfile <url> replace.
	cmds := fake.commands()
	var load *fakeCmd
	for i := range cmds {
		if s, _ := cmds[i].Command[0].(string); s == "loadfile" {
			load = &cmds[i]
			break
		}
	}
	if load == nil {
		t.Fatalf("no loadfile command recorded; got %v", cmds)
	}
	if len(load.Command) != 3 || load.Command[1] != tr.URL || load.Command[2] != "replace" {
		t.Fatalf("loadfile args = %v, want [%q replace]", load.Command, tr.URL)
	}

	// Correlation survives interleaved idle events: this command's reply is
	// preceded by an idle line, yet must still arrive.
	if err := p.SetVolume(42); err != nil {
		t.Fatalf("SetVolume after interleaved idle: correlation broken: %v", err)
	}
	if got := p.Snapshot().Volume; got != 42 {
		t.Fatalf("Snapshot.Volume = %d, want 42", got)
	}

	// Events surface in script order; the idle event must not surface at all.
	evs := collectEvents(t, p.Events(), EventEndOfFile, 2*time.Second)
	want := []EventKind{EventFileLoaded, EventPause, EventTimePos, EventEndOfFile}
	got := kinds(evs)
	if len(got) != len(want) {
		t.Fatalf("events = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("events = %v, want %v", got, want)
		}
	}
	if evs[1].Paused {
		t.Errorf("EventPause.Paused = true, want false")
	}
	if evs[2].Position != 0.5 {
		t.Errorf("EventTimePos.Position = %v, want 0.5", evs[2].Position)
	}

	// After end-file the backend reports idle.
	if st := p.Snapshot().State; st != StateIdle {
		t.Errorf("state after end-file = %v, want idle", st)
	}
}

// TestMPVCommands verifies each Player method emits the right IPC command
// and that clamping/rollback behave as documented.
func TestMPVCommands(t *testing.T) {
	sock, fake := startFakeMPV(t, fakeMPVOptions{})
	p := newTestPlayer(t, sock)

	if err := p.Pause(); err != nil {
		t.Fatalf("Pause: %v", err)
	}
	if err := p.Resume(); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if err := p.Toggle(); err != nil {
		t.Fatalf("Toggle: %v", err)
	}
	if err := p.SeekBy(-5); err != nil {
		t.Fatalf("SeekBy: %v", err)
	}
	if err := p.SetVolume(150); err != nil { // clamped to 100
		t.Fatalf("SetVolume: %v", err)
	}
	if err := p.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}

	want := [][]any{
		{"set_property", "pause", true},
		{"set_property", "pause", false},
		{"get_property", "pause"},
		{"set_property", "pause", true}, // Toggle flips mpv's reported false
		{"add", "time-pos", float64(-5)},
		{"set_property", "volume", float64(100)},
		{"stop"},
	}
	cmds := fake.commands()
	// Skip the four observe_property calls the constructor makes.
	got := make([][]any, 0, len(cmds))
	for _, c := range cmds {
		if s, _ := c.Command[0].(string); s != "observe_property" {
			got = append(got, c.Command)
		}
	}
	if len(got) != len(want) {
		t.Fatalf("commands = %v, want %v", got, want)
	}
	for i := range want {
		if len(got[i]) != len(want[i]) {
			t.Fatalf("command[%d] = %v, want %v", i, got[i], want[i])
		}
		for j := range want[i] {
			if got[i][j] != want[i][j] {
				t.Fatalf("command[%d] = %v, want %v", i, got[i], want[i])
			}
		}
	}

	if st := p.Snapshot().State; st != StateIdle {
		t.Errorf("state after Stop = %v, want idle", st)
	}
	if v := p.Snapshot().Volume; v != 100 {
		t.Errorf("volume after clamp = %d, want 100", v)
	}
}

// TestMPVLoadBareVideoID proves the URL fallback: with no Track.URL the
// watch page is derived from VideoID for yt-dlp to resolve.
func TestMPVLoadBareVideoID(t *testing.T) {
	sock, fake := startFakeMPV(t, fakeMPVOptions{})
	p := newTestPlayer(t, sock)

	if err := p.Load(context.Background(), Track{VideoID: "vid1234567", Title: "T"}); err != nil {
		t.Fatalf("Load: %v", err)
	}
	cmds := fake.commands()
	found := false
	for _, c := range cmds {
		if s, _ := c.Command[0].(string); s == "loadfile" {
			want := "https://www.youtube.com/watch?v=vid1234567"
			if c.Command[1] != want {
				t.Fatalf("loadfile url = %v, want %s", c.Command[1], want)
			}
			found = true
		}
	}
	if !found {
		t.Fatal("no loadfile recorded")
	}

	// A track with neither field must be rejected, not sent as an empty URL.
	if err := p.Load(context.Background(), Track{Title: "x"}); err == nil {
		t.Fatal("Load of URL-less, ID-less track: want error, got nil")
	}
}

// TestMPVCloseIsClean asserts orderly shutdown: quit sent, socket unlinked,
// event channel closed, subsequent calls rejected, Close idempotent.
func TestMPVCloseIsClean(t *testing.T) {
	sock, fake := startFakeMPV(t, fakeMPVOptions{})
	p := newTestPlayer(t, sock)

	if err := p.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := p.Close(); err != nil { // idempotent via sync.Once
		t.Fatalf("second Close: %v", err)
	}

	// Event channel must be closed (drain anything buffered first).
	drained := 0
	for {
		if _, ok := <-p.Events(); !ok {
			break
		}
		drained++
		if drained > mpvEventBuffer+10 {
			t.Fatal("events channel never closed")
		}
	}

	if _, err := os.Stat(sock); !os.IsNotExist(err) {
		t.Fatalf("socket file still present after Close (stat err=%v)", err)
	}

	select {
	case <-fake.connDone:
	case <-time.After(2 * time.Second):
		t.Fatal("fake mpv connection still open after Close")
	}

	// quit must have been the last recorded command.
	cmds := fake.commands()
	if len(cmds) == 0 {
		t.Fatal("no commands recorded")
	}
	if s, _ := cmds[len(cmds)-1].Command[0].(string); s != "quit" {
		t.Fatalf("last command = %v, want quit", cmds[len(cmds)-1].Command)
	}

	// Post-close commands fail with the sentinel, not a panic.
	err := p.Load(context.Background(), Track{URL: "https://x"})
	if !errors.Is(err, ErrPlayerClosed) {
		t.Fatalf("Load after Close = %v, want ErrPlayerClosed", err)
	}
	if err := p.Pause(); !errors.Is(err, ErrPlayerClosed) {
		t.Fatalf("Pause after Close = %v, want ErrPlayerClosed", err)
	}
}

// TestMPVErrorEvents maps a failing end-file (reason=error) onto EventError
// with mpv's file_error text, so the conductor can surface it.
func TestMPVErrorEvents(t *testing.T) {
	sock, _ := startFakeMPV(t, fakeMPVOptions{
		endFileAfter:  10 * time.Millisecond,
		endFileReason: "error",
	})
	p := newTestPlayer(t, sock)

	if err := p.Load(context.Background(), Track{URL: "https://x"}); err != nil {
		t.Fatalf("Load: %v", err)
	}
	evs := collectEvents(t, p.Events(), EventError, 2*time.Second)
	last := evs[len(evs)-1]
	if last.Err == nil || last.Err.Error() != "mpv: file failed: unrecognized" {
		t.Fatalf("EventError.Err = %v, want mpv: file failed: unrecognized", last.Err)
	}
}
