// Package player defines the playback contract shared by the TUI, the CLI
// control commands, and concrete backends (mpv over JSON IPC). The interface
// is declared here — with no mpv dependency — so the TUI can be developed
// and tested against a fake backend (Track D), while Track C implements
// MPVPlayer in this same package.
package player

import "context"

// Track is a playable item. Fields are display-ready (already localized/
// trimmed by the parser layer). VideoID is the stable key for dedupe and
// resume logic.
type Track struct {
	VideoID   string  `json:"video_id"`
	Title     string  `json:"title"`
	Artist    string  `json:"artist,omitempty"`
	Album     string  `json:"album,omitempty"`
	DurationS float64 `json:"duration_s"` // 0 = unknown
	// URL is the playable address handed to the backend (mpv stream/page URL).
	// When empty the backend derives one from VideoID — added by Track C so
	// the caller can pass a pre-resolved stream URL without changing the
	// Player interface.
	URL string `json:"url,omitempty"`
}

// State is the coarse playback state shown in the UI.
type State int

const (
	StateIdle State = iota
	StatePlaying
	StatePaused
)

// EventKind discriminates Event.
type EventKind int

const (
	// EventFileLoaded fires when a track's audio is ready (metadata known).
	EventFileLoaded EventKind = iota
	// EventTimePos fires on position updates (~15 Hz from mpv).
	EventTimePos
	// EventPause fires when pause toggles.
	EventPause
	// EventEndOfFile fires when the current track finishes naturally.
	EventEndOfFile
	// EventError carries a backend failure (stream died, mpv exited…).
	EventError
)

// Event is a single playback notification. Which fields are set depends on
// Kind: TimePos → Position; Pause → Paused; Error → Err.
type Event struct {
	Kind     EventKind
	Position float64
	Paused   bool
	Err      error
}

// Player is the backend contract. Implementations must be safe for use from
// the Bubble Tea update loop (all methods called from a single goroutine),
// except Events, which is fed by the backend's own reader goroutine.
type Player interface {
	// Load starts playback of t, replacing the current item.
	Load(ctx context.Context, t Track) error
	// Pause suspends playback.
	Pause() error
	// Resume continues playback.
	Resume() error
	// Toggle flips pause/play.
	Toggle() error
	// SeekBy moves the playhead by delta seconds (negative rewinds).
	SeekBy(deltaS float64) error
	// SetVolume sets absolute volume 0-100.
	SetVolume(pct int) error
	// Stop ends playback and returns to idle (mpv stays alive).
	Stop() error
	// Snapshot returns the current state for one-shot rendering.
	Snapshot() Snapshot
	// Events returns the backend's event stream. Single consumer.
	Events() <-chan Event
	// Close tears the backend down (kills mpv, removes sockets).
	Close() error
}

// Snapshot describes the current playhead and track.
type Snapshot struct {
	State    State
	Track    Track
	Position float64
	Volume   int
}
