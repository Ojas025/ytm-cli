package ctlsocket

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sync/atomic"
	"time"
)

// Client is the CLI side of the protocol: one request per connection, which
// keeps the client stateless and lets the server's per-connection goroutine
// model stay trivial.
type Client struct {
	// Path is the socket file. Empty means DefaultPath().
	Path string
	// nextID sequences request ids so a stray or duplicated response can
	// be detected rather than misattributed.
	nextID atomic.Int64
}

// NewClient returns a client for path ("" → DefaultPath()).
func NewClient(path string) *Client {
	return &Client{Path: path}
}

func (c *Client) socketPath() string {
	if c.Path == "" {
		return DefaultPath()
	}
	return c.Path
}

// Do sends one command and waits for its response.
//
// A failed dial means nobody is listening and is typed ErrNoInstance so the
// CLI can print "no ytm-cli instance running" (exit non-zero) instead of a
// raw syscall error. A dial that succeeds but then errors is a different
// failure: the instance is alive, the command failed.
func (c *Client) Do(ctx context.Context, cmd string, args ...string) (Result, error) {
	dialer := net.Dialer{Timeout: DialTimeout}
	conn, err := dialer.DialContext(ctx, "unix", c.socketPath())
	if err != nil {
		return Result{}, fmt.Errorf("%w (%s)", ErrNoInstance, c.socketPath())
	}
	defer conn.Close()

	req := Request{ID: int(c.nextID.Add(1)), Cmd: cmd, Args: args}
	payload, err := json.Marshal(req)
	if err != nil {
		return Result{}, err
	}
	// Bounded by DialTimeout already for the connect; the write and read
	// below get the remaining context deadline when the caller set one,
	// otherwise the protocol's own read deadline applies.
	deadline := time.Now().Add(ReadTimeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	_ = conn.SetDeadline(deadline)
	if _, err := conn.Write(append(payload, '\n')); err != nil {
		return Result{}, fmt.Errorf("ctlsocket: write: %w", err)
	}

	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		return Result{}, fmt.Errorf("ctlsocket: read: %w", err)
	}
	var resp Response
	if err := json.Unmarshal([]byte(line), &resp); err != nil {
		return Result{}, fmt.Errorf("ctlsocket: decode response: %w", err)
	}
	if resp.ID != req.ID {
		return Result{}, fmt.Errorf("ctlsocket: response id %d does not match request %d", resp.ID, req.ID)
	}
	if !resp.OK {
		return Result{}, &RemoteError{Message: resp.Error}
	}
	data, err := json.Marshal(resp.Result)
	if err != nil {
		return Result{}, err
	}
	// A nil Result marshals to "null"; normalize to an empty payload so
	// Result.Decode reports "no result" instead of decoding null.
	if string(data) == "null" {
		data = nil
	}
	return Result{data: data}, nil
}

// IsNoInstance reports whether err means "the socket does not dial" — the
// signal for control commands to print their friendly message.
func IsNoInstance(err error) bool { return errors.Is(err, ErrNoInstance) }
