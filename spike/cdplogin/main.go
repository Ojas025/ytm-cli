// Command cdplogin is spike T02: capture a Google session for authenticated
// InnerTube use WITHOUT ever signing in while remote debugging is attached.
//
// Two-phase design (REPORT.md explains why — Google's risk engine showed
// "This browser or app may not be secure" when sign-in happened under an
// active --remote-debugging-port on a fresh profile):
//
//	Phase 1: the human signs in (2FA included) in an ordinary Brave window
//	  launched with NO debugging flag. Completion is detected by reading
//	  cookie NAMES from the profile's SQLite cookie store — names are
//	  plaintext even though values are encrypted at rest.
//	Phase 2: after the window is closed, the SAME profile is relaunched WITH
//	  --remote-debugging-port=0, cookies are read decrypted over CDP, and an
//	  authenticated WEB_REMIX InnerTube search proves they work.
//
// --warm skips phase 1 by copying the user's existing signed-in default
// Brave profile (Brave must be closed first). --capture-only skips phase 1
// on a profile that is already signed in.
//
// Security invariant: this program never prints cookie values, the SAPISID
// secret, or the Authorization header — only names, counts, booleans,
// HTTP statuses, and URLs.
package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha1"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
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
	_ "modernc.org/sqlite" // registers the "sqlite" database/sql driver
)

// Named constants keep every tunable of the spike auditable in one place —
// REPORT.md quotes them.
const (
	// loginURL lands on Google ServiceLogin and continues to
	// music.youtube.com after a successful sign-in (ytm-rs flow).
	loginURL = "https://accounts.google.com/ServiceLogin?service=youtube&continue=https%3A%2F%2Fmusic.youtube.com%2F"

	// musicURL is phase 2's landing page: no login happens there, it just
	// gives the debug session a meaningful target.
	musicURL = "https://music.youtube.com/"

	pollInterval = 2 * time.Second

	phase1DefaultWait = 10 * time.Minute
	// phase1HintAfter is when we warn about the unobservable
	// "browser may not be secure" interstitial (phase 1 has no CDP, so the
	// page content cannot be inspected — see REPORT.md).
	phase1HintAfter = 3 * time.Minute
	// phase1Heartbeat is how often the waiting line is repeated even
	// when nothing changed, so the operator knows we are alive.
	phase1Heartbeat = 10 * time.Second

	devToolsLineTimeout = 30 * time.Second
	httpTimeout         = 10 * time.Second

	// cookieFetchFailureLimit consecutive CDP failures before re-attaching
	// to a fresh page target.
	cookieFetchFailureLimit = 3

	braveGracePeriod = 5 * time.Second
	// profileUnlockWait bounds the wait for Chromium to release its
	// profile singleton lock after phase 1 closes.
	profileUnlockWait = 5 * time.Second
	// unlockPoll is how often the singleton lock is re-checked.
	unlockPoll = 200 * time.Millisecond

	innerTubeEndpoint   = "https://music.youtube.com/youtubei/v1/search?prettyPrint=false"
	innerTubeClientName = "WEB_REMIX"
	// innerTubeClientVersion mirrors the ytm-rs WEB_REMIX client string.
	innerTubeClientVersion = "1.20261006.10.00"
	innerTubeHL            = "en"
	innerTubeGL            = "US"

	// sapisidHashScope is the origin folded into the SAPISIDHASH signature;
	// it must match the API host we call.
	sapisidHashScope = "https://music.youtube.com"

	userAgent = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/158.0.0.0 Safari/537.36"

	// maxVerifyBody bounds how much response body is read when checking
	// for USER_SESSION_ID / decoding JSON.
	maxVerifyBody = 4 << 20 // 4 MiB

	// progressEvery is how many copied files pass between warm-copy logs.
	progressEvery = 5000
)

// Process exit codes, documented in README.md.
const (
	exitOK              = 0
	exitVerifyFailed    = 1
	exitPhase1Timeout   = 2
	exitPhase2Failed    = 3
	exitPhase1Closed    = 4
	exitWarmPrecondFail = 5
	exitInterrupted     = 130
)

