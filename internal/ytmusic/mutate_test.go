package ytmusic

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"testing"
)

// sapisidHashPattern is the exact shape the web player sends; anything else is
// silently treated as anonymous by Google.
var sapisidHashPattern = regexp.MustCompile(`^SAPISIDHASH \d+_[0-9a-f]{40}$`)

// verifySapisidHash recomputes SHA-1 over "<ts> <SAPISID> <origin>" from the
// header alone. It is deliberately an independent implementation so a change
// to sapisidHash cannot quietly pass both the code and the test.
func verifySapisidHash(t *testing.T, authorization, sapisid string) {
	t.Helper()
	if !sapisidHashPattern.MatchString(authorization) {
		t.Fatalf("Authorization = %q, does not match %s", authorization, sapisidHashPattern)
	}
	parts := strings.SplitN(strings.TrimPrefix(authorization, "SAPISIDHASH "), "_", 2)
	sum := sha1.Sum([]byte(parts[0] + " " + sapisid + " " + domain))
	want := hex.EncodeToString(sum[:])
	if parts[1] != want {
		t.Fatalf("hash = %s, want sha1(%q) = %s", parts[1], parts[0]+" "+sapisid+" "+domain, want)
	}
}

// assertStandardHeaders checks the headers every InnerTube call must carry;
// missing Origin/Referer is one of the ways an endpoint starts refusing.
func assertStandardHeaders(t *testing.T, h http.Header) {
	t.Helper()
	for key, want := range map[string]string{
		"Content-Type": "application/json",
		"Origin":       domain,
		"X-Origin":     domain,
		"User-Agent":   userAgent,
	} {
		if got := h.Get(key); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
	if cookie := h.Get("Cookie"); !strings.Contains(cookie, "SAPISID=testsapisid") {
		t.Errorf("Cookie = %q, missing the SAPISID", cookie)
	}
}

// TestRateRequestShape proves a like goes out as a signed POST to the right
// endpoint with the right body — without ever touching the network.
func TestRateRequestShape(t *testing.T) {
	const sapisid = "testsapisid"
	cases := []struct {
		name      string
		rating    string
		wantPath  string
		wantVideo string
		wantErr   bool
	}{
		{name: "like", rating: RatingLike, wantPath: "/youtubei/v1/like/like", wantVideo: "videoid12345"},
		{name: "dislike", rating: RatingDislike, wantPath: "/youtubei/v1/like/dislike", wantVideo: "videoid12345"},
		{name: "clear", rating: RatingNone, wantPath: "/youtubei/v1/like/removelike", wantVideo: "videoid12345"},
		{name: "unknown rating", rating: "meh", wantErr: true},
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
					Header: r.Header.Clone(),
				}
				_, _ = w.Write([]byte(`{}`))
			})
			client, _ := newAPIClient(t, handler, Options{Source: signedSource(sapisid)})

			err := client.Rate(context.Background(), "videoid12345", tc.rating)
			if tc.wantErr {
				if err == nil {
					t.Fatal("Rate accepted an unknown rating")
				}
				if len(got.Path) > 0 {
					t.Errorf("a rejected rating still sent a request to %q", got.Path)
				}
				return
			}
			if err != nil {
				t.Fatalf("Rate: %v", err)
			}
			if got.Method != http.MethodPost {
				t.Errorf("method = %q, want POST", got.Method)
			}
			if got.Path != tc.wantPath {
				t.Errorf("path = %q, want %q", got.Path, tc.wantPath)
			}
			if got.Query.Get("prettyPrint") != "false" {
				t.Errorf("prettyPrint = %q", got.Query.Get("prettyPrint"))
			}
			target, _ := got.Body["target"].(map[string]any)
			if target == nil || target["videoId"] != tc.wantVideo {
				t.Errorf("body target = %v, want videoId %q", got.Body["target"], tc.wantVideo)
			}
			contextClient, _ := got.Body["context"].(map[string]any)["client"].(map[string]any)
			if contextClient["clientName"] != "WEB_REMIX" {
				t.Errorf("clientName = %v, want WEB_REMIX", contextClient["clientName"])
			}
			assertStandardHeaders(t, got.Header)
			verifySapisidHash(t, got.Header.Get("Authorization"), sapisid)
		})
	}
}

