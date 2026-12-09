// Auth command tree: login from several sources, status, refresh, logout.
// OWNED BY TRACK A. All session logic lives in internal/auth; this file
// only wires cobra flags to it and formats output — never cookie values.
package main

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"time"

	"github.com/ojas/musicli/internal/auth"
	"github.com/spf13/cobra"
)

// stdinLimit caps --paste input: a full Google session header is a few
// KiB, so a megabyte is generous while still refusing a stray `cat` of a
// huge file.
const stdinLimit = 1 << 20

// newAuthCmd returns the `auth` root with login/status/refresh/logout.
func newAuthCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "auth",
		Short: "Sign in and manage your YouTube Music session",
	}
	cmd.AddCommand(
		newAuthLoginCmd(),
		newAuthStatusCmd(),
		newAuthRefreshCmd(),
		newAuthLogoutCmd(),
	)
	return cmd
}

// newAuthLoginCmd returns `auth login` with its mutually exclusive source
// flags: --import/--profile, --paste, --cookies-file. With no source flag
// the primary CDP path is announced (not yet integrated).
func newAuthLoginCmd() *cobra.Command {
	var (
		importBrowser string
		profile       string
		paste         bool
		cookiesFile   string
	)
	cmd := &cobra.Command{
		Use:   "login",
		Short: "Sign in from a browser, a pasted Cookie header, or a cookies file",
		RunE: func(c *cobra.Command, args []string) error {
			ctx := c.Context()
			sources := 0
			for _, name := range []string{"import", "paste", "cookies-file"} {
				if c.Flags().Changed(name) {
					sources++
				}
			}
			if sources > 1 {
				return errors.New("pick exactly one of --import, --paste, --cookies-file")
			}
			if profile != "" && !c.Flags().Changed("import") {
				return errors.New("--profile only applies to --import")
			}

			opts := auth.LoginOptions{
				Browser: importBrowser,
				Profile: profile,
				Path:    cookiesFile,
				Stdin:   io.LimitReader(os.Stdin, stdinLimit),
			}
			switch {
			case c.Flags().Changed("import"):
				opts.Source = auth.SourceImport
			case c.Flags().Changed("paste"):
				opts.Source = auth.SourcePaste
			case c.Flags().Changed("cookies-file"):
				opts.Source = auth.SourceFile
			default:
				// Primary path is the dedicated CDP window; its harness is
				// still landing in spike/cdplogin.
				c.Println("auth login: browser sign-in not yet implemented (see spike/cdplogin)")
				c.Println("use a source flag instead: --import [browser] [--profile P], --paste, or --cookies-file F")
				return nil
			}

			name, cookieData, err := auth.Login(ctx, opts)
			if err != nil {
				return err
			}
			vault := auth.NewVault()
			session := auth.Session{
				Source:  string(opts.Source),
				Browser: opts.Browser,
				Profile: opts.Profile,
				Path:    opts.Path,
				Account: name,
				Cookies: string(cookieData),
			}
			if err := auth.SaveSession(ctx, vault, session); err != nil {
				return err
			}
			c.Printf("signed in as %s (%s, stored via %s)\n",
				name, sourceLabel(opts), vault.Source())
			return nil
		},
	}
	cmd.Flags().StringVar(&importBrowser, "import", "",
		"import cookies from a browser: chrome|brave|edge|firefox|safari|chromium|opera|vivaldi|librewolf")
	cmd.Flags().StringVar(&profile, "profile", "", "browser profile name for --import")
	cmd.Flags().BoolVar(&paste, "paste", false, "read a Cookie header from stdin (name=value; name2=value2)")
	cmd.Flags().StringVar(&cookiesFile, "cookies-file", "", "read cookies from a cookies.txt or JSON cookie file")
	return cmd
}

// sourceLabel renders the login source for the confirmation line.
func sourceLabel(opts auth.LoginOptions) string {
	switch opts.Source {
	case auth.SourceImport:
		if opts.Browser != "" {
			return "import " + opts.Browser
		}
		return "import"
	case auth.SourcePaste:
		return "paste"
	case auth.SourceFile:
		return "file"
	default:
		return string(opts.Source)
	}
}

// statusReport is the --json shape of `auth status`; tags keep it stable
// for scripts.
type statusReport struct {
	SignedIn      bool      `json:"signed_in"`
	Account       string    `json:"account,omitempty"`
	Source        string    `json:"source,omitempty"`
	Storage       string    `json:"storage,omitempty"`
	SavedAt       time.Time `json:"saved_at,omitempty"`
	LastValidated time.Time `json:"last_validated,omitempty"`
	LastRotated   time.Time `json:"last_rotated,omitempty"`
	Rotation      string    `json:"rotation"`
}

