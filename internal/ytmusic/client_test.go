package ytmusic

import (
	"strings"
	"testing"
	"time"
)

func TestSapisidHashIsStableForATimestamp(t *testing.T) {
	// Vector: SHA-1 over "1700000000 cookievalue https://music.youtube.com".
	got := sapisidHash("SAPISIDHASH", "cookievalue", domain, time.Unix(1700000000, 0))
	const want = "SAPISIDHASH 1700000000_031014b0fdd30a38eb8e7de2aa9b76b489ecdc71"
	if got != want {
		t.Fatalf("sapisidHash = %q, want %q", got, want)
	}
}

func TestAuthorizationCoversEveryScheme(t *testing.T) {
	client := &Client{cookieValues: map[string]string{
		"SAPISID":           "one",
		"__Secure-1PAPISID": "two",
		"__Secure-3PAPISID": "three",
	}}
	authorization := client.authorization(time.Unix(1700000000, 0))
	for _, scheme := range []string{"SAPISIDHASH", "SAPISID1PHASH", "SAPISID3PHASH"} {
		if !strings.Contains(authorization, scheme+" 1700000000_") {
			t.Errorf("authorization missing %s: %q", scheme, authorization)
		}
	}
}

func TestAuthorizationFallsBackToTheOnlyCookie(t *testing.T) {
	client := &Client{sapisid: "only"}
	if got := client.authorization(time.Unix(1, 0)); !strings.HasPrefix(got, "SAPISIDHASH ") {
		t.Fatalf("authorization = %q", got)
	}
}

func TestSearchParams(t *testing.T) {
	cases := []struct {
		name string
		opts SearchOptions
		want string
	}{
		{name: "no filter", opts: SearchOptions{}, want: ""},
		{name: "songs", opts: SearchOptions{Kind: "song"}, want: "EgWKAQIIAWoMEA4QChADEAQQCRAF"},
		{name: "albums", opts: SearchOptions{Kind: "album"}, want: "EgWKAQIYAWoMEA4QChADEAQQCRAF"},
		{name: "playlists", opts: SearchOptions{Kind: "playlist"}, want: playlistParams},
		{name: "library scope", opts: SearchOptions{Kind: "song", Library: true}, want: "EgWKAQIIAWoKEAUQCRADEAoYBA%3D%3D"},
		{name: "library no filter", opts: SearchOptions{Library: true}, want: libraryAllParams},
		{name: "exact all", opts: SearchOptions{Exact: true}, want: exactAllParams},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := searchParams(tc.opts); got != tc.want {
				t.Fatalf("searchParams = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestContinuationFromPrefersLegacyToken(t *testing.T) {
	response := map[string]any{
		"continuations": []any{
			map[string]any{"nextContinuationData": map[string]any{"continuation": "TOKEN"}},
		},
	}
	got := continuationFrom(response)
	if got.Token != "TOKEN" || !got.Legacy {
		t.Fatalf("continuationFrom = %+v", got)
	}
}

func TestContinuationFromReadsModernToken(t *testing.T) {
	response := map[string]any{
		"contents": []any{
			map[string]any{"continuationItemRenderer": map[string]any{
				"continuationEndpoint": map[string]any{
					"continuationCommand": map[string]any{"token": "TOKEN"},
				},
			}},
		},
	}
	got := continuationFrom(response)
	if got.Token != "TOKEN" || got.Legacy {
		t.Fatalf("continuationFrom = %+v", got)
	}
}

func TestCheckWriteResponseDetectsGatedWrite(t *testing.T) {
	response := map[string]any{
		"actions": []any{
			map[string]any{"showEngagementPanelEndpoint": map[string]any{
				"identifier": map[string]any{"tag": "some-dialog"},
			}},
		},
	}
	err := checkWriteResponse(response)
	if err == nil {
		t.Fatal("expected a gated write to be reported as an error")
	}
	if !strings.Contains(err.Error(), "some-dialog") {
		t.Fatalf("error does not name the dialog: %v", err)
	}
}

func TestCheckWriteResponseAllowsNormalWrite(t *testing.T) {
	if err := checkWriteResponse(map[string]any{"status": "STATUS_SUCCEEDED"}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}
