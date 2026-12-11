package player

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"
)

// Tuning knobs for the IPC client. Every value is named and placed here so
// behaviour is greppable in one spot; the timing constants are grounded in
// the T03 spike measurements (spike/mpv/REPORT.md), not guessed.
const (
	mpvSocketName         = "ytm-cli-mpv.sock"    // socket filename under the runtime dir
	mpvFallbackRuntimeDir = "/tmp"                // used when no runtime dir is available
	xdgRuntimeDirEnv      = "XDG_RUNTIME_DIR"     // standard per-user runtime dir variable
	runtimeDirPattern     = "/run/user/%d"        // Linux fallback when XDG is unset
	mpvDefaultYtdlFormat  = "bestaudio/best"      // same default --no-video implies (spike §3)
	mpvEventBuffer        = 256                   // ~17s of 15 Hz time-pos before reader backpressure
	mpvDefaultVolume      = 100                   // mpv's own default; seeds Snapshot until set
	mpvSocketWaitTimeout  = 5 * time.Second       // spike: socket live within 50-100ms
	mpvSocketPollInterval = 50 * time.Millisecond // dial retry cadence while waiting for the socket
	mpvCloseTimeout       = 3 * time.Second       // spike: `quit` exits cleanly well inside this
	mpvCommandTimeout     = 10 * time.Second      // floor: first-audio latency alone measured ~5s
	mpvLineBufferSize     = 1024 * 1024           // max IPC line (a huge playlist reply)
	mpvOutputTailBytes    = 4096                  // bounded capture of --msg-level=all=v output
	volumeMin             = 0
	volumeMax             = 100
)

// observe_property ids. mpv echoes these back on every property-change event,
// so the mapping from id → property must be stable for the process lifetime.
const (
	propTimePos    = 1
	propDuration   = 2
	propPause      = 3
	propMediaTitle = 4
)

// mpv `end-file` reasons we translate; everything else (stop, quit,
// redirect) is not a natural end and must not trigger auto-advance.
const (
	endReasonEOF   = "eof"
	endReasonError = "error"
)

// ErrPlayerClosed is returned by every command after Close; callers can use
// errors.Is to tell "backend gone" from a real playback failure.
var ErrPlayerClosed = errors.New("mpv: player is closed")

// observedProp pairs an observe_property id with its property name.
type observedProp struct {
	id   int
	name string
}

// observedProperties are subscribed once at startup: position, length,
// pause flag and the real stream title (which may differ from what the
// search result reported).
var observedProperties = []observedProp{
	{propTimePos, "time-pos"},
	{propDuration, "duration"},
	{propPause, "pause"},
	{propMediaTitle, "media-title"},
}

