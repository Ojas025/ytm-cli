package ytmusic

import (
	"context"
	"fmt"
	"strings"
)

// Song returns the metadata YouTube attaches to a single track or video.
func (c *Client) Song(ctx context.Context, videoID string) (Item, error) {
	info, details, err := c.player(ctx, videoID)
	if err != nil {
		return Item{}, err
	}
	if !info.Playable && info.Reason != "" {
		// Metadata is still worth returning; the caller decides what to do with
		// an unplayable track.
		c.debugf("video %s not playable: %s", videoID, info.Reason)
	}
	item := Item{
		VideoID:     info.VideoID,
		Name:        info.Title,
		Artists:     []string{info.Author},
		Duration:    formatDuration(info.DurationSec),
		Count:       navString(details, "viewCount"),
		Thumbnail:   largestThumbnail(nav(details, "thumbnail", "thumbnails")),
		ArtistIDs:   []string{navString(details, "channelId")},
		DurationSec: info.DurationSec,
	}
	kind := "song"
	switch navString(details, "musicVideoType") {
	case "MUSIC_VIDEO_TYPE_OMV", "MUSIC_VIDEO_TYPE_UGC":
		kind = "video"
	case "MUSIC_VIDEO_TYPE_PODCAST_EPISODE":
		kind = "episode"
	}
	finalizeKnown(&item, kind)
	return item, nil
}

// Stream resolves the playable formats for a video. YouTube frequently returns
// a ciphered signature instead of a plain URL for the web client; those entries
// are reported as ciphered rather than silently dropped, since only a
// JavaScript player can unscramble them.
func (c *Client) Stream(ctx context.Context, videoID string) (StreamInfo, error) {
	info, _, err := c.player(ctx, videoID)
	return info, err
}

func (c *Client) player(ctx context.Context, videoID string) (StreamInfo, map[string]any, error) {
	videoID = strings.TrimSpace(videoID)
	if videoID == "" {
		return StreamInfo{}, nil, fmt.Errorf("video id required")
	}
	response, err := c.request(ctx, "player", map[string]any{"videoId": videoID})
	if err != nil {
		return StreamInfo{}, nil, err
	}
	details := navMap(response, "videoDetails")
	if details == nil {
		return StreamInfo{}, nil, fmt.Errorf("%w: %s", ErrNotFound, videoID)
	}
	status := navString(response, "playabilityStatus", "status")
	info := StreamInfo{
		VideoID:     firstNonEmpty(navString(details, "videoId"), videoID),
		Title:       navString(details, "title"),
		Author:      navString(details, "author"),
		DurationSec: navInt(details, "lengthSeconds"),
		Playable:    status == "OK",
		Reason: firstNonEmpty(
			navString(response, "playabilityStatus", "reason"),
			runsText(response, "playabilityStatus", "messages"),
		),
	}
	if !info.Playable && info.Reason == "" {
		info.Reason = status
	}

	for _, list := range []string{"formats", "adaptiveFormats"} {
		for _, raw := range navList(response, "streamingData", list) {
			info.Formats = append(info.Formats, parseFormat(raw))
		}
	}
	return info, details, nil
}

func parseFormat(raw any) StreamFormat {
	mime := navString(raw, "mimeType")
	url := navString(raw, "url")
	return StreamFormat{
		Itag:         navInt(raw, "itag"),
		MimeType:     mime,
		Bitrate:      navInt(raw, "bitrate"),
		AudioQuality: navString(raw, "audioQuality"),
		AudioOnly:    strings.HasPrefix(mime, "audio/"),
		URL:          url,
		Ciphered:     url == "" && navString(raw, "signatureCipher") != "",
	}
}

// Queue returns what YouTube would play next for a video or playlist — the
// radio/autoplay list behind the "up next" panel.
func (c *Client) Queue(ctx context.Context, videoID, playlistID string, limit int) ([]Item, error) {
	if videoID == "" && playlistID == "" {
		return nil, fmt.Errorf("video or playlist id required")
	}
	body := map[string]any{
		"isAudioOnly":                   true,
		"enablePersistentPlaylistPanel": true,
		"params":                        "wAEB",
	}
	if videoID != "" {
		body["videoId"] = videoID
	}
	if playlistID != "" {
		body["playlistId"] = playlistID
	}
	return c.collectItems(ctx, "next", body, limit)
}

func formatDuration(seconds int) string {
	if seconds <= 0 {
		return ""
	}
	hours := seconds / 3600
	minutes := (seconds % 3600) / 60
	secs := seconds % 60
	if hours > 0 {
		return fmt.Sprintf("%d:%02d:%02d", hours, minutes, secs)
	}
	return fmt.Sprintf("%d:%02d", minutes, secs)
}
