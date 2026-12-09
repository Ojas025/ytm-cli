package ytmusic

import (
	"encoding/json"
	"testing"
)

// songRow is a trimmed musicResponsiveListItemRenderer, keeping only the fields
// the extractor reads.
const songRow = `{
  "contents": [
    {"musicResponsiveListItemRenderer": {
      "flexColumns": [
        {"musicResponsiveListItemFlexColumnRenderer": {"text": {"runs": [{"text": "Wonderwall"}]}}},
        {"musicResponsiveListItemFlexColumnRenderer": {"text": {"runs": [
          {"text": "Oasis", "navigationEndpoint": {"browseEndpoint": {"browseId": "UCmMUZ",
            "browseEndpointContextSupportedConfigs": {"browseEndpointContextMusicConfig": {"pageType": "MUSIC_PAGE_TYPE_ARTIST"}}}}},
          {"text": " • "},
          {"text": "Morning Glory", "navigationEndpoint": {"browseEndpoint": {"browseId": "MPREb_9",
            "browseEndpointContextSupportedConfigs": {"browseEndpointContextMusicConfig": {"pageType": "MUSIC_PAGE_TYPE_ALBUM"}}}}},
          {"text": " • "},
          {"text": "4:19"}
        ]}}}
      ],
      "playlistItemData": {"videoId": "ZrOKjDZOtkA", "playlistSetVideoId": "SET123"},
      "badges": [{"musicInlineBadgeRenderer": {"icon": {"iconType": "MUSIC_EXPLICIT_BADGE"}}}],
      "overlay": {"musicItemThumbnailOverlayRenderer": {"content": {"musicPlayButtonRenderer": {
        "playNavigationEndpoint": {"watchEndpoint": {"videoId": "ZrOKjDZOtkA",
          "watchEndpointMusicSupportedConfigs": {"watchEndpointMusicConfig": {"musicVideoType": "MUSIC_VIDEO_TYPE_ATV"}}}}}}}}
    }}
  ]
}`

func TestExtractItemsReadsSongRow(t *testing.T) {
	var response any
	if err := json.Unmarshal([]byte(songRow), &response); err != nil {
		t.Fatalf("fixture is not valid json: %v", err)
	}
	items := extractItems(response)
	if len(items) != 1 {
		t.Fatalf("got %d items, want 1", len(items))
	}
	item := items[0]

	if item.Type != "song" {
		t.Errorf("Type = %q, want song", item.Type)
	}
	if item.Name != "Wonderwall" {
		t.Errorf("Name = %q", item.Name)
	}
	if item.ID != "ZrOKjDZOtkA" || item.VideoID != "ZrOKjDZOtkA" {
		t.Errorf("ID = %q, VideoID = %q", item.ID, item.VideoID)
	}
	if item.SetVideoID != "SET123" {
		t.Errorf("SetVideoID = %q, want SET123", item.SetVideoID)
	}
	if len(item.Artists) != 1 || item.Artists[0] != "Oasis" {
		t.Errorf("Artists = %v", item.Artists)
	}
	if item.Album != "Morning Glory" {
		t.Errorf("Album = %q", item.Album)
	}
	if item.Duration != "4:19" || item.DurationSec != 259 {
		t.Errorf("Duration = %q (%ds)", item.Duration, item.DurationSec)
	}
	if !item.Explicit {
		t.Error("Explicit = false, want true")
	}
	if item.URL != "https://music.youtube.com/watch?v=ZrOKjDZOtkA" {
		t.Errorf("URL = %q", item.URL)
	}
}

const albumCard = `{"items": [{"musicTwoRowItemRenderer": {
  "title": {"runs": [{"text": "Morning Glory"}]},
  "subtitle": {"runs": [{"text": "Album"}, {"text": " • "}, {"text": "Oasis",
    "navigationEndpoint": {"browseEndpoint": {"browseId": "UCmMUZ",
      "browseEndpointContextSupportedConfigs": {"browseEndpointContextMusicConfig": {"pageType": "MUSIC_PAGE_TYPE_ARTIST"}}}}},
    {"text": " • "}, {"text": "1995"}]},
  "navigationEndpoint": {"browseEndpoint": {"browseId": "MPREb_9",
    "browseEndpointContextSupportedConfigs": {"browseEndpointContextMusicConfig": {"pageType": "MUSIC_PAGE_TYPE_ALBUM"}}}}
}}]}`

func TestExtractItemsReadsAlbumCard(t *testing.T) {
	var response any
	if err := json.Unmarshal([]byte(albumCard), &response); err != nil {
		t.Fatalf("fixture is not valid json: %v", err)
	}
	items := extractItems(response)
	if len(items) != 1 {
		t.Fatalf("got %d items, want 1", len(items))
	}
	item := items[0]
	if item.Type != "album" {
		t.Errorf("Type = %q, want album", item.Type)
	}
	if item.ID != "MPREb_9" {
		t.Errorf("ID = %q", item.ID)
	}
	if item.Year != "1995" {
		t.Errorf("Year = %q", item.Year)
	}
	if len(item.Artists) != 1 || item.Artists[0] != "Oasis" {
		t.Errorf("Artists = %v", item.Artists)
	}
}

func TestKeepTracksDropsShelfButtons(t *testing.T) {
	items := []Item{
		{Name: "Shuffle all", PlaylistID: "RDAO123", Type: "playlist"},
		{Name: "Wonderwall", VideoID: "ZrOKjDZOtkA", Type: "song"},
	}
	kept := keepTracks(items)
	if len(kept) != 1 || kept[0].Name != "Wonderwall" {
		t.Fatalf("keepTracks = %+v", kept)
	}
}

func TestFindRendererHitsDescends(t *testing.T) {
	const nested = `{"a": {"outer": {"inner": {"title": "x"}}}}`
	var response any
	if err := json.Unmarshal([]byte(nested), &response); err != nil {
		t.Fatal(err)
	}
	if hits := findRendererHits(response, false, "outer", "inner"); len(hits) != 1 {
		t.Fatalf("without descend got %d hits, want 1", len(hits))
	}
	if hits := findRendererHits(response, true, "outer", "inner"); len(hits) != 2 {
		t.Fatalf("with descend got %d hits, want 2", len(hits))
	}
}
