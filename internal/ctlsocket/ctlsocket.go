// Package ctlsocket implements the control plane between CLI clients
// (`ytm-cli play now`, `seek`, …) and a running TUI process: line-delimited
// JSON over a unix socket in the user's runtime directory.
//
// Why a socket file instead of a port: it is per-user (mode 0600), needs no
// port bookkeeping, and the path doubles as the liveness probe — if the file
// dials, an instance is running.
//
// Protocol: one JSON object per line, one request per line.
//
//	→ {"id":1,"cmd":"now","args":[]}
//	← {"id":1,"ok":true,"result":{...}}
//	← {"id":1,"ok":false,"error":"..."}
package ctlsocket

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"
)

// Socket and protocol tuning. Every value is named here so behaviour is
// greppable in one spot; the deadlines exist so a wedged client cannot pin a
// server goroutine forever (the TUI must never be held hostage by a CLI).
const (
	// SocketName is the fixed file name under the runtime dir. Fixed, not
	// random, so clients can find the instance without discovery logic.
	SocketName = "ytm-cli.sock"
	// MaxLineBytes bounds one request line. Generous for any legitimate
	// command (they are a few hundred bytes) but small enough that a
	// hostile or buggy writer cannot make the server allocate unboundedly.
	MaxLineBytes = 64 << 10
	// ReadTimeout is the per-line read deadline on the server side.
	ReadTimeout = 5 * time.Second
	// ConnTimeout caps a whole connection (open → last byte written) so
	// slow-loris clients are cut off even across many small lines.
	ConnTimeout = 10 * time.Second
	// DialTimeout bounds the client's connect attempt: "no instance" must
	// be reported fast, never after a network-stack hang.
	DialTimeout = 2 * time.Second
	// probeTimeout bounds the server's own liveness probe at startup.
	probeTimeout = 500 * time.Millisecond
)

// Typed errors so callers (and exit codes) can distinguish "nobody is
// listening" from a command that failed inside a live instance.
var (
	// ErrAlreadyRunning means the socket dials: another instance owns it.
	ErrAlreadyRunning = errors.New("ctlsocket: another ytm-cli instance is already running")
	// ErrNoInstance means the socket does not dial: start the TUI first.
	ErrNoInstance = errors.New("no ytm-cli instance running")
	// ErrUnknownCommand is returned by Router for a cmd no route claims.
	ErrUnknownCommand = errors.New("ctlsocket: unknown command")
	// errLineTooLarge is server-internal: a request line over MaxLineBytes.
	errLineTooLarge = errors.New("ctlsocket: request line too large")
)

// Request is the client→server envelope. ID lets the client correlate a
// response with its request even though a connection may carry several
// lines; Args are positional strings so the protocol stays trivially
// debuggable by hand (nc + one line of JSON).
type Request struct {
	ID   int      `json:"id"`
	Cmd  string   `json:"cmd"`
	Args []string `json:"args,omitempty"`
}

// Response is the server→client envelope. Result is omitted when the
// command produced nothing (pause/stop), Error is omitted on success —
// the omitempty pair keeps the wire format one-sided and unambiguous.
type Response struct {
	ID     int    `json:"id"`
	OK     bool   `json:"ok"`
	Result any    `json:"result,omitempty"`
	Error  string `json:"error,omitempty"`
}

// Result carries a successful response's payload as raw JSON so the caller
// decodes it into the type it expects (NowResult, QueueResult, …) without
// the protocol package knowing about player types.
type Result struct {
	data json.RawMessage
}

// Bytes returns the raw JSON payload (nil when the command returned none).
func (r Result) Bytes() []byte { return r.data }

// Decode unmarshals the payload into v. An empty payload is an error: a
// caller that asked for data should not silently succeed with zero values.
func (r Result) Decode(v any) error {
	if len(r.data) == 0 {
		return errors.New("ctlsocket: command returned no result")
	}
	return json.Unmarshal(r.data, v)
}

// RemoteError is an ok:false response: the instance is running, but the
// command itself failed (bad args, empty queue, player error).
type RemoteError struct {
	Message string
}

func (e *RemoteError) Error() string { return "ctlsocket: " + e.Message }

// HandlerFunc processes one request and returns the result to marshal.
// Handlers run one goroutine per connection and must be safe for
// concurrent use across connections.
type HandlerFunc func(ctx context.Context, req Request) (any, error)

// Router dispatches requests by command name. It is the glue between the
// generic server and a concrete implementation (see internal/playback):
// the TUI registers its commands once, unknown commands get a uniform
// error instead of each caller re-implementing the switch.
type Router struct {
	mu     sync.RWMutex
	routes map[string]HandlerFunc
}

// NewRouter returns an empty router.
func NewRouter() *Router {
	return &Router{routes: make(map[string]HandlerFunc)}
}

// Handle registers h for cmd. Registering the same cmd twice replaces the
// handler: tests and hot-reload style wiring rely on that being allowed.
func (r *Router) Handle(cmd string, h HandlerFunc) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.routes[cmd] = h
}

// HandleFunc makes Router itself a HandlerFunc: unknown commands surface as
// ErrUnknownCommand so the server can answer ok:false uniformly.
func (r *Router) HandleFunc(ctx context.Context, req Request) (any, error) {
	r.mu.RLock()
	h, ok := r.routes[req.Cmd]
	r.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("%w: %q", ErrUnknownCommand, req.Cmd)
	}
	return h(ctx, req)
}
