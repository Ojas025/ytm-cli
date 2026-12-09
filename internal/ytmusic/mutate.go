package ytmusic

import (
	"context"
	"fmt"
	"strings"
)

// Rating values accepted by Rate/RatePlaylist.
const (
	RatingLike    = "like"
	RatingDislike = "dislike"
	RatingNone    = "none"
)

func ratingEndpoint(rating string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(rating)) {
	case RatingLike:
		return "like/like", nil
	case RatingDislike:
		return "like/dislike", nil
	case RatingNone, "":
		return "like/removelike", nil
	default:
		return "", fmt.Errorf("unknown rating %q (use like, dislike or none)", rating)
	}
}

// Rate likes, dislikes or clears the rating of a song or video. Liking a song
// is what puts it in the YouTube Music library.
func (c *Client) Rate(ctx context.Context, videoID, rating string) error {
	endpoint, err := ratingEndpoint(rating)
	if err != nil {
		return err
	}
	if strings.TrimSpace(videoID) == "" {
		return fmt.Errorf("video id required")
	}
	response, err := c.request(ctx, endpoint, map[string]any{"target": map[string]any{"videoId": videoID}})
	if err != nil {
		return err
	}
	return checkWriteResponse(response)
}

// RatePlaylist likes or unlikes a playlist or album, which adds or removes it
// from the library.
func (c *Client) RatePlaylist(ctx context.Context, playlistID, rating string) error {
	endpoint, err := ratingEndpoint(rating)
	if err != nil {
		return err
	}
	playlistID = strings.TrimPrefix(strings.TrimSpace(playlistID), "VL")
	if playlistID == "" {
		return fmt.Errorf("playlist id required")
	}
	response, err := c.request(ctx, endpoint, map[string]any{"target": map[string]any{"playlistId": playlistID}})
	if err != nil {
		return err
	}
	return checkWriteResponse(response)
}

// Subscribe follows artists; Unsubscribe reverses it.
func (c *Client) Subscribe(ctx context.Context, channelIDs []string) error {
	return c.subscription(ctx, "subscription/subscribe", channelIDs)
}

func (c *Client) Unsubscribe(ctx context.Context, channelIDs []string) error {
	return c.subscription(ctx, "subscription/unsubscribe", channelIDs)
}

func (c *Client) subscription(ctx context.Context, endpoint string, channelIDs []string) error {
	if len(channelIDs) == 0 {
		return fmt.Errorf("channel id required")
	}
	response, err := c.request(ctx, endpoint, map[string]any{"channelIds": channelIDs})
	if err != nil {
		return err
	}
	return checkWriteResponse(response)
}

type CreatePlaylistOptions struct {
	Title       string
	Description string
	// Privacy is PRIVATE, PUBLIC or UNLISTED.
	Privacy  string
	VideoIDs []string
}

// CreatePlaylist creates a playlist and returns its id.
func (c *Client) CreatePlaylist(ctx context.Context, opts CreatePlaylistOptions) (string, error) {
	title := strings.TrimSpace(opts.Title)
	if title == "" {
		return "", fmt.Errorf("playlist title required")
	}
	// YouTube Music's own client crashes on angle brackets in a title, so it
	// never sends them; reject rather than create a broken playlist.
	if strings.ContainsAny(title, "<>") {
		return "", fmt.Errorf("playlist title must not contain < or >")
	}
	privacy := strings.ToUpper(strings.TrimSpace(opts.Privacy))
	if privacy == "" {
		privacy = "PRIVATE"
	}
	switch privacy {
	case "PRIVATE", "PUBLIC", "UNLISTED":
	default:
		return "", fmt.Errorf("unknown privacy %q (use private, public or unlisted)", opts.Privacy)
	}

	body := map[string]any{
		"title":         title,
		"description":   stripTags(opts.Description),
		"privacyStatus": privacy,
	}
	if len(opts.VideoIDs) > 0 {
		body["videoIds"] = opts.VideoIDs
	}
	response, err := c.request(ctx, "playlist/create", body)
	if err != nil {
		return "", err
	}
	if err := checkWriteResponse(response); err != nil {
		return "", err
	}
	playlistID := navString(response, "playlistId")
	if playlistID == "" {
		playlistID = findFirstString(response, "playlistId")
	}
	if playlistID == "" {
		return "", fmt.Errorf("playlist created but no id was returned")
	}
	return playlistID, nil
}