// newAuthStatusCmd returns `auth status`: signed-in state, account name,
// source, storage backend, last validation, and rotation health. A missing
// session returns errAuthRequired → exit code 2.
func newAuthStatusCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show the stored session",
		RunE: func(c *cobra.Command, args []string) error {
			ctx := c.Context()
			vault := auth.NewVault()
			session, err := auth.LoadSession(ctx, vault)
			if auth.IsNoSession(err) {
				return errAuthRequired
			}
			if err != nil {
				return err
			}
			report := statusReport{
				SignedIn:      true,
				Account:       session.Account,
				Source:        sourceDisplay(session),
				Storage:       vault.Source(),
				SavedAt:       session.SavedAt,
				LastValidated: session.LastValidated,
				LastRotated:   session.LastRotated,
				Rotation:      rotationHealth(session),
			}
			if g.json {
				encoded, err := json.MarshalIndent(report, "", "  ")
				if err != nil {
					return err
				}
				c.Println(string(encoded))
				return nil
			}
			c.Printf("signed in:     yes\n")
			c.Printf("account:       %s\n", report.Account)
			c.Printf("source:        %s\n", report.Source)
			c.Printf("storage:       %s\n", report.Storage)
			c.Printf("saved:         %s\n", formatTime(report.SavedAt))
			c.Printf("last validated:%s\n", formatTime(report.LastValidated))
			c.Printf("rotation:      %s\n", report.Rotation)
			return nil
		},
	}
}

// sourceDisplay enriches the raw source with its parameters, e.g.
// "import chrome".
func sourceDisplay(session auth.Session) string {
	switch session.Source {
	case string(auth.SourceImport):
		if session.Browser != "" {
			return "import " + session.Browser
		}
		return "import"
	case "":
		return "unknown"
	default:
		return session.Source
	}
}

// rotationHealth reads the persisted keep-alive stamps. The loop itself
// only runs inside the TUI process, so a CLI invocation reports the last
// recorded activity rather than live state.
func rotationHealth(session auth.Session) string {
	if session.LastRotated.IsZero() {
		return "idle; never rotated"
	}
	return "idle; last rotation " + session.LastRotated.Format(time.RFC3339)
}

// formatTime renders a timestamp for humans, blank when unset.
func formatTime(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	return t.Format(time.RFC3339)
}

// newAuthRefreshCmd returns `auth refresh`: re-run the source recorded at
// login time, verify, and re-store. Without reusable metadata it tells the
// user to log in again.
func newAuthRefreshCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "refresh",
		Short: "Renew the stored session by re-running the original login source",
		RunE: func(c *cobra.Command, args []string) error {
			ctx := c.Context()
			vault := auth.NewVault()
			session, err := auth.LoadSession(ctx, vault)
			if auth.IsNoSession(err) {
				return errAuthRequired
			}
			if err != nil {
				return err
			}
			opts, reusable := refreshOptions(session)
			if !reusable {
				c.Println("stored session cannot be refreshed automatically; run `ytm-cli auth login` again")
				return nil
			}
			name, cookieData, err := auth.Login(ctx, opts)
			if err != nil {
				return err
			}
			session.Account = name
			session.Cookies = string(cookieData)
			session.SavedAt = time.Now()
			if err := auth.SaveSession(ctx, vault, session); err != nil {
				return err
			}
			c.Printf("refreshed: signed in as %s (%s, stored via %s)\n",
				name, sourceLabel(opts), vault.Source())
			return nil
		},
	}
}

// refreshOptions rebuilds LoginOptions from the envelope's metadata.
// --paste can only re-run when stdin is piped (reading a terminal would
// hang); without metadata the caller must re-login.
func refreshOptions(session auth.Session) (auth.LoginOptions, bool) {
	switch session.Source {
	case string(auth.SourceImport):
		return auth.LoginOptions{
			Source:  auth.SourceImport,
			Browser: session.Browser,
			Profile: session.Profile,
		}, true
	case string(auth.SourceFile):
		if session.Path == "" {
			return auth.LoginOptions{}, false
		}
		return auth.LoginOptions{Source: auth.SourceFile, Path: session.Path}, true
	case string(auth.SourcePaste):
		if stdinIsTerminal() {
			return auth.LoginOptions{}, false
		}
		return auth.LoginOptions{
			Source: auth.SourcePaste,
			Stdin:  io.LimitReader(os.Stdin, stdinLimit),
		}, true
	default: // cdp (not implemented) or unknown metadata
		return auth.LoginOptions{}, false
	}
}

// stdinIsTerminal reports whether stdin is an interactive terminal, where
// blocking for a piped Cookie header would hang the command.
func stdinIsTerminal() bool {
	info, err := os.Stdin.Stat()
	if err != nil {
		return true // can't tell; assume interactive rather than hang
	}
	return info.Mode()&os.ModeCharDevice != 0
}

// newAuthLogoutCmd returns `auth logout`: wipe both storage backends and
// confirm. A partial keyring failure still reports what happened to the
// file so the user knows which copy may remain.
func newAuthLogoutCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "logout",
		Short: "Delete the stored session",
		RunE: func(c *cobra.Command, args []string) error {
			vault := auth.NewVault()
			err := vault.Delete(c.Context())
			if err == nil {
				c.Println("signed out")
				return nil
			}
			// Report the file side's outcome explicitly: Delete joins both
			// sides' errors, so the file cleanup result must not hide.
			fileState := "file session removed"
			if path := vault.FilePath(); path != "" {
				if _, statErr := os.Stat(path); statErr == nil {
					fileState = "file session still present: " + path
				}
			}
			c.Printf("logout incomplete: %s\n%s\n", cleanError(err), fileState)
			return err
		},
	}
}

// cleanError flattens an errors.Join tree to one printable line without
// ever including cookie values (the underlying errors only name entries
// and statuses).
func cleanError(err error) string {
	return strings.TrimSpace(strings.ReplaceAll(err.Error(), "\n", "; "))
}
