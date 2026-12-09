// Command cdplogin is spike T02: prove we can drive a normal (non-automated)
// Brave window through a manual Google sign-in, capture the resulting session
// cookies over CDP, and use them for one authenticated InnerTube call.
//
// Security invariant: this program never prints cookie values, the SAPISID
// secret, or the computed Authorization header — only cookie names, counts,
// booleans, HTTP statuses, and page URLs.
//
// It blocks until a human completes sign-in (including 2FA) in the Brave
// window it opens; that is by design — see README.md.
package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/storage"
	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/remote"
)

// Constants are named (no magic numbers) so the spike's exact parameters are
// auditable in one place — REPORT.md quotes them.
const (
	// loginURL lands on Google's ServiceLogin and, after a successful
	// sign-in, continues to music.youtube.com (same flow ytm-rs expects).
	loginURL = "https://accounts.google.com/ServiceLogin?service=youtube&continue=https%3A%2F%2Fmusic.youtube.com%2F"

	musicURLPrefix = "https://music.youtube.com/"

	// pollInterval is how often the cookie store and page URLs are sampled.
	pollInterval = 2 * time.Second

	// devToolsLineTimeout bounds the wait for Chromium's
	// "DevTools listening on ws://..." stderr line after launch.
	devToolsLineTimeout = 30 * time.Second

	httpTimeout = 10 * time.Second

	// cookieFetchFailureLimit consecutive CDP failures before we re-attach
	// to a fresh page target (the human may have closed the tab).
	cookieFetchFailureLimit = 3

	// braveGracePeriod is how long SIGTERM gets before SIGKILL on cleanup.
	braveGracePeriod = 5 * time.Second

	innerTubeEndpoint   = "https://music.youtube.com/youtubei/v1/search?prettyPrint=false"
	innerTubeClientName = "WEB_REMIX"
	// innerTubeClientVersion mirrors the ytm-rs WEB_REMIX client string.
	innerTubeClientVersion = "1.20261006.10.00"
	innerTubeHL            = "en"
	innerTubeGL            = "US"

	// sapisidHashScope is the origin string folded into the SAPISIDHASH
	// signature; it must match the API host we call.
	sapisidHashScope = "https://music.youtube.com"

	// userAgent imitates a current desktop Chrome so Google does not flag
	// the requests as a non-browser client.
	userAgent = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/158.0.0.0 Safari/537.36"

	// maxVerifyBody bounds how much of a response body we read when
	// checking for USER_SESSION_ID / decoding JSON.
	maxVerifyBody = 4 << 20 // 4 MiB
)

// sapisidNames are the cookie names that carry the SAPISID secret; any one of
// them is sufficient to compute SAPISIDHASH (they share the same value).
var sapisidNames = []string{"SAPISID", "__Secure-1PAPISID", "__Secure-3PAPISID"}

// cookieFetchURLs are sampled by the Network.getCookies fallback so cookies
// for both the Google login origin and the YouTube destinations are visible.
var cookieFetchURLs = []string{
	"https://accounts.google.com/",
	"https://www.google.com/",
	"https://music.youtube.com/",
	"https://www.youtube.com/",
}

func main() {
	os.Exit(run())
}

