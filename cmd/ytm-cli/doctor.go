package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os/exec"
	"strings"
	"time"

	"github.com/ojas/musicli/internal/auth"
	"github.com/ojas/musicli/internal/ctlsocket"
	"github.com/spf13/cobra"
)

// Exec lookups are package vars so tests substitute fakes without touching
// PATH or the network.
var (
	execLookPath = exec.LookPath
	runVersion   = func(ctx context.Context, bin string) (string, error) {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, bin, "--version").Output()
		if err != nil {
			return "", err
		}
		line := strings.SplitN(string(out), "\n", 2)[0]
		return strings.TrimSpace(line), nil
	}
	networkProbe = func(ctx context.Context) error {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodHead, "https://music.youtube.com", nil)
		if err != nil {
			return err
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return err
		}
		resp.Body.Close()
		if resp.StatusCode >= 500 {
			return fmt.Errorf("music.youtube.com returned %d", resp.StatusCode)
		}
		return nil
	}
)

// check is one doctor line. The remedy is the point: doctor exists so a
// user who hits a failure knows the exact next command to run.
type check struct {
	Name    string `json:"name"`
	OK      bool   `json:"ok"`
	Warn    bool   `json:"warn,omitempty"`
	Detail  string `json:"detail"`
	Remedy  string `json:"remedy,omitempty"`
}

// newDoctorCmd builds `doctor`: dependency, session, network and instance
// checks. Exit 0 when nothing FAILs (warnings allowed), 1 otherwise — so
// `ytm-cli doctor && ytm-cli` is a valid pre-flight in scripts.
func newDoctorCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "doctor",
		Short: "Check dependencies, auth and network",
		Long: `Doctor verifies everything ytm-cli needs at runtime: mpv, yt-dlp,
a JavaScript runtime for yt-dlp's player scripts, the credential store,
your stored session, reachability of music.youtube.com, and whether a
ytm-cli instance is already running.`,
		RunE: func(c *cobra.Command, args []string) error {
			ctx := c.Context()
			checks := []check{
				detectBinary(ctx, "mpv", "install mpv (https://mpv.io or your package manager)"),
				detectYtdlp(ctx),
				detectJSRuntime(ctx),
				detectSession(ctx),
				detectNetwork(ctx),
				detectInstance(),
			}
			failed := false
			for _, ck := range checks {
				if !ck.OK && !ck.Warn {
					failed = true
				}
			}
			if g.json {
				encoded, err := json.MarshalIndent(checks, "", "  ")
				if err != nil {
					return err
				}
				c.Println(string(encoded))
			} else {
				for _, ck := range checks {
					c.Println(formatCheck(ck))
				}
			}
			if failed {
				return errDoctor
			}
			return nil
		},
	}
}

// errDoctor is the generic failure marker; the per-check output has already
// been printed, so SilenceUsage keeps the error line short.
var errDoctor = fmt.Errorf("doctor found problems")

// detectBinary reports whether a required binary is on PATH and its version.
func detectBinary(ctx context.Context, name, remedy string) check {
	path, err := execLookPath(name)
	if err != nil {
		return check{Name: name, Detail: "not found", Remedy: remedy}
	}
	detail := path
	if version, verr := runVersion(ctx, path); verr == nil {
		detail = version
	}
	return check{Name: name, OK: true, Detail: detail}
}

// detectYtdlp treats yt-dlp as required (mpv's ytdl hook shells out to it)
// and warns when it predates the player_js_variant cutoff the stream path
// relies on — a warning, not a failure: older yt-dlp still plays most
// tracks, it just misses newer player quirks.
func detectYtdlp(ctx context.Context) check {
	ck := detectBinary(ctx, "yt-dlp", "install yt-dlp (pipx install yt-dlp or your package manager)")
	if !ck.OK {
		return ck
	}
	// yt-dlp prints e.g. "2026.08.19"; compare as a date-ish string.
	if idx := strings.IndexAny(ck.Detail, "0123456789"); idx >= 0 {
		ver := ck.Detail[idx:]
		if len(ver) >= 10 && ver < minSupportedYtdlp {
			ck.Warn = true
			ck.Remedy = "update yt-dlp (yt-dlp -U) — older versions miss newer YouTube player changes"
		}
	}
	return ck
}