// TestQueueRequestShape checks the `next` call: URL, body keys and the same
// SAPISIDHASH signature as every other endpoint.
func TestQueueRequestShape(t *testing.T) {
	const sapisid = "testsapisid"
	cases := []struct {
		name       string
		videoID    string
		playlistID string
		wantErr    bool
		wantVideo  string
		wantList   string
	}{
		{name: "from a video", videoID: "videoid12345", wantVideo: "videoid12345"},
		{name: "from a playlist", playlistID: "PLabc123", wantList: "PLabc123"},
		{name: "needs an id", wantErr: true},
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
					Body:   body,
					Header: r.Header.Clone(),
				}
				_, _ = w.Write([]byte(`{}`))
			})
			client, _ := newAPIClient(t, handler, Options{Source: signedSource(sapisid)})

			_, err := client.Queue(context.Background(), tc.videoID, tc.playlistID, 5)
			if tc.wantErr {
				if err == nil {
					t.Fatal("Queue accepted an empty target")
				}
				return
			}
			if err != nil {
				t.Fatalf("Queue: %v", err)
			}
			if got.Method != http.MethodPost || got.Path != "/youtubei/v1/next" {
				t.Errorf("request = %s %s, want POST /youtubei/v1/next", got.Method, got.Path)
			}
			if videoID, _ := got.Body["videoId"].(string); videoID != tc.wantVideo {
				t.Errorf("videoId = %v, want %q", got.Body["videoId"], tc.wantVideo)
			}
			if playlistID, _ := got.Body["playlistId"].(string); playlistID != tc.wantList {
				t.Errorf("playlistId = %v, want %q", got.Body["playlistId"], tc.wantList)
			}
			if got.Body["isAudioOnly"] != true {
				t.Errorf("isAudioOnly = %v, want true", got.Body["isAudioOnly"])
			}
			if got.Body["params"] != "wAEB" {
				t.Errorf("params = %v, want wAEB", got.Body["params"])
			}
			assertStandardHeaders(t, got.Header)
			verifySapisidHash(t, got.Header.Get("Authorization"), sapisid)
		})
	}
}

// TestCreatePlaylistRequestShape covers the remaining write family: the body
// must carry the sanitized title and privacy status.
func TestCreatePlaylistRequestShape(t *testing.T) {
	var got recordedRequest
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		got = recordedRequest{Method: r.Method, Path: r.URL.Path, Body: body, Header: r.Header.Clone()}
		_, _ = w.Write([]byte(`{"playlistId":"PLnewplaylist"}`))
	})
	client, _ := newAPIClient(t, handler, Options{})

	id, err := client.CreatePlaylist(context.Background(), CreatePlaylistOptions{
		Title:       "My mix",
		Description: "plain <i>text</i> here",
		Privacy:     "private",
	})
	if err != nil {
		t.Fatalf("CreatePlaylist: %v", err)
	}
	if id != "PLnewplaylist" {
		t.Errorf("id = %q", id)
	}
	if got.Path != "/youtubei/v1/playlist/create" {
		t.Errorf("path = %q", got.Path)
	}
	// YouTube crashes on angle brackets in a title, so it is rejected outright;
	// descriptions are stripped instead of rejected.
	if got.Body["title"] != "My mix" {
		t.Errorf("title = %q, want %q", got.Body["title"], "My mix")
	}
	if got.Body["description"] != "plain text here" {
		t.Errorf("description = %q", got.Body["description"])
	}
	if got.Body["privacyStatus"] != "PRIVATE" {
		t.Errorf("privacyStatus = %v, want PRIVATE", got.Body["privacyStatus"])
	}
	verifySapisidHash(t, got.Header.Get("Authorization"), "testsapisid")
}

// TestCreatePlaylistRejectsAngleBrackets pins the local validation: a title
// YouTube's own client crashes on must never reach the network.
func TestCreatePlaylistRejectsAngleBrackets(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("a rejected title still reached the network")
	})
	client, _ := newAPIClient(t, handler, Options{})
	if _, err := client.CreatePlaylist(context.Background(), CreatePlaylistOptions{Title: "<script>"}); err == nil {
		t.Fatal("CreatePlaylist accepted angle brackets in the title")
	}
}
