// Package tui implements the Bubble Tea application: a lazygit-style panel
// grid (now-playing, playlists, queue, songs) with numbered focus and the
// full keymap from the plan. It runs against the consumer-side interfaces in
// deps.go, so it works today against the mocks in mock.go and is wired to the
// real ytmusic/player/queue backends later without changes here.
package tui

import (
	"os"

	tea "github.com/charmbracelet/bubbletea"
)

// Run launches the TUI and blocks until the user quits. nil deps falls
// back to the mock backends so the surface stays interactive in demos and
// tests; cmd/ytm-cli passes the real wiring from internal/app together
// with its cleanup, which runs after the program exits (mpv shutdown,
// rotation stop, cookie-jar removal).
func Run(opts Options, deps *Deps, cleanup func()) error {
	// main.go already folds NO_COLOR into Options; check it here too so any
	// direct caller (tests, future subcommands) gets the same behaviour.
	if os.Getenv("NO_COLOR") != "" {
		opts.NoColor = true
	}
	if deps == nil {
		mocked, mockCleanup := NewMockDeps()
		deps, cleanup = &mocked, mockCleanup
	}
	if cleanup != nil {
		defer cleanup()
	}

	m, err := newModel(*deps, opts)
	if err != nil {
		return err
	}
	program := tea.NewProgram(m, tea.WithAltScreen())
	_, err = program.Run()
	return err
}
