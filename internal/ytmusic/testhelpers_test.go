package ytmusic

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// testClientVersion is the version the fake homepage serves; it differs from
// the fallback so a test can tell a real scrape from the constant.
const testClientVersion = "1.20999999.99.00"

// testVisitorID is the visitor id the fake homepage serves.
const testVisitorID = "VISITOR+ID%3DFROMPAGE"

// configHTML mirrors the two fields the scraper reads out of the real player
// page. Everything else on the page is irrelevant to the parser.
const configHTML = `<html><head><script>ytcfg.set({
  "INNERTUBE_CLIENT_VERSION":"` + testClientVersion + `",
  "VISITOR_DATA":"` + testVisitorID + `"});</script></head><body>music</body></html>`

// stubSource hands the client a fixed cookie jar so tests never read the real
// browser cookie store.
type stubSource struct {
	cookies []*http.Cookie
	err     error
}

func (s stubSource) Cookies(context.Context) ([]*http.Cookie, error) {
	return s.cookies, s.err
}

// signedSource is a jar carrying only a SAPISID — enough for the client to
// authenticate, with no other session material in the test.
func signedSource(sapisid string) stubSource {
	return stubSource{cookies: []*http.Cookie{{Name: "SAPISID", Value: sapisid}}}
}

// hostRewriter points every request at a local server so code paths that
// hardcode music.youtube.com (the homepage client-version scrape) can be
// exercised without the network.
type hostRewriter struct {
	target *url.URL
	base   http.RoundTripper
}

func (t hostRewriter) RoundTrip(r *http.Request) (*http.Response, error) {
	clone := r.Clone(r.Context())
	rewritten := *r.URL
	rewritten.Scheme = t.target.Scheme
	rewritten.Host = t.target.Host
	clone.URL = &rewritten
	clone.Host = t.target.Host
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	return base.RoundTrip(clone)
}

// failingTransport fails every request, standing in for an offline machine.
type failingTransport struct{}

func (failingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, context.DeadlineExceeded
}

// newConfigClient builds a client whose homepage fetches land on srv and whose
// diagnostics go to the returned buffer (so warnf output can be asserted).
func newConfigClient(t *testing.T, srv *httptest.Server, opts Options) (*Client, *bytes.Buffer) {
	t.Helper()
	target, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatalf("parse test server url: %v", err)
	}
	var buf bytes.Buffer
	opts.ErrWriter = &buf
	if opts.Source == nil {
		opts.Source = signedSource("testsapisid")
	}
	if opts.HTTPClient == nil {
		opts.HTTPClient = &http.Client{
			Transport: hostRewriter{target: target},
			Timeout:   5 * time.Second,
		}
	}
	if opts.BaseURL == "" {
		opts.BaseURL = srv.URL + "/youtubei/v1/"
	}
	client, err := NewClient(opts)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	return client, &buf
}

// writeConfigCache seeds the on-disk client config cache with the given age,
// which is how tests control the TTL without an injectable clock.
func writeConfigCache(t *testing.T, path, version string, age time.Duration) {
	t.Helper()
	data, err := json.Marshal(sessionCache{
		ClientVersion: version,
		VisitorID:     "cached-visitor",
		FetchedAt:     time.Now().Add(-age),
	})
	if err != nil {
		t.Fatalf("marshal cache: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir cache dir: %v", err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write cache: %v", err)
	}
}

// newAPIClient serves handler on a local InnerTube stand-in and pre-seeds the
// config cache, so endpoint tests never leave the machine.
func newAPIClient(t *testing.T, handler http.Handler, opts Options) (*Client, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	opts.BaseURL = srv.URL + "/youtubei/v1/"
	if opts.Source == nil {
		opts.Source = signedSource("testsapisid")
	}
	if opts.CachePath == "" {
		cachePath := filepath.Join(t.TempDir(), "session.json")
		writeConfigCache(t, cachePath, "1.00000000.00.00", 0)
		opts.CachePath = cachePath
	}
	client, err := NewClient(opts)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	return client, srv
}

// recordedRequest is what one InnerTube call sent, captured at the transport
// so assertions cover URL, method, body and headers together.
type recordedRequest struct {
	Method string
	Path   string
	Query  url.Values
	Body   map[string]any
	Header http.Header
}

// recorder tees response bodies (for fixture recording) and keeps the last
// request per path (for header/body assertions).
type recorder struct {
	base http.RoundTripper

	mu       sync.Mutex
	bodies   map[string][][]byte
	requests map[string]recordedRequest
}

func newRecorder() *recorder {
	return &recorder{
		base:     http.DefaultTransport,
		bodies:   map[string][][]byte{},
		requests: map[string]recordedRequest{},
	}
}

func (r *recorder) RoundTrip(req *http.Request) (*http.Response, error) {
	var body map[string]any
	if req.Body != nil {
		data, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		_ = json.Unmarshal(data, &body)
		req.Body = io.NopCloser(bytes.NewReader(data))
		req.ContentLength = int64(len(data))
	}
	resp, err := r.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	payload, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		return nil, err
	}
	resp.Body = io.NopCloser(bytes.NewReader(payload))

	r.mu.Lock()
	defer r.mu.Unlock()
	r.bodies[req.URL.Path] = append(r.bodies[req.URL.Path], payload)
	r.requests[req.URL.Path] = recordedRequest{
		Method: req.Method,
		Path:   req.URL.Path,
		Query:  req.URL.Query(),
		Body:   body,
		Header: req.Header.Clone(),
	}
	return resp, nil
}

// firstBody is the response to the first call on a path — the page a fixture
// should capture, before any continuation overwrites it.
func (r *recorder) firstBody(path string) []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.bodies[path]) == 0 {
		return nil
	}
	return r.bodies[path][0]
}

func (r *recorder) lastBody(path string) []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.bodies[path]) == 0 {
		return nil
	}
	return r.bodies[path][len(r.bodies[path])-1]
}

func (r *recorder) lastRequest(path string) recordedRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.requests[path]
}