// sapisidNames are the cookies carrying the SAPISID secret; any one of them
// suffices for SAPISIDHASH (they share the same value). Phase 1 watches for
// exactly these names — presence is the sign-in success condition, mirroring
// ytm-rs.
var sapisidNames = []string{"SAPISID", "__Secure-1PAPISID", "__Secure-3PAPISID"}

// phase1WatchNames is the SQL IN-list for the cookie-NAME poll: the primary
// SAPISID-family cookies plus LOGIN_INFO as the secondary "reached YouTube
// after login" signal.
var phase1WatchNames = []string{"SAPISID", "__Secure-1PAPISID", "__Secure-3PAPISID", "LOGIN_INFO"}

// cookieFetchURLs are sampled by the Network.getCookies CDP fallback so
// cookies for both Google and YouTube origins are visible.
var cookieFetchURLs = []string{
	"https://accounts.google.com/",
	"https://www.google.com/",
	"https://music.youtube.com/",
	"https://www.youtube.com/",
}

// warmExcludedDirs are never copied in warm mode: caches dwarf the profile
// and carry no session state. Service Worker is excluded for speed too —
// cookies live in the cookie DB, not in SW storage.
var warmExcludedDirs = map[string]bool{
	"Cache":             true,
	"Code Cache":        true,
	"GPUCache":          true,
	"Service Worker":    true,
	"GrShaderCache":     true,
	"ShaderCache":       true,
	"DawnGraphiteCache": true,
	"DawnWebGPUCache":   true,
}

// warmExcludedFiles are singleton/lock files that must not carry over into
// the copied profile (they point at the old browser instance).
var warmExcludedFiles = map[string]bool{
	"SingletonLock":      true,
	"SingletonSocket":    true,
	"SingletonCookie":    true,
	"DevToolsActivePort": true,
}

// errNoSuchDB signals "cookie database not created yet" — normal during the
// first seconds of a fresh profile, not an error to shout about.
var errNoSuchDB = errors.New("cookie database not created yet")

func main() {
	os.Exit(run())
}

// run is separate from main so deferred cleanup (closing Brave, detaching
// chromedp) executes on every exit path — os.Exit skips defers.
func run() int {
	profile := flag.String("profile", "", "reuse this profile directory instead of creating a fresh temp dir")
	warm := flag.Bool("warm", false, "skip phase 1: copy the existing signed-in default Brave profile (Brave must be closed first)")
	captureOnly := flag.Bool("capture-only", false, "skip phase 1: run phase 2 capture on an existing, already signed-in profile dir")
	wait := flag.Duration("wait", phase1DefaultWait, "phase 1 timeout waiting for Google sign-in")
	keepBrowser := flag.Bool("keep-browser", false, "leave Brave running after phase 2 finishes")
	flag.Parse()

	rootCtx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()

	profileDir := *profile
	if profileDir == "" {
		var err error
		profileDir, err = os.MkdirTemp("", "cdplogin-profile-")
		if err != nil {
			logf("[setup] FATAL: create profile dir: %v", err)
			return exitPhase2Failed
		}
	} else if err := os.MkdirAll(profileDir, 0o700); err != nil {
		logf("[setup] FATAL: create profile dir: %v", err)
		return exitPhase2Failed
	}
	logf("[setup] profile dir: %s", profileDir)
	logf("[setup] modes: warm=%v capture_only=%v phase1_wait=%s", *warm, *captureOnly, *wait)

	if *warm {
		if err := prepareWarmProfile(profileDir); err != nil {
			logf("[warm] FAILED: %v", err)
			return exitWarmPrecondFail
		}
		logf("[setup] phase 1 skipped: warm profile ready")
	} else if *captureOnly {
		logf("[setup] phase 1 skipped: capture-only mode")
	} else {
		if code := phase1(rootCtx, profileDir, *wait); code != exitOK {
			return code
		}
	}
	return phase2(rootCtx, profileDir, *keepBrowser)
}

