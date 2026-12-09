package ytmusic

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestClientConfigScrape hits the (rewritten) homepage, checks the parser
// reads both fields and that the result is cached for the next process.
func TestClientConfigScrape(t *testing.T) {
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path != "/" {
			t.Errorf("homepage path = %q, want /", r.URL.Path)
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, configHTML)
	}))
	defer srv.Close()

	cachePath := filepath.Join(t.TempDir(), "session.json")
	client, _ := newConfigClient(t, srv, Options{CachePath: cachePath})
	if err := client.HasSession(context.Background()); err != nil {
		t.Fatalf("HasSession: %v", err)
	}
	if client.clientVersion != testClientVersion {
		t.Errorf("clientVersion = %q, want %q", client.clientVersion, testClientVersion)
	}
	if client.visitorID != testVisitorID {
		t.Errorf("visitorID = %q, want %q", client.visitorID, testVisitorID)
	}
	if hits.Load() != 1 {
		t.Errorf("homepage fetches = %d, want 1", hits.Load())
	}
	// The second client must be served from disk, not the network.
	second, _ := newConfigClient(t, srv, Options{CachePath: cachePath})
	if err := second.HasSession(context.Background()); err != nil {
		t.Fatalf("second HasSession: %v", err)
	}
	if second.clientVersion != testClientVersion {
		t.Errorf("cached clientVersion = %q, want %q", second.clientVersion, testClientVersion)
	}
	if hits.Load() != 1 {
		t.Errorf("homepage fetches after cache hit = %d, want 1", hits.Load())
	}
}

// TestClientConfigFallback covers every way the scrape can fail: an error
// status, a page with no version in it, and a dead network. All must land on
// the fallback constant rather than an empty version.
func TestClientConfigFallback(t *testing.T) {
	cases := []struct {
		name    string
		handler http.HandlerFunc
		offline bool
	}{
		{
			name: "http 500 even with a version in the body",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = io.WriteString(w, configHTML)
			},
		},
		{
			name: "success without a version",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, "<html><body>no player config here</body></html>")
			},
		},
		{
			name:    "network failure",
			offline: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(tc.handler)
			defer srv.Close()
			opts := Options{CachePath: filepath.Join(t.TempDir(), "session.json")}
			if tc.offline {
				opts.HTTPClient = &http.Client{Transport: failingTransport{}}
				opts.BaseURL = srv.URL + "/youtubei/v1/"
			}
			client, _ := newConfigClient(t, srv, opts)
			if err := client.HasSession(context.Background()); err != nil {
				t.Fatalf("HasSession: %v", err)
			}
			if client.clientVersion != fallbackClientVersion {
				t.Errorf("clientVersion = %q, want fallback %q", client.clientVersion, fallbackClientVersion)
			}
			// The fallback is still cached, so the next start does not retry.
			cached, ok := client.readCache()
			if !ok || cached.ClientVersion != fallbackClientVersion {
				t.Errorf("readCache = %+v ok=%v, want fallback cached", cached, ok)
			}
		})
	}
}

// TestClientConfigCacheTTL pins the 24h TTL: a fresh entry is reused without
// a fetch, a stale one triggers a refetch.
func TestClientConfigCacheTTL(t *testing.T) {
	cases := []struct {
		name      string
		age       time.Duration
		wantFetch bool
	}{
		{name: "fresh entry is reused", age: time.Hour, wantFetch: false},
		{name: "entry at the TTL edge is reused", age: cacheTTL - time.Minute, wantFetch: false},
		{name: "stale entry is refetched", age: cacheTTL + time.Minute, wantFetch: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var hits atomic.Int64
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				_, _ = io.WriteString(w, configHTML)
			}))
			defer srv.Close()

			cachePath := filepath.Join(t.TempDir(), "session.json")
			writeConfigCache(t, cachePath, "1.00000000.00.00", tc.age)

			client, _ := newConfigClient(t, srv, Options{CachePath: cachePath})
			if err := client.HasSession(context.Background()); err != nil {
				t.Fatalf("HasSession: %v", err)
			}
			if got := hits.Load() > 0; got != tc.wantFetch {
				t.Errorf("fetched homepage = %v, want %v", got, tc.wantFetch)
			}
			wantVersion := "1.00000000.00.00"
			if tc.wantFetch {
				wantVersion = testClientVersion
			}
			if client.clientVersion != wantVersion {
				t.Errorf("clientVersion = %q, want %q", client.clientVersion, wantVersion)
			}
		})
	}
}

// TestCacheWriteFailureIsReported is the fix for the upstream gap where
// writeCache dropped every error: a failed write must be visible on the
// injectable errWriter while the request itself still succeeds.
func TestCacheWriteFailureIsReported(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, configHTML)
	}))
	defer srv.Close()

	// A regular file where a directory is expected makes MkdirAll fail.
	blocker := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatalf("write blocker: %v", err)
	}
	cachePath := filepath.Join(blocker, "session.json")

	client, buf := newConfigClient(t, srv, Options{CachePath: cachePath})
	if err := client.HasSession(context.Background()); err != nil {
		t.Fatalf("HasSession should survive a cache write failure: %v", err)
	}
	if !strings.Contains(buf.String(), "cache write failed") {
		t.Errorf("errWriter got %q, want a cache write failure warning", buf.String())
	}

	// And the error itself is returned to the caller.
	if err := client.writeCache(sessionCache{ClientVersion: "x", FetchedAt: time.Now()}); err == nil {
		t.Error("writeCache = nil error, want the MkdirAll failure")
	}
}

// TestWriteCacheUsesPrivatePermissions checks the cache never lands world
// readable — it holds a visitor id tied to the session.
func TestWriteCacheUsesPrivatePermissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "session.json")
	client := &Client{cachePath: path}
	if err := client.writeCache(sessionCache{ClientVersion: "v", FetchedAt: time.Now()}); err != nil {
		t.Fatalf("writeCache: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("cache permissions = %o, want 600", perm)
	}
}

// TestAnonymousClientSkipsTheSAPISIDCheck pins the read-only anonymous mode:
// no cookies at all, and session setup still succeeds.
func TestAnonymousClientSkipsTheSAPISIDCheck(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, configHTML)
	}))
	defer srv.Close()

	opts := Options{
		Anonymous: true,
		Source:    stubSource{},
		CachePath: filepath.Join(t.TempDir(), "session.json"),
	}
	client, _ := newConfigClient(t, srv, opts)
	if err := client.HasSession(context.Background()); err != nil {
		t.Fatalf("anonymous HasSession: %v", err)
	}
	if authorization := client.authorization(time.Now()); authorization != "" {
		t.Errorf("anonymous authorization = %q, want empty", authorization)
	}

	// The default mode still refuses to run without a login.
	authed, _ := newConfigClient(t, srv, Options{
		Source:    stubSource{},
		CachePath: filepath.Join(t.TempDir(), "session.json"),
	})
	if err := authed.HasSession(context.Background()); err != ErrNotAuthenticated {
		t.Errorf("authenticated HasSession = %v, want %v", err, ErrNotAuthenticated)
	}
}