// run is separated from main so deferred cleanup (killing Brave, detaching
// chromedp) executes on every exit path — os.Exit skips defers.
func run() int {
	profile := flag.String("profile", "", "reuse this Brave profile directory instead of creating a fresh temp dir")
	keepBrowser := flag.Bool("keep-browser", false, "leave Brave running when the program exits")
	wait := flag.Duration("wait", 15*time.Minute, "max time to wait for the human to finish Google sign-in")
	flag.Parse()

	rootCtx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()

	profileDir := *profile
	if profileDir == "" {
		var err error
		profileDir, err = os.MkdirTemp("", "cdplogin-profile-")
		if err != nil {
			logf("[setup] FATAL: create profile dir: %v", err)
			return 1
		}
	} else if err := os.MkdirAll(profileDir, 0o700); err != nil {
		logf("[setup] FATAL: create profile dir: %v", err)
		return 1
	}
	logf("[setup] profile dir: %s", profileDir)
	logf("[setup] login URL: %s", loginURL)

	// Launch Brave exactly as REPORT.md documents: dedicated profile,
	// ephemeral debug port, no first-run noise, DBS-related features off,
	// and NO automation flags so Google treats it as a normal browser.
	brave, stderrLines, err := launchBrave(profileDir)
	if err != nil {
		logf("[setup] FATAL: launch brave: %v", err)
		return 1
	}
	closed := false
	defer func() {
		if !closed {
			stopBrave(brave)
		}
	}()

	wsURL, err := waitForDevToolsWS(stderrLines, profileDir)
	if err != nil {
		logf("[setup] FATAL: %v", err)
		return 1
	}
	port, err := portFromWSURL(wsURL)
	if err != nil {
		logf("[setup] FATAL: %v", err)
		return 1
	}
	logf("[setup] CDP port: %s (from %s)", port, wsURL)

	// /json/version is the canonical way to learn the browser websocket
	// URL; the stderr line is the fallback (spec requires trying it).
	browserWS, err := fetchBrowserWSURL(port)
	if err != nil {
		logf("[setup] /json/version failed (%v); falling back to stderr DevTools URL", err)
		browserWS = wsURL
	} else {
		logf("[setup] /json/version OK — browser endpoint discovered")
	}

	tgt, err := pickPageTarget(port)
	if err != nil {
		logf("[setup] FATAL: list targets: %v", err)
		return 1
	}
	logf("[setup] attaching to target %s (%s)", tgt.ID, truncate(tgt.URL, 80))

	allocCtx, allocCancel := remote.NewAllocator(rootCtx, browserWS)
	defer allocCancel()

	// WithTargetID attaches to the human's login tab instead of opening a
	// second tab; WithDetachOnCancel stops cleanup from closing their tab.
	tabCtx, tabCancel := chromedp.NewContext(allocCtx,
		chromedp.WithTargetID(target.ID(tgt.ID)),
		chromedp.WithDetachOnCancel(),
	)
	defer tabCancel()

	waitCtx, waitCancel := context.WithTimeout(rootCtx, *wait)
	defer waitCancel()

	cookies, mechanism, _, timedOut := pollForSignIn(waitCtx, port, tabCtx, &tabCancel, allocCtx)
	if timedOut {
		logf("[capture] TIMEOUT after %s: sign-in never completed. The Brave window stays open until you close it.", *wait)
		logf("[capture] Check: did the window reach music.youtube.com? Was a Google account signed in?")
		return 2
	}
	logf("[capture] sign-in detected via CDP (%s)", mechanism)

	// Names and counts only — values never leave memory.
	names := cookieNames(cookies)
	logf("[capture] %d cookies captured", len(names))
	logf("[capture] cookie names: %s", strings.Join(names, ", "))

	ck := youtubeCookieHeader(cookies)
	if ck == "" {
		logf("[verify] FATAL: no youtube.com-scoped cookies captured")
		return 1
	}

	// Verification 1 (light): plain GET www.youtube.com must embed a
	// signed-in session marker.
	homeStatus, homeOK, homeErr := verifyYouTubeHome(rootCtx, ck)
	if homeErr != nil {
		logf("[verify] GET https://www.youtube.com/ error: %v", homeErr)
	} else {
		logf("[verify] GET https://www.youtube.com/ -> status=%d user_session_id=%v", homeStatus, homeOK)
	}

	// Verification 2 (the real one): authenticated InnerTube search.
	sapisid, sapisidName := sapisidValue(cookies)
	if sapisid == "" {
		logf("[verify] FATAL: no SAPISID-family cookie; cannot build SAPISIDHASH")
		return 1
	}
	ts := time.Now().Unix()
	// authz holds the Authorization secret; it is deliberately never logged.
	authz := fmt.Sprintf("SAPISIDHASH %d_%s", ts, sapisidHash(ts, sapisid))
	logf("[verify] SAPISIDHASH computed from cookie %s (ts=%d, value redacted)", sapisidName, ts)

	searchStatus, searchOK, searchErr := verifyInnerTubeSearch(rootCtx, ck, authz)
	if searchErr != nil {
		logf("[verify] POST youtubei/v1/search error: %v", searchErr)
	} else {
		logf("[verify] POST %s -> status=%d contents_present=%v", innerTubeEndpoint, searchStatus, searchOK)
	}

	if searchOK {
		logf("[verify] VERIFIED: authenticated InnerTube call succeeded")
	} else {
		logf("[verify] NOT VERIFIED: InnerTube call did not return 200 with contents")
	}

	if *keepBrowser {
		closed = true
		logf("[done] Brave left running (profile: %s) — close the window yourself when finished", profileDir)
	} else {
		logf("[done] stopping Brave (profile kept at %s; rerun with -profile to reuse the session)", profileDir)
	}
	if searchOK {
		return 0
	}
	return 1
}

