// Read-only library/search command tree. OWNED BY TRACK B — replace this
// stub wholesale. All printing must honor --json / --plain global flags.
package main

import "github.com/spf13/cobra"

// newAPICmd returns the `search` root command (plus its --type filters once
// implemented).
func newAPICmd() *cobra.Command {
	return &cobra.Command{
		Use:     "search",
		Aliases: []string{"s"},
		Short:   "Search YouTube Music (stub — Track B)",
		Args:    cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			c.Println("search: not implemented yet (Track B)")
			return nil
		},
	}
}

// newLibraryCmd returns the `playlists` command (and `playlist <id>` once
// implemented).
func newLibraryCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "playlists",
		Short: "List playlists (stub — Track B)",
		RunE: func(c *cobra.Command, args []string) error {
			c.Println("playlists: not implemented yet (Track B)")
			return nil
		},
	}
}
