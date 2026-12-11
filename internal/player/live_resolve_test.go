package player

// live_resolve_test.go is F2's resolve leg (PLAN §3): prove a known public
// track still resolves to a playable stream URL through the exact yt-dlp
// invocation mpv's ytdl_hook uses. Gated like every live test
// (YTM_CLI_LIVE=1) and skipped when yt-dlp is absent, so hermetic
// `go test ./...` never touches the network.

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// canaryVideoID is "Me at the zoo" — the first video ever uploaded to
// YouTube. A canary needs a target that cannot be deleted, made private or
// region-locked; any music track could be, this one cannot.
const canaryVideoID = "jNQXAC9IVRw"

// canaryResolveTimeout bounds one yt-dlp invocation in CI; cold starts with
// a JS challenge routinely take ~10s, anything near two minutes is a hang.
const canaryResolveTimeout = 2 * time.Minute

// TestLiveResolveKnownTrack fails loudly when stream resolution breaks —
// the exact drift class the weekly canary exists to catch (PLAN §6: JS
// challenge / PO token / SABR changes).
func TestLiveResolveKnownTrack(t *testing.T) {
	if os.Getenv("YTM_CLI_LIVE") == "" {
		t.Skip("set YTM_CLI_LIVE=1 to run live YouTube Music tests")
	}
	if testing.Short() {
		t.Skip("live tests are excluded from -short")
	}
	if _, err := exec.LookPath("yt-dlp"); err != nil {
		t.Skip("yt-dlp not on PATH")
	}

	ctx, cancel := context.WithTimeout(context.Background(), canaryResolveTimeout)
	defer cancel()
	r := NewStreamResolver("", canaryResolveTimeout)
	got, err := r.Prefetch(ctx, Track{VideoID: canaryVideoID, Title: "canary"})
	if err != nil {
		t.Fatalf("resolve %s: %v", canaryVideoID, err)
	}
	// The URL is a signed credential — assert its shape, never print it.
	if !strings.HasPrefix(got.URL, "https://") {
		t.Fatalf("resolved URL is not an https stream (length %d)", len(got.URL))
	}
	if got.DurationS <= 0 || got.DurationS > 120 {
		t.Errorf("duration = %v, want the 19s canary clip", got.DurationS)
	}
	if _, ok := r.Peek(canaryVideoID); !ok {
		t.Error("resolved track missing from the TTL cache")
	}
	t.Logf("resolved %s (duration %.0fs, URL length %d)", canaryVideoID, got.DurationS, len(got.URL))
}
