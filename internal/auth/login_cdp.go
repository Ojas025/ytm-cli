// Seamless CDP login source for `ytm-cli auth login`, ported from the
// proven two-phase harness in spike/cdplogin (see its REPORT.md for the
// evidence behind every decision here).
//
// Two-phase design — Google's risk engine rejects a sign-in that happens
// while a remote-debugging port is attached ("This browser or app may not
// be secure"), so credentials are NEVER entered under CDP:
//
//	Phase 1: the human signs in (2FA included) in an ordinary browser
//	  window launched with NO debugging flag. Completion is detected by
//	  reading cookie NAMES from the profile's SQLite cookie store — names
//	  are plaintext even though values are encrypted at rest.
//	Phase 2: after the window is closed, the SAME profile is relaunched
//	  WITH --remote-debugging-port=0 and the decrypted cookies are read
//	  over CDP (Storage.getCookies; Network.getAllCookies no longer
//	  exists in the protocol), then verified by Login's single
//	  authenticated call (Verify).
//
// Security invariant (matches the spike): this file never prints cookie
// values, the SAPISID secret, or Authorization headers — only names,
// counts, booleans, and statuses, and only to stderr.
package auth

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/storage"
	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/remote"
	"github.com/ojas/musicli/internal/player"
	_ "modernc.org/sqlite" // registers the "sqlite" database/sql driver
)

// Tunables of the two-phase flow. They are named and grouped so the
// REPORT.md rationale (quoted next to each) stays auditable in code.
const (
	// loginURL lands on Google ServiceLogin and continues to
	// music.youtube.com after a successful sign-in (ytm-rs flow).
	loginURL = "https://accounts.google.com/ServiceLogin?service=youtube&continue=https%3A%2F%2Fmusic.youtube.com%2F"

	// musicURL is phase 2's landing page: no login happens there, it
	// just gives the debug session a meaningful target.
	musicURL = "https://music.youtube.com/"

	// cdpPollInterval is how often phase 1 re-reads the cookie DB.
	cdpPollInterval = 2 * time.Second

	// phase1DefaultWait is the phase-1 sign-in timeout. Ten minutes
	// comfortably covers a human doing 2FA on a phone.
	phase1DefaultWait = 10 * time.Minute
	// phase1HintAfter is when we warn about the unobservable
	// "browser may not be secure" interstitial (phase 1 has no CDP, so
	// the page content cannot be inspected — REPORT.md §1).
	phase1HintAfter = 3 * time.Minute
	// phase1Heartbeat repeats the waiting line even when nothing
	// changed, so the operator knows we are alive.
	phase1Heartbeat = 10 * time.Second

	// devToolsLineTimeout bounds the wait for the browser to publish a
	// DevTools websocket endpoint after the phase-2 relaunch.
	devToolsLineTimeout = 30 * time.Second
	// cdpHTTPTimeout bounds each CDP discovery/HTTP call.
	cdpHTTPTimeout = 10 * time.Second

	// cookieFetchFailureLimit consecutive CDP cookie-fetch failures
	// before re-attaching to a fresh page target (the human may close
	// the tab).
	cookieFetchFailureLimit = 3

	// browserGracePeriod is the SIGTERM→SIGKILL grace when closing the
	// browser so the profile singleton lock is released for phase 2.
	browserGracePeriod = 5 * time.Second
	// profileUnlockWait bounds the wait for Chromium to release the
	// profile singleton lock after phase 1 closes.
	profileUnlockWait = 5 * time.Second
	// unlockPoll is how often the singleton lock is re-checked.
	unlockPoll = 200 * time.Millisecond

	// tempProfilePrefix names the disposable profile dir this login
	// creates for itself (plan §1 finding 1: it is deleted after a
	// successful vault save unless --keep-profile says otherwise).
	tempProfilePrefix = "ytm-cli-profile-"

	// warmProgressEvery is how many copied files pass between warm-copy
	// log lines (real profiles hold tens of thousands of files).
	warmProgressEvery = 5000
)

// Typed failures of the CDP source, so callers can tell "the human never
// signed in" from "capture broke" with errors.Is while keeping the cause.
var (
	// ErrSignInTimeout marks phase 1's deadline: no SAPISID-family
	// cookie appeared in time. The message carries the --warm fallback
	// because the undetectable "browser may not be secure" interstitial
	// is the most common cause.
	ErrSignInTimeout = errors.New("sign-in timed out")
	// ErrSignInClosed marks phase 1's "window closed before sign-in was
	// detected" path.
	ErrSignInClosed = errors.New("sign-in window closed before sign-in completed")
	// ErrCaptureFailed marks phase-2 CDP capture failures (launch, no
	// DevTools endpoint, cookie fetch).
	ErrCaptureFailed = errors.New("cookie capture failed")
	// ErrWarmPrecondition marks a failed --warm profile copy (default
	// profile missing or the browser still running).
	ErrWarmPrecondition = errors.New("warm profile unavailable")
	// ErrBrowserNotFound marks a valid --browser name whose executable
	// is not installed / not on PATH.
	ErrBrowserNotFound = errors.New("browser not found")

	// errNoSuchDB signals "cookie database not created yet" — normal
	// during the first seconds of a fresh profile, not an error to
	// shout about.
	errNoSuchDB = errors.New("cookie database not created yet")
)

// sapisidNames are the cookies carrying the SAPISID secret; any one of
// them suffices for SAPISIDHASH (they share the same value). Phase 1
// watches for exactly these names — presence is the sign-in success
// condition, mirroring ytm-rs.
var sapisidNames = []string{"SAPISID", "__Secure-1PAPISID", "__Secure-3PAPISID"}

// phase1WatchNames is the SQL IN-list for the cookie-NAME poll: the
// primary SAPISID-family cookies plus LOGIN_INFO as the secondary
// "reached YouTube after login" signal.
var phase1WatchNames = []string{"SAPISID", "__Secure-1PAPISID", "__Secure-3PAPISID", "LOGIN_INFO"}

