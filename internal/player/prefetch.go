// This file implements C4 (PLAN §3): prefetch resolves the next track's
// stream URL while the current track is still playing, so the ~3.4s yt-dlp
// resolution measured in the T03 spike happens off the critical path of the
// track change. Resolution is delegated to yt-dlp — the same binary mpv's
// ytdl_hook shells out to — rather than duplicating YouTube's player-cipher
// logic, which is the exact surface yt-dlp exists to keep patched.
//
// Stream URLs are signed and expire (hours), so entries carry a TTL; a stale
// or failed prefetch is never fatal — MPVPlayer.Load falls back to passing
// the watch URL to mpv and letting ytdl_hook resolve it lazily, which is the
// pre-C4 behaviour.
package player

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultPrefetchTTL bounds how long a resolved stream URL is trusted.
	// YouTube URLs stay valid for hours; 20 minutes keeps the cache well
	// inside that window even when the user pauses mid-track.
	DefaultPrefetchTTL = 20 * time.Minute
	// defaultResolveTimeout bounds one yt-dlp invocation so a hung network
	// cannot pin a prefetch goroutine forever.
	defaultResolveTimeout = 45 * time.Second
	// resolveOutputTemplate is yt-dlp's --print layout: id, URL, duration
	// separated by the ASCII unit separator, which cannot occur in a title.
	resolveOutputTemplate = "%(id)s\u001f%(url)s\u001f%(duration)s"
	// fieldSep splits resolveOutputTemplate's fields.
	fieldSep = "\u001f"
)

// Prefetcher resolves a track's playable stream URL ahead of time. Prefetch
// must be safe for concurrent use; returning an error means "no prefetch",
// never "fail the playback".
type Prefetcher interface {
	Prefetch(ctx context.Context, t Track) (Track, error)
}

// peeker is the optional cache-read side of a Prefetcher. MPVPlayer.Load
// type-asserts for it so a cache hit costs nothing and a prefetcher without
// a cache simply never matches — Load then keeps its lazy-resolve path.
type peeker interface {
	Peek(videoID string) (Track, bool)
}

// resolveFunc exists so tests can inject a resolver without spawning yt-dlp.
type resolveFunc func(ctx context.Context, videoID string) (Track, error)

// StreamResolver is a Prefetcher backed by yt-dlp with a TTL cache. The zero
// value is not usable; construct with NewStreamResolver.
type StreamResolver struct {
	// Ytdlp is the yt-dlp binary; empty → "yt-dlp".
	Ytdlp string
	// Timeout bounds one resolve; 0 → defaultResolveTimeout.
	Timeout time.Duration
	// TTL is how long a resolved URL stays cached; 0 → DefaultPrefetchTTL.
	TTL time.Duration
	// CookieFile, when non-empty, is passed to yt-dlp as --cookies so
	// prefetched URLs authenticate exactly like mpv's own ytdl_hook (which
	// reads the same Netscape jar). Failure with cookies still falls back to
	// mpv's lazy resolve, never to an error the user has to fix.
	CookieFile string

	resolve resolveFunc // test seam; nil → yt-dlp invocation

	mu    sync.Mutex
	cache map[string]resolverEntry
}

type resolverEntry struct {
	track   Track
	expires time.Time
}

// NewStreamResolver builds a resolver. Both arguments are optional (empty/0
// select the defaults).
func NewStreamResolver(ytdlp string, timeout time.Duration) *StreamResolver {
	return &StreamResolver{Ytdlp: ytdlp, Timeout: timeout}
}

// Prefetch resolves t's stream URL, serving from cache when fresh. The
// returned Track keeps the caller's display fields and adopts yt-dlp's
// duration only when the caller doesn't have one, so the TUI's row data is
// never regressed by the resolve.
func (r *StreamResolver) Prefetch(ctx context.Context, t Track) (Track, error) {
	if t.VideoID == "" {
		return Track{}, errors.New("prefetch: track has no video id")
	}
	if got, ok := r.Peek(t.VideoID); ok {
		return got, nil
	}

	resolve := r.resolve
	if resolve == nil {
		resolve = runYtdlp(r.Ytdlp, r.Timeout, r.CookieFile)
	}
	resolved, err := resolve(ctx, t.VideoID)
	if err != nil {
		return Track{}, err
	}
	if resolved.URL == "" {
		return Track{}, fmt.Errorf("prefetch: yt-dlp returned no url for %s", t.VideoID)
	}
	if resolved.Title == "" {
		resolved.Title = t.Title
	}
	if resolved.Artist == "" {
		resolved.Artist = t.Artist
	}
	if resolved.DurationS == 0 {
		resolved.DurationS = t.DurationS
	}

	ttl := r.TTL
	if ttl <= 0 {
		ttl = DefaultPrefetchTTL
	}
	r.mu.Lock()
	if r.cache == nil {
		r.cache = make(map[string]resolverEntry)
	}
	r.cache[t.VideoID] = resolverEntry{track: resolved, expires: time.Now().Add(ttl)}
	r.mu.Unlock()
	return resolved, nil
}

// Peek answers from the cache only — never resolves — so Load can test for a
// hit without ever blocking on the network. Expired entries count as misses.
func (r *StreamResolver) Peek(videoID string) (Track, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.cache[videoID]
	if !ok || !time.Now().Before(e.expires) {
		return Track{}, false
	}
	return e.track, true
}

// runYtdlp builds the production resolver. `-g` prints stream URLs; yt-dlp
// normally emits one URL per format, but with the --print template only the
// single best line survives, which is exactly the one mpv would pick too.
// The URL itself never appears in error strings: it is a signed credential.
func runYtdlp(bin string, timeout time.Duration, cookieFile string) resolveFunc {
	return func(ctx context.Context, videoID string) (Track, error) {
		if bin == "" {
			bin = "yt-dlp"
		}
		if timeout <= 0 {
			timeout = defaultResolveTimeout
		}
		cctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		args := []string{"--no-warnings", "--no-playlist", "-g",
			"--print", resolveOutputTemplate}
		if cookieFile != "" {
			args = append(args, "--cookies", cookieFile)
		}
		args = append(args, "https://www.youtube.com/watch?v="+videoID)
		cmd := exec.CommandContext(cctx, bin, args...)
		out, err := cmd.Output()
		if err != nil {
			return Track{}, fmt.Errorf("yt-dlp resolve %s: %w", videoID, err)
		}
		return parseYtdlpLine(string(out))
	}
}

// parseYtdlpLine reads one "id␟url␟duration" line. Trailing newlines from
// yt-dlp are tolerated; a missing URL is an error (never echoed, since the
// line contains the signed URL).
func parseYtdlpLine(out string) (Track, error) {
	line := strings.TrimSpace(out)
	if i := strings.IndexByte(line, '\n'); i >= 0 {
		line = strings.TrimSpace(line[:i])
	}
	fields := strings.Split(line, fieldSep)
	if len(fields) < 2 || fields[0] == "" || fields[1] == "" {
		return Track{}, errors.New("prefetch: unexpected yt-dlp output (no url)")
	}
	t := Track{VideoID: fields[0], URL: fields[1]}
	if len(fields) > 2 && fields[2] != "" {
		if secs, err := strconv.ParseFloat(fields[2], 64); err == nil {
			t.DurationS = secs
		}
	}
	return t, nil
}
