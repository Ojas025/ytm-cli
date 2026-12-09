package ytmusic

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"testing"
)

// responsiveRow builds a minimal musicResponsiveListItemRenderer: title in the first
// flex column, artist and duration in the second, video id in playlistItemData.
func responsiveRow(title, artist, videoID string) map[string]any {
	return map[string]any{
		"musicResponsiveListItemRenderer": map[string]any{
			"flexColumns": []any{
				map[string]any{"musicResponsiveListItemFlexColumnRenderer": map[string]any{
					"text": map[string]any{"runs": []any{map[string]any{"text": title}}},
				}},
				map[string]any{"musicResponsiveListItemFlexColumnRenderer": map[string]any{
					"text": map[string]any{"runs": []any{
						map[string]any{"text": artist, "navigationEndpoint": map[string]any{
							"browseEndpoint": map[string]any{
								"browseId": "UCtestartistchannel",
								"browseEndpointContextSupportedConfigs": map[string]any{
									"browseEndpointContextMusicConfig": map[string]any{"pageType": "MUSIC_PAGE_TYPE_ARTIST"},
								},
							},
						}},
						map[string]any{"text": " • "},
						map[string]any{"text": "3:33"},
					}},
				}},
			},
			"playlistItemData": map[string]any{"videoId": videoID},
		},
	}
}

// searchPage renders a response holding items plus a continuation of the given
// flavour, which is what the two pagination dialects look like on the wire.
func searchPage(items []map[string]any, continuation string, legacy bool) map[string]any {
	contents := []any{}
	for _, item := range items {
		contents = append(contents, item)
	}
	page := map[string]any{
		"contents": map[string]any{
			"sectionListRenderer": map[string]any{"contents": contents},
		},
	}
	if continuation == "" {
		return page
	}
	if legacy {
		page["continuations"] = []any{
			map[string]any{"nextContinuationData": map[string]any{"continuation": continuation}},
		}
		return page
	}
	page["contents"].(map[string]any)["sectionListRenderer"].(map[string]any)["contents"] = append(contents,
		map[string]any{"continuationItemRenderer": map[string]any{
			"continuationEndpoint": map[string]any{
				"continuationCommand": map[string]any{"token": continuation},
			},
		}})
	return page
}

// TestCollectItemsFollowsContinuations proves both pagination dialects: the
// legacy token is replayed as ctoken query parameters, the modern one in the
// request body, and pages are stitched together up to the limit.
func TestCollectItemsFollowsContinuations(t *testing.T) {
	cases := []struct {
		name       string
		legacy     bool
		wantLegacy bool
	}{
		{name: "modern continuationItemRenderer", legacy: false, wantLegacy: false},
		{name: "legacy continuations token", legacy: true, wantLegacy: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var pages int
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				pages++
				var body map[string]any
				_ = json.NewDecoder(r.Body).Decode(&body)

				var page map[string]any
				switch {
				case pages == 1:
					page = searchPage(
						[]map[string]any{responsiveRow("First", "One", "vid000000001"), responsiveRow("Second", "Two", "vid000000002")},
						"CONTTOKEN", tc.legacy)
				case body["continuation"] == "CONTTOKEN" && !tc.legacy:
					page = searchPage([]map[string]any{responsiveRow("Third", "Three", "vid000000003")}, "", false)
				case r.URL.Query().Get("ctoken") == "CONTTOKEN" && tc.legacy:
					page = searchPage([]map[string]any{responsiveRow("Third", "Three", "vid000000003")}, "", false)
				default:
					t.Errorf("unexpected continuation request: query=%v body=%v", r.URL.Query(), body)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				_ = json.NewEncoder(w).Encode(page)
			})

			client, _ := newAPIClient(t, handler, Options{})
			result, err := client.Search(context.Background(), "lofi", SearchOptions{Kind: "song", Limit: 3})
			if err != nil {
				t.Fatalf("Search: %v", err)
			}
			if len(result.Items) != 3 {
				t.Fatalf("got %d items, want 3", len(result.Items))
			}
			wantNames := []string{"First", "Second", "Third"}
			for i, want := range wantNames {
				if result.Items[i].Name != want {
					t.Errorf("item[%d].Name = %q, want %q", i, result.Items[i].Name, want)
				}
			}
			if pages != 2 {
				t.Errorf("requests = %d, want 2", pages)
			}
		})
	}
}

// TestContinuationRequestShape pins the wire format of each dialect: legacy
// tokens ride in the query string with type=next, modern ones in the body.
func TestContinuationRequestShape(t *testing.T) {
	cases := []struct {
		name        string
		next        continuation
		wantQuery   url.Values
		wantBodyKey string
		wantBodyVal string
	}{
		{
			name: "legacy",
			next: continuation{Token: "LTOKEN", Legacy: true},
			wantQuery: url.Values{
				"ctoken":       []string{"LTOKEN"},
				"continuation": []string{"LTOKEN"},
				"type":         []string{"next"},
			},
			wantBodyKey: "query",
			wantBodyVal: "lofi",
		},
		{
			name:        "modern",
			next:        continuation{Token: "MTOKEN"},
			wantBodyKey: "continuation",
			wantBodyVal: "MTOKEN",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var got recordedRequest
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				_ = json.NewDecoder(r.Body).Decode(&body)
				got = recordedRequest{
					Method: r.Method,
					Path:   r.URL.Path,
					Query:  r.URL.Query(),
					Body:   body,
				}
				_ = json.NewEncoder(w).Encode(map[string]any{})
			})
			client, _ := newAPIClient(t, handler, Options{})
			if _, err := client.continueRequest(context.Background(), "search",
				map[string]any{"query": "lofi"}, tc.next); err != nil {
				t.Fatalf("continueRequest: %v", err)
			}
			if got.Method != http.MethodPost {
				t.Errorf("method = %q, want POST", got.Method)
			}
			if got.Path != "/youtubei/v1/search" {
				t.Errorf("path = %q", got.Path)
			}
			if tc.wantQuery != nil {
				for key, want := range tc.wantQuery {
					if got.Query.Get(key) != want[0] {
						t.Errorf("query %s = %q, want %q", key, got.Query.Get(key), want[0])
					}
				}
			}
			if got.Body[tc.wantBodyKey] != tc.wantBodyVal {
				t.Errorf("body[%s] = %v, want %v", tc.wantBodyKey, got.Body[tc.wantBodyKey], tc.wantBodyVal)
			}
		})
	}
}
