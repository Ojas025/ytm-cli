package player

// prefetch_test.go covers C4: the yt-dlp-backed StreamResolver (cache, TTL,
// parse) and MPVPlayer.Load consuming a cache hit — all against the scripted
// fake mpv, so no network and no yt-dlp binary are involved.

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// stubResolve returns a deterministic resolver and counts invocations.
func stubResolve(count *atomic.Int32, err error) resolveFunc {
	return func(_ context.Context, videoID string) (Track, error) {
		count.Add(1)
		if err != nil {
			return Track{}, err
		}
		return Track{VideoID: videoID, URL: "https://resolved.invalid/" + videoID}, nil
	}
}

func TestStreamResolverCachesResolution(t *testing.T) {
	var count atomic.Int32
	r := NewStreamResolver("", 0)
	r.resolve = stubResolve(&count, nil)

	got, err := r.Prefetch(context.Background(), Track{VideoID: "abc", Title: "Song"})
	if err != nil {
		t.Fatalf("Prefetch: %v", err)
	}
	if got.URL != "https://resolved.invalid/abc" {
		t.Fatalf("URL = %q, want resolved URL", got.URL)
	}
	// Display fields survive the resolve: the caller's title wins.
	if got.Title != "Song" {
		t.Fatalf("Title = %q, want %q", got.Title, "Song")
	}

	// Second call must be served from cache — no extra resolve.
	if _, err := r.Prefetch(context.Background(), Track{VideoID: "abc"}); err != nil {
		t.Fatalf("second Prefetch: %v", err)
	}
	if n := count.Load(); n != 1 {
		t.Fatalf("resolve called %d times, want 1 (cache)", n)
	}
}

func TestStreamResolverPeekMissAndExpiry(t *testing.T) {
	r := NewStreamResolver("", 0)
	if _, ok := r.Peek("nope"); ok {
		t.Fatal("Peek on empty cache = hit")
	}

	var count atomic.Int32
	r.resolve = stubResolve(&count, nil)
	r.TTL = 10 * time.Millisecond
	if _, err := r.Prefetch(context.Background(), Track{VideoID: "abc"}); err != nil {
		t.Fatalf("Prefetch: %v", err)
	}
	if _, ok := r.Peek("abc"); !ok {
		t.Fatal("Peek right after resolve = miss")
	}
	time.Sleep(20 * time.Millisecond)
	if _, ok := r.Peek("abc"); ok {
		t.Fatal("Peek after TTL = hit, want expired")
	}
}

func TestStreamResolverPropagatesResolveError(t *testing.T) {
	var count atomic.Int32
	r := NewStreamResolver("", 0)
	r.resolve = stubResolve(&count, errors.New("boom"))

	if _, err := r.Prefetch(context.Background(), Track{VideoID: "abc"}); !strings.Contains(err.Error(), "boom") {
		t.Fatalf("Prefetch err = %v, want boom", err)
	}
	// A failure must not poison the cache: the next attempt resolves again.
	if _, err := r.Prefetch(context.Background(), Track{VideoID: "abc"}); err == nil {
		t.Fatal("second Prefetch after error = nil, want retry")
	}
	if n := count.Load(); n != 2 {
		t.Fatalf("resolve called %d times, want 2 (no negative caching)", n)
	}
}

func TestParseYtdlpOutput(t *testing.T) {
	cases := []struct {
		name    string
		in      string
		wantID  string
		wantURL string
		wantDur float64
		wantErr bool
	}{
		// The real layout: metadata line first (id␟duration), then -g's
		// stream URL. %(url)s is NA before format selection, so the URL
		// never appears on the template line (F2 canary finding).
		{name: "metadata then url", in: "vid1\u001f245\nhttps://x/1\n", wantID: "vid1", wantURL: "https://x/1", wantDur: 245},
		{name: "na url lines skipped", in: "vid1\u001f10\nNA\nhttps://x/2\n", wantID: "vid1", wantURL: "https://x/2", wantDur: 10},
		{name: "missing duration tolerated", in: "vid1\u001fNA\nhttps://x/1\n", wantID: "vid1", wantURL: "https://x/1"},
		{name: "no url", in: "vid1\u001f19\n", wantErr: true},
		{name: "only non-https lines", in: "vid1\u001f19\nNA\n", wantErr: true},
		{name: "empty output", in: "\n", wantErr: true},
		{name: "plain url line (no metadata)", in: "https://x/1\n", wantErr: true},
		{name: "malformed metadata line", in: "vid1\nhttps://x/1\n", wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseYtdlpOutput(tc.in)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("parseYtdlpOutput(%q) = %+v, want error", tc.in, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseYtdlpOutput: %v", err)
			}
			if got.VideoID != tc.wantID || got.URL != tc.wantURL || got.DurationS != tc.wantDur {
				t.Fatalf("got %+v, want id=%s url=%s dur=%v", got, tc.wantID, tc.wantURL, tc.wantDur)
			}
		})
	}
}

// TestLoadUsesPrefetchCache is the C4 end-to-end at the player level: a
// warm cache makes loadfile carry the resolved URL (no yt-dlp wait inside
// mpv), and a cold cache keeps the pre-C4 watch URL (mpv resolves lazily).
func TestLoadUsesPrefetchCache(t *testing.T) {
	sock, fake := startFakeMPV(t, fakeMPVOptions{})

	var count atomic.Int32
	res := NewStreamResolver("", 0)
	res.resolve = stubResolve(&count, nil)

	p, err := NewMPVPlayer(MPVOptions{SocketPath: sock, dialOnly: true, Prefetcher: res})
	if err != nil {
		t.Fatalf("NewMPVPlayer: %v", err)
	}
	t.Cleanup(func() { _ = p.Close() })

	// Cold cache: Load passes the watch URL for mpv to resolve lazily.
	if err := p.Load(context.Background(), Track{VideoID: "cold", Title: "Cold"}); err != nil {
		t.Fatalf("Load cold: %v", err)
	}
	if u := lastLoadfile(t, fake); u != "https://www.youtube.com/watch?v=cold" {
		t.Fatalf("cold loadfile = %q, want watch URL", u)
	}

	// Warm the cache exactly as the conductor would.
	if _, err := res.Prefetch(context.Background(), Track{VideoID: "warm", Title: "Warm"}); err != nil {
		t.Fatalf("Prefetch: %v", err)
	}
	if err := p.Load(context.Background(), Track{VideoID: "warm", Title: "Warm"}); err != nil {
		t.Fatalf("Load warm: %v", err)
	}
	if u := lastLoadfile(t, fake); u != "https://resolved.invalid/warm" {
		t.Fatalf("warm loadfile = %q, want resolved URL", u)
	}
	if n := count.Load(); n != 1 {
		t.Fatalf("resolve called %d times, want 1", n)
	}
}

// lastLoadfile returns the URL of the most recent loadfile command.
func lastLoadfile(t *testing.T, fake *fakeMPV) string {
	t.Helper()
	var url string
	for _, c := range fake.commands() {
		if len(c.Command) >= 2 && c.Command[0] == "loadfile" {
			u, _ := c.Command[1].(string)
			url = u
		}
	}
	if url == "" {
		t.Fatal("no loadfile command recorded")
	}
	return url
}
