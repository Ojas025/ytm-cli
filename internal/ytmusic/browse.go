package ytmusic

import (
	"context"
	"fmt"
	"strings"
)

// Library browse ids. These are stable feed identifiers the web player uses.
const (
	browseLibraryPlaylists     = "FEmusic_liked_playlists"
	browseLibrarySongs         = "FEmusic_liked_videos"
	browseLibraryAlbums        = "FEmusic_liked_albums"
	browseLibraryArtists       = "FEmusic_library_corpus_track_artists"
	browseLibrarySubscriptions = "FEmusic_library_corpus_artists"
	browseLibraryPodcasts      = "FEmusic_library_non_music_audio_list"
	browseHistory              = "FEmusic_history"
)

// Library sort orders, in the same encoding the sort dropdown sends.
var libraryOrderParams = map[string]string{
	"a-z":            "ggMGKgQIARAA",
	"z-a":            "ggMGKgQIARAB",
	"recently-added": "ggMGKgQIABAB",
}

// LibraryOrders lists the accepted --order values.
func LibraryOrders() []string {
	return []string{"a-z", "z-a", "recently-added"}
}

func orderParam(order string) (string, error) {
	order = strings.TrimSpace(strings.ToLower(order))
	if order == "" {
		return "", nil
	}
	param, ok := libraryOrderParams[order]
	if !ok {
		return "", fmt.Errorf("unknown order %q (use one of %s)", order, strings.Join(LibraryOrders(), ", "))
	}
	return param, nil
}

func (c *Client) browseList(ctx context.Context, browseID, order string, limit int) ([]Item, error) {
	body := map[string]any{"browseId": browseID}
	param, err := orderParam(order)
	if err != nil {
		return nil, err
	}
	if param != "" {
		body["params"] = param
	}
	items, err := c.collectItems(ctx, "browse", body, padLimit(limit))
	if err != nil {
		return nil, err
	}
	return clampItems(keepIdentified(items), limit), nil
}

// keepIdentified drops the grid's action tiles — "New playlist", "Add podcast"
// — which render like items but point at nothing.
func keepIdentified(items []Item) []Item {
	kept := make([]Item, 0, len(items))
	for _, item := range items {
		if item.BrowseID == "" && item.PlaylistID == "" && item.VideoID == "" {
			continue
		}
		kept = append(kept, item)
	}
	return kept
}

func (c *Client) LibrarySongs(ctx context.Context, limit int, order string) ([]Item, error) {
	items, err := c.browseList(ctx, browseLibrarySongs, order, padLimit(limit))
	if err != nil {
		return nil, err
	}
	return clampItems(keepTracks(items), limit), nil
}

// padLimit asks for a couple of extra rows so filtering out the shelf's UI
// entries still leaves a full page.
func padLimit(limit int) int {
	if limit <= 0 {
		return 0
	}
	return limit + 2
}

func (c *Client) LibraryAlbums(ctx context.Context, limit int, order string) ([]Item, error) {
	return c.browseList(ctx, browseLibraryAlbums, order, limit)
}

func (c *Client) LibraryArtists(ctx context.Context, limit int, order string) ([]Item, error) {
	return c.browseList(ctx, browseLibraryArtists, order, limit)
}

func (c *Client) LibrarySubscriptions(ctx context.Context, limit int, order string) ([]Item, error) {
	return c.browseList(ctx, browseLibrarySubscriptions, order, limit)
}

func (c *Client) LibraryPodcasts(ctx context.Context, limit int, order string) ([]Item, error) {
	return c.browseList(ctx, browseLibraryPodcasts, order, limit)
}

func (c *Client) LibraryPlaylists(ctx context.Context, limit int, order string) ([]Item, error) {
	return c.browseList(ctx, browseLibraryPlaylists, order, limit)
}

