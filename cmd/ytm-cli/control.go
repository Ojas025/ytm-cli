// Playback control command tree (thin clients over the control socket).
// OWNED BY WAVE 4 (Track E) — replace this stub wholesale.
package main

import "github.com/spf13/cobra"

func newControlCmd() *cobra.Command {
	root := &cobra.Command{
		Use:   "play",
		Short: "Resume playback (stub — Wave 4)",
		RunE: func(c *cobra.Command, args []string) error {
			c.Println("play: not implemented yet (Wave 4)")
			return nil
		},
	}
	for _, name := range []string{"pause", "toggle", "next", "prev", "stop", "seek", "vol", "queue", "like", "now"} {
		n := name
		root.AddCommand(&cobra.Command{
			Use:   n,
			Short: n + " (stub — Wave 4)",
			RunE: func(c *cobra.Command, args []string) error {
				c.Println(n + ": not implemented yet (Wave 4)")
				return nil
			},
		})
	}
	return root
}