// pollForSignIn samples the cookie store and page URLs every pollInterval
// until the sign-in success condition holds (SAPISID-family cookie AND
// (VISITOR_INFO1_LIVE or LOGIN_INFO) AND a visit to music.youtube.com —
// mirroring ytm-rs plus the navigation the ServiceLogin continue URL
// performs). Returns timedOut=true if waitCtx expires first.
func pollForSignIn(waitCtx context.Context, port string, tabCtx context.Context, tabCancel *context.CancelFunc, allocCtx context.Context) ([]*network.Cookie, string, bool, bool) {
	var (
		cookies      []*network.Cookie
		mechanism    string
		musicVisited bool
		fetchErrs    int
	)
	for {
		if err := waitCtx.Err(); err != nil {
			return cookies, mechanism, musicVisited, true
		}

		pages, err := fetchPageTargets(port)
		if err != nil {
			logf("[poll] cannot list page targets: %v (is the Brave window still open?)", err)
		} else {
			if anyPageHasPrefix(pages, musicURLPrefix) {
				if !musicVisited {
					logf("[poll] navigation observed: %s", musicURLPrefix)
				}
				musicVisited = true
			}
		}

		cs, mech, err := fetchCookies(tabCtx)
		if err != nil {
			fetchErrs++
			logf("[poll] cookie fetch failed (%d/%d): %v", fetchErrs, cookieFetchFailureLimit, err)
			if fetchErrs >= cookieFetchFailureLimit {
				// The human may have closed the tab; re-attach to
				// whatever page is open now.
				(*tabCancel)()
				if tgt, terr := pickPageTarget(port); terr == nil {
					logf("[poll] re-attaching to target %s (%s)", tgt.ID, truncate(tgt.URL, 80))
					newCtx, newCancel := chromedp.NewContext(allocCtx,
						chromedp.WithTargetID(target.ID(tgt.ID)),
						chromedp.WithDetachOnCancel(),
					)
					tabCtx, *tabCancel = newCtx, newCancel
					fetchErrs = 0
				} else {
					logf("[poll] re-attach failed: %v", terr)
				}
			}
		} else {
			fetchErrs = 0
			cookies, mechanism = cs, mech

			sapisid := hasAnyCookie(cs, sapisidNames...)
			visitor := hasCookie(cs, "VISITOR_INFO1_LIVE")
			loginInfo := hasCookie(cs, "LOGIN_INFO")
			// secure1psid is logged as an extra confidence signal only;
			// the success condition below follows the ytm-rs spec.
			secure1psid := hasCookie(cs, "__Secure-1PSID") || hasCookie(cs, "SID")

			logf("[poll] page=%s cookies=%d via=%s sapisid=%v visitor_info1_live=%v login_info=%v signed_in_sid=%v music_visited=%v",
				pageSummary(pages), len(cs), mech, sapisid, visitor, loginInfo, secure1psid, musicVisited)

			if sapisid && (visitor || loginInfo) && musicVisited {
				return cs, mech, musicVisited, false
			}
		}

		select {
		case <-waitCtx.Done():
			return cookies, mechanism, musicVisited, true
		case <-time.After(pollInterval):
		}
	}
}