// ---------------------------------------------------------------------------
// Phase 1: ordinary sign-in window, no debugging, cookie-NAME watch.
// ---------------------------------------------------------------------------

// phase1 launches Brave with NO remote-debugging flag and waits for the
// human to complete Google sign-in + 2FA. Success is a SAPISID-family
// cookie NAME appearing in the profile's SQLite cookie store; the window is
// then closed gracefully so the profile is unlocked for phase 2.
func phase1(ctx context.Context, profileDir string, wait time.Duration) int {
	logf("[phase1] entering phase 1: ordinary sign-in window, NO remote debugging")
	fmt.Println("Phase 1: complete Google sign-in + 2FA in the Brave window (no debugging attached). Waiting...")

	brave, _, err := launchBrave(profileDir, loginURL, false)
	if err != nil {
		logf("[phase1] FATAL: launch brave: %v", err)
		return exitPhase2Failed
	}
	closed := false
	defer func() {
		if !closed {
			closeBrowser(profileDir, brave)
		}
	}()

	start := time.Now()
	deadline := start.Add(wait)
	hinted := false
	lastState := ""
	lastPrint := time.Time{}

	for {
		if ctx.Err() != nil {
			logf("[phase1] interrupted after %s (signal)", time.Since(start).Round(time.Second))
			return exitInterrupted
		}

		// Did the human close the window before sign-in was detected?
		if !browserAlive(profileDir, brave) {
			logf("[phase1] FAILED: the Brave window was closed before sign-in was detected.")
			logf("[phase1] If Google showed \"This browser or app may not be secure\", rerun with --warm (close Brave first) to copy your existing signed-in profile.")
			return exitPhase1Closed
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
			logf("[phase1] waiting: cookie_db=%s %s", dbState, state)
			lastState, lastPrint = state, time.Now()
		}

		if sapisid {
			logf("[phase1] sign-in detected: SAPISID-family cookie present (login_info=%v, elapsed=%s)",
				loginInfo, time.Since(start).Round(time.Second))
			break
		}

		if !hinted && time.Since(start) >= phase1HintAfter {
			hinted = true
			fmt.Println("Phase 1 hint: if Google showed \"This browser or app may not be secure\", close the window; we will fall back to copying your existing signed-in Brave profile (warm-profile mode) — rerun with --warm.")
		}

		if time.Now().After(deadline) {
			logf("[phase1] TIMEOUT: no sign-in after %s — closing the window.", time.Since(start).Round(time.Second))
			logf("[phase1] If Google showed \"This browser or app may not be secure\", rerun with --warm (close Brave first).")
			logf("[phase1] If you finished signing in elsewhere, rerun with -capture-only -profile %s", profileDir)
			closeBrowser(profileDir, brave)
			closed = true
			return exitPhase1Timeout
		}

		select {
		case <-ctx.Done():
			logf("[phase1] interrupted after %s (signal)", time.Since(start).Round(time.Second))
			return exitInterrupted
		case <-time.After(pollInterval):
		}
	}

	// Success: close the window so the profile singleton lock is released
	// before phase 2 relaunches the same profile.
	logf("[phase1] closing the sign-in window (SIGTERM, %s grace, then SIGKILL)", braveGracePeriod)
	closeBrowser(profileDir, brave)
	closed = true
	if err := waitProfileUnlocked(profileDir, profileUnlockWait); err != nil {
		logf("[phase1] WARNING: %v — phase 2 may fail to start", err)
	}
	logf("[phase1] done: profile is signed in and unlocked (%s)", profileDir)
	return exitOK
}

// cookieDBPath returns the Chromium cookie DB. M117+ (Brave 158 included)
// keeps it in Default/Network/Cookies; older layouts use Default/Cookies.
// The expected new location is returned when neither exists yet so the
// caller can keep polling a fresh profile.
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

