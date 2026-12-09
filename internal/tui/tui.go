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

// Run launches the TUI and blocks until the user quits. It currently builds
// the root model around mock backends so the whole surface is interactive
// before Tracks A/B/C land; integration swaps Deps, not this package.
func Run(opts Options) error {
	// main.go already folds NO_COLOR into Options; check it here too so any
	// direct caller (tests, future subcommands) gets the same behaviour.
	if os.Getenv("NO_COLOR") != "" {
		opts.NoColor = true
	}
	deps, cleanup := NewMockDeps()
	defer cleanup()

	program := tea.NewProgram(newModel(deps, opts), tea.WithAltScreen())
	_, err := program.Run()
	return err
}
