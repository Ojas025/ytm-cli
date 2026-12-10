package auth

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/ojas/musicli/internal/cookies"
	"github.com/ojas/musicli/internal/ytmusic"
)

// SourceKind identifies how a login acquired its cookies. It is persisted
// in the session envelope so `auth refresh` can re-run the same path.
type SourceKind string

const (
	// SourceCDP is the primary path: a dedicated browser window captured
	// over the Chrome DevTools Protocol; the two-phase implementation
	// lives in login_cdp.go (ported from spike/cdplogin).
	SourceCDP SourceKind = "cdp"
	// SourceImport reads the cookies out of an installed browser's store
	// via sweetcookie.
	SourceImport SourceKind = "import"
	// SourcePaste reads a raw Cookie header from stdin.
	SourcePaste SourceKind = "paste"
	// SourceFile reads a cookies.txt / JSON cookie file from disk.
	SourceFile SourceKind = "file"
)

const (
	// defaultImportDomain scopes --import to the youtube.com family, which
	// is where the session cookies live.
	defaultImportDomain = "youtube.com"
	// verifyTimeout bounds the single identity call; Google answers the
	// account menu well within it on a healthy connection.
	verifyTimeout = 15 * time.Second
	// maxPasteBytes caps --paste input so piping a huge file into the
	// command cannot blow up memory; a full Google session header is a few
	// KiB.
	maxPasteBytes = 1 << 20
)

var (
	// ErrVerifyFailed wraps every failure of the authenticated identity
	// call, so callers can distinguish "cookies rejected" from "storage
	// broken" with errors.Is while still seeing the cause.
	ErrVerifyFailed = errors.New("verification failed")
	// ErrUnknownSource rejects a SourceKind outside the known set.
	ErrUnknownSource = errors.New("unknown login source")
	// ErrEmptyCookieHeader marks --paste input with no parseable cookies.
	ErrEmptyCookieHeader = errors.New("empty cookie header")
	// ErrUnknownBrowser rejects an --import browser name outside the set
	// sweetcookie accepts.
	ErrUnknownBrowser = errors.New("unknown browser")
	// ErrMissingInput marks a source flag that names no input (e.g.
	// --cookies-file with an empty path).
	ErrMissingInput = errors.New("missing input")
)

// acceptedBrowsers are the --import browser names, verbatim sweetcookie
// identifiers (verified against sweetcookie/types.go and passed straight
// through by cookies.BrowserSource).
var acceptedBrowsers = []string{
	"brave", "chromium", "chrome", "edge", "firefox",
	"librewolf", "opera", "safari", "vivaldi",
}

// LoginOptions configures Login; only Source is mandatory.
type LoginOptions struct {
	Source SourceKind
	// Browser and Profile configure SourceImport (--import, --profile).
	// Browser also selects the CDP browser for SourceCDP (--browser).
	Browser string
	Profile string
	// Path configures SourceFile (--cookies-file).
	Path string
	// Stdin supplies SourcePaste's raw Cookie header.
	Stdin io.Reader
	// Domain overrides the import scope; empty means youtube.com.
	Domain string

	// ProfileDir (--profile-dir) reuses an existing profile directory
	// for SourceCDP instead of creating a disposable temp one; such a
	// profile is the caller's and is never deleted by CleanupProfile.
	ProfileDir string
	// KeepProfile (--keep-profile) keeps even a temp profile this login
	// created itself; otherwise it is removed after the vault save
	// (plan §1 finding 1: lingering session copies get flagged).
	KeepProfile bool
	// Warm (--warm) skips phase 1 by copying the browser's default
	// signed-in profile instead of asking for a sign-in.
	Warm bool
	// ProfileDirOut, when non-nil, receives the profile directory the
	// CDP login actually used (created temp or ProfileDir), so the
	// caller can run CleanupProfile after SaveSession succeeded.
	ProfileDirOut *string
}

// Login runs the full "cookie jar → verify → caller vaults" pipeline:
// it fetches cookies from opts' source, requires an APISID-family cookie
// (naming what's missing otherwise), makes exactly one authenticated call
// to fetch the account identity, and returns the display name plus the
// canonical Cookie header for the caller to store.
func Login(ctx context.Context, opts LoginOptions) (string, []byte, error) {
	jar, err := cookiesFrom(ctx, opts)
	if err != nil {
		return "", nil, err
	}
	if err := RequireAuthCookies(jar); err != nil {
		return "", nil, err
	}
	name, err := Verify(ctx, jar)
	if err != nil {
		return "", nil, err
	}
	return name, []byte(headerFromJar(jar)), nil
}