// readCookieNames reads only cookie NAMES from the profile's SQLite store.
// Values are encrypted at rest (os_crypt / keyring), but names are
// plaintext — all phase 1 needs. The DB is opened read-only with a busy
// timeout so Brave's own writes are never blocked or disturbed.
func readCookieNames(dbPath string) (map[string]bool, error) {
	if _, err := os.Stat(dbPath); err != nil {
		return nil, errNoSuchDB
	}
	// file: URI so SQLite applies mode=ro itself (a plain path would open
	// read-write). _pragma is executed by the driver after opening.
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

// quoteList renders constant cookie names as a SQL IN-list. The inputs are
// compile-time constants of this program, never user input.
func quoteList(items []string) string {
	quoted := make([]string, len(items))
	for i, s := range items {
		quoted[i] = "'" + strings.ReplaceAll(s, "'", "''") + "'"
	}
	return strings.Join(quoted, ", ")
}

// ---------------------------------------------------------------------------
// Phase 2: relaunch under remote debugging, CDP capture, InnerTube verify.
// ---------------------------------------------------------------------------

// phase2 relaunches the signed-in profile WITH remote debugging, captures
// cookies over CDP (decrypted — the whole point of CDP), prints names only,
// and proves them with an authenticated InnerTube search.
func phase2(ctx context.Context, profileDir string, keepBrowser bool) int {
	logf("[phase2] entering phase 2: relaunching the same profile WITH remote debugging (no login happens here)")

	brave, stderrLines, err := launchBrave(profileDir, musicURL, true)
	if err != nil {
		logf("[phase2] FATAL: launch brave: %v", err)
		return exitPhase2Failed
	}
	stopped := false
	defer func() {
		if !stopped {
			closeBrowser(profileDir, brave)
		}
	}()

	wsURL, err := waitForDevToolsWS(stderrLines, profileDir)
	if err != nil {
		logf("[phase2] FATAL: %v", err)
		return exitPhase2Failed
	}
	port, err := portFromWSURL(wsURL)
	if err != nil {
		logf("[phase2] FATAL: %v", err)
		return exitPhase2Failed
	}
	logf("[phase2] CDP port: %s", port)

	// /json/version is the canonical way to learn the browser websocket
	// URL; the stderr DevTools line is the fallback.
	browserWS, err := fetchBrowserWSURL(port)
	if err != nil {
		logf("[phase2] /json/version failed (%v); falling back to stderr DevTools URL", err)
		browserWS = wsURL
	} else {
		logf("[phase2] /json/version OK — browser endpoint discovered")
	}

	tgt, err := pickPageTarget(port)
	if err != nil {
		logf("[phase2] FATAL: list targets: %v", err)
		return exitPhase2Failed
	}
	logf("[phase2] attaching to target %s (%s)", tgt.ID, truncate(tgt.URL, 80))

	allocCtx, allocCancel := remote.NewAllocator(ctx, browserWS)
	defer allocCancel()
	// WithTargetID attaches to the launched tab instead of opening a
	// second one; WithDetachOnCancel stops cleanup from closing it.
	tabCtx, tabCancel := chromedp.NewContext(allocCtx,
		chromedp.WithTargetID(target.ID(tgt.ID)),
		chromedp.WithDetachOnCancel(),
	)
	defer tabCancel()

	cookies, mechanism, err := fetchCookiesWithRetry(tabCtx, port, allocCtx, &tabCancel)
	if err != nil {
		logf("[phase2] FATAL: cookie capture over CDP failed: %v", err)
		return exitPhase2Failed
	}

	// Filter to the Google/YouTube cookie scope; print NAMES only.
	filtered := filterCookies(cookies, "google.com", "youtube.com")
	names := cookieNames(filtered)
	logf("[phase2] captured %d google/youtube cookies of %d total, via %s", len(names), len(cookies), mechanism)
	logf("[phase2] cookie names: %s", strings.Join(names, ", "))

	ck := youtubeCookieHeader(cookies)
	if ck == "" {
		logf("[phase2] FATAL: no youtube.com-scoped cookies in the profile — is it signed in?")
		printSummary(profileDir, names, "verified: FAILED (no youtube cookies)", 0)
		return exitVerifyFailed
	}

	// Light check first (ytm-rs style): plain GET must embed a session.
	homeStatus, homeOK, homeErr := verifyYouTubeHome(ctx, ck)
	if homeErr != nil {
		logf("[phase2] GET https://www.youtube.com/ error: %v", homeErr)
	} else {
		logf("[phase2] GET https://www.youtube.com/ -> status=%d user_session_id=%v", homeStatus, homeOK)
	}

	// The real proof: authenticated WEB_REMIX InnerTube search.
	sapisid, sapisidName := sapisidValue(cookies)
	if sapisid == "" {
		logf("[phase2] FATAL: no SAPISID-family cookie — cannot build SAPISIDHASH")
		printSummary(profileDir, names, "verified: FAILED (no SAPISID)", 0)
		return exitVerifyFailed
	}
	ts := time.Now().Unix()
	// authz holds the Authorization secret; it is deliberately never logged.
	authz := fmt.Sprintf("SAPISIDHASH %d_%s", ts, sapisidHash(ts, sapisid))
	logf("[phase2] SAPISIDHASH computed from cookie %s (ts=%d, value redacted)", sapisidName, ts)

	searchStatus, searchOK, searchErr := verifyInnerTubeSearch(ctx, ck, authz)
	if searchErr != nil {
		logf("[phase2] POST youtubei/v1/search error: %v", searchErr)
	} else {
		logf("[phase2] POST %s -> status=%d contents_present=%v", innerTubeEndpoint, searchStatus, searchOK)
	}

	verdict := "verified: FAILED"
	if searchOK {
		verdict = "verified: OK"
	}
	printSummary(profileDir, names, verdict, searchStatus)

	if keepBrowser {
		stopped = true
		logf("[phase2] Brave left running (profile: %s) — close the window yourself when finished", profileDir)
	} else {
		logf("[phase2] stopping Brave (profile kept at %s)", profileDir)
	}
	if searchOK {
		return exitOK
	}
	return exitVerifyFailed
}

// printSummary is the plain-text end-of-run report required by the spike.
func printSummary(profileDir string, names []string, verdict string, status int) {
	fmt.Println("=== SUMMARY ===")
	fmt.Printf("profile: %s\n", profileDir)
	fmt.Printf("cookies captured (google.com + youtube.com): %d\n", len(names))
	fmt.Printf("cookie names: %s\n", strings.Join(names, ", "))
	fmt.Printf("verification (InnerTube search): %s (HTTP %d)\n", verdict, status)
	fmt.Println("================")
}

// fetchCookiesWithRetry reads the browser cookie store over CDP, re-attaching
// to a fresh page target if the tab disappears (the human may close it).
func fetchCookiesWithRetry(tabCtx context.Context, port string, allocCtx context.Context, tabCancel *context.CancelFunc) ([]*network.Cookie, string, error) {
	var lastErr error
	for attempt := 0; attempt < cookieFetchFailureLimit; attempt++ {
		cookies, mechanism, err := fetchCookies(tabCtx)
		if err == nil {
			return cookies, mechanism, nil
		}
		lastErr = err
		logf("[phase2] cookie fetch failed (%d/%d): %v", attempt+1, cookieFetchFailureLimit, err)

		(*tabCancel)()
		tgt, terr := pickPageTarget(port)
		if terr != nil {
			lastErr = fmt.Errorf("list targets: %w", terr)
			break
		}
		logf("[phase2] re-attaching to target %s (%s)", tgt.ID, truncate(tgt.URL, 80))
		newCtx, newCancel := chromedp.NewContext(allocCtx,
			chromedp.WithTargetID(target.ID(tgt.ID)),
			chromedp.WithDetachOnCancel(),
		)
		tabCtx, *tabCancel = newCtx, newCancel
	}
	return nil, "", lastErr
}

// ---------------------------------------------------------------------------
// Brave launch / lifecycle.
// ---------------------------------------------------------------------------

// launchBrave starts Brave with a dedicated profile. With debug=true it
// also passes --remote-debugging-port=0 (phase 2 only — phase 1 must run
// with NO debugging flag or Google's risk engine rejects the sign-in).
// Returns the process plus a channel streaming stderr (the DevTools line
// lives there; stdout is discarded).
func launchBrave(profileDir, pageURL string, debug bool) (*exec.Cmd, <-chan string, error) {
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
	logf("[launch] brave flags: %s", strings.Join(args[:len(args)-1], " "))
	brave := exec.Command("brave", args...)
	// Own process group so cleanup can kill Brave and all its children
	// without touching our own group.
	brave.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stderr, err := brave.StderrPipe()
	if err != nil {
		return nil, nil, err
	}
	if err := brave.Start(); err != nil {
		return nil, nil, err
	}
	lines := make(chan string, 128)
	go func() {
		defer close(lines)
		sc := bufio.NewScanner(stderr)
		for sc.Scan() {
			// Non-blocking: phase 1 never reads this channel, and a
			// full buffer must not stall Brave's stderr pipe. The
			// DevTools line (phase 2) arrives within the first lines.
			select {
			case lines <- sc.Text():
			default:
			}
		}
	}()
	return brave, lines, nil
}

// waitForDevToolsWS returns the browser websocket URL, preferring the
// "DevTools listening on ws://..." stderr line and falling back to the
// DevToolsActivePort file Chromium writes in the profile root.
func waitForDevToolsWS(lines <-chan string, profileDir string) (string, error) {
	devToolsRe := regexp.MustCompile(`DevTools listening on (ws://\S+)`)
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
				return "", fmt.Errorf("brave exited before publishing a DevTools endpoint; recent output: %s",
					strings.Join(tail(recent, 8), " | "))
			}
			recent = append(recent, line)
			if m := devToolsRe.FindStringSubmatch(line); m != nil {
				return m[1], nil
			}
		case <-ticker.C:
			if ws, err := wsFromPortFile(portFile); err == nil {
				// A previous run may have left a stale port file
				// behind; only trust it if the endpoint answers.
				if probeDevTools(ws) == nil {
					return ws, nil
				}
			}
		case <-deadline:
			return "", fmt.Errorf("no DevTools endpoint after %s; recent output: %s",
				devToolsLineTimeout, strings.Join(tail(recent, 8), " | "))
		}
	}
}

