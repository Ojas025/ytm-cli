package ytmusic

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/ojas/musicli/internal/cookies"
)

const (
	domain  = "https://music.youtube.com"
	baseAPI = domain + "/youtubei/v1/"
	// userAgent has to look like a desktop browser: InnerTube answers a bare
	// Go user agent with a stripped-down response.
	userAgent = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0.0.0 Safari/537.36"
	// fallbackClientVersion is used when the live version cannot be read from
	// the web player. YouTube accepts a slightly stale version — keep it
	// roughly current (last verified scrape: 1.20261206.14.00).
	fallbackClientVersion = "1.20261206.14.00"
	cacheTTL              = 24 * time.Hour
)

type Options struct {
	Source     cookies.Source
	HTTPClient *http.Client
	BaseURL    string
	// Anonymous drops the SAPISID requirement so read-only calls (search,
	// public playlists) work with no account at all — the weekly canary and
	// `ytm-cli search` before login both need this. Signed-in behaviour is
	// unchanged: any cookie the source returns is still sent and signed.
	Anonymous bool
	// Location is the InnerTube `gl` (two-letter country code); Language is `hl`.
	Location  string
	Language  string
	Timeout   time.Duration
	CachePath string
	Debug     bool
	ErrWriter io.Writer
}

type Client struct {
	baseURL   string
	location  string
	language  string
	cachePath string
	debug     bool
	anonymous bool
	errWriter io.Writer
	http      *http.Client
	source    cookies.Source

	mu            sync.Mutex
	cookieHeader  string
	cookieValues  map[string]string
	sapisid       string
	clientVersion string
	visitorID     string
	loaded        bool
}

func NewClient(opts Options) (*Client, error) {
	if opts.Source == nil {
		return nil, errors.New("cookie source required")
	}
	baseURL := opts.BaseURL
	if baseURL == "" {
		baseURL = baseAPI
	}
	httpClient := opts.HTTPClient
	if httpClient == nil {
		timeout := opts.Timeout
		if timeout == 0 {
			timeout = 10 * time.Second
		}
		httpClient = &http.Client{Timeout: timeout}
	}
	errWriter := opts.ErrWriter
	if errWriter == nil {
		errWriter = os.Stderr
	}
	return &Client{
		baseURL:   baseURL,
		location:  strings.ToUpper(strings.TrimSpace(opts.Location)),
		language:  strings.TrimSpace(opts.Language),
		cachePath: opts.CachePath,
		debug:     opts.Debug,
		anonymous: opts.Anonymous,
		errWriter: errWriter,
		http:      httpClient,
		source:    opts.Source,
	}, nil
}

// request posts an InnerTube call and returns the decoded response.
func (c *Client) request(ctx context.Context, endpoint string, body map[string]any) (map[string]any, error) {
	return c.requestRaw(ctx, endpoint, body, nil)
}

func (c *Client) requestRaw(ctx context.Context, endpoint string, body map[string]any, query url.Values) (map[string]any, error) {
	if err := c.ensureSession(ctx); err != nil {
		return nil, err
	}
	payload := map[string]any{"context": c.innertubeContext()}
	for key, value := range body {
		payload[key] = value
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}

	target := c.baseURL + endpoint + "?prettyPrint=false"
	if len(query) > 0 {
		target += "&" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(encoded))
	if err != nil {
		return nil, err
	}
	c.applyHeaders(req)

	c.debugf("POST %s", endpoint)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	c.debugf("%s -> %s", endpoint, resp.Status)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, apiErrorFromResponse(resp)
	}
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	var decoded map[string]any
	if err := json.Unmarshal(data, &decoded); err != nil {
		return nil, fmt.Errorf("decode %s response: %w", endpoint, err)
	}
	if c.debug {
		c.debugf("%s: %d bytes, loggedOut=%v", endpoint, len(data),
			nav(decoded, "responseContext", "mainAppWebResponseContext", "loggedOut"))
		// The renderer tree changes without notice; YTMOGO_DUMP is the escape
		// hatch for seeing exactly what came back.
		if os.Getenv("YTMOGO_DUMP") != "" {
			_, _ = fmt.Fprintln(c.errWriter, string(data))
		}
	}
	return decoded, nil
}