// cookieFetchURLs are sampled by the Network.getCookies CDP fallback so
// cookies for both Google and YouTube origins are visible.
var cookieFetchURLs = []string{
	"https://accounts.google.com/",
	"https://www.google.com/",
	"https://music.youtube.com/",
	"https://www.youtube.com/",
}

// cdpBrowserBins maps each accepted --browser name to the executables to
// try on PATH, in preference order — distro packaging differs (Debian
// chromium vs chromium-browser, google-chrome vs google-chrome-stable).
var cdpBrowserBins = map[string][]string{
	"brave":    {"brave"},
	"chrome":   {"google-chrome-stable", "google-chrome", "chrome"},
	"chromium": {"chromium", "chromium-browser"},
	"edge":     {"microsoft-edge-stable", "microsoft-edge", "microsoft-edge-beta"},
}

// cdpBrowserNames lists the accepted --browser names in display order
// (map iteration is randomized, so error messages need a fixed slice).
var cdpBrowserNames = []string{"brave", "chrome", "chromium", "edge"}

// warmProfileSubdir maps a browser name to its default profile location
// under the user config dir (the stock Linux install layout).
var warmProfileSubdir = map[string]string{
	"brave":    filepath.Join("BraveSoftware", "Brave-Browser"),
	"chrome":   "google-chrome",
	"chromium": "chromium",
	"edge":     "microsoft-edge",
}

// warmExcludedDirs are never copied in warm mode: caches dwarf the
// profile and carry no session state. Service Worker is excluded for
// speed too — cookies live in the cookie DB, not in SW storage.
var warmExcludedDirs = map[string]bool{
	"Cache":            true,
	"Code Cache":       true,
	"GPUCache":         true,
	"Service Worker":   true,
	"GrShaderCache":    true,
	"ShaderCache":      true,
	"DawnGraphiteCache": true,
	"DawnWebGPUCache":  true,
}

// warmExcludedFiles are singleton/lock files that must not carry over
// into the copied profile (they point at the old browser instance).
var warmExcludedFiles = map[string]bool{
	"SingletonLock":     true,
	"SingletonSocket":   true,
	"SingletonCookie":   true,
	"DevToolsActivePort": true,
}

// devToolsRe extracts the browser websocket URL from the browser's
// stderr ("DevTools listening on ws://…").
var devToolsRe = regexp.MustCompile(`DevTools listening on (ws://\S+)`)

// loginCDP runs the two-phase seamless sign-in and returns the captured
// cookie jar; Login then applies RequireAuthCookies + Verify like every
// other source. The profile dir is created here (or reused from
// opts.ProfileDir) and reported back through opts.ProfileDirOut so the
// caller can apply the cleanup policy — CleanupProfile — after the vault
// save succeeded; a failing login leaves the profile in place (and logs
// its path) so an interrupted sign-in can be resumed with --profile-dir.
func loginCDP(ctx context.Context, opts LoginOptions) ([]*http.Cookie, error) {
	bin, browserName, err := resolveCDPBrowser(opts.Browser)
	if err != nil {
		return nil, err
	}

	profileDir := strings.TrimSpace(opts.ProfileDir)
	createdByUs := profileDir == ""
	if createdByUs {
		profileDir, err = os.MkdirTemp("", tempProfilePrefix)
		if err != nil {
			return nil, fmt.Errorf("create profile dir: %w", err)
		}
	} else if err := os.MkdirAll(profileDir, 0o700); err != nil {
		return nil, fmt.Errorf("create profile dir: %w", err)
	}
	// Hand the actually-used directory back to the caller (see
	// CleanupProfile); nil is allowed for library-style callers that
	// manage cleanup themselves.
	if opts.ProfileDirOut != nil {
		*opts.ProfileDirOut = profileDir
	}
	cdpLogf("[setup] profile dir: %s (created_by_us=%v warm=%v)", profileDir, createdByUs, opts.Warm)

	if opts.Warm {
		// --warm skips phase 1 entirely by cloning the user's existing
		// signed-in default profile (REPORT.md §1: the fallback when
		// Google's risk engine rejects a fresh-profile sign-in).
		if err := prepareWarmProfile(browserName, profileDir); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrWarmPrecondition, err)
		}
		cdpLogf("[setup] phase 1 skipped: warm profile ready")
	} else {
		// Pre-flight liveness probe: cookie NAMES alone prove nothing —
		// a profile whose session Google invalidated server-side passes
		// name detection instantly and only dies later at Verify. When
		// the profile already carries auth cookies, capture once and
		// Verify now: a live session skips the sign-in window entirely
		// (the seamless path), a dead one forces interactive sign-in
		// with an honest message instead of a 0-second fake success.
		stale := false
		if profileHasAuthCookies(profileDir) {
			probe, perr := phase2Capture(ctx, profileDir, bin)
			if perr == nil {
				if jar := prepareJar(probe); jar != nil {
					if _, verr := Verify(ctx, jar); verr == nil {
						cdpLogf("[setup] existing profile session is live — sign-in window skipped")
						return jar, nil
					}
					stale = true
					cdpLogf("[setup] profile has auth cookies but Google rejects the session (revoked or expired) — interactive sign-in required")
				} else {
					perr = fmt.Errorf("%w: no google/youtube cookies in the profile", ErrCaptureFailed)
				}
			}
			if perr != nil && !stale {
				cdpLogf("[setup] liveness probe skipped: %v", perr)
			}
		}
		if err := phase1(ctx, profileDir, bin, stale, opts.Stdin); err != nil {
			return nil, err
		}
	}

	cookies, err := phase2Capture(ctx, profileDir, bin)
	if err != nil {
		return nil, err
	}
	jar := prepareJar(cookies)
	if jar == nil {
		return nil, fmt.Errorf("%w: no google/youtube cookies in the profile — is it signed in?", ErrCaptureFailed)
	}
	return jar, nil
}