// wsFromPortFile parses DevToolsActivePort: line 1 = port, line 2 = browser
// path (e.g. /devtools/browser/<uuid>).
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
// endpoint actually answers, so a stale DevToolsActivePort file left by an
// earlier run cannot be mistaken for a live browser.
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

// fetchPageTargets lists browser targets over HTTP discovery (no CDP needed).
func fetchPageTargets(port string) ([]pageTarget, error) {
	var targets []pageTarget
	if err := httpGetJSON(devToolsHTTP(port)+"/json/list", &targets); err != nil {
		return nil, err
	}
	return targets, nil
}

// pickPageTarget prefers the launched page (Google login or music), then any
// page — the tab a chromedp session should attach to.
func pickPageTarget(port string) (pageTarget, error) {
	targets, err := fetchPageTargets(port)
	if err != nil {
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

// closeBrowser terminates Brave gracefully: SIGTERM to the process group,
// up to braveGracePeriod, then SIGKILL — so the profile is released for
// phase 2. Falls back to the profile's singleton-lock owner when the
// spawned process already exited (URL forwarded to an existing instance).
func closeBrowser(profileDir string, cmd *exec.Cmd) {
	if processAlive(cmd) {
		stopBrave(cmd)
		return
	}
	if pid, ok := lockPID(profileDir); ok && pidAlive(pid) {
		logf("[cleanup] spawned process exited earlier; stopping browser pid %d", pid)
		_ = syscall.Kill(pid, syscall.SIGTERM)
		deadline := time.Now().Add(braveGracePeriod)
		for time.Now().Before(deadline) && pidAlive(pid) {
			time.Sleep(unlockPoll)
		}
		if pidAlive(pid) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			time.Sleep(unlockPoll)
		}
	}
}

// stopBrave terminates Brave's whole process group (SIGTERM, then SIGKILL
// after a grace period) so no orphaned children keep the debug port open.
func stopBrave(cmd *exec.Cmd) {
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
		logf("[cleanup] brave stopped")
	case <-time.After(braveGracePeriod):
		_ = signalGroup(syscall.SIGKILL)
		<-done
		logf("[cleanup] brave force-killed after grace period")
	}
}

