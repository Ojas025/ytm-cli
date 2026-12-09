// Doctor command. OWNED BY WAVE 4 (Track E) — replace this stub wholesale.
package main

import "github.com/spf13/cobra"

func newDoctorCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "doctor",
		Short: "Check dependencies, auth and network (stub — Wave 4)",
		RunE: func(c *cobra.Command, args []string) error {
			c.Println("doctor: not implemented yet (Wave 4)")
			return nil
		},
	}
}