// prepareJar scopes captured cookies to the Google/YouTube family, mints
// the SOCS consent cookie when absent, honours the YTM_SAVE_JAR debug
// hook, and logs NAMES only. Shared by the pre-flight probe and the final
// capture so both paths produce byte-identical jars.
func prepareJar(cookies []*network.Cookie) []*http.Cookie {
	// Scope to the Google/YouTube family; NAMES only are ever logged.
	filtered := filterCookies(cookies, "google.com", "youtube.com")
	// Google answers InnerTube with logged_in=0 when the SOCS consent
	// cookie is absent (observed: account_menu returned the anonymous menu
	// until this was added). A fresh profile that never rendered the
	// consent interstitial never gets one, so mint the accepted-consent
	// value ytm-rs also sends explicitly.
	if !hasCookieName(filtered, "SOCS") {
		filtered = append(filtered, &network.Cookie{
			Name:   "SOCS",
			Value:  "CAISAiAD",
			Domain: ".youtube.com",
			Path:   "/",
		})
	}
	// YTM_SAVE_JAR persists the captured jar as 0600 Netscape format so a
	// verify failure can be debugged with curl against the live endpoint.
	// Debug affordance only — never set in normal use, delete after.
	if p := os.Getenv("YTM_SAVE_JAR"); p != "" {
		if err := player.WriteNetscapeJar(p, jarFromCookies(filtered)); err != nil {
			cdpLogf("[capture] YTM_SAVE_JAR write failed: %v", err)
		} else {
			cdpLogf("[capture] debug jar saved to %s (0600, delete after use)", p)
		}
	}
	names := cookieNames(filtered)
	cdpLogf("[capture] scoped %d google/youtube cookies; names: %s",
		len(names), strings.Join(names, ", "))
	if len(filtered) == 0 {
		// Surfaced by the caller as ErrCaptureFailed — see loginCDP.
		return nil
	}
	return jarFromCookies(filtered)
}