// processAlive reports whether the spawned process is still running, using
// the zombie-aware probe (a closed window leaves an unreaped child behind).
func processAlive(cmd *exec.Cmd) bool {
	if cmd == nil || cmd.Process == nil {
		return false
	}
	return pidAlive(cmd.Process.Pid)
}

// browserAlive reports whether a Brave instance is still using the profile:
// either the process we spawned, or the owner of the profile singleton lock.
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

// pidAlive reports whether a pid exists AND is not a zombie. A closed-but-
// unreaped child must count as dead, otherwise phase 1 would never notice the
// user closing the Brave window (EPERM counts as alive: exists, not ours).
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

// waitProfileUnlocked waits for Chromium to release the profile singleton
// lock so phase 2 can relaunch the same profile.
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
// Warm mode: reuse the user's existing signed-in default profile.
// ---------------------------------------------------------------------------

// prepareWarmProfile copies the user's default Brave profile (already
// signed in) into profileDir so phase 2 can run without any sign-in.
// Refuses to copy while Brave is running — a live profile would both race
// the copy and stay locked for phase 2.
func prepareWarmProfile(profileDir string) error {
	src := defaultBraveProfile()
	st, err := os.Stat(src)
	if err != nil || !st.IsDir() {
		return fmt.Errorf("default Brave profile not found at %s", src)
	}
	if pid := runningBravePID(src); pid != 0 {
		return fmt.Errorf("Brave is running (pid %d) using %s — close Brave first, then rerun with --warm", pid, src)
	}
	logf("[warm] copying %s -> %s (caches and singleton locks excluded)", src, profileDir)
	start := time.Now()
	files, err := copyProfile(src, profileDir)
	if err != nil {
		return fmt.Errorf("copy profile: %w", err)
	}
	logf("[warm] copied %d files in %s", files, time.Since(start).Round(time.Second))
	return nil
}