// launchBrave starts Brave with a dedicated profile and ephemeral debug port
// and returns the process plus a channel streaming its stderr (the DevTools
// line lives there). stdout is discarded — Brave writes nothing useful there.
func launchBrave(profileDir string) (*exec.Cmd, <-chan string, error) {
	args := []string{
		"--user-data-dir=" + profileDir,
		"--remote-debugging-port=0",
		"--no-first-run",
		"--no-default-browser-check",
		"--disable-features=DeviceBoundSessions,EnableBoundSessionCredentials",
		loginURL,
	}
	logf("[setup] brave flags: %s", strings.Join(args[:len(args)-1], " "))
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
			lines <- sc.Text()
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
				if ws, err := wsFromPortFile(portFile); err == nil {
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
				return ws, nil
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
		return "", fmt.Errorf("malformed DevToolsActivePort")
	}
	return fmt.Sprintf("ws://127.0.0.1:%s%s", strings.TrimSpace(lines[0]), strings.TrimSpace(lines[1])), nil
}

// portFromWSURL extracts the debug port from a ws://127.0.0.1:<port>/...
// URL so HTTP endpoints (/json/version, /json/list) can be queried.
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
	ID  string `json:"id"`
	Type string `json:"type"`
	URL string `json:"url"`
}

// fetchPageTargets lists browser targets over HTTP discovery (no CDP needed).
func fetchPageTargets(port string) ([]pageTarget, error) {
	var targets []pageTarget
	if err := httpGetJSON(devToolsHTTP(port)+"/json/list", &targets); err != nil {
		return nil, err
	}
	return targets, nil
}

// pickPageTarget prefers the Google login tab, then any music.youtube.com
// tab, then any page — the tab the human is expected to sign in on.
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
		if strings.HasPrefix(t.URL, "https://accounts.google.com/") {
			return *t, nil
		}
		if firstPage == nil {
			firstPage = t
		}
	}
	for i := range targets {
		t := &targets[i]
		if t.Type == "page" && strings.HasPrefix(t.URL, musicURLPrefix) {
			return *t, nil
		}
	}
	if firstPage != nil {
		return *firstPage, nil
	}
	return pageTarget{}, errors.New("no page targets found")
}

// fetchCookies reads the decrypted cookie store over CDP. Storage.getCookies
// is the current browser-wide command (successor of Network.getAllCookies);
// Network.getCookies with an explicit URL list is the page-target fallback.
// We use CDP rather than the Cookies SQLite file because Chromium encrypts
// values at rest (os_crypt / Brave keyring) — see REPORT.md.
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

// hasCookie reports presence of a cookie by name — boolean only, values stay
// in memory.
func hasCookie(cookies []*network.Cookie, name string) bool {
	for _, c := range cookies {
		if c.Name == name {
			return true
		}
	}
	return false
}

// hasAnyCookie reports whether any of the named cookies is present.
func hasAnyCookie(cookies []*network.Cookie, names ...string) bool {
	for _, n := range names {
		if hasCookie(cookies, n) {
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

// youtubeCookieHeader builds the Cookie request header from cookies scoped to
// youtube.com. The result is used in-memory only and never logged.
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
	req.Header.Set("Referer", musicURLPrefix)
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

// httpGetJSON fetches a discovery endpoint and decodes it. http.Client's
// default redirect handling is fine for /json/* — no cookies involved.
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

// pageSummary picks the most informative page URL to show in poll logs
// (music page > login page > first page).
func pageSummary(pages []pageTarget) string {
	var first string
	for _, p := range pages {
		if p.Type != "page" {
			continue
		}
		if first == "" {
			first = p.URL
		}
		if strings.HasPrefix(p.URL, musicURLPrefix) {
			return truncate(p.URL, 90)
		}
		if strings.HasPrefix(p.URL, "https://accounts.google.com/") {
			first = p.URL
		}
	}
	if first == "" {
		return "(no page targets)"
	}
	return truncate(first, 90)
}

// anyPageHasPrefix reports whether any page target sits at the given URL
// prefix — used to detect the post-login redirect to music.youtube.com.
func anyPageHasPrefix(pages []pageTarget, prefix string) bool {
	for _, p := range pages {
		if p.Type == "page" && strings.HasPrefix(p.URL, prefix) {
			return true
		}
	}
	return false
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