// History returns the recently played items YouTube still retains. It is not a
// complete listening archive.
func (c *Client) History(ctx context.Context, limit int) ([]Item, error) {
	items, err := c.collectItems(ctx, "browse", map[string]any{"browseId": browseHistory}, padLimit(limit))
	if err != nil {
		return nil, err
	}
	return clampItems(keepTracks(items), limit), nil
}

// Album returns the album header plus its track list.
func (c *Client) Album(ctx context.Context, browseID string) (Item, []Item, error) {
	return c.browseDetail(ctx, browseID, "album", 0)
}

// Playlist returns the playlist header plus up to limit tracks.
func (c *Client) Playlist(ctx context.Context, playlistID string, limit int) (Item, []Item, error) {
	browseID := playlistID
	if !strings.HasPrefix(browseID, "VL") {
		browseID = "VL" + browseID
	}
	item, tracks, err := c.browseDetail(ctx, browseID, "playlist", limit)
	if err != nil {
		return Item{}, nil, err
	}
	item.PlaylistID = strings.TrimPrefix(browseID, "VL")
	return item, tracks, nil
}

// Podcast returns the show header plus its episodes.
func (c *Client) Podcast(ctx context.Context, playlistID string, limit int) (Item, []Item, error) {
	browseID := playlistID
	if !strings.HasPrefix(browseID, "MPSP") {
		browseID = "MPSP" + browseID
	}
	return c.browseDetail(ctx, browseID, "podcast", limit)
}

// Episode returns a single podcast episode.
func (c *Client) Episode(ctx context.Context, videoID string) (Item, error) {
	browseID := videoID
	if !strings.HasPrefix(browseID, "MPED") {
		browseID = "MPED" + browseID
	}
	item, _, err := c.browseDetail(ctx, browseID, "episode", 0)
	return item, err
}

// Artist returns the artist header plus the items from their shelves — top
// songs, albums and singles, in the order YouTube lays them out.
func (c *Client) Artist(ctx context.Context, browseID string) (Item, []Item, error) {
	return c.browseDetail(ctx, browseID, "artist", 0)
}

func (c *Client) browseDetail(ctx context.Context, browseID, kind string, limit int) (Item, []Item, error) {
	if strings.TrimSpace(browseID) == "" {
		return Item{}, nil, fmt.Errorf("%s id required", kind)
	}
	body := map[string]any{"browseId": browseID}
	response, err := c.request(ctx, "browse", body)
	if err != nil {
		return Item{}, nil, err
	}
	header := headerItem(response, kind, browseID)
	if header.Name == "" {
		return Item{}, nil, fmt.Errorf("%w: %s", ErrNotFound, browseID)
	}

	// The header itself renders as a list item on some surfaces; tracksOnly
	// keeps the contents from repeating it or the shelf's play buttons.
	tracksOnly := kind == "album" || kind == "playlist" || kind == "podcast"

	root := any(response)
	if tracksOnly {
		root = trackShelf(response)
	}
	tracks := extractItems(root)
	// Take the continuation from the same shelf the tracks came from, or
	// paging would walk into the suggestions shelf and append its tracks.
	next := continuationFrom(root)
	for next.Token != "" && (limit <= 0 || len(tracks) < padLimit(limit)) {
		page, err := c.continueRequest(ctx, "browse", body, next)
		if err != nil {
			c.debugf("continuation failed: %v", err)
			break
		}
		more := extractItems(page)
		if len(more) == 0 {
			break
		}
		tracks = append(tracks, more...)
		next = continuationFrom(page)
	}
	if tracksOnly {
		tracks = keepTracks(tracks)
	}
	tracks = clampItems(tracks, limit)

	return header, tracks, nil
}

// trackShelf narrows the response to the shelf that holds the actual contents.
// A playlist page also ships a "suggestions" shelf of tracks you might add;
// scanning the whole response would list those as if they were in the playlist.
func trackShelf(response any) any {
	for _, key := range []string{"musicPlaylistShelfRenderer", "musicShelfRenderer"} {
		if hits := findRenderersOrdered(response, key); len(hits) > 0 {
			return hits[0].Renderer
		}
	}
	return response
}

