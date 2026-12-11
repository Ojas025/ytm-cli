package tui

import (
	"context"
	"errors"
	"time"

	"github.com/ojas/musicli/internal/player"
	"github.com/ojas/musicli/internal/ytmusic"
)

// errUnsupported is returned by capability checks when a backend does not
// implement an optional extension; the TUI turns it into a status toast
// instead of failing silently.
var errUnsupported = errors.New("not supported by this backend")

// Library is the read side of YouTube Music the TUI consumes. Every signature
// is copied verbatim from internal/ytmusic so *ytmusic.Client satisfies it
// with no adapter (see the compile-time assertions below) — Track B can evolve
// the client without this file having to change, and integration is a plain
// wiring job in cmd/ytm-cli.
type Library interface {
	Search(ctx context.Context, query string, opts ytmusic.SearchOptions) (ytmusic.SearchResult, error)
	Playlist(ctx context.Context, playlistID string, limit int) (ytmusic.Item, []ytmusic.Item, error)
	LibraryPlaylists(ctx context.Context, limit int, order string) ([]ytmusic.Item, error)
	LibrarySongs(ctx context.Context, limit int, order string) ([]ytmusic.Item, error)
}

// Rater is an optional Library extension. `L` likes a track only when the
// backend implements it; otherwise the TUI toasts "not supported yet", which
// is why Rate is not part of Library itself.
type Rater interface {
	Rate(ctx context.Context, videoID, rating string) error
}

// Playback is the fixed control surface Track D drives. It is a subset of
// player.Player, so the real backend satisfies it unchanged.
type Playback interface {
	Snapshot() player.Snapshot
	Toggle() error
	SeekBy(float64) error
	SetVolume(int) error
	Events() <-chan player.Event
}

// Loader starts playback of a chosen track. It exists as a separate
// capability so a backend that can only report state (the mock in tests, an
// idle mpv) still works for every panel except "enter".
type Loader interface {
	Load(ctx context.Context, t player.Track) error
}

// QueueView is the read-only queue contract. The method set and signatures
// are exactly what *queue.Queue (Track C) implements — do not change them.
type QueueView interface {
	Snapshot() []player.Track
	CurrentIndex() int
	Len() int
}

// QueueEditor is the optional write side of the queue. All methods are pure
// queue-state mutations: they never touch playback, because the TUI loads
// tracks exclusively through Loader. That keeps one code path for "play this"
// whether it comes from a key press, a queue advance, or a playlist.
//
// NOTE for Track C: if queue.Queue.Next/Prev already load the new track
// internally, drop the TUI's follow-up Load rather than double-loading.
type QueueEditor interface {
	Enqueue(tracks ...player.Track) error
	PlayNext(track player.Track) error
	Remove(index int) error
	Next() error
	Prev() error
	// SetContext replaces the queue with tracks and moves the cursor to index;
	// this is what `enter` means by "replaces queue with list context".
	SetContext(tracks []player.Track, index int) error
	PlayAt(index int) error
}

// QueueSettings owns shuffle/repeat. When a queue does not implement it the
// TUI mirrors the flags locally so the Now Playing indicators still work.
type QueueSettings interface {
	Shuffle() bool
	Repeat() string // "off" | "all" | "one"
	ToggleShuffle() error
	CycleRepeat() error
}

// Compile-time proof that the real backend satisfies these contracts without
// an adapter. If any of these fail, a signature drifted and integration wiring
// in cmd/ytm-cli would break — fix the drift, do not delete the assertion.
var (
	_ Library  = (*ytmusic.Client)(nil)
	_ Rater    = (*ytmusic.Client)(nil)
	_ Playback = (player.Player)(nil)
	_ Loader   = (player.Player)(nil)
)

// Deps is everything the root model reaches for. The three backends may be
// nil (tests, partially wired builds); the model toasts instead of panicking.
type Deps struct {
	Library  Library
	Playback Playback
	Queue    QueueView
	// Now is the model's clock. The progress bar extrapolates the playhead
	// between backend events with it, and tests inject a fixed time so
	// snapshots are deterministic.
	Now func() time.Time
	// Notices carries out-of-band messages from background services (the
	// rotation loop's session-expiry signal) into the status line as toasts.
	// nil disables the subscription; the producer buffers and never blocks
	// on it, so a slow TUI cannot stall auth maintenance.
	Notices <-chan string
}

// Options carries global CLI flags into the TUI. The field names are part of
// the cmd/ytm-cli contract and must not change.
type Options struct {
	NoColor bool
	Verbose bool
	// Theme selects the colour scheme: "dark" (default) or "light" for
	// terminals with a light background. Validated by config.Parse.
	Theme string
	// Keybinds maps action names (keymap field names, e.g. "quit") to
	// space-separated keys, overriding the defaults. An unknown action is
	// an error, not a no-op.
	Keybinds map[string]string
}