// defaultBraveProfile is the stock Linux install location of the user's
// Brave profile.
func defaultBraveProfile() string {
	return filepath.Join(os.Getenv("HOME"), ".config", "BraveSoftware", "Brave-Browser")
}

// runningBravePID finds a live Brave instance using profileDir: primarily
// via Chromium's SingletonLock symlink, with a /proc cmdline scan as
// fallback (covers instances started with an explicit --user-data-dir but a
// missing lock). Returns 0 when no instance is running.
func runningBravePID(profileDir string) int {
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

// copyProfile recursively copies src into dst, skipping warmExcludedDirs
// (caches would dwarf the copy and hold no session state) and
// warmExcludedFiles/symlinks (singleton locks must not survive into the new
// profile). Returns the number of files copied.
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
		if files%progressEvery == 0 {
			logf("[warm] ... %d files copied", files)
		}
		return nil
	})
	return files, err
}

// ---------------------------------------------------------------------------
// CDP cookie capture and verification.
// ---------------------------------------------------------------------------

// fetchCookies reads the decrypted cookie store over CDP. Storage.getCookies
// is the current browser-wide command (Network.getAllCookies was removed
// from the protocol); Network.getCookies with an explicit URL list is the
// page-target fallback. CDP is mandatory: values are encrypted at rest
// (os_crypt / Brave keyring) — see REPORT.md.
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

// filterCookies keeps cookies scoped to any of the given domain suffixes
// (google.com / youtube.com in phase 2).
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

