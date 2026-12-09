package ytmusic

import "testing"

func TestParseTarget(t *testing.T) {
	cases := []struct {
		name  string
		input string
		want  Target
	}{
		{
			name:  "bare video id",
			input: "ZrOKjDZOtkA",
			want:  Target{VideoID: "ZrOKjDZOtkA", Kind: "song"},
		},
		{
			name:  "watch url carries both ids",
			input: "https://music.youtube.com/watch?v=ZrOKjDZOtkA&list=PL0GvsLQil0Mm",
			want:  Target{VideoID: "ZrOKjDZOtkA", PlaylistID: "PL0GvsLQil0Mm", Kind: "song"},
		},
		{
			name:  "playlist url",
			input: "https://music.youtube.com/playlist?list=PL0GvsLQil0Mm",
			want:  Target{PlaylistID: "PL0GvsLQil0Mm", Kind: "playlist"},
		},
		{
			name:  "browse url",
			input: "https://music.youtube.com/browse/MPREb_IInSY5QXXrW",
			want:  Target{BrowseID: "MPREb_IInSY5QXXrW", Kind: "album"},
		},
		{
			name:  "channel url",
			input: "https://music.youtube.com/channel/UCmMUZbaYdNH0bEd1PAlAqsA",
			want:  Target{BrowseID: "UCmMUZbaYdNH0bEd1PAlAqsA", Kind: "artist"},
		},
		{
			name:  "short link",
			input: "https://youtu.be/ZrOKjDZOtkA",
			want:  Target{VideoID: "ZrOKjDZOtkA", Kind: "song"},
		},
		{
			name:  "VL prefix is stripped",
			input: "VLPL0GvsLQil0Mm",
			want:  Target{PlaylistID: "PL0GvsLQil0Mm", Kind: "playlist"},
		},
		{
			name:  "liked music",
			input: "LM",
			want:  Target{PlaylistID: "LM", Kind: "playlist"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ParseTarget(tc.input)
			if got != tc.want {
				t.Fatalf("ParseTarget(%q) = %+v, want %+v", tc.input, got, tc.want)
			}
		})
	}
}

func TestVideoIDRejectsNonVideo(t *testing.T) {
	if _, err := VideoID("MPREb_IInSY5QXXrW"); err == nil {
		t.Fatal("expected an album browse id to be rejected as a video")
	}
}

func TestChannelIDsRejectsNonArtist(t *testing.T) {
	if _, err := ChannelIDs([]string{"MPREb_IInSY5QXXrW"}); err == nil {
		t.Fatal("expected an album browse id to be rejected as a channel")
	}
}

func TestPlaylistIDAcceptsBrowseForm(t *testing.T) {
	got, err := PlaylistID("VLPLabc")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != "PLabc" {
		t.Fatalf("PlaylistID = %q, want %q", got, "PLabc")
	}
}