func (c *Client) applyHeaders(req *http.Request) {
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "*/*")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", domain)
	req.Header.Set("Referer", domain+"/")
	req.Header.Set("X-Origin", domain)
	req.Header.Set("X-Goog-AuthUser", "0")
	if c.language != "" {
		req.Header.Set("Accept-Language", c.language)
	}
	if c.visitorID != "" {
		req.Header.Set("X-Goog-Visitor-Id", c.visitorID)
	}
	if c.cookieHeader != "" {
		req.Header.Set("Cookie", c.cookieHeader)
	}
	if authorization := c.authorization(time.Now()); authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
}

func (c *Client) innertubeContext() map[string]any {
	client := map[string]any{
		"clientName":    "WEB_REMIX",
		"clientVersion": c.clientVersion,
	}
	if c.language != "" {
		client["hl"] = c.language
	}
	if c.location != "" {
		client["gl"] = c.location
	}
	return map[string]any{"client": client, "user": map[string]any{}}
}

// authSchemes pairs each APISID cookie with the authorization scheme Google
// expects for it. The browser sends every scheme it has a cookie for, and the
// first-party and third-party cookies are not interchangeable — signing a
// __Secure-3PAPISID value as plain SAPISIDHASH is silently treated as anonymous.
var authSchemes = []struct {
	Cookie string
	Scheme string
}{
	{Cookie: "SAPISID", Scheme: "SAPISIDHASH"},
	{Cookie: "__Secure-1PAPISID", Scheme: "SAPISID1PHASH"},
	{Cookie: "__Secure-3PAPISID", Scheme: "SAPISID3PHASH"},
}

func (c *Client) authorization(now time.Time) string {
	parts := make([]string, 0, len(authSchemes))
	for _, scheme := range authSchemes {
		value := c.cookieValues[scheme.Cookie]
		if value == "" {
			continue
		}
		parts = append(parts, sapisidHash(scheme.Scheme, value, domain, now))
	}
	if len(parts) == 0 {
		if c.sapisid == "" {
			return ""
		}
		return sapisidHash("SAPISIDHASH", c.sapisid, domain, now)
	}
	return strings.Join(parts, " ")
}

// sapisidHash reproduces one authorization token the web player sends:
// SHA-1 over "<unix seconds> <APISID cookie> <origin>".
func sapisidHash(scheme, sapisid, origin string, now time.Time) string {
	timestamp := fmt.Sprint(now.Unix())
	sum := sha1.Sum([]byte(timestamp + " " + sapisid + " " + origin))
	return scheme + " " + timestamp + "_" + hex.EncodeToString(sum[:])
}

// ensureSession loads cookies, derives the SAPISID and resolves the InnerTube
// client version. It runs once per process.
func (c *Client) ensureSession(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.loaded {
		return nil
	}
	jar, err := c.source.Cookies(ctx)
	if err != nil {
		return err
	}
	c.cookieHeader = cookieHeader(jar)
	c.cookieValues = cookieValues(jar)
	c.sapisid = pickSAPISID(jar)
	// An anonymous client has nothing to sign with; only the default
	// (authenticated) mode treats that as a missing login.
	if c.sapisid == "" && !c.anonymous {
		return ErrNotAuthenticated
	}
	c.clientVersion, c.visitorID = c.resolveClientConfig(ctx)
	c.loaded = true
	return nil
}