// minSupportedYtdlp is the oldest yt-dlp release the stream path was
// verified against; below it, player_js_variant handling may be missing.
const minSupportedYtdlp = "2026.11.23"

// detectJSRuntime: yt-dlp's YouTube extractor needs a JS runtime to solve
// player challenges (node/deno/quickjs). Missing → warn with the exact fix,
// because yt-dlp still resolves many tracks without it.
func detectJSRuntime(ctx context.Context) check {
	for _, bin := range []string{"node", "deno", "quickjs", "qjs"} {
		if path, err := execLookPath(bin); err == nil {
			detail := path
			if version, verr := runVersion(ctx, path); verr == nil {
				detail = version
			}
			return check{Name: "js-runtime", OK: true, Detail: detail}
		}
	}
	return check{
		Name:   "js-runtime",
		Detail: "node, deno and quickjs all missing",
		Remedy: "install node (or deno) so yt-dlp can solve YouTube player challenges",
	}
}

// detectSession reports sign-in state from the vault. Never prints cookie
// material — only what auth.Status already exposes.
func detectSession(ctx context.Context) check {
	vault := auth.NewVault()
	session, err := auth.LoadSession(ctx, vault)
	switch {
	case err == nil:
		detail := "signed in"
		if session.Account != "" {
			detail = "signed in as " + session.Account
		}
		return check{Name: "session", OK: true, Detail: detail + " (" + vault.Source() + ")"}
	case auth.IsNoSession(err):
		// Not signed in is a warning, not a failure: anonymous browsing and
		// most playback work, and `doctor && ytm-cli` should pass pre-login.
		return check{
			Name:   "session",
			OK:     true,
			Warn:   true,
			Detail: "not signed in",
			Remedy: "ytm-cli auth login   (or: --import <browser>, --paste, --cookies-file)",
		}
	default:
		return check{
			Name:   "session",
			Detail: "unreadable: " + err.Error(),
			Remedy: "ytm-cli auth login  (recreates the session)",
		}
	}
}

// detectNetwork proves reachability of the API host; a HEAD to the SPA is
// enough (the app never needs a 2xx from it, just a non-5xx answer).
func detectNetwork(ctx context.Context) check {
	if err := networkProbe(ctx); err != nil {
		return check{
			Name:   "music.youtube.com",
			Detail: err.Error(),
			Remedy: "check network/proxy/VPN — ytm-cli needs music.youtube.com reachable",
		}
	}
	return check{Name: "music.youtube.com", OK: true, Detail: "reachable"}
}

// detectInstance: a running TUI owns the control socket. Not a problem —
// informational, so commands like `ytm-cli now` know where to talk.
func detectInstance() check {
	path := ctlsocket.DefaultPath()
	conn, err := net.DialTimeout("unix", path, ctlsocket.DialTimeout)
	if err != nil {
		return check{Name: "instance", OK: true, Detail: "none running"}
	}
	conn.Close()
	return check{Name: "instance", OK: true, Detail: "running at " + path}
}

// formatCheck renders one aligned line with a glyph, detail and remedy.
func formatCheck(ck check) string {
	glyph := "ok  "
	switch {
	case ck.Warn:
		glyph = "warn"
	case !ck.OK:
		glyph = "FAIL"
	}
	line := fmt.Sprintf("[%s] %-18s %s", glyph, ck.Name, ck.Detail)
	if ck.Remedy != "" && (!ck.OK || ck.Warn) {
		line += "\n       → " + ck.Remedy
	}
	return line
}