// profileHasAuthCookies reports whether the profile's cookie store already
// carries a SAPISID-family NAME — the same signal watchSignIn uses, and
// equally incapable of proving the session is alive (that is what the
// pre-flight Verify in loginCDP is for).
func profileHasAuthCookies(profileDir string) bool {
	names, err := readCookieNames(cookieDBPath(profileDir))
	if err != nil {
		return false
	}
	for _, n := range sapisidNames {
		if names[n] {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// Phase 1: ordinary sign-in window, no debugging, cookie-NAME watch.
// ---------------------------------------------------------------------------

// phase1 launches the browser with NO remote-debugging flag and waits for
// the human to complete Google sign-in + 2FA. Normal success is a
// SAPISID-family cookie NAME appearing in the profile's SQLite cookie
// store; when stale is set the names already exist but Google rejects the
// session, so the human's explicit confirmation on stdin is the only
// trustworthy signal (name detection would pass in 0 seconds). Either way
// the window is then closed gracefully so the profile is unlocked for
// phase 2.
func phase1(ctx context.Context, profileDir, bin string, stale bool, stdin io.Reader) error {
	cdpLogf("[phase1] entering phase 1: ordinary sign-in window, NO remote debugging (stale_session=%v)", stale)
	if stale {
		fmt.Fprintln(os.Stderr, "The profile's Google session is no longer valid (expired or revoked).")
		fmt.Fprintln(os.Stderr, "Sign in in the browser window, then press Enter here to continue.")
	} else {
		fmt.Fprintln(os.Stderr, "Phase 1: sign in in the browser window (no debugging attached). Waiting...")
	}

	cmd, _, err := launchBrowser(bin, profileDir, loginURL, false)
	if err != nil {
		return fmt.Errorf("%w: launch %s: %v", ErrSignInClosed, filepath.Base(bin), err)
	}
	closed := false
	defer func() {
		if !closed {
			closeBrowser(profileDir, cmd)
		}
	}()

	alive := func() bool { return browserAlive(profileDir, cmd) }
	if stale {
		err = awaitConfirmation(ctx, stdin, alive, phase1DefaultWait, cdpPollInterval)
	} else {
		err = watchSignIn(ctx, profileDir, phase1DefaultWait, cdpPollInterval, alive)
	}
	if err != nil {
		if errors.Is(err, ErrSignInClosed) {
			cdpLogf("[phase1] %v", err)
			cdpLogf("[phase1] If Google showed \"This browser or app may not be secure\", rerun with --warm (close your regular browser first) to copy your existing signed-in profile.")
		}
		return err
	}

	// Success: close the window so the profile singleton lock is
	// released before phase 2 relaunches the same profile.
	cdpLogf("[phase1] closing the sign-in window (SIGTERM, %s grace, then SIGKILL)", browserGracePeriod)
	closeBrowser(profileDir, cmd)
	closed = true
	if err := waitProfileUnlocked(profileDir, profileUnlockWait); err != nil {
		cdpLogf("[phase1] WARNING: %v — phase 2 may fail to start", err)
	}
	cdpLogf("[phase1] done: profile is signed in and unlocked (%s)", profileDir)
	return nil
}

// watchSignIn polls the profile's SQLite cookie store until a
// SAPISID-family cookie NAME appears — the phase-1 success condition
// (values stay encrypted at rest; only names are read, read-only, with a
// busy timeout so the browser's own writes are never disturbed). alive
// reports whether the sign-in window is still open, timeout bounds the
// wait, and poll is the check interval; tests inject a tiny timeout and
// a stub alive to exercise every exit path in milliseconds.
func watchSignIn(ctx context.Context, profileDir string, timeout, poll time.Duration, alive func() bool) error {
	start := time.Now()
	deadline := start.Add(timeout)
	hinted := false
	lastState := ""
	lastPrint := time.Time{}

	for {
		if err := ctx.Err(); err != nil {
			cdpLogf("[phase1] interrupted after %s (signal)", time.Since(start).Round(time.Second))
			return err
		}

		// Did the human close the window before sign-in was detected?
		if alive != nil && !alive() {
			return fmt.Errorf("%w: the browser window was closed before sign-in was detected", ErrSignInClosed)
		}

		dbPath := cookieDBPath(profileDir)
		names, err := readCookieNames(dbPath)
		dbState := "missing"
		if err == nil {
			dbState = "ready"
		} else if !errors.Is(err, errNoSuchDB) {
			dbState = "error: " + err.Error()
		}

		sapisid := false
		for _, n := range sapisidNames {
			if names[n] {
				sapisid = true
				break
			}
		}
		loginInfo := names["LOGIN_INFO"]

		state := fmt.Sprintf("sapisid=%v login_info=%v", sapisid, loginInfo)
		if state != lastState || time.Since(lastPrint) >= phase1Heartbeat {
			cdpLogf("[phase1] waiting: cookie_db=%s %s", dbState, state)
			lastState, lastPrint = state, time.Now()
		}

		if sapisid {
			cdpLogf("[phase1] sign-in detected: SAPISID-family cookie present (login_info=%v, elapsed=%s)",
				loginInfo, time.Since(start).Round(time.Second))
			return nil
		}

		if !hinted && time.Since(start) >= phase1HintAfter {
			hinted = true
			fmt.Fprintln(os.Stderr, "Phase 1 hint: if Google showed \"This browser or app may not be secure\", close the window and rerun with --warm (close your regular browser first) to copy your existing signed-in profile.")
		}

		if time.Now().After(deadline) {
			cdpLogf("[phase1] TIMEOUT: no sign-in after %s — closing the window.", time.Since(start).Round(time.Second))
			return fmt.Errorf("%w: no sign-in after %s; if Google showed \"This browser or app may not be secure\", rerun with --warm (close your regular browser first) to copy your existing signed-in profile, then `auth login --profile-dir <dir>` to resume",
				ErrSignInTimeout, timeout)
		}

		select {
		case <-ctx.Done():
			cdpLogf("[phase1] interrupted after %s (signal)", time.Since(start).Round(time.Second))
			return ctx.Err()
		case <-time.After(poll):
		}
	}
}

// awaitConfirmation is phase 1's success path for a stale session: cookie
// names already exist, so name detection proves nothing and the human's
// explicit "I signed in" (one Enter on stdin) is the signal. It still
// notices a closed window (poll) and the overall timeout so it cannot
// hang forever; a non-interactive stdin fails fast with a rerun hint
// instead of silently consuming the deadline.
func awaitConfirmation(ctx context.Context, stdin io.Reader, alive func() bool, timeout, poll time.Duration) error {
	if stdin == nil {
		stdin = os.Stdin
	}
	start := time.Now()
	confirmation := make(chan error, 1)
	go func() {
		line, err := bufio.NewReader(stdin).ReadString('\n')
		if err != nil && !(errors.Is(err, io.EOF) && len(line) > 0) {
			// EOF with no data means stdin can never confirm (piped /
			// closed) — fail now rather than waiting out the timeout.
			confirmation <- fmt.Errorf("%w: cannot confirm sign-in — stdin is not interactive; rerun `auth login` in a terminal",
				ErrSignInTimeout)
			return
		}
		confirmation <- nil
	}()

	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			cdpLogf("[phase1] interrupted after %s (signal)", time.Since(start).Round(time.Second))
			return ctx.Err()
		case err := <-confirmation:
			if err != nil {
				return err
			}
			cdpLogf("[phase1] sign-in confirmed by operator (elapsed=%s)", time.Since(start).Round(time.Second))
			return nil
		case <-ticker.C:
			if alive != nil && !alive() {
				return fmt.Errorf("%w: the browser window was closed before sign-in was confirmed", ErrSignInClosed)
			}
			if time.Now().After(start.Add(timeout)) {
				return fmt.Errorf("%w: no confirmation after %s", ErrSignInTimeout, timeout)
			}
		}
	}
}

// cookieDBPath returns the Chromium cookie DB. M117+ (Brave 158
// included) keeps it in Default/Network/Cookies; older layouts use
// Default/Cookies. The expected new location is returned when neither
// exists yet so the caller can keep polling a fresh profile.
func cookieDBPath(profileDir string) string {
	for _, rel := range []string{
		filepath.Join("Default", "Network", "Cookies"),
		filepath.Join("Default", "Cookies"),
	} {
		p := filepath.Join(profileDir, rel)
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return filepath.Join(profileDir, "Default", "Network", "Cookies")
}

// readCookieNames reads only cookie NAMES from the profile's SQLite
// store. Values are encrypted at rest (os_crypt / keyring), but names
// are plaintext — all phase 1 needs. The DB is opened read-only with a
// busy timeout so the browser's own writes are never blocked.
func readCookieNames(dbPath string) (map[string]bool, error) {
	if _, err := os.Stat(dbPath); err != nil {
		return nil, errNoSuchDB
	}
	// file: URI so SQLite applies mode=ro itself (a plain path would
	// open read-write). _pragma is executed by the driver after opening.
	dsn := (&url.URL{Scheme: "file", Path: dbPath}).String() +
		"?mode=ro&_pragma=busy_timeout(2000)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	defer db.Close()

	query := fmt.Sprintf("SELECT name FROM cookies WHERE name IN (%s)",
		quoteList(phase1WatchNames))
	rows, err := db.Query(query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	found := map[string]bool{}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		found[n] = true
	}
	return found, rows.Err()
}

// quoteList renders constant cookie names as a SQL IN-list. The inputs
// are compile-time constants of this program, never user input, but the
// quoting is still applied so the helper stays safe if that ever changes.
func quoteList(items []string) string {
	quoted := make([]string, len(items))
	for i, s := range items {
		quoted[i] = "'" + strings.ReplaceAll(s, "'", "''") + "'"
	}
	return strings.Join(quoted, ", ")
}

// ---------------------------------------------------------------------------
// Phase 2: relaunch under remote debugging, CDP capture.
// ---------------------------------------------------------------------------

// phase2Capture relaunches the signed-in profile WITH remote debugging,
// discovers the DevTools endpoint, attaches chromedp to the launched
// tab, and reads the decrypted cookie store over CDP. No Google login
// happens in this phase, so the debug port never observes credentials.
func phase2Capture(ctx context.Context, profileDir, bin string) ([]*network.Cookie, error) {
	cdpLogf("[phase2] entering phase 2: relaunching the same profile WITH remote debugging (no login happens here)")

	cmd, stderrLines, err := launchBrowser(bin, profileDir, musicURL, true)
	if err != nil {
		return nil, fmt.Errorf("%w: launch %s: %v", ErrCaptureFailed, filepath.Base(bin), err)
	}
	stopped := false
	defer func() {
		if !stopped {
			closeBrowser(profileDir, cmd)
		}
	}()

	wsURL, err := waitForDevToolsWS(stderrLines, profileDir)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrCaptureFailed, err)
	}
	port, err := portFromWSURL(wsURL)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrCaptureFailed, err)
	}
	cdpLogf("[phase2] CDP port: %s", port)

	// /json/version is the canonical way to learn the browser websocket
	// URL; the stderr DevTools line is the fallback.
	browserWS, err := fetchBrowserWSURL(port)
	if err != nil {
		cdpLogf("[phase2] /json/version failed (%v); falling back to stderr DevTools URL", err)
		browserWS = wsURL
	} else {
		cdpLogf("[phase2] /json/version OK — browser endpoint discovered")
	}

	tgt, err := pickPageTarget(port)
	if err != nil {
		return nil, fmt.Errorf("%w: list targets: %v", ErrCaptureFailed, err)
	}
	cdpLogf("[phase2] attaching to target %s (%s)", tgt.ID, truncate(tgt.URL, 80))

	allocCtx, allocCancel := remote.NewAllocator(ctx, browserWS)
	defer allocCancel()
	// WithTargetID attaches to the launched tab instead of opening a
	// second one; WithDetachOnCancel stops cleanup from closing it.
	tabCtx, tabCancel := chromedp.NewContext(allocCtx,
		chromedp.WithTargetID(target.ID(tgt.ID)),
		chromedp.WithDetachOnCancel(),
	)
	defer func() { tabCancel() }()

	cookies, mechanism, err := fetchCookiesWithRetry(tabCtx, port, allocCtx, &tabCancel)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrCaptureFailed, err)
	}
	cdpLogf("[phase2] captured %d cookies via %s", len(cookies), mechanism)
	// Detach before killing the browser so chromedp's cleanup does not
	// race the shutdown (both cancels are idempotent; the defers above
	// repeat them safely).
	tabCancel()
	allocCancel()
	closeBrowser(profileDir, cmd)
	stopped = true
	return cookies, nil
}