func cookieHeader(jar []*http.Cookie) string {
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

func cookieValues(jar []*http.Cookie) map[string]string {
	byName := map[string]string{}
	for _, cookie := range jar {
		if cookie != nil && cookie.Name != "" {
			if _, seen := byName[cookie.Name]; !seen {
				byName[cookie.Name] = cookie.Value
			}
		}
	}
	return byName
}

// pickSAPISID reports whether any usable auth cookie exists at all, and which
// value to fall back to when none of the named schemes matched.
func pickSAPISID(jar []*http.Cookie) string {
	byName := cookieValues(jar)
	for _, name := range []string{"__Secure-3PAPISID", "SAPISID", "__Secure-1PAPISID", "APISID"} {
		if value := strings.TrimSpace(byName[name]); value != "" {
			return value
		}
	}
	return ""
}

// HasSession reports whether the configured cookies carry a usable session,
// without performing any API call.
func (c *Client) HasSession(ctx context.Context) error {
	return c.ensureSession(ctx)
}

type sessionCache struct {
	ClientVersion string    `json:"client_version"`
	VisitorID     string    `json:"visitor_id"`
	FetchedAt     time.Time `json:"fetched_at"`
}

var (
	clientVersionPattern = regexp.MustCompile(`"INNERTUBE_CLIENT_VERSION":"([^"]+)"`)
	visitorDataPattern   = regexp.MustCompile(`"VISITOR_DATA":"([^"]+)"`)
)

// resolveClientConfig reads the live client version and visitor id from the web
// player, caching them per profile so ordinary commands cost one request. A
// failure here is not fatal: the fallback version still works.
func (c *Client) resolveClientConfig(ctx context.Context) (string, string) {
	if cached, ok := c.readCache(); ok {
		return cached.ClientVersion, cached.VisitorID
	}
	version, visitor := c.fetchClientConfig(ctx)
	if version == "" {
		version = fallbackClientVersion
	}
	// A cache miss only costs one extra request next run, but silently losing
	// the write would hide a real problem (disk full, bad permissions), so the
	// failure is surfaced on the injectable errWriter instead of dropped.
	if err := c.writeCache(sessionCache{ClientVersion: version, VisitorID: visitor, FetchedAt: time.Now()}); err != nil {
		c.warnf("client config cache write failed: %v", err)
	}
	return version, visitor
}

func (c *Client) fetchClientConfig(ctx context.Context) (string, string) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, domain+"/", nil)
	if err != nil {
		return "", ""
	}
	req.Header.Set("User-Agent", userAgent)
	if c.cookieHeader != "" {
		req.Header.Set("Cookie", c.cookieHeader)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		c.debugf("client config fetch failed: %v", err)
		return "", ""
	}
	defer func() { _ = resp.Body.Close() }()
	// A non-2xx page (a captcha, a maintenance notice) must not be scraped:
	// its markup could contain a version string that is not the player's.
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		c.debugf("client config fetch: unexpected status %s", resp.Status)
		return "", ""
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return "", ""
	}
	version := ""
	if match := clientVersionPattern.FindSubmatch(body); len(match) == 2 {
		version = string(match[1])
	}
	visitor := ""
	if match := visitorDataPattern.FindSubmatch(body); len(match) == 2 {
		visitor = string(match[1])
	}
	c.debugf("client version %q visitor %t cookies-accepted %t", version, visitor != "",
		bytes.Contains(body, []byte(`"LOGGED_IN":true`)))
	return version, visitor
}

func (c *Client) readCache() (sessionCache, bool) {
	if c.cachePath == "" {
		return sessionCache{}, false
	}
	data, err := os.ReadFile(c.cachePath)
	if err != nil {
		return sessionCache{}, false
	}
	var cached sessionCache
	if err := json.Unmarshal(data, &cached); err != nil {
		return sessionCache{}, false
	}
	if cached.ClientVersion == "" || time.Since(cached.FetchedAt) > cacheTTL {
		return sessionCache{}, false
	}
	return cached, true
}

// writeCache persists the resolved client config. Errors are returned rather
// than swallowed: callers decide whether a cache miss is worth telling the
// user about (it is — a silently failing cache refetches on every start).
func (c *Client) writeCache(cached sessionCache) error {
	if c.cachePath == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(c.cachePath), 0o755); err != nil {
		return err
	}
	data, err := json.Marshal(cached)
	if err != nil {
		return err
	}
	return os.WriteFile(c.cachePath, data, 0o600)
}

func (c *Client) debugf(format string, args ...any) {
	if !c.debug {
		return
	}
	_, _ = fmt.Fprintf(c.errWriter, "ytmogo: "+format+"\n", args...)
}

// warnf reports a non-fatal problem even when debug is off, so issues like a
// failed cache write stay visible in normal operation.
func (c *Client) warnf(format string, args ...any) {
	_, _ = fmt.Fprintf(c.errWriter, "ytmogo: warning: "+format+"\n", args...)
}