// ipcMessage is one newline-delimited JSON line from mpv. Replies always
// carry request_id; unsolicited events never do — that asymmetry lets the
// reader route a line without guessing, which matters because an `idle`
// event races ahead of command replies (observed in the T03 spike).
type ipcMessage struct {
	Event     string          `json:"event,omitempty"`
	ID        int             `json:"id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Data      json.RawMessage `json:"data,omitempty"` // omitted entirely when the value is unavailable (idle)
	Err       string          `json:"error,omitempty"`
	RequestID *int            `json:"request_id,omitempty"`
	Reason    string          `json:"reason,omitempty"`
	FileError string          `json:"file_error,omitempty"`
}

// ipcReply is the correlated half of ipcMessage: what sendCommand waits for.
type ipcReply struct {
	Data json.RawMessage
	Err  string // mpv's error field: "success" or a failure description
}

// MPVOptions configures NewMPVPlayer. The zero value is usable: socket path
// and ytdl format fall back to the defaults below.
type MPVOptions struct {
	// SocketPath is the --input-ipc-server path. Empty selects
	// os.UserRuntimeDir()/ytm-cli-mpv.sock (falls back to /tmp when the
	// runtime dir is unavailable), keeping the socket out of shared /tmp
	// where possible so parallel sessions cannot collide.
	SocketPath string
	// CookieJarPath, when non-empty, is passed as
	// --ytdl-raw-options=cookies=<path>. The auth layer writes the Netscape
	// jar first (WriteNetscapeJar) — mpv/yt-dlp only ever read the file, so
	// the raw cookie header is never handed to mpv itself.
	CookieJarPath string
	// YtdlFormat overrides yt-dlp's format selection; empty → "bestaudio/best".
	YtdlFormat string
	// ExtraArgs are appended verbatim to mpv's argv (mpv last-wins), e.g.
	// proxy or demuxer overrides.
	ExtraArgs []string
	// Logger receives IPC diagnostics; nil → silent.
	Logger *log.Logger
	// Prefetcher, when non-nil, supplies stream URLs ahead of time (C4): a
	// cache hit makes Load instant, misses keep mpv's lazy ytdl resolution.
	Prefetcher Prefetcher

	// dialOnly skips spawning mpv and connects to an existing socket instead.
	// Unexported test seam: the fake-mpv tests pre-create the listener so CI
	// never needs a real mpv binary.
	dialOnly bool
}

// MPVPlayer implements Player by driving one mpv child process over
// line-delimited JSON IPC. A dedicated reader goroutine owns the socket:
// it correlates replies by request_id and routes unsolicited events onto
// the Events channel, so command senders never assume in-order responses.
type MPVPlayer struct {
	opts   MPVOptions
	logger *log.Logger
	socket string

	cmd      *exec.Cmd
	procDone chan struct{} // closed once cmd.Wait returns
	out      *tailBuffer   // bounded tail of mpv's stdout/stderr

	conn    net.Conn
	writeMu sync.Mutex // serializes socket writes (partial-write safety)

	mu       sync.Mutex // guards snapshot state, pending map, closed flag
	snap     Snapshot
	pending  map[int]chan ipcReply // request_id → waiter
	nextReq  int
	duration float64 // last observed duration (mpv knows the real length)
	title    string  // last observed media-title
	closed   bool

	events  chan Event    // buffered; single consumer (the Conductor)
	closing chan struct{} // closed first by Close to unblock emitters/waiters
	done    chan struct{} // closed when the reader goroutine exits

	closeOnce sync.Once
	closeErr  error
}

// NewMPVPlayer spawns (or, in dialOnly test mode, attaches to) an mpv
// process and subscribes to the observed properties. It returns only once
// the IPC socket answers, so the first Load cannot race process startup.
func NewMPVPlayer(opts MPVOptions) (*MPVPlayer, error) {
	opts = opts.withDefaults()
	p := &MPVPlayer{
		opts:    opts,
		logger:  opts.Logger,
		socket:  opts.SocketPath,
		events:  make(chan Event, mpvEventBuffer),
		closing: make(chan struct{}),
		done:    make(chan struct{}),
		pending: make(map[int]chan ipcReply),
		snap:    Snapshot{State: StateIdle, Volume: mpvDefaultVolume},
	}

	if !opts.dialOnly {
		// A crashed earlier run can leave a stale socket file behind; mpv
		// cannot bind over it, so unlink before spawning. Never do this in
		// dialOnly mode — the fake server owns that path.
		_ = os.Remove(p.socket)
		if err := p.spawn(); err != nil {
			return nil, err
		}
	}

	conn, err := p.dial()
	if err != nil {
		// Include mpv's own output: "socket never appeared" is almost always
		// an mpv-side startup failure (bad flag, missing yt-dlp).
		if p.out != nil && p.out.String() != "" {
			err = fmt.Errorf("%w (mpv output: %s)", err, p.out.String())
		}
		p.killSpawned()
		_ = os.Remove(p.socket)
		return nil, err
	}
	p.conn = conn
	go p.readLoop(conn)

	// Subscribe observers before returning; a failure here means the IPC
	// channel is already broken, so tear everything down rather than hand
	// back a half-alive player.
	for _, prop := range observedProperties {
		if _, err := p.sendCommand(context.Background(), "observe_property", prop.id, prop.name); err != nil {
			_ = p.Close()
			return nil, fmt.Errorf("mpv: observing %s: %w", prop.name, err)
		}
	}
	return p, nil
}

// withDefaults fills the zero-value options; empty YtdlFormat becomes the
// package default so mpv always gets an explicit --ytdl-format.
func (o MPVOptions) withDefaults() MPVOptions {
	if o.SocketPath == "" {
		o.SocketPath = defaultSocketPath()
	}
	if o.YtdlFormat == "" {
		o.YtdlFormat = mpvDefaultYtdlFormat
	}
	return o
}

// defaultSocketPath mirrors os.UserRuntimeDir semantics ($XDG_RUNTIME_DIR,
// else /run/user/<uid> when present) with the mandated /tmp fallback; the
// toolchain in use does not expose os.UserRuntimeDir, so the lookup is
// local. The fallback guarantees a writable location even without XDG.
func defaultSocketPath() string {
	dir := os.Getenv(xdgRuntimeDirEnv)
	if dir == "" {
		if uid := os.Getuid(); uid >= 0 {
			candidate := fmt.Sprintf(runtimeDirPattern, uid)
			if fi, err := os.Stat(candidate); err == nil && fi.IsDir() {
				dir = candidate
			}
		}
	}
	if dir == "" {
		dir = mpvFallbackRuntimeDir
	}
	return filepath.Join(dir, mpvSocketName)
}

// mpvArgs builds argv from options. Order matters: ExtraArgs go last so
// callers can override any default (mpv resolves duplicate flags
// last-wins).
func mpvArgs(opts MPVOptions, socket string) []string {
	args := []string{
		"--idle=yes",         // stay alive between tracks; we drive everything over IPC
		"--no-video",         // audio only; also makes ytdl_hook pick bestaudio (spike §3)
		"--audio-display=no", // never open a window for embedded cover art
		"--input-ipc-server=" + socket,
		"--msg-level=all=v", // verbose output feeds tailBuffer for post-mortems
		"--ytdl-format=" + opts.YtdlFormat,
	}
	if opts.CookieJarPath != "" {
		args = append(args, "--ytdl-raw-options=cookies="+opts.CookieJarPath)
	}
	return append(args, opts.ExtraArgs...)
}

// spawn starts mpv with Pdeathsig (Linux) so an orphaned audio process can
// never outlive a crashed TUI.
func (p *MPVPlayer) spawn() error {
	cmd := exec.Command("mpv", mpvArgs(p.opts, p.socket)...)
	cmd.SysProcAttr = mpvSysProcAttr()
	p.out = &tailBuffer{max: mpvOutputTailBytes}
	cmd.Stdout = p.out
	cmd.Stderr = p.out
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("mpv: failed to start (is mpv installed? see ytm-cli doctor): %w", err)
	}
	p.cmd = cmd
	p.procDone = make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(p.procDone)
	}()
	return nil
}

// dial waits for the IPC socket to appear and connects. The poll loop
// tolerates mpv's startup delay (50-100ms measured) without a fixed sleep.
func (p *MPVPlayer) dial() (net.Conn, error) {
	deadline := time.Now().Add(mpvSocketWaitTimeout)
	var lastErr error
	for {
		conn, err := net.Dial("unix", p.socket)
		if err == nil {
			return conn, nil
		}
		lastErr = err
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("mpv: ipc socket %s not ready after %s: %w", p.socket, mpvSocketWaitTimeout, lastErr)
		}
		time.Sleep(mpvSocketPollInterval)
	}
}

// killSpawned force-terminates the child on constructor failure paths so a
// broken IPC handshake never leaks a running mpv.
func (p *MPVPlayer) killSpawned() {
	if p.cmd == nil || p.cmd.Process == nil {
		return
	}
	_ = p.cmd.Process.Kill()
	if p.procDone != nil {
		select {
		case <-p.procDone:
		case <-time.After(mpvCloseTimeout):
		}
	}
}

// readLoop is the single owner of the socket read side: it correlates
// replies by request_id and routes events, so command senders never have
// to assume response ordering (idle events race ahead of replies).
func (p *MPVPlayer) readLoop(conn net.Conn) {
	defer func() {
		// Surface unexpected death to the consumer, but stay silent during
		// an intentional Close (which closed `closing` first).
		select {
		case <-p.closing:
		default:
			p.emit(Event{Kind: EventError, Err: errors.New("mpv: ipc connection closed unexpectedly")})
		}
		// done must close last: Close waits on it before closing `events`,
		// guaranteeing no send-on-closed-channel.
		close(p.done)
	}()

	scanner := bufio.NewScanner(conn)
	scanner.Buffer(make([]byte, 0, 64*1024), mpvLineBufferSize)
	for scanner.Scan() {
		line := scanner.Bytes()
		var m ipcMessage
		if err := json.Unmarshal(line, &m); err != nil {
			p.logf("mpv: unparseable ipc line %q: %v", line, err)
			continue
		}
		p.dispatch(m)
	}
	if err := scanner.Err(); err != nil {
		p.logf("mpv: ipc read error: %v", err)
	}
}

// dispatch routes one parsed line: events go to the event handler, replies
// to their correlated waiter. A reply for an already-abandoned request_id
// (caller timed out) is dropped deliberately — the waiter is gone.
func (p *MPVPlayer) dispatch(m ipcMessage) {
	if m.Event != "" {
		p.handleEvent(m)
		return
	}
	if m.RequestID == nil {
		return // not an event and not a correlated reply; nothing to do
	}
	p.mu.Lock()
	ch, ok := p.pending[*m.RequestID]
	if ok {
		delete(p.pending, *m.RequestID)
	}
	p.mu.Unlock()
	if ok {
		ch <- ipcReply{Data: m.Data, Err: m.Err}
	}
}

// handleEvent maps mpv's unsolicited events onto the Event contract. Only
// genuinely user-visible transitions become Events; raw IPC traffic
// (start-file, idle) stays internal because the contract has no kind for it.
func (p *MPVPlayer) handleEvent(m ipcMessage) {
	switch m.Event {
	case "property-change":
		p.handlePropertyChange(m)
	case "file-loaded":
		// mpv's media-title reflects what yt-dlp actually resolved, which can
		// beat the search-result title; prefer it once metadata is in.
		p.mu.Lock()
		if p.title != "" {
			p.snap.Track.Title = p.title
		}
		p.mu.Unlock()
		p.emit(Event{Kind: EventFileLoaded})
	case "end-file":
		// mpv is idle again after any end-file; the conductor decides what
		// (if anything) loads next.
		p.setState(StateIdle)
		switch m.Reason {
		case endReasonEOF:
			p.emit(Event{Kind: EventEndOfFile})
		case endReasonError:
			p.emit(Event{Kind: EventError, Err: fmt.Errorf("mpv: file failed: %s", m.FileError)})
		}
	case "error":
		p.setState(StateIdle)
		p.emit(Event{Kind: EventError, Err: fmt.Errorf("mpv: %s", m.Err)})
	case "idle":
		// No EventKind for idleness; state flips on end-file/Stop/Load, so
		// this is only observed for diagnostics (it also races replies —
		// the reason correlation exists).
	}
}

// handlePropertyChange updates the cached snapshot and emits the events the
// contract defines. `data` is omitted when a property is unavailable (e.g.
// time-pos while idle) — that is a no-op, not an error.
func (p *MPVPlayer) handlePropertyChange(m ipcMessage) {
	switch m.Name {
	case "time-pos":
		v, ok := asFloat(m.Data)
		if !ok {
			return
		}
		p.mu.Lock()
		p.snap.Position = v
		p.mu.Unlock()
		p.emit(Event{Kind: EventTimePos, Position: v})
	case "pause":
		v, ok := asBool(m.Data)
		if !ok {
			return
		}
		p.mu.Lock()
		// Ignore the initial false dump while idle: pause=false must not
		// flip an idle player into StatePlaying.
		if p.snap.State != StateIdle {
			if v {
				p.snap.State = StatePaused
			} else {
				p.snap.State = StatePlaying
			}
		}
		p.mu.Unlock()
		p.emit(Event{Kind: EventPause, Paused: v})
	case "duration":
		if v, ok := asFloat(m.Data); ok {
			p.mu.Lock()
			p.duration = v
			p.mu.Unlock()
		}
	case "media-title":
		if s, ok := asString(m.Data); ok {
			p.mu.Lock()
			// Adopt the resolved title only while something is loaded, so a
			// stale dump cannot overwrite the current track's name.
			if p.snap.State != StateIdle {
				p.snap.Track.Title = s
			}
			p.title = s
			p.mu.Unlock()
		}
	}
}

// emit blocks only when the buffer is full AND the player is alive, so the
// reader applies natural backpressure to a slow consumer but exits promptly
// on Close instead of deadlocking.
func (p *MPVPlayer) emit(ev Event) {
	select {
	case p.events <- ev:
	case <-p.closing:
	case <-p.done:
	}
}

// sendCommand writes one command and blocks for its correlated reply. The
// timeout is a last-resort wedge guard (≥10s: first-audio latency alone is
// ~5s), never a playback deadline.
func (p *MPVPlayer) sendCommand(ctx context.Context, args ...any) (ipcReply, error) {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return ipcReply{}, ErrPlayerClosed
	}
	p.nextReq++
	id := p.nextReq
	ch := make(chan ipcReply, 1)
	p.pending[id] = ch
	p.mu.Unlock()

	payload, err := json.Marshal(map[string]any{"command": args, "request_id": id})
	if err != nil {
		p.dropPending(id)
		return ipcReply{}, err
	}
	payload = append(payload, '\n')

	p.writeMu.Lock()
	_, err = p.conn.Write(payload)
	p.writeMu.Unlock()
	if err != nil {
		p.dropPending(id)
		return ipcReply{}, fmt.Errorf("mpv: ipc write: %w", err)
	}

	ctx, cancel := context.WithTimeout(ctx, mpvCommandTimeout)
	defer cancel()
	select {
	case rep := <-ch:
		if rep.Err != "" && rep.Err != "success" {
			return rep, fmt.Errorf("mpv: %s", rep.Err)
		}
		return rep, nil
	case <-ctx.Done():
		p.dropPending(id)
		return ipcReply{}, fmt.Errorf("mpv: no reply for %v: %w", args, ctx.Err())
	case <-p.closing:
		p.dropPending(id)
		return ipcReply{}, ErrPlayerClosed
	case <-p.done:
		p.dropPending(id)
		return ipcReply{}, ErrPlayerClosed
	}
}

// dropPending abandons a waiter after timeout/shutdown; a late reply then
// finds no channel and is dropped by dispatch.
func (p *MPVPlayer) dropPending(id int) {
	p.mu.Lock()
	delete(p.pending, id)
	p.mu.Unlock()
}

// Load starts playback of t, replacing the current item. Snapshot state is
// set optimistically before the write and rolled back on failure, because
// file-loaded events (seconds later, after yt-dlp resolution) must never
// observe the previous track.
func (p *MPVPlayer) Load(ctx context.Context, t Track) error {
	// C4: a prefetched URL skips yt-dlp's ~3.4s resolve entirely. A miss is
	// not an error — the watch URL below lets ytdl_hook resolve lazily, so
	// prefetch can only ever improve the wait, never break playback.
	if t.URL == "" {
		if pk, ok := p.opts.Prefetcher.(peeker); ok {
			if r, hit := pk.Peek(t.VideoID); hit {
				t.URL = r.URL
			}
		}
	}
	u := streamURL(t)
	if u == "" {
		return fmt.Errorf("mpv: track %q has neither URL nor VideoID", t.Title)
	}

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return ErrPlayerClosed
	}
	prev := p.snap
	prevTitle, prevDur := p.title, p.duration
	p.snap.Track = t
	p.snap.Position = 0
	p.snap.State = StatePlaying
	p.title = ""
	p.duration = 0
	p.mu.Unlock()

	if _, err := p.sendCommand(ctx, "loadfile", u, "replace"); err != nil {
		p.mu.Lock()
		p.snap, p.title, p.duration = prev, prevTitle, prevDur
		p.mu.Unlock()
		return err
	}
	return nil
}

// streamURL prefers an explicit URL; a bare VideoID falls back to the watch
// page because mpv's ytdl_hook resolves those itself — delegating stream
// resolution to yt-dlp is the entire reason for the mpv backend.
func streamURL(t Track) string {
	if t.URL != "" {
		return t.URL
	}
	if t.VideoID != "" {
		return "https://www.youtube.com/watch?v=" + url.QueryEscape(t.VideoID)
	}
	return ""
}

// Pause suspends playback.
func (p *MPVPlayer) Pause() error { return p.setPause(true) }

// Resume continues playback.
func (p *MPVPlayer) Resume() error { return p.setPause(false) }

// setPause is the shared set_property pause path; it re-reads nothing, so
// callers that need the current value (Toggle) must query it first.
func (p *MPVPlayer) setPause(v bool) error {
	_, err := p.sendCommand(context.Background(), "set_property", "pause", v)
	return err
}

// Toggle queries mpv's actual pause flag rather than a cached copy: the
// cache can drift if a command was lost, and mpv is the source of truth.
func (p *MPVPlayer) Toggle() error {
	rep, err := p.sendCommand(context.Background(), "get_property", "pause")
	if err != nil {
		return err
	}
	var paused bool
	if err := json.Unmarshal(rep.Data, &paused); err != nil {
		return fmt.Errorf("mpv: bad pause property: %w", err)
	}
	return p.setPause(!paused)
}

// SeekBy moves the playhead by delta via mpv's `add`, which is atomic on
// the server side — no read-modify-write race with concurrent ticks.
func (p *MPVPlayer) SeekBy(deltaS float64) error {
	_, err := p.sendCommand(context.Background(), "add", "time-pos", deltaS)
	return err
}

// SetVolume clamps to 0-100 and applies the value; Snapshot reports it only
// after mpv acknowledged the change.
func (p *MPVPlayer) SetVolume(pct int) error {
	if pct < volumeMin {
		pct = volumeMin
	}
	if pct > volumeMax {
		pct = volumeMax
	}
	if _, err := p.sendCommand(context.Background(), "set_property", "volume", pct); err != nil {
		return err
	}
	p.mu.Lock()
	p.snap.Volume = pct
	p.mu.Unlock()
	return nil
}

// Stop ends playback and returns to idle; mpv itself stays alive so the
// next Load is immediate (no respawn latency between tracks).
func (p *MPVPlayer) Stop() error {
	if _, err := p.sendCommand(context.Background(), "stop"); err != nil {
		return err
	}
	p.setState(StateIdle)
	p.mu.Lock()
	p.snap.Position = 0
	p.mu.Unlock()
	return nil
}

// setState flips the coarse playback state under the snapshot lock.
func (p *MPVPlayer) setState(st State) {
	p.mu.Lock()
	p.snap.State = st
	p.mu.Unlock()
}

// Snapshot returns a copy of the last-known properties; mpv fills in the
// real duration once the stream is demuxed, which is strictly better than
// the search result's guess (and the only place it can come from).
func (p *MPVPlayer) Snapshot() Snapshot {
	p.mu.Lock()
	defer p.mu.Unlock()
	s := p.snap
	if s.Track.DurationS == 0 && p.duration > 0 {
		s.Track.DurationS = p.duration
	}
	return s
}

// Events returns the backend's event stream (single consumer: the Conductor).
func (p *MPVPlayer) Events() <-chan Event { return p.events }

// Close tears the backend down: ask mpv to quit, force-kill on a hang,
// unlink the socket, and close the event channel so consumers can observe
// termination. Safe to call repeatedly.
func (p *MPVPlayer) Close() error {
	p.closeOnce.Do(func() { p.closeErr = p.shutdown() })
	return p.closeErr
}

// shutdown implements Close; the ordering matters: `closing` first unblocks
// every emitter/waiter, and `events` is closed only after the reader
// confirmed exit, which makes a send-on-closed-channel impossible.
func (p *MPVPlayer) shutdown() error {
	p.mu.Lock()
	p.closed = true
	p.mu.Unlock()
	close(p.closing)

	var forcedKill bool
	if p.conn != nil {
		// Fire-and-forget quit: no reply correlation, we are leaving.
		if b, err := json.Marshal(map[string]any{"command": []any{"quit"}}); err == nil {
			p.writeMu.Lock()
			_, _ = p.conn.Write(append(b, '\n'))
			p.writeMu.Unlock()
		}
		// Closing our end delivers the buffered quit and then EOF; the
		// reader exits on EOF either way.
		_ = p.conn.Close()
	}

	if p.cmd != nil && p.procDone != nil {
		select {
		case <-p.procDone:
		case <-time.After(mpvCloseTimeout):
			forcedKill = true
			_ = p.cmd.Process.Kill()
			select {
			case <-p.procDone:
			case <-time.After(mpvCloseTimeout):
				p.logf("mpv: process did not die after kill")
			}
		}
	}

	// Wait for the reader before closing the channel it sends on.
	select {
	case <-p.done:
	case <-time.After(mpvCloseTimeout):
		p.logf("mpv: ipc reader did not exit")
	}

	// Always unlink: a stale socket file breaks the next startup.
	_ = os.Remove(p.socket)
	close(p.events)

	if forcedKill {
		return errors.New("mpv: did not exit after quit; force-killed")
	}
	return nil
}

// logf routes diagnostics to the caller's logger, silently if none — tests
// and headless runs must not depend on log output.
func (p *MPVPlayer) logf(format string, args ...any) {
	if p.logger != nil {
		p.logger.Printf(format, args...)
	}
}

// asFloat/asBool/asString decode an optional property-change payload;
// mpv omits `data` entirely when the value is unavailable.
func asFloat(raw json.RawMessage) (float64, bool) {
	if len(raw) == 0 {
		return 0, false
	}
	var v float64
	if err := json.Unmarshal(raw, &v); err != nil {
		return 0, false
	}
	return v, true
}

func asBool(raw json.RawMessage) (bool, bool) {
	if len(raw) == 0 {
		return false, false
	}
	var v bool
	if err := json.Unmarshal(raw, &v); err != nil {
		return false, false
	}
	return v, true
}

func asString(raw json.RawMessage) (string, bool) {
	if len(raw) == 0 {
		return "", false
	}
	var v string
	if err := json.Unmarshal(raw, &v); err != nil {
		return "", false
	}
	return v, true
}

// tailBuffer retains only the last max bytes written, so hours of
// --msg-level=all=v output cannot grow without bound while a failed socket
// wait can still report why mpv died.
type tailBuffer struct {
	mu  sync.Mutex
	b   []byte
	max int
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.b = append(t.b, p...)
	if len(t.b) > t.max {
		t.b = t.b[len(t.b)-t.max:]
	}
	return len(p), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.b)
}