// fetchCookiesWithRetry reads the browser cookie store over CDP,
// re-attaching to a fresh page target if the tab disappears (the human
// may close it). tabCancel is a pointer because a re-attach replaces the
// cancel func; callers must defer a closure (not the func value) so the
// latest cancel runs.
func fetchCookiesWithRetry(tabCtx context.Context, port string, allocCtx context.Context, tabCancel *context.CancelFunc) ([]*network.Cookie, string, error) {
	var lastErr error
	for attempt := 0; attempt < cookieFetchFailureLimit; attempt++ {
		cookies, mechanism, err := fetchCookies(tabCtx)
		if err == nil {
			cdpLogf("[phase2] cookie fetch via %s succeeded", mechanism)
			return cookies, mechanism, nil
		}
		lastErr = err
		cdpLogf("[phase2] cookie fetch failed (%d/%d): %v", attempt+1, cookieFetchFailureLimit, err)

		(*tabCancel)()
		tgt, terr := pickPageTarget(port)
		if terr != nil {
			lastErr = fmt.Errorf("list targets: %w", terr)
			break
		}
		cdpLogf("[phase2] re-attaching to target %s (%s)", tgt.ID, truncate(tgt.URL, 80))
		newCtx, newCancel := chromedp.NewContext(allocCtx,
			chromedp.WithTargetID(target.ID(tgt.ID)),
			chromedp.WithDetachOnCancel(),
		)
		tabCtx, *tabCancel = newCtx, newCancel
	}
	return nil, "", lastErr
}

// fetchCookies reads the decrypted cookie store over CDP.
// Storage.getCookies is the current browser-wide command
// (Network.getAllCookies was removed from the protocol); Network.getCookies
// with an explicit URL list is the page-target fallback. CDP is
// mandatory: values are encrypted at rest (os_crypt / keyring) — a
// direct DB read yields nothing usable (REPORT.md §3).
func fetchCookies(ctx context.Context) ([]*network.Cookie, string, error) {
	res, err := chromedp.Call(ctx, storage.GetCookies, storage.GetCookiesParams{})
	if err == nil {
		return res.Cookies, "Storage.getCookies", nil
	}
	storageErr := err
	res2, err := chromedp.Call(ctx, network.GetCookies, network.GetCookiesParams{URLs: cookieFetchURLs})
	if err == nil {
		return res2.Cookies, "Network.getCookies", nil
	}
	return nil, "", fmt.Errorf("Storage.getCookies: %v; Network.getCookies: %w", storageErr, err)
}

// waitForDevToolsWS returns the browser websocket URL, preferring the
// "DevTools listening on ws://..." stderr line and falling back to the
// DevToolsActivePort file Chromium writes in the profile root. The file
// is only trusted when its endpoint answers a probe: a previous run may
// have left a stale port file behind (observed in the spike).
func waitForDevToolsWS(lines <-chan string, profileDir string) (string, error) {
	portFile := filepath.Join(profileDir, "DevToolsActivePort")
	deadline := time.After(devToolsLineTimeout)
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()

	var recent []string
	for {
		select {
		case line, ok := <-lines:
			if !ok {
				// Browser exited: one last port-file check, then fail.
				if ws, err := wsFromPortFile(portFile); err == nil && probeDevTools(ws) == nil {
					return ws, nil
				}
				return "", fmt.Errorf("browser exited before publishing a DevTools endpoint; recent output: %s",
					strings.Join(tail(recent, 8), " | "))
			}
			recent = append(recent, line)
			if m := devToolsRe.FindStringSubmatch(line); m != nil {
				return m[1], nil
			}
		case <-ticker.C:
			if ws, err := wsFromPortFile(portFile); err == nil && probeDevTools(ws) == nil {
				return ws, nil
			}
		case <-deadline:
			return "", fmt.Errorf("no DevTools endpoint after %s; recent output: %s",
				devToolsLineTimeout, strings.Join(tail(recent, 8), " | "))
		}
	}
}

