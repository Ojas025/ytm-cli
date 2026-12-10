package ctlsocket

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"time"
)

// Server owns the unix socket: it binds once at startup, accepts
// connections, and gives every connection its own goroutine so one slow
// client never blocks the others (the TUI is the server — it must stay
// responsive while a CLI client misbehaves).
type Server struct {
	// Path is the socket file. Empty means DefaultPath().
	Path string
}

// NewServer returns a server bound to path ("" → DefaultPath()).
func NewServer(path string) *Server {
	return &Server{Path: path}
}

func (s *Server) socketPath() string {
	if s.Path == "" {
		return DefaultPath()
	}
	return s.Path
}

// Serve binds the socket and runs the accept loop until ctx is cancelled.
//
// Startup order matters for stale-socket recovery: a crashed earlier run
// leaves the file behind, but so does a live instance. So probe first —
// if the path dials, someone is home and we return ErrAlreadyRunning; if
// it does not dial, the file is stale and safe to unlink before binding.
func (s *Server) Serve(ctx context.Context, handler HandlerFunc) error {
	if handler == nil {
		return errors.New("ctlsocket: nil handler")
	}
	path := s.socketPath()

	if conn, err := net.DialTimeout("unix", path, probeTimeout); err == nil {
		_ = conn.Close()
		return fmt.Errorf("%w (%s)", ErrAlreadyRunning, path)
	}
	// Stale file: unlink (ignore "never existed") then bind fresh.
	_ = os.Remove(path)
	ln, err := net.Listen("unix", path)
	if err != nil {
		return fmt.Errorf("ctlsocket: listen %s: %w", path, err)
	}
	// The socket must be private to the user: any local process could
	// otherwise drive playback or read queue state.
	if err := os.Chmod(path, 0o600); err != nil {
		_ = ln.Close()
		_ = os.Remove(path)
		return fmt.Errorf("ctlsocket: chmod %s: %w", path, err)
	}

	// Tear down with the context and always clean the file: a leftover
	// socket path would make the next run's startup probe lie.
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = ln.Close()
		case <-done:
		}
	}()

	acceptErr := acceptLoop(ctx, ln, handler)
	close(done)
	_ = ln.Close()
	_ = os.Remove(path)
	return acceptErr
}

// acceptLoop runs until the listener closes. A close triggered by ctx
// cancellation is a clean shutdown (nil); anything else is reported so the
// caller sees a bind/accept failure instead of silence.
func acceptLoop(ctx context.Context, ln net.Listener, handler HandlerFunc) error {
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return fmt.Errorf("ctlsocket: accept: %w", err)
		}
		go serveConn(ctx, conn, handler)
	}
}

// serveConn handles one connection: one request per line until EOF or the
// connection deadline. A panic in a handler must not take down the TUI, so
// it is recovered and reported as a failed request instead.
func serveConn(ctx context.Context, conn net.Conn, handler HandlerFunc) {
	defer conn.Close()
	// Total-connection deadline first; each line read then tightens its
	// own read deadline on top of it.
	_ = conn.SetDeadline(time.Now().Add(ConnTimeout))

	reader := bufio.NewReader(conn)
	for {
		_ = conn.SetReadDeadline(time.Now().Add(ReadTimeout))
		line, err := readLine(reader, MaxLineBytes)
		if err != nil {
			if errors.Is(err, errLineTooLarge) {
				// Answer before closing so the writer learns why.
				writeResponse(conn, Response{OK: false, Error: err.Error()})
			}
			return // EOF, timeout or oversize: connection is done
		}
		if len(line) == 0 {
			continue // stray newline; nothing to answer
		}
		var req Request
		if err := json.Unmarshal(line, &req); err != nil {
			writeResponse(conn, Response{OK: false, Error: "invalid request json: " + err.Error()})
			continue
		}
		resp := Response{ID: req.ID, OK: true}
		result, err := dispatch(ctx, handler, req)
		if err != nil {
			resp.OK = false
			resp.Error = err.Error()
		} else {
			resp.Result = result
		}
		writeResponse(conn, resp)
	}
}

// dispatch runs the handler with panic recovery: a buggy command must
// degrade to an error response, never a dead TUI.
func dispatch(ctx context.Context, handler HandlerFunc, req Request) (result any, err error) {
	defer func() {
		if r := recover(); r != nil {
			result = nil
			err = fmt.Errorf("ctlsocket: handler panic: %v", r)
		}
	}()
	return handler(ctx, req)
}

// readLine reads up to and including '\n', refusing anything over max
// bytes. It grows the buffer only in bounded steps: a writer that never
// sends a newline is cut off at max instead of being buffered whole.
func readLine(r *bufio.Reader, max int) ([]byte, error) {
	var out []byte
	for {
		frag, err := r.ReadSlice('\n')
		out = append(out, frag...)
		if len(out) > max {
			return nil, errLineTooLarge
		}
		switch {
		case err == nil:
			return out[:len(out)-1], nil // drop the newline
		case errors.Is(err, bufio.ErrBufferFull):
			continue // keep accumulating within the cap
		default:
			return nil, err // EOF or a socket error
		}
	}
}

// writeResponse marshals and writes one line. Best-effort: a client that
// already hung up only loses its own reply.
func writeResponse(conn net.Conn, resp Response) {
	data, err := json.Marshal(resp)
	if err != nil {
		return
	}
	_, _ = conn.Write(append(data, '\n'))
}