// headerRenderers are the header shapes YouTube Music has shipped over time;
// which one a page uses depends on the surface and the rollout.
var headerRenderers = []string{
	"musicResponsiveHeaderRenderer",
	"musicDetailHeaderRenderer",
	"musicEditablePlaylistDetailHeaderRenderer",
	"musicImmersiveHeaderRenderer",
	"musicVisualHeaderRenderer",
}

func headerItem(response any, kind, browseID string) Item {
	item := Item{BrowseID: browseID}
	// A playlist you own is wrapped in an editable header that carries no title
	// of its own; the titled header sits inside it. Pick the first hit that
	// actually has a title rather than assuming the outermost one does.
	var header map[string]any
	for _, hit := range findRendererHits(response, true, headerRenderers...) {
		if strings.TrimSpace(runsText(hit.Renderer, "title", "runs")) != "" {
			header = hit.Renderer
			break
		}
	}
	if header == nil {
		finalizeKnown(&item, kind)
		return item
	}

	item.Name = strings.TrimSpace(runsText(header, "title", "runs"))
	details := parseSubtitleRuns(concatRuns(
		navList(header, "straplineTextOne", "runs"),
		navList(header, "subtitle", "runs"),
		navList(header, "secondSubtitle", "runs"),
	))
	applyDetails(&item, details)

	if item.Owner == "" {
		item.Owner = strings.TrimSpace(runsText(header, "straplineTextOne", "runs"))
	}
	if subscribers := runsText(header, "subscriptionButton", "subscribeButtonRenderer", "subscriberCountText", "runs"); subscribers != "" {
		item.Count = subscribers
	}
	item.Thumbnail = firstNonEmpty(
		largestThumbnail(nav(header, "thumbnail", "musicThumbnailRenderer", "thumbnail", "thumbnails")),
		largestThumbnail(nav(header, "thumbnail", "croppedSquareThumbnailRenderer", "thumbnail", "thumbnails")),
		largestThumbnail(nav(header, "foregroundThumbnail", "musicThumbnailRenderer", "thumbnail", "thumbnails")),
	)
	item.Explicit = hasExplicitBadge(header)

	// The play button on a detail header carries the playlist that plays the
	// whole album or show.
	if item.PlaylistID == "" {
		item.PlaylistID = firstNonEmpty(
			navString(header, "buttons", 0, "musicPlayButtonRenderer", "playNavigationEndpoint", "watchEndpoint", "playlistId"),
			findFirstString(nav(header, "buttons"), "playlistId"),
		)
	}

	finalizeKnown(&item, kind)
	return item
}

// Account reports which login the stored cookies belong to.
func (c *Client) Account(ctx context.Context) (Account, error) {
	response, err := c.request(ctx, "account/account_menu", nil)
	if err != nil {
		return Account{}, err
	}
	// The signed-in identity lives in the header of the account popup; the
	// remaining accountItem entries are the account switcher.
	for _, header := range findRenderers(response, "activeAccountHeaderRenderer") {
		account := Account{
			Name:   strings.TrimSpace(runsText(header, "accountName", "runs")),
			Handle: strings.TrimSpace(runsText(header, "channelHandle", "runs")),
			Email:  strings.TrimSpace(runsText(header, "email", "runs")),
		}
		if account.Name != "" {
			return account, nil
		}
	}
	for _, renderer := range findRenderers(response, "accountItem") {
		if !navBool(renderer, "isSelected") {
			continue
		}
		account := Account{
			Name:   strings.TrimSpace(runsText(renderer, "accountName", "runs")),
			Handle: strings.TrimSpace(runsText(renderer, "accountByline", "runs")),
		}
		if account.Name != "" {
			return account, nil
		}
	}
	return Account{}, fmt.Errorf("%w: account details", ErrNotFound)
}
