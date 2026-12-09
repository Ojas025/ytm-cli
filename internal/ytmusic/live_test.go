package ytmusic

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// liveEnv gates every test that talks to the real YouTube Music endpoints.
// They are opt-in (YTM_CLI_LIVE=1) and always excluded from -short, so a normal
// `go test ./...` never depends on Google's availability.
func liveEnv(t *testing.T) {
	t.Helper()
	if os.Getenv("YTM_CLI_LIVE") == "" {
		t.Skip("set YTM_CLI_LIVE=1 to run live YouTube Music tests")
	}
	if testing.Short() {
		t.Skip("live tests are excluded from -short")
	}
}

// liveClient builds an anonymous (cookie-less) client wired through a recorder,
// so one run can assert behaviour and capture the raw response for fixtures.
func liveClient(t *testing.T) (*Client, *recorder) {
	t.Helper()
	liveEnv(t)
	rec := newRecorder()
	client, err := NewClient(Options{
		Source:     stubSource{},
		Anonymous:  true,
		HTTPClient: &http.Client{Transport: rec, Timeout: 60 * time.Second},
		CachePath:  filepath.Join(t.TempDir(), "session.json"),
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	return client, rec
}

// scrubKeys are session- or person-scoped fields that must never be committed.
// Video ids, titles and channel ids stay: they are public data.
var scrubKeys = map[string]bool{
	"visitorData":           true,
	"visitorId":             true,
	"serviceTrackingParams": true,
	"trackingParams":        true,
	"clickTrackingParams":   true,
	"loggingContext":        true,
	"vssLoggingContext":     true,
	"responseId":            true,
	"EXPERIMENT_TOKENS":     true,
	"EXTERNAL_SESSION_IDS":  true,
	"sessionIds":            true,
	"cookie":                true,
	"cookies":               true,
}

// scrub removes every personal/session field from a decoded response tree.
func scrub(value any) {
	switch node := value.(type) {
	case map[string]any:
		for key, child := range node {
			if scrubKeys[key] {
				delete(node, key)
				continue
			}
			scrub(child)
		}
	case []any:
		for _, child := range node {
			scrub(child)
		}
	}
}

// assertScrubbed is a second pair of eyes: the fixture writer must not be the
// only thing standing between personal data and the repository.
func assertScrubbed(t *testing.T, data []byte) {
	t.Helper()
	for key := range scrubKeys {
		if strings.Contains(string(data), `"`+key+`"`) {
			t.Errorf("fixture still contains %q", key)
		}
	}
}

// recordFixture writes a scrubbed response body to testdata when
// YTM_CLI_RECORD=1; otherwise the live test only asserts.
func recordFixture(t *testing.T, name string, body []byte) {
	t.Helper()
	if os.Getenv("YTM_CLI_RECORD") == "" {
		return
	}
	var decoded any
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("decode response for recording: %v", err)
	}
	scrub(decoded)
	// Compact encoding: these are machine-read fixtures, and indentation
	// triples a recorded InnerTube page's size.
	scrubbed, err := json.Marshal(decoded)
	if err != nil {
		t.Fatalf("encode scrubbed response: %v", err)
	}
	assertScrubbed(t, scrubbed)
	path := filepath.Join("testdata", name)
	if err := os.MkdirAll("testdata", 0o755); err != nil {
		t.Fatalf("mkdir testdata: %v", err)
	}
	if err := os.WriteFile(path, append(scrubbed, '\n'), 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	t.Logf("recorded %s (%d bytes)", path, len(scrubbed))
}

// TestLiveClientVersionScrape verifies the scrape against today's player page:
// a real version (not the fallback) and a visitor id.
func TestLiveClientVersionScrape(t *testing.T) {
	client, _ := liveClient(t)
	if err := client.HasSession(context.Background()); err != nil {
		t.Fatalf("HasSession: %v", err)
	}
	if client.clientVersion == "" || client.clientVersion == fallbackClientVersion {
		t.Fatalf("clientVersion = %q (fallback %q); the scrape found nothing on music.youtube.com",
			client.clientVersion, fallbackClientVersion)
	}
	// Versions look like 1.20261206.14.00 (occasionally with a rollout suffix
	// such as -canary_control_1.20261208.11.00), so drift in the page is
	// caught here rather than by a mystery parse failure later.
	if !regexp.MustCompile(`^\d+\.\d{8}\.\d+\.\d+(-[\w.]+)?$`).MatchString(client.clientVersion) {
		t.Errorf("clientVersion %q does not look like a live InnerTube version", client.clientVersion)
	}
	if client.visitorID == "" {
		t.Error("visitor id missing from the homepage scrape")
	}
	t.Logf("live client version %s, visitor id present=%t", client.clientVersion, client.visitorID != "")
}

// TestLiveSearchSongs is the B2 canary: unauthenticated song search for "lofi".
func TestLiveSearchSongs(t *testing.T) {
	client, rec := liveClient(t)
	result, err := client.Search(context.Background(), "lofi", SearchOptions{Kind: "song", Limit: 20})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if result.Total == 0 {
		t.Fatal("no results at all for \"lofi\"")
	}
	songs := 0
	complete := 0
	for _, item := range result.Items {
		if item.Name == "" || item.VideoID == "" || len(item.Artists) == 0 || item.Artists[0] == "" {
			// Some rows genuinely carry no artist data; the fixture test pins
			// the ones that do, this only guards against a wholesale failure.
			t.Logf("row without title+artist+videoId: name=%q artist=%v videoId=%q",
				item.Name, item.Artists, item.VideoID)
			continue
		}
		songs++
		complete++
	}
	if complete == 0 {
		t.Fatalf("no song carried title+artist+videoId (%d items)", len(result.Items))
	}
	// Anonymous means anonymous: no Authorization header may go out.
	if auth := rec.lastRequest("/youtubei/v1/search").Header.Get("Authorization"); auth != "" {
		t.Errorf("anonymous search sent Authorization %q", auth)
	}
	t.Logf("%d/%d songs fully populated, first: %q by %q", complete, len(result.Items),
		result.Items[0].Name, result.Items[0].Artists)
	recordFixture(t, "search_songs.json", rec.firstBody("/youtubei/v1/search"))
}

// TestLivePlaylistBrowse browses a public playlist found through search, which
// exercises browse + track extraction + continuation end to end.
func TestLivePlaylistBrowse(t *testing.T) {
	client, rec := liveClient(t)
	found, err := client.Search(context.Background(), "lofi", SearchOptions{Kind: "playlist", Limit: 5})
	if err != nil {
		t.Fatalf("playlist search: %v", err)
	}
	var playlistID string
	for _, item := range found.Items {
		if id := itemID(item); strings.HasPrefix(id, "PL") || strings.HasPrefix(id, "VL") {
			playlistID = strings.TrimPrefix(id, "VL")
			break
		}
	}
	if playlistID == "" {
		t.Fatalf("search returned no public playlist to browse (%d items)", len(found.Items))
	}

	header, tracks, err := client.Playlist(context.Background(), playlistID, 20)
	if err != nil {
		t.Fatalf("Playlist(%s): %v", playlistID, err)
	}
	if header.Name == "" {
		t.Error("playlist header has no title")
	}
	withVideo := 0
	for _, track := range tracks {
		if track.VideoID != "" {
			withVideo++
		}
	}
	if withVideo == 0 {
		t.Fatalf("playlist %s yielded no tracks with a video id (%d tracks)", playlistID, len(tracks))
	}
	t.Logf("playlist %q (%s): %d/%d tracks playable", header.Name, playlistID, withVideo, len(tracks))
	recordFixture(t, "playlist_public.json", rec.firstBody("/youtubei/v1/browse"))
}

// TestLiveLibraryNeedsAuth records what an unauthenticated library call does,
// so the failure mode is documented rather than discovered in the TUI.
func TestLiveLibraryNeedsAuth(t *testing.T) {
	client, _ := liveClient(t)
	items, err := client.LibraryPlaylists(context.Background(), 10, "")
	switch {
	case err != nil:
		t.Logf("anonymous LibraryPlaylists failed as expected: %v", err)
	case len(items) == 0:
		t.Log("anonymous LibraryPlaylists returned no items (library requires sign-in)")
	default:
		t.Errorf("anonymous LibraryPlaylists returned %d items; expected the library to require auth", len(items))
	}
}
