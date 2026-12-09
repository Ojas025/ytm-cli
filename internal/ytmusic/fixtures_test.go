package ytmusic

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// loadFixture reads a recorded response from testdata and decodes it, failing
// loudly when a fixture went missing rather than silently skipping coverage.
func loadFixture(t *testing.T, name string) (map[string]any, []byte) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("decode fixture %s: %v", name, err)
	}
	return decoded, data
}

// TestSearchSongsFixture parses the recorded unauthenticated search for "lofi".
// It also re-checks scrubbing: a fixture that regains a session field must fail
// here, not at review time.
func TestSearchSongsFixture(t *testing.T) {
	response, raw := loadFixture(t, "search_songs.json")
	assertScrubbed(t, raw)

	items := extractItems(response)
	if len(items) == 0 {
		t.Fatal("search fixture yielded no items")
	}
	complete := 0
	songs := 0
	for _, item := range items {
		if item.Type == "song" {
			songs++
		}
		if item.Name == "" || item.VideoID == "" || len(item.Artists) == 0 || item.Artists[0] == "" {
			continue
		}
		complete++
	}
	if songs == 0 {
		t.Errorf("no item typed as a song (%d items)", len(items))
	}
	if complete == 0 {
		t.Fatalf("no song carried title+artist+videoId (%d items)", len(items))
	}
	t.Logf("%d items, %d songs, %d with title+artist+videoId", len(items), songs, complete)
}

// TestSearchFixturePlainArtist pins the recorded case that exposed the gap:
// YouTube prints "Rd Memix" without a browse endpoint, and the extractor must
// still surface it as the artist.
func TestSearchFixturePlainArtist(t *testing.T) {
	response, _ := loadFixture(t, "search_songs.json")
	for _, item := range extractItems(response) {
		if item.VideoID != "V07NKIjbYVg" {
			continue
		}
		if len(item.Artists) == 0 || item.Artists[0] != "Rd Memix" {
			t.Fatalf("plain-text artist lost: %+v", item)
		}
		return
	}
	t.Fatal("fixture no longer contains the plain-artist song V07NKIjbYVg")
}

// TestPlaylistFixture parses a recorded public playlist browse: header title
// plus playable tracks, exactly the path `ytm-cli playlist` takes.
func TestPlaylistFixture(t *testing.T) {
	response, raw := loadFixture(t, "playlist_public.json")
	assertScrubbed(t, raw)

	header := headerItem(response, "playlist", "PLrecorded")
	if header.Name == "" {
		t.Fatal("playlist header has no title")
	}
	tracks := keepTracks(extractItems(trackShelf(response)))
	if len(tracks) == 0 {
		t.Fatal("playlist fixture yielded no tracks with a video id")
	}
	for _, track := range tracks {
		if track.Name == "" {
			t.Errorf("track without a title: %+v", track)
		}
	}
	t.Logf("playlist %q: %d tracks", header.Name, len(tracks))
}