// cookiesFrom dispatches to the configured source. Every source converges
// on []*http.Cookie so the verification path is identical regardless of
// where the cookies came from.
func cookiesFrom(ctx context.Context, opts LoginOptions) ([]*http.Cookie, error) {
	switch opts.Source {
	case SourceCDP, "":
		return loginCDP(ctx, opts)
	case SourceImport:
		browser, err := normalizeBrowser(opts.Browser)
		if err != nil {
			return nil, err
		}
		domain := strings.TrimSpace(opts.Domain)
		if domain == "" {
			domain = defaultImportDomain
		}
		source := cookies.BrowserSource{Browser: browser, Profile: opts.Profile, Domain: domain}
		return source.Cookies(ctx)
	case SourcePaste:
		return readPaste(opts.Stdin)
	case SourceFile:
		return loadCookiesFile(ctx, opts.Path)
	default:
		return nil, fmt.Errorf("%w: %q", ErrUnknownSource, opts.Source)
	}
}

// normalizeBrowser maps user input to the sweetcookie browser identifier.
// The accepted names are already sweetcookie's own (case-insensitive), so
// mapping is validation plus lowercasing; empty means "any default
// browser", which cookies.BrowserSource handles itself.
func normalizeBrowser(name string) (string, error) {
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" {
		return "", nil
	}
	for _, accepted := range acceptedBrowsers {
		if name == accepted {
			return name, nil
		}
	}
	return "", fmt.Errorf("%w %q (accepted: %s)", ErrUnknownBrowser, name,
		strings.Join(acceptedBrowsers, ", "))
}

// readPaste consumes a raw Cookie request header ("a=b; c=d") from r.
func readPaste(r io.Reader) ([]*http.Cookie, error) {
	if r == nil {
		return nil, fmt.Errorf("%w: no stdin", ErrEmptyCookieHeader)
	}
	data, err := io.ReadAll(io.LimitReader(r, maxPasteBytes))
	if err != nil {
		return nil, err
	}
	return ParseCookieHeader(string(data))
}

// ParseCookieHeader parses a Cookie request header with browser tolerance:
// segments split on ';' outside double quotes, first '=' separates name
// and value (so values may contain '='), quoted values are unquoted, and
// malformed segments are skipped the way net/http's own parser skips them.
func ParseCookieHeader(header string) ([]*http.Cookie, error) {
	if strings.TrimSpace(header) == "" {
		return nil, ErrEmptyCookieHeader
	}
	var jar []*http.Cookie
	for _, segment := range splitCookieHeader(header) {
		segment = strings.TrimSpace(segment)
		if segment == "" {
			continue
		}
		name, value, found := strings.Cut(segment, "=")
		name = strings.TrimSpace(name)
		if !found || name == "" {
			continue // net/http skips attribute-less segments too
		}
		value = strings.TrimSpace(value)
		if len(value) >= 2 && value[0] == '"' && value[len(value)-1] == '"' {
			value = value[1 : len(value)-1]
		}
		jar = append(jar, &http.Cookie{Name: name, Value: value})
	}
	if len(jar) == 0 {
		return nil, ErrEmptyCookieHeader
	}
	return jar, nil
}

// splitCookieHeader splits on ';' but not inside a quoted value, so a
// quoted cookie value may legally contain ';'.
func splitCookieHeader(s string) []string {
	var parts []string
	var current strings.Builder
	inQuotes := false
	for _, r := range s {
		switch {
		case r == '"':
			inQuotes = !inQuotes
			current.WriteRune(r)
		case r == ';' && !inQuotes:
			parts = append(parts, current.String())
			current.Reset()
		default:
			current.WriteRune(r)
		}
	}
	return append(parts, current.String())
}

// headerFromJar renders the jar as the canonical Cookie request header
// (first occurrence of each name wins, matching how the values are read
// back for signing).
func headerFromJar(jar []*http.Cookie) string {
	seen := map[string]bool{}
	parts := make([]string, 0, len(jar))
	for _, cookie := range jar {
		if cookie == nil || cookie.Name == "" || seen[cookie.Name] {
			continue
		}
		seen[cookie.Name] = true
		parts = append(parts, cookie.Name+"="+cookie.Value)
	}
	return strings.Join(parts, "; ")
}

