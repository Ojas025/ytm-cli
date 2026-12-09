package ytmusic

import (
	"fmt"
	"net/url"
	"strings"
)

// Target is what a user-supplied id, URL or share link resolves to. A single
// input can carry more than one identifier — a watch URL usually names both a
// video and the playlist it was played from.
type Target struct {
	VideoID    string
	PlaylistID string
	BrowseID   string
	// Kind is the type implied by the input, when it can be told apart.
	Kind string
}

// ParseTarget accepts a bare id, a music.youtube.com URL, a youtube.com URL or
// a youtu.be short link.
func ParseTarget(input string) Target {
	input = strings.TrimSpace(input)
	if input == "" {
		return Target{}
	}
	if !strings.Contains(input, "/") && !strings.Contains(input, "?") {
		return targetFromBareID(input)
	}

	parsed, err := url.Parse(input)
	if err != nil || parsed.Host == "" {
		return targetFromBareID(input)
	}

	target := Target{}
	query := parsed.Query()
	target.VideoID = query.Get("v")
	target.PlaylistID = query.Get("list")

	segments := strings.Split(strings.Trim(parsed.Path, "/"), "/")
	switch {
	case strings.HasSuffix(parsed.Host, "youtu.be") && len(segments) > 0:
		target.VideoID = segments[0]
	case len(segments) >= 2 && (segments[0] == "browse" || segments[0] == "channel"):
		target.BrowseID = segments[1]
	case len(segments) >= 2 && segments[0] == "watch":
		// /watch/<id> is rare but appears in some shares.
		if target.VideoID == "" {
			target.VideoID = segments[1]
		}
	}

	target.Kind = kindFromTarget(target)
	return target
}

func targetFromBareID(id string) Target {
	target := Target{}
	switch {
	case strings.HasPrefix(id, "MPRE"), strings.HasPrefix(id, "MPLA"),
		strings.HasPrefix(id, "MPSP"), strings.HasPrefix(id, "MPED"),
		strings.HasPrefix(id, "UC"), strings.HasPrefix(id, "FEmusic"):
		target.BrowseID = id
	case strings.HasPrefix(id, "VL"):
		target.PlaylistID = strings.TrimPrefix(id, "VL")
	case strings.HasPrefix(id, "PL"), strings.HasPrefix(id, "OLAK5uy_"),
		strings.HasPrefix(id, "RDCLAK"), strings.HasPrefix(id, "LM"),
		strings.HasPrefix(id, "RDAMPL"):
		target.PlaylistID = id
	default:
		// An 11-character opaque id is a video; anything else is passed through
		// as a browse id and let the API decide.
		if len(id) == 11 {
			target.VideoID = id
		} else {
			target.BrowseID = id
		}
	}
	target.Kind = kindFromTarget(target)
	return target
}

func kindFromTarget(target Target) string {
	switch {
	case strings.HasPrefix(target.BrowseID, "MPRE"):
		return "album"
	case strings.HasPrefix(target.BrowseID, "MPSP"):
		return "podcast"
	case strings.HasPrefix(target.BrowseID, "MPED"):
		return "episode"
	case strings.HasPrefix(target.BrowseID, "UC"), strings.HasPrefix(target.BrowseID, "MPLA"):
		return "artist"
	case target.VideoID != "":
		return "song"
	case target.PlaylistID != "":
		return "playlist"
	case target.BrowseID != "":
		return "browse"
	}
	return ""
}

// VideoID resolves an input that must name a song, video or episode.
func VideoID(input string) (string, error) {
	target := ParseTarget(input)
	if target.VideoID == "" {
		return "", fmt.Errorf("%w: no video id in %q", ErrInvalidInput, input)
	}
	return target.VideoID, nil
}

// VideoIDs resolves a list of inputs, failing on the first one that is not a
// video, so a bulk write never runs half way.
func VideoIDs(inputs []string) ([]string, error) {
	ids := make([]string, 0, len(inputs))
	for _, input := range inputs {
		id, err := VideoID(input)
		if err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, nil
}

// PlaylistID resolves an input that must name a playlist.
func PlaylistID(input string) (string, error) {
	target := ParseTarget(input)
	if target.PlaylistID != "" {
		return target.PlaylistID, nil
	}
	if strings.HasPrefix(target.BrowseID, "VL") {
		return strings.TrimPrefix(target.BrowseID, "VL"), nil
	}
	return "", fmt.Errorf("%w: no playlist id in %q", ErrInvalidInput, input)
}

// BrowseID resolves an input that must name a browsable entity (album, artist,
// podcast, episode).
func BrowseID(input string) (string, error) {
	target := ParseTarget(input)
	if target.BrowseID == "" {
		return "", fmt.Errorf("%w: no browse id in %q", ErrInvalidInput, input)
	}
	return target.BrowseID, nil
}

// ChannelIDs resolves artist inputs to channel ids for subscribe/unsubscribe.
func ChannelIDs(inputs []string) ([]string, error) {
	ids := make([]string, 0, len(inputs))
	for _, input := range inputs {
		id, err := BrowseID(input)
		if err != nil {
			return nil, err
		}
		if !strings.HasPrefix(id, "UC") {
			return nil, fmt.Errorf("%w: %q is not an artist channel id", ErrInvalidInput, input)
		}
		ids = append(ids, id)
	}
	return ids, nil
}