// hasCookie reports presence of a cookie by name — boolean only, values
// stay in memory.
func hasCookie(cookies []*network.Cookie, name string) bool {
	for _, c := range cookies {
		if c.Name == name {
			return true
		}
	}
	return false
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

// youtubeCookieHeader builds the Cookie request header from cookies scoped
// to youtube.com. Used in-memory only, never logged.
func youtubeCookieHeader(cookies []*network.Cookie) string {
	var b strings.Builder
	for _, c := range cookies {
		if !domainMatches(c.Domain, "youtube.com") {
			continue
		}
		if b.Len() > 0 {
			b.WriteString("; ")
		}
		fmt.Fprintf(&b, "%s=%s", c.Name, c.Value)
	}
	return b.String()
}

// domainMatches applies cookie domain-suffix matching on dot boundaries
// (".youtube.com" covers youtube.com and music.youtube.com).
func domainMatches(cookieDomain, domain string) bool {
	d := strings.TrimPrefix(cookieDomain, ".")
	return d == domain || strings.HasSuffix(d, "."+domain)
}

// sapisidValue returns the SAPISID secret and the cookie name it came from.
// The value must never be printed.
func sapisidValue(cookies []*network.Cookie) (string, string) {
	for _, name := range sapisidNames {
		for _, c := range cookies {
			if c.Name == name && c.Value != "" {
				return c.Value, name
			}
		}
	}
	return "", ""
}

// sapisidHash computes Google's double-submit token:
// sha1("<unixts> <sapisid> <scope>") hex-encoded.
func sapisidHash(unixTS int64, sapisid string) string {
	sum := sha1.Sum([]byte(fmt.Sprintf("%d %s %s", unixTS, sapisid, sapisidHashScope)))
	return hex.EncodeToString(sum[:])
}

// verifyYouTubeHome performs the light ytm-rs-style check: a plain GET of
// www.youtube.com with the captured cookies must embed USER_SESSION_ID.
func verifyYouTubeHome(ctx context.Context, cookieHeader string) (int, bool, error) {
	reqCtx, cancel := context.WithTimeout(ctx, httpTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, "https://www.youtube.com/", nil)
	if err != nil {
		return 0, false, err
	}
	req.Header.Set("Cookie", cookieHeader)
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, false, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxVerifyBody))
	if err != nil {
		return resp.StatusCode, false, err
	}
	return resp.StatusCode, bytes.Contains(body, []byte("USER_SESSION_ID")), nil
}

// verifyInnerTubeSearch performs the authenticated WEB_REMIX search call.
// Returns (status, contentsPresent, err); the Authorization value is passed
// in but never logged here either.
func verifyInnerTubeSearch(ctx context.Context, cookieHeader, authz string) (int, bool, error) {
	payload := map[string]any{
		"query": "test",
		"context": map[string]any{
			"client": map[string]any{
				"clientName":    innerTubeClientName,
				"clientVersion": innerTubeClientVersion,
				"hl":            innerTubeHL,
				"gl":            innerTubeGL,
			},
		},
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return 0, false, err
	}

	reqCtx, cancel := context.WithTimeout(ctx, httpTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, innerTubeEndpoint, bytes.NewReader(body))
	if err != nil {
		return 0, false, err
	}
	req.Header.Set("Cookie", cookieHeader)
	req.Header.Set("Authorization", authz)
	req.Header.Set("Origin", "https://music.youtube.com")
	req.Header.Set("Referer", musicURL)
	req.Header.Set("X-Goog-AuthUser", "0")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", userAgent)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, false, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxVerifyBody))
	if err != nil {
		return resp.StatusCode, false, err
	}
	// Only key presence matters; response contents are never printed.
	var parsed map[string]json.RawMessage
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return resp.StatusCode, false, fmt.Errorf("response is not JSON: %w", err)
	}
	_, hasContents := parsed["contents"]
	_, hasError := parsed["error"]
	return resp.StatusCode, resp.StatusCode == http.StatusOK && hasContents && !hasError, nil
}

// ---------------------------------------------------------------------------
// Small utilities.
// ---------------------------------------------------------------------------

// httpGetJSON fetches a CDP discovery endpoint and decodes it.
func httpGetJSON(url string, v any) error {
	client := &http.Client{Timeout: httpTimeout}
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

// logf prints a timestamped status line. Only names/booleans/statuses are
// ever passed in — never cookie values.
func logf(format string, a ...any) {
	fmt.Printf("[%s] %s\n", time.Now().Format("15:04:05"), fmt.Sprintf(format, a...))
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