// wsFromPortFile parses DevToolsActivePort: line 1 = port, line 2 =
// browser path (e.g. /devtools/browser/<uuid>).
func wsFromPortFile(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) < 2 {
		return "", errors.New("malformed DevToolsActivePort")
	}
	return fmt.Sprintf("ws://127.0.0.1:%s%s", strings.TrimSpace(lines[0]), strings.TrimSpace(lines[1])), nil
}

// portFromWSURL extracts the debug port from a ws://127.0.0.1:<port>/...
// URL so HTTP discovery endpoints can be queried.
func portFromWSURL(ws string) (string, error) {
	u, err := url.Parse(ws)
	if err != nil {
		return "", fmt.Errorf("parse DevTools URL: %w", err)
	}
	port := u.Port()
	if port == "" {
		return "", fmt.Errorf("DevTools URL has no port: %s", ws)
	}
	return port, nil
}

// probeDevTools checks that a DevTools websocket URL's HTTP discovery
// endpoint actually answers, so a stale DevToolsActivePort file cannot
// be mistaken for a live browser.
func probeDevTools(ws string) error {
	port, err := portFromWSURL(ws)
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get(devToolsHTTP(port) + "/json/version")
	if err != nil {
		return err
	}
	resp.Body.Close()
	return nil
}

// fetchBrowserWSURL asks the browser for its own websocket URL via
// GET /json/version — the canonical discovery method.
func fetchBrowserWSURL(port string) (string, error) {
	var v struct {
		WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
	}
	if err := httpGetJSON(devToolsHTTP(port)+"/json/version", &v); err != nil {
		return "", err
	}
	if v.WebSocketDebuggerURL == "" {
		return "", errors.New("/json/version returned no webSocketDebuggerUrl")
	}
	return v.WebSocketDebuggerURL, nil
}

// pageTarget mirrors the fields we need from GET /json/list entries.
type pageTarget struct {
	ID   string `json:"id"`
	Type string `json:"type"`
	URL  string `json:"url"`
}

// pickPageTarget prefers the launched page (Google login or music),
// then any page — the tab a chromedp session should attach to.
func pickPageTarget(port string) (pageTarget, error) {
	var targets []pageTarget
	if err := httpGetJSON(devToolsHTTP(port)+"/json/list", &targets); err != nil {
		return pageTarget{}, err
	}
	var firstPage *pageTarget
	for i := range targets {
		t := &targets[i]
		if t.Type != "page" {
			continue
		}
		if strings.HasPrefix(t.URL, "https://accounts.google.com/") || strings.HasPrefix(t.URL, musicURL) {
			return *t, nil
		}
		if firstPage == nil {
			firstPage = t
		}
	}
	if firstPage != nil {
		return *firstPage, nil
	}
	return pageTarget{}, errors.New("no page targets found")
}

// ---------------------------------------------------------------------------
// Browser launch / lifecycle.
// ---------------------------------------------------------------------------

// launchBrowser starts the browser with a dedicated profile. With
// debug=true it also passes --remote-debugging-port=0 (phase 2 only —
// phase 1 must run with NO debugging flag or Google's risk engine
// rejects the sign-in). Flags deliberately exclude --enable-automation
// (it sets navigator.webdriver, a bot signal) and always disable
// DeviceBoundSessions so captured cookies stay usable from plain HTTP
// clients (plan §1 finding 1; Windows best-effort). Returns the process
// plus a channel streaming stderr (the DevTools line lives there).
func launchBrowser(bin, profileDir, pageURL string, debug bool) (*exec.Cmd, <-chan string, error) {
	args := []string{
		"--user-data-dir=" + profileDir,
	}
	if debug {
		args = append(args, "--remote-debugging-port=0")
	}
	args = append(args,
		"--no-first-run",
		"--no-default-browser-check",
		"--disable-features=DeviceBoundSessions,EnableBoundSessionCredentials",
		pageURL,
	)
	cdpLogf("[launch] %s flags: %s", filepath.Base(bin), strings.Join(args[:len(args)-1], " "))
	cmd := exec.Command(bin, args...)
	// Own process group so cleanup can kill the browser and all its
	// children without touching our own group.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, nil, err
	}
	lines := make(chan string, 128)
	go func() {
		defer close(lines)
		sc := bufio.NewScanner(stderr)
		for sc.Scan() {
			// Non-blocking: phase 1 never reads this channel, and a
			// full buffer must not stall the browser's stderr pipe. The
			// DevTools line (phase 2) arrives within the first lines.
			select {
			case lines <- sc.Text():
			default:
			}
		}
	}()
	return cmd, lines, nil
}

// closeBrowser terminates the browser gracefully: SIGTERM to the process
// group, up to browserGracePeriod, then SIGKILL — so the profile is
// released for phase 2. Falls back to the profile's singleton-lock
// owner when the spawned process already exited (the URL was forwarded
// to an existing instance).
func closeBrowser(profileDir string, cmd *exec.Cmd) {
	if processAlive(cmd) {
		stopBrowser(cmd)
		return
	}
	if pid, ok := lockPID(profileDir); ok && pidAlive(pid) {
		cdpLogf("[cleanup] spawned process exited earlier; stopping browser pid %d", pid)
		_ = syscall.Kill(pid, syscall.SIGTERM)
		deadline := time.Now().Add(browserGracePeriod)
		for time.Now().Before(deadline) && pidAlive(pid) {
			time.Sleep(unlockPoll)
		}
		if pidAlive(pid) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			time.Sleep(unlockPoll)
		}
	}
}

// stopBrowser terminates the browser's whole process group (SIGTERM,
// then SIGKILL after the grace period) so no orphaned children keep the
// debug port open.
func stopBrowser(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	pgid, pgerr := syscall.Getpgid(cmd.Process.Pid)
	signalGroup := func(sig syscall.Signal) error {
		if pgerr == nil {
			return syscall.Kill(-pgid, sig)
		}
		return cmd.Process.Signal(sig)
	}
	_ = signalGroup(syscall.SIGTERM)

	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	select {
	case <-done:
		cdpLogf("[cleanup] browser stopped")
	case <-time.After(browserGracePeriod):
		_ = signalGroup(syscall.SIGKILL)
		<-done
		cdpLogf("[cleanup] browser force-killed after grace period")
	}
}

