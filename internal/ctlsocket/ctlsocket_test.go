package ctlsocket

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// startServer runs Serve in the background on a fresh socket under the
// test's temp dir and returns a stop that shuts it down cleanly. The wait
// loop exists so no test races the bind: Do must never observe a file that
// is not yet listening.
func startServer(t *testing.T, h HandlerFunc) (string, func()) {
	t.Helper()
	path := filepath.Join(t.TempDir(), SocketName)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- NewServer(path).Serve(ctx, h) }()
	waitForDial(t, path)
	return path, func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Serve returned %v on shutdown", err)
		}
	}
}

func echoHandler() HandlerFunc {
	return func(_ context.Context, req Request) (any, error) {
		return map[string]any{"cmd": req.Cmd, "args": req.Args}, nil
	}
}

// waitForDial blocks until the socket at path accepts a connection, so no
// test races the bind.
func waitForDial(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if conn, err := net.DialTimeout("unix", path, 100*time.Millisecond); err == nil {
			_ = conn.Close()
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("server never bound %s", path)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestRequestResponseRoundTrip pins the basic envelope contract: one Do in,
// an ok:true response out, payload decodable by the caller.
func TestRequestResponseRoundTrip(t *testing.T) {
	path, stop := startServer(t, echoHandler())
	defer stop()

	client := NewClient(path)
	result, err := client.Do(context.Background(), "now", "alpha", "beta")
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	var got struct {
		Cmd  string   `json:"cmd"`
		Args []string `json:"args"`
	}
	if err := result.Decode(&got); err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if got.Cmd != "now" {
		t.Errorf("cmd = %q, want %q", got.Cmd, "now")
	}
	wantArgs := []string{"alpha", "beta"}
	if len(got.Args) != len(wantArgs) || got.Args[0] != wantArgs[0] || got.Args[1] != wantArgs[1] {
		t.Errorf("args = %v, want %v", got.Args, wantArgs)
	}
}

// TestUnknownCommandError pins that an unrouted command answers ok:false
// with a message naming the command — the CLI prints it, not a stack.
func TestUnknownCommandError(t *testing.T) {
	path, stop := startServer(t, NewRouter().HandleFunc)
	defer stop()

	_, err := NewClient(path).Do(context.Background(), "definitely-not-a-command")
	if err == nil {
		t.Fatal("expected an error for an unknown command")
	}
	if !strings.Contains(err.Error(), "unknown command") {
		t.Errorf("error = %q, want it to mention unknown command", err)
	}
	if !strings.Contains(err.Error(), "definitely-not-a-command") {
		t.Errorf("error = %q, want it to name the command", err)
	}
}

// TestStaleSocketRecovery pins the startup probe: a socket file whose
// listener is gone must be unlinked and rebound, not treated as live.
func TestStaleSocketRecovery(t *testing.T) {
	path := filepath.Join(t.TempDir(), SocketName)
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	// Simulate a crashed instance: the file stays behind after close.
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	if err := ln.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("stale socket file missing before test: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- NewServer(path).Serve(ctx, echoHandler()) }()
	waitForDial(t, path)

	result, err := NewClient(path).Do(context.Background(), "now")
	if err != nil {
		t.Fatalf("Do against recovered socket: %v", err)
	}
	if len(result.Bytes()) == 0 {
		t.Fatal("empty result after stale-socket recovery")
	}
	cancel()
	if err := <-done; err != nil {
		t.Errorf("Serve: %v", err)
	}
}

// TestAlreadyRunning pins the typed error when a live instance owns the
// socket: the second server must refuse instead of stealing the path.
func TestAlreadyRunning(t *testing.T) {
	path, stop := startServer(t, echoHandler())
	defer stop()

	err := NewServer(path).Serve(context.Background(), echoHandler())
	if !errors.Is(err, ErrAlreadyRunning) {
		t.Fatalf("Serve = %v, want ErrAlreadyRunning", err)
	}
	// The live instance must survive the refused attempt.
	if _, err := NewClient(path).Do(context.Background(), "now"); err != nil {
		t.Fatalf("live instance broken by second Serve: %v", err)
	}
}

// TestConcurrentRequests pins that per-connection goroutines keep parallel
// clients isolated: every response must match its own request.
func TestConcurrentRequests(t *testing.T) {
	path, stop := startServer(t, echoHandler())
	defer stop()

	const clients = 25
	var wg sync.WaitGroup
	errs := make(chan error, clients)
	for i := 0; i < clients; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			want := fmt.Sprintf("arg-%d", i)
			result, err := NewClient(path).Do(context.Background(), "now", want)
			if err != nil {
				errs <- fmt.Errorf("client %d: %w", i, err)
				return
			}
			var got struct {
				Args []string `json:"args"`
			}
			if err := result.Decode(&got); err != nil {
				errs <- fmt.Errorf("client %d decode: %w", i, err)
				return
			}
			if len(got.Args) != 1 || got.Args[0] != want {
				errs <- fmt.Errorf("client %d got args %v, want [%s]", i, got.Args, want)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}

// TestOversizedLineRejected pins the 64KB cap: a writer that exceeds it
// gets an explicit error response instead of being buffered without bound.
func TestOversizedLineRejected(t *testing.T) {
	path, stop := startServer(t, echoHandler())
	defer stop()

	conn, err := net.DialTimeout("unix", path, DialTimeout)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))

	oversized := strings.Repeat("x", MaxLineBytes+1024)
	if _, err := fmt.Fprintf(conn, "%s\n", oversized); err != nil {
		t.Fatalf("write oversized line: %v", err)
	}
	line, err := readStringWithEOF(conn)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	var resp Response
	if err := json.Unmarshal([]byte(line), &resp); err != nil {
		t.Fatalf("decode response %q: %v", line, err)
	}
	if resp.OK {
		t.Fatal("oversized line accepted, want ok:false")
	}
	if !strings.Contains(resp.Error, "too large") {
		t.Errorf("error = %q, want it to mention the size limit", resp.Error)
	}
}

// readStringWithEOF reads one line, treating a close after the line as
// success — the server answers and then drops the connection.
func readStringWithEOF(conn net.Conn) (string, error) {
	var sb strings.Builder
	buf := make([]byte, 1)
	for {
		n, err := conn.Read(buf)
		if n > 0 {
			if buf[0] == '\n' {
				return sb.String(), nil
			}
			sb.WriteByte(buf[0])
		}
		if err != nil {
			if sb.Len() > 0 {
				return sb.String(), nil
			}
			return "", err
		}
	}
}

// TestNoInstance pins the typed client error when nothing is listening:
// control commands turn it into the friendly "start the TUI" message.
func TestNoInstance(t *testing.T) {
	client := NewClient(filepath.Join(t.TempDir(), "absent.sock"))
	_, err := client.Do(context.Background(), "now")
	if !errors.Is(err, ErrNoInstance) {
		t.Fatalf("Do = %v, want ErrNoInstance", err)
	}
}

// TestServerRemovesSocketOnShutdown pins cleanup: after Serve returns the
// path must be gone, so the next run's startup probe cannot be fooled.
func TestServerRemovesSocketOnShutdown(t *testing.T) {
	path, stop := startServer(t, echoHandler())
	stop()
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("socket still present after shutdown: %v", err)
	}
}
