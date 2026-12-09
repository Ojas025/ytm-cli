// Package tui implements the Bubble Tea application: a lazygit-style panel
// grid (now-playing, playlists, queue, songs) with numbered focus and a
// full keymap. OWNED BY TRACK D — this stub only satisfies the root command
// until the real model lands.
package tui

import "fmt"

// Options carries global CLI flags into the TUI.
type Options struct {
	NoColor bool
	Verbose bool
}

// Run launches the TUI and blocks until the user quits.
func Run(opts Options) error {
	return fmt.Errorf("tui: not implemented yet (Track D)")
}
