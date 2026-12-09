package ytmusic

import "context"

// API is the surface the CLI depends on. Keeping it an interface lets commands
// be tested against a fake without touching the network.
type API interface {
	HasSession(ctx context.Context) error

	Search(ctx context.Context, query string, opts SearchOptions) (SearchResult, error)
	Suggestions(ctx context.Context, query string) ([]string, error)

	Song(ctx context.Context, videoID string) (Item, error)
	Album(ctx context.Context, browseID string) (Item, []Item, error)
	Artist(ctx context.Context, browseID string) (Item, []Item, error)
	Playlist(ctx context.Context, playlistID string, limit int) (Item, []Item, error)
	Podcast(ctx context.Context, playlistID string, limit int) (Item, []Item, error)
	Episode(ctx context.Context, videoID string) (Item, error)

	LibrarySongs(ctx context.Context, limit int, order string) ([]Item, error)
	LibraryAlbums(ctx context.Context, limit int, order string) ([]Item, error)
	LibraryArtists(ctx context.Context, limit int, order string) ([]Item, error)
	LibraryPlaylists(ctx context.Context, limit int, order string) ([]Item, error)
	LibrarySubscriptions(ctx context.Context, limit int, order string) ([]Item, error)
	LibraryPodcasts(ctx context.Context, limit int, order string) ([]Item, error)
	History(ctx context.Context, limit int) ([]Item, error)
	Account(ctx context.Context) (Account, error)

	Rate(ctx context.Context, videoID, rating string) error
	RatePlaylist(ctx context.Context, playlistID, rating string) error
	Subscribe(ctx context.Context, channelIDs []string) error
	Unsubscribe(ctx context.Context, channelIDs []string) error

	CreatePlaylist(ctx context.Context, opts CreatePlaylistOptions) (string, error)
	DeletePlaylist(ctx context.Context, playlistID string) error
	AddPlaylistItems(ctx context.Context, playlistID string, videoIDs []string, allowDuplicates bool) error
	RemovePlaylistItems(ctx context.Context, playlistID string, removals []PlaylistRemoval) error

	Queue(ctx context.Context, videoID, playlistID string, limit int) ([]Item, error)
	Stream(ctx context.Context, videoID string) (StreamInfo, error)
}

var _ API = (*Client)(nil)