// processAlive reports whether the spawned process is still running,
// using the zombie-aware probe (a closed window leaves an unreaped
// child behind — see pidAlive).
func processAlive(cmd *exec.Cmd) bool {
	if cmd == nil || cmd.Process == nil {
		return false
	}
	return pidAlive(cmd.Process.Pid)
}

// browserAlive reports whether a browser instance is still using the
// profile: either the process we spawned, or the owner of the profile
// singleton lock.
func browserAlive(profileDir string, cmd *exec.Cmd) bool {
	if processAlive(cmd) {
		return true
	}
	pid, ok := lockPID(profileDir)
	return ok && pidAlive(pid)
}

// lockPID parses Chromium's SingletonLock symlink (<hostname>-<pid>).
func lockPID(profileDir string) (int, bool) {
	target, err := os.Readlink(filepath.Join(profileDir, "SingletonLock"))
	if err != nil {
		return 0, false
	}
	i := strings.LastIndex(target, "-")
	if i < 0 {
		return 0, false
	}
	pid, err := strconv.Atoi(target[i+1:])
	if err != nil {
		return 0, false
	}
	return pid, true
}

// pidAlive reports whether a pid exists AND is not a zombie. A
// closed-but-unreaped child must count as dead, otherwise phase 1 would
// never notice the user closing the window (the spike hit exactly this:
// /usr/bin/brave execs, so a closed window leaves a zombie that
// kill(pid,0) reports as alive). EPERM counts as alive: exists, not ours.
func pidAlive(pid int) bool {
	// /proc/<pid>/stat looks like "pid (comm) state ppid ..."; comm may
	// itself contain spaces and parentheses, so parse after the last ')'.
	if b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid)); err == nil {
		s := string(b)
		i := strings.LastIndex(s, ")")
		if i < 0 || i+2 >= len(s) {
			return true
		}
		switch s[i+2] {
		case 'Z', 'X': // zombie / dead
			return false
		}
		return true
	}
	// No /proc entry (reaped, or non-Linux): fall back to signal 0.
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// waitProfileUnlocked waits for Chromium to release the profile
// singleton lock so phase 2 can relaunch the same profile.
func waitProfileUnlocked(profileDir string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		pid, ok := lockPID(profileDir)
		if !ok || !pidAlive(pid) {
			return nil
		}
		time.Sleep(unlockPoll)
	}
	return fmt.Errorf("profile still locked after %s", timeout)
}

// ---------------------------------------------------------------------------
// Browser resolution.
// ---------------------------------------------------------------------------

// resolveCDPBrowser maps the --browser name to an executable on PATH
// and returns it together with the canonical name (warm-profile lookup
// keys on the canonical name, not the executable — chrome resolves to
// google-chrome). Empty means the default (brave — the browser this flow
// is verified against). An unknown name is ErrUnknownBrowser; a known
// name with no installed executable is ErrBrowserNotFound so the message
// can suggest installing it instead of misreporting a typo.
func resolveCDPBrowser(name string) (string, string, error) {
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" {
		name = "brave"
	}
	bins, ok := cdpBrowserBins[name]
	if !ok {
		return "", "", fmt.Errorf("%w %q (accepted: %s)", ErrUnknownBrowser, name,
			strings.Join(cdpBrowserNames, ", "))
	}
	tried := make([]string, 0, len(bins))
	for _, candidate := range bins {
		if p, err := exec.LookPath(candidate); err == nil {
			return p, name, nil
		}
		tried = append(tried, candidate)
	}
	return "", "", fmt.Errorf("%w: %q (tried %s) — install it or pass --browser",
		ErrBrowserNotFound, name, strings.Join(tried, ", "))
}

// ---------------------------------------------------------------------------
// Warm mode: reuse the user's existing signed-in default profile.
// ---------------------------------------------------------------------------

// prepareWarmProfile copies the user's default profile (already signed
// in) into profileDir so phase 2 can run without any sign-in. Refuses
// to copy while the browser is running — a live profile would both race
// the copy and stay locked for phase 2.
func prepareWarmProfile(browserName, profileDir string) error {
	src := defaultProfileDir(browserName)
	st, err := os.Stat(src)
	if err != nil || !st.IsDir() {
		return fmt.Errorf("default %s profile not found at %s", browserName, src)
	}
	if pid := runningBrowserPID(src); pid != 0 {
		return fmt.Errorf("%s is running (pid %d) using %s — close it first, then rerun with --warm",
			browserName, pid, src)
	}
	cdpLogf("[warm] copying %s -> %s (caches and singleton locks excluded)", src, profileDir)
	start := time.Now()
	files, err := copyProfile(src, profileDir)
	if err != nil {
		return fmt.Errorf("copy profile: %w", err)
	}
	cdpLogf("[warm] copied %d files in %s", files, time.Since(start).Round(time.Second))
	return nil
}

// defaultProfileDir is the stock Linux install location of the user's
// profile for the given browser.
func defaultProfileDir(browserName string) string {
	base, err := os.UserConfigDir()
	if err != nil || base == "" {
		base = filepath.Join(os.Getenv("HOME"), ".config")
	}
	return filepath.Join(base, warmProfileSubdir[browserName])
}

// runningBrowserPID finds a live browser instance using profileDir:
// primarily via Chromium's SingletonLock symlink, with a /proc cmdline
// scan as fallback (covers instances started with an explicit
// --user-data-dir but a missing lock). Returns 0 when none is running.
func runningBrowserPID(profileDir string) int {
	if pid, ok := lockPID(profileDir); ok && pidAlive(pid) {
		return pid
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return 0
	}
	self := strconv.Itoa(os.Getpid())
	for _, e := range entries {
		if !e.IsDir() || e.Name() == self || e.Name()[0] < '0' || e.Name()[0] > '9' {
			continue
		}
		b, err := os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline"))
		if err != nil || !bytes.Contains(b, []byte(profileDir)) {
			continue
		}
		if pid, err := strconv.Atoi(e.Name()); err == nil {
			return pid
		}
	}
	return 0
}