func (c *Client) DeletePlaylist(ctx context.Context, playlistID string) error {
	playlistID = normalizePlaylistID(playlistID)
	if playlistID == "" {
		return fmt.Errorf("playlist id required")
	}
	response, err := c.request(ctx, "playlist/delete", map[string]any{"playlistId": playlistID})
	if err != nil {
		return err
	}
	return checkWriteResponse(response)
}

// AddPlaylistItems appends videos to a playlist. Duplicates are rejected by
// YouTube unless allowDuplicates is set.
func (c *Client) AddPlaylistItems(ctx context.Context, playlistID string, videoIDs []string, allowDuplicates bool) error {
	playlistID = normalizePlaylistID(playlistID)
	if playlistID == "" {
		return fmt.Errorf("playlist id required")
	}
	if len(videoIDs) == 0 {
		return fmt.Errorf("at least one video id required")
	}
	actions := make([]any, 0, len(videoIDs))
	for _, videoID := range videoIDs {
		action := map[string]any{"action": "ACTION_ADD_VIDEO", "addedVideoId": videoID}
		if allowDuplicates {
			action["dedupeOption"] = "DEDUPE_OPTION_SKIP"
		}
		actions = append(actions, action)
	}
	response, err := c.request(ctx, "browse/edit_playlist", map[string]any{
		"playlistId": playlistID,
		"actions":    actions,
	})
	if err != nil {
		return err
	}
	if err := checkWriteResponse(response); err != nil {
		return err
	}
	if status := navString(response, "status"); status != "" && !strings.Contains(status, "SUCCEEDED") {
		return fmt.Errorf("youtube music rejected the edit: %s", status)
	}
	return nil
}

// PlaylistRemoval identifies one occurrence of a track inside a playlist.
type PlaylistRemoval struct {
	VideoID    string
	SetVideoID string
}

// RemovePlaylistItems deletes tracks from a playlist. YouTube needs the
// setVideoId of each occurrence, which only the playlist owner's view exposes.
func (c *Client) RemovePlaylistItems(ctx context.Context, playlistID string, removals []PlaylistRemoval) error {
	playlistID = normalizePlaylistID(playlistID)
	if playlistID == "" {
		return fmt.Errorf("playlist id required")
	}
	actions := make([]any, 0, len(removals))
	for _, removal := range removals {
		if removal.VideoID == "" || removal.SetVideoID == "" {
			continue
		}
		actions = append(actions, map[string]any{
			"action":         "ACTION_REMOVE_VIDEO",
			"removedVideoId": removal.VideoID,
			"setVideoId":     removal.SetVideoID,
		})
	}
	if len(actions) == 0 {
		return fmt.Errorf("no removable tracks: setVideoId is missing (do you own this playlist?)")
	}
	response, err := c.request(ctx, "browse/edit_playlist", map[string]any{
		"playlistId": playlistID,
		"actions":    actions,
	})
	if err != nil {
		return err
	}
	return checkWriteResponse(response)
}

func normalizePlaylistID(playlistID string) string {
	return strings.TrimPrefix(strings.TrimSpace(playlistID), "VL")
}

// stripTags removes HTML tags, which YouTube rejects in playlist descriptions.
func stripTags(text string) string {
	var b strings.Builder
	depth := 0
	for _, r := range text {
		switch r {
		case '<':
			depth++
		case '>':
			if depth > 0 {
				depth--
			}
		default:
			if depth == 0 {
				b.WriteRune(r)
			}
		}
	}
	return b.String()
}