// loadCookiesFile reads --cookies-file F. The fork's cookies.FileSource
// speaks the JSON cookie-store format (internal/cookies/store.go), while
// the plan and every browser export speak Netscape cookies.txt — so the
// format is sniffed here and Netscape parsed locally, covering both.
func loadCookiesFile(ctx context.Context, path string) ([]*http.Cookie, error) {
	if strings.TrimSpace(path) == "" {
		return nil, fmt.Errorf("%w: --cookies-file needs a path", ErrMissingInput)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if looksNetscape(data) {
		return parseNetscape(data)
	}
	return cookies.FileSource{Path: path}.Cookies(ctx)
}

// looksNetscape sniffs the format by the first content line: Netscape
// files start with a "# Netscape HTTP Cookie File" banner (or straight
// into tab-separated records), while the JSON store starts with '['.
func looksNetscape(data []byte) bool {
	for _, line := range strings.Split(string(data), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "# Netscape") || strings.HasPrefix(trimmed, "# HTTP Cookie File") {
			return true
		}
		if strings.HasPrefix(trimmed, "#HttpOnly_") {
			return true
		}
		if strings.HasPrefix(trimmed, "#") {
			continue // plain comment banner line
		}
		return strings.Count(line, "\t") >= 6 // first record decides
	}
	return false
}

// parseNetscape reads the Netscape cookies.txt format (domain, include
// subdomains, path, secure, expiry, name, value — tab-separated). Broken
// lines are skipped rather than failing the whole import: parsers in this
// project return partial results, never a hard stop (plan §1.5).
func parseNetscape(data []byte) ([]*http.Cookie, error) {
	var jar []*http.Cookie
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimRight(line, "\r")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		httpOnly := false
		if strings.HasPrefix(trimmed, "#HttpOnly_") {
			httpOnly = true
			trimmed = strings.TrimPrefix(trimmed, "#HttpOnly_")
		} else if strings.HasPrefix(trimmed, "#") {
			continue
		}
		fields := strings.Split(trimmed, "\t")
		if len(fields) < 7 {
			continue
		}
		domain, path, secure := fields[0], fields[2], fields[3]
		expiry, _ := strconv.ParseInt(fields[4], 10, 64)
		name, value := fields[5], fields[6]
		if name == "" {
			continue
		}
		cookie := &http.Cookie{
			Name:     name,
			Value:    value,
			Path:     path,
			Domain:   strings.TrimPrefix(domain, "."),
			Secure:   strings.EqualFold(secure, "TRUE"),
			HttpOnly: httpOnly,
		}
		if expiry > 0 {
			cookie.Expires = time.Unix(expiry, 0).UTC()
		}
		jar = append(jar, cookie)
	}
	if len(jar) == 0 {
		return nil, cookies.ErrNoCookies
	}
	return jar, nil
}

// jarSource serves a fixed in-memory cookie jar to the ytmusic client.
// The client reads cookies once per process through cookies.Source, so a
// plain slice adapter is all the verification call needs.
type jarSource []*http.Cookie

// Cookies returns the fixed jar, ignoring ctx: nothing is fetched.
func (s jarSource) Cookies(context.Context) ([]*http.Cookie, error) {
	return s, nil
}

// Verify makes ONE authenticated call with the given cookies — the
// account menu through the forked ytmusic client, which signs the request
// with SAPISIDHASH itself — and returns the account's display name. Any
// failure is wrapped in ErrVerifyFailed so callers can tell "cookies
// rejected" apart from storage problems while keeping the cause.
func Verify(ctx context.Context, jar []*http.Cookie) (string, error) {
	if err := RequireAuthCookies(jar); err != nil {
		return "", err
	}
	client, err := ytmusic.NewClient(ytmusic.Options{
		Source:  jarSource(jar),
		Timeout: verifyTimeout,
		// YTMOGO_DUMP is the escape hatch for "why did verify fail": with
		// it set, the raw account_menu body and the loggedOut flag land on
		// stderr — cookie values are never part of that output.
		Debug:     os.Getenv("YTMOGO_DUMP") != "",
		ErrWriter: os.Stderr,
	})
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrVerifyFailed, err)
	}
	account, err := client.Account(ctx)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrVerifyFailed, err)
	}
	name := strings.TrimSpace(account.Name)
	if name == "" {
		return "", fmt.Errorf("%w: account menu carried no name", ErrVerifyFailed)
	}
	return name, nil
}