// copyProfile recursively copies src into dst, skipping
// warmExcludedDirs (caches would dwarf the copy and hold no session
// state) and warmExcludedFiles/symlinks (singleton locks must not
// survive into the new profile). Returns the number of files copied.
func copyProfile(src, dst string) (int, error) {
	files := 0
	err := filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		base := d.Name()
		if d.IsDir() {
			if warmExcludedDirs[base] {
				return fs.SkipDir
			}
			return os.MkdirAll(filepath.Join(dst, rel), 0o700)
		}
		if warmExcludedFiles[base] {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil // stale links point at the old instance
		}
		if !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		perm := info.Mode().Perm()
		if perm == 0 {
			perm = 0o600
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(filepath.Join(dst, rel), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, in); err != nil {
			out.Close()
			return err
		}
		if err := out.Close(); err != nil {
			return err
		}
		files++
		if files%warmProgressEvery == 0 {
			cdpLogf("[warm] ... %d files copied", files)
		}
		return nil
	})
	return files, err
}

// ---------------------------------------------------------------------------
// Profile cleanup (plan §1 finding 1).
// ---------------------------------------------------------------------------

// CleanupProfile applies the login profile-cleanup policy AFTER the
// vault save succeeded. A profile this login created in its own temp
// dir is a disposable session copy and must not linger — ytm-rs
// evidence: Google flags lingering copies as stale/stolen — while a
// profile the caller supplied via --profile-dir is theirs to keep (it
// may be their only signed-in session), as is any profile kept via
// --keep-profile. It reports whether the directory was removed.
func CleanupProfile(opts LoginOptions, profileDir string) (bool, error) {
	if profileDir == "" || !shouldRemoveProfile(opts) {
		return false, nil
	}
	if err := os.RemoveAll(profileDir); err != nil {
		return false, fmt.Errorf("remove login profile %s: %w", profileDir, err)
	}
	cdpLogf("[cleanup] removed disposable login profile %s", profileDir)
	return true, nil
}

// shouldRemoveProfile is the pure cleanup decision: only profiles this
// login created for itself (no --profile-dir) and not protected by
// --keep-profile are removed.
func shouldRemoveProfile(opts LoginOptions) bool {
	if opts.KeepProfile {
		return false
	}
	if strings.TrimSpace(opts.ProfileDir) != "" {
		return false // explicit --profile-dir: the caller owns it
	}
	return true
}

// ---------------------------------------------------------------------------
// Cookie projection helpers (names/booleans only are ever logged).
// ---------------------------------------------------------------------------

// filterCookies keeps cookies scoped to any of the given domain
// suffixes (google.com / youtube.com).
func filterCookies(cookies []*network.Cookie, domains ...string) []*network.Cookie {
	var out []*network.Cookie
	for _, c := range cookies {
		for _, d := range domains {
			if domainMatches(c.Domain, d) {
				out = append(out, c)
				break
			}
		}
	}
	return out
}

// cookieNames returns sorted unique cookie names — safe to print.
func cookieNames(cookies []*network.Cookie) []string {
	seen := map[string]bool{}
	for _, c := range cookies {
		seen[c.Name] = true
	}
	names := make([]string, 0, len(seen))
	for n := range seen {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// hasCookieName reports whether the jar already carries a cookie by name —
// used to decide when the synthetic SOCS consent cookie must be added.
func hasCookieName(cookies []*network.Cookie, name string) bool {
	for _, c := range cookies {
		if c.Name == name {
			return true
		}
	}
	return false
}

// domainMatches applies cookie domain-suffix matching on dot boundaries
// (".youtube.com" covers youtube.com and music.youtube.com).
func domainMatches(cookieDomain, domain string) bool {
	d := strings.TrimPrefix(cookieDomain, ".")
	return d == domain || strings.HasSuffix(d, "."+domain)
}

// jarFromCookies projects CDP cookies onto the net/http jar every other
// login source converges on, so RequireAuthCookies + Verify see an
// identical shape regardless of where the cookies came from. Values stay
// in memory only.
func jarFromCookies(cookies []*network.Cookie) []*http.Cookie {
	jar := make([]*http.Cookie, 0, len(cookies))
	for _, c := range cookies {
		if c.Name == "" {
			continue
		}
		ck := &http.Cookie{
			Name:     c.Name,
			Value:    c.Value,
			Path:     c.Path,
			Secure:   c.Secure,
			HttpOnly: c.HTTPOnly,
		}
		if c.Domain != "" {
			ck.Domain = strings.TrimPrefix(c.Domain, ".")
		}
		jar = append(jar, ck)
	}
	return jar
}

// ---------------------------------------------------------------------------
// Small utilities.
// ---------------------------------------------------------------------------

// httpGetJSON fetches a CDP discovery endpoint and decodes it.
func httpGetJSON(url string, v any) error {
	client := &http.Client{Timeout: cdpHTTPTimeout}
	resp, err := client.Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: status %d", url, resp.StatusCode)
	}
	return json.NewDecoder(resp.Body).Decode(v)
}

// devToolsHTTP maps a CDP port to its HTTP discovery base URL.
func devToolsHTTP(port string) string {
	return "http://127.0.0.1:" + port
}

// cdpLogf writes a timestamped progress line to stderr. Callers must
// only ever pass names, counts, booleans, and statuses — never cookie
// values or Authorization material (the spike's discipline).
func cdpLogf(format string, a ...any) {
	fmt.Fprintf(os.Stderr, "[%s] %s\n", time.Now().Format("15:04:05"), fmt.Sprintf(format, a...))
}

// truncate keeps log lines readable without hiding the interesting part.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

// tail returns the last n lines for error context.
func tail(lines []string, n int) []string {
	if len(lines) <= n {
		return lines
	}
	return lines[len(lines)-n:]
}
