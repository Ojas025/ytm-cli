package ytmusic

// Item is the single shape every listing command emits. YouTube Music mixes
// songs, videos, albums, artists, playlists, podcasts and episodes in the same
// shelves, so one struct with optional fields beats seven near-identical ones.
type Item struct {
	Type string `json:"type"`
	// ID is the identifier a user would pass back to ytmogo: a videoId for
	// songs/videos/episodes, a browseId for albums/artists/podcasts, a
	// playlistId for playlists.
	ID string `json:"id"`

	VideoID    string `json:"video_id,omitempty"`
	BrowseID   string `json:"browse_id,omitempty"`
	PlaylistID string `json:"playlist_id,omitempty"`
	// SetVideoID identifies one occurrence of a track inside a playlist and is
	// required to remove it again.
	SetVideoID string `json:"set_video_id,omitempty"`

	Name        string   `json:"name"`
	Artists     []string `json:"artists,omitempty"`
	ArtistIDs   []string `json:"artist_ids,omitempty"`
	Album       string   `json:"album,omitempty"`
	AlbumID     string   `json:"album_id,omitempty"`
	Owner       string   `json:"owner,omitempty"`
	Duration    string   `json:"duration,omitempty"`
	DurationSec int      `json:"duration_seconds,omitempty"`
	Year        string   `json:"year,omitempty"`
	// Count is the secondary label YouTube attached to the item, verbatim and
	// already localized: "293 songs", "5.6M views", "3.08K subscribers". What
	// it counts depends on the surface, so ytmogo passes it through rather than
	// guessing a unit from the request language.
	Count      string `json:"count,omitempty"`
	Explicit   bool   `json:"explicit,omitempty"`
	LikeStatus string `json:"like_status,omitempty"`
	Thumbnail  string `json:"thumbnail,omitempty"`
	URL        string `json:"url,omitempty"`

	// looseLabels carries the numeric subtitle labels between parsing and type
	// resolution; it never leaves the package.
	looseLabels []string
}

type SearchResult struct {
	Type  string `json:"type"`
	Query string `json:"query"`
	Total int    `json:"total"`
	Items []Item `json:"items"`
}

type ItemPage struct {
	Total int    `json:"total"`
	Items []Item `json:"items"`
}

// Account is what `ytmogo user account` reports: enough to tell which login the
// cookies belong to, nothing more.
type Account struct {
	Name    string `json:"name"`
	Handle  string `json:"handle,omitempty"`
	Channel string `json:"channel_id,omitempty"`
	Email   string `json:"email,omitempty"`
}

// StreamFormat is one playable representation of a video as returned by the
// `player` endpoint.
type StreamFormat struct {
	Itag         int    `json:"itag"`
	MimeType     string `json:"mime_type"`
	Bitrate      int    `json:"bitrate,omitempty"`
	AudioQuality string `json:"audio_quality,omitempty"`
	AudioOnly    bool   `json:"audio_only"`
	// URL is empty when YouTube returned a ciphered signature instead; see
	// Ciphered.
	URL      string `json:"url,omitempty"`
	Ciphered bool   `json:"ciphered"`
}

type StreamInfo struct {
	VideoID     string         `json:"video_id"`
	Title       string         `json:"title,omitempty"`
	Author      string         `json:"author,omitempty"`
	DurationSec int            `json:"duration_seconds,omitempty"`
	Playable    bool           `json:"playable"`
	Reason      string         `json:"reason,omitempty"`
	Formats     []StreamFormat `json:"formats"`
}
