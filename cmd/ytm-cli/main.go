// Command ytm-cli is a terminal YouTube Music player: a lazygit-style TUI
// plus structured CLI commands. This file owns only the root command, global
// flags, and wiring — each command tree lives in its own file so parallel
// work never collides here.
package main

import (
	"context"
	"errors"
	"net"
	"os"
	"os/exec"

	"github.com/ojas/musicli/internal/app"
	"github.com/ojas/musicli/internal/config"
	"github.com/ojas/musicli/internal/tui"
	"github.com/ojas/musicli/internal/ytmusic"
	"github.com/spf13/cobra"
)

// version is stamped at release time via -ldflags "-X main.version=...".
var version = "dev"

// globalOpts collects persistent flags shared by every subcommand. Output
// format flags (--json/--plain) are honored by commands that print data;
// --no-color additionally honors the NO_COLOR environment variable.
type globalOpts struct {
	json    bool
	plain   bool
	noColor bool
	verbose bool
}

var g globalOpts

// errAuthRequired marks commands that need a signed-in session; it maps to a
// distinct exit code so scripts can branch on it.
var errAuthRequired = errors.New("not signed in: run `ytm-cli auth login`")

func main() {
	root := &cobra.Command{
		Use:   "ytm-cli",
		Short: "Terminal YouTube Music player",
		Long: `ytm-cli plays YouTube Music in your terminal: a lazygit-style TUI
(panels for now-playing, playlists, queue and songs) plus structured CLI
commands for auth, search, library browsing and playback control.`,
		Version:       version,
		SilenceUsage:  true,
		SilenceErrors: false,
		// No subcommand → launch the TUI with the real wiring.
		RunE: func(cmd *cobra.Command, args []string) error {
			// Config is loaded here, not inside the TUI, so a malformed
			// file fails fast with a line-numbered error instead of
			// starting the UI with silently ignored settings.
			cfg, err := config.Load()
			if err != nil {
				return err
			}
			application, err := app.Build(cmd.Context())
			if err != nil {
				return err
			}
			return tui.Run(tui.Options{
				NoColor:  g.noColor || os.Getenv("NO_COLOR") != "",
				Verbose:  g.verbose,
				Theme:    cfg.Theme,
				Keybinds: cfg.Keybinds,
			}, application.Deps, application.Cleanup)
		},
	}

	pf := root.PersistentFlags()
	pf.BoolVar(&g.json, "json", false, "machine-readable JSON output where supported")
	pf.BoolVar(&g.plain, "plain", false, "single-line plain output where supported")
	pf.BoolVar(&g.noColor, "no-color", false, "disable ANSI color (also honors NO_COLOR)")
	pf.BoolVarP(&g.verbose, "verbose", "v", false, "verbose diagnostics")

	root.AddCommand(
		newAuthCmd(),
		newAPICmd(),
		newLibraryCmd(),
		newDoctorCmd(),
		newControlCmd(),
	)

	if err := root.Execute(); err != nil {
		os.Exit(exitCode(err))
	}
}

// exitCode maps errors to stable process exit codes so scripts can rely on
// them: 0 ok, 1 generic, 2 auth required, 3 not found, 4 network, 5 missing
// dependency. Documented in README.
func exitCode(err error) int {
	switch {
	case err == nil:
		return 0
	case errors.Is(err, errAuthRequired):
		return 2
	case errors.Is(err, ytmusic.ErrNotFound):
		return 3
	case errors.Is(err, exec.ErrNotFound):
		return 5
	case errors.Is(err, context.DeadlineExceeded):
		return 4
	default:
		var netErr net.Error
		if errors.As(err, &netErr) {
			return 4
		}
		return 1
	}
}
