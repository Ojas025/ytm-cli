package ytmusic

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

const (
	rendererResponsiveList = "musicResponsiveListItemRenderer"
	rendererTwoRow         = "musicTwoRowItemRenderer"
	rendererPanelVideo     = "playlistPanelVideoRenderer"
)

var (
	durationPattern = regexp.MustCompile(`^\d{1,2}(:\d{2}){1,2}$`)
	yearPattern     = regexp.MustCompile(`^\d{4}$`)
	digitPattern    = regexp.MustCompile(`\d`)
)

// extractItems pulls every list-shaped result out of an InnerTube response.
// Search shelves, library grids, playlist tracks and history all nest the same
// two renderers, so one pass over the tree covers every listing command.
func extractItems(root any) []Item {
	hits := findRenderersOrdered(root, rendererResponsiveList, rendererTwoRow, rendererPanelVideo)
	items := make([]Item, 0, len(hits))
	for _, hit := range hits {
		var (
			item Item
			ok   bool
		)
		switch hit.Kind {
		case rendererResponsiveList:
			item, ok = itemFromResponsiveList(hit.Renderer)
		case rendererTwoRow:
			item, ok = itemFromTwoRow(hit.Renderer)
		case rendererPanelVideo:
			item, ok = itemFromPanelVideo(hit.Renderer)
		}
		if ok {
			items = append(items, item)
		}
	}
	return items
}

// itemFromPanelVideo reads the queue-shaped renderer used by the watch panel,
// which is what `ytmogo queue` lists.
func itemFromPanelVideo(r map[string]any) (Item, bool) {
	item := Item{}
	item.Name = strings.TrimSpace(runsText(r, "title", "runs"))
	if item.Name == "" {
		return item, false
	}
	item.VideoID = firstNonEmpty(
		navString(r, "videoId"),
		navString(r, "navigationEndpoint", "watchEndpoint", "videoId"),
	)
	item.PlaylistID = navString(r, "navigationEndpoint", "watchEndpoint", "playlistId")
	item.SetVideoID = navString(r, "playlistSetVideoId")
	item.Duration = runsText(r, "lengthText", "runs")
	item.Explicit = hasExplicitBadge(r)
	item.Thumbnail = largestThumbnail(nav(r, "thumbnail", "thumbnails"))

	details := parseSubtitleRuns(navList(r, "longBylineText", "runs"))
	applyDetails(&item, details)

	videoType := navString(r, "navigationEndpoint", "watchEndpoint", "watchEndpointMusicSupportedConfigs", "watchEndpointMusicConfig", "musicVideoType")
	finalizeItem(&item, "", videoType)
	return item, true
}

// itemFromResponsiveList reads the row-shaped renderer used by search results,
// playlist tracks, library songs and history.
func itemFromResponsiveList(r map[string]any) (Item, bool) {
	item := Item{}
	item.Name = strings.TrimSpace(flexText(r, 0))
	if item.Name == "" {
		return item, false
	}

	item.VideoID = navString(r, "playlistItemData", "videoId")
	item.SetVideoID = navString(r, "playlistItemData", "playlistSetVideoId")

	playEndpoint := nav(r, "overlay", "musicItemThumbnailOverlayRenderer", "content", "musicPlayButtonRenderer", "playNavigationEndpoint")
	if item.VideoID == "" {
		item.VideoID = navString(playEndpoint, "watchEndpoint", "videoId")
	}
	if item.VideoID == "" {
		item.VideoID = navString(flexRun(r, 0, 0), "navigationEndpoint", "watchEndpoint", "videoId")
	}
	item.PlaylistID = firstNonEmpty(
		navString(playEndpoint, "watchPlaylistEndpoint", "playlistId"),
		navString(playEndpoint, "watchEndpoint", "playlistId"),
	)
	item.BrowseID = firstNonEmpty(
		navString(r, "navigationEndpoint", "browseEndpoint", "browseId"),
		navString(flexRun(r, 0, 0), "navigationEndpoint", "browseEndpoint", "browseId"),
	)

	pageType := firstNonEmpty(
		navString(r, "navigationEndpoint", "browseEndpoint", "browseEndpointContextSupportedConfigs", "browseEndpointContextMusicConfig", "pageType"),
		navString(flexRun(r, 0, 0), "navigationEndpoint", "browseEndpoint", "browseEndpointContextSupportedConfigs", "browseEndpointContextMusicConfig", "pageType"),
	)
	videoType := navString(playEndpoint, "watchEndpoint", "watchEndpointMusicSupportedConfigs", "watchEndpointMusicConfig", "musicVideoType")

	// Fixed columns carry the duration in playlist and library views; in search
	// results it shows up as a loose run in the subtitle instead.
	item.Duration = runsText(r, "fixedColumns", 0, "musicResponsiveListItemFixedColumnRenderer", "text", "runs")

	details := parseSubtitleRuns(concatRuns(flexRuns(r, 1), flexRuns(r, 2)))
	applyDetails(&item, details)
	// YouTube prints the artist as plain text — no browse endpoint — whenever
	// it cannot link the channel, which is common on user uploads. Only linked
	// runs are classified above, so recover the name from the leading run.
	if len(item.Artists) == 0 {
		if artist := leadingPlainTextRun(flexRuns(r, 1)); artist != "" {
			item.Artists = []string{artist}
		}
	}

	item.Explicit = hasExplicitBadge(r)
	item.LikeStatus = navString(r, "menu", "menuRenderer", "topLevelButtons", 0, "likeButtonRenderer", "likeStatus")
	item.Thumbnail = largestThumbnail(nav(r, "thumbnail", "musicThumbnailRenderer", "thumbnail", "thumbnails"))

	finalizeItem(&item, pageType, videoType)
	return item, true
}

// itemFromTwoRow reads the card-shaped renderer used by library grids and
// carousels (albums, artists, playlists, podcasts).
func itemFromTwoRow(r map[string]any) (Item, bool) {
	item := Item{}
	item.Name = strings.TrimSpace(runsText(r, "title", "runs"))
	if item.Name == "" {
		return item, false
	}

	item.BrowseID = navString(r, "navigationEndpoint", "browseEndpoint", "browseId")
	pageType := navString(r, "navigationEndpoint", "browseEndpoint", "browseEndpointContextSupportedConfigs", "browseEndpointContextMusicConfig", "pageType")

	playEndpoint := nav(r, "thumbnailOverlay", "musicItemThumbnailOverlayRenderer", "content", "musicPlayButtonRenderer", "playNavigationEndpoint")
	item.PlaylistID = firstNonEmpty(
		navString(playEndpoint, "watchPlaylistEndpoint", "playlistId"),
		navString(playEndpoint, "watchEndpoint", "playlistId"),
	)
	item.VideoID = firstNonEmpty(
		navString(playEndpoint, "watchEndpoint", "videoId"),
		navString(r, "navigationEndpoint", "watchEndpoint", "videoId"),
	)
	videoType := navString(playEndpoint, "watchEndpoint", "watchEndpointMusicSupportedConfigs", "watchEndpointMusicConfig", "musicVideoType")

	details := parseSubtitleRuns(navList(r, "subtitle", "runs"))
	applyDetails(&item, details)

	item.Explicit = hasExplicitBadge(r)
	item.Thumbnail = largestThumbnail(nav(r, "thumbnailRenderer", "musicThumbnailRenderer", "thumbnail", "thumbnails"))

	finalizeItem(&item, pageType, videoType)
	return item, true
}

// subtitleDetails holds what a subtitle row can carry, before we know which
// fields the item type actually uses.
type subtitleDetails struct {
	Artists   []string
	ArtistIDs []string
	Album     string
	AlbumID   string
	Owner     string
	Duration  string
	Year      string
	// Loose are the remaining numeric labels (view counts, subscriber counts,
	// track counts). Which one it is depends on the item type, and the wording
	// depends on the request language, so the type decides — not a keyword.
	Loose []string
}

func parseSubtitleRuns(runs []any) subtitleDetails {
	details := subtitleDetails{}
	for _, run := range runs {
		text := strings.TrimSpace(navString(run, "text"))
		if text == "" || text == "•" || text == "·" {
			continue
		}
		browseID := navString(run, "navigationEndpoint", "browseEndpoint", "browseId")
		pageType := navString(run, "navigationEndpoint", "browseEndpoint", "browseEndpointContextSupportedConfigs", "browseEndpointContextMusicConfig", "pageType")
		switch {
		case pageType == "MUSIC_PAGE_TYPE_ARTIST" || strings.HasPrefix(browseID, "UC"):
			details.Artists = append(details.Artists, text)
			details.ArtistIDs = append(details.ArtistIDs, browseID)
		case pageType == "MUSIC_PAGE_TYPE_ALBUM" || strings.HasPrefix(browseID, "MPRE"):
			details.Album = text
			details.AlbumID = browseID
		case pageType == "MUSIC_PAGE_TYPE_USER_CHANNEL":
			details.Owner = text
		case durationPattern.MatchString(text):
			details.Duration = text
		case yearPattern.MatchString(text):
			details.Year = text
		case digitPattern.MatchString(text):
			details.Loose = append(details.Loose, text)
		default:
			// Type labels ("Album", "Single", "Playlist") and anything else we
			// do not need: the renderer already told us the type.
		}
	}
	return details
}

func applyDetails(item *Item, details subtitleDetails) {
	item.Artists = details.Artists
	item.ArtistIDs = details.ArtistIDs
	if item.Album == "" {
		item.Album = details.Album
		item.AlbumID = details.AlbumID
	}
	if item.Owner == "" {
		item.Owner = details.Owner
	}
	if item.Duration == "" {
		item.Duration = details.Duration
	}
	item.Year = details.Year
	item.looseLabels = details.Loose
}

// finalizeItem decides the item type from the identifiers the renderer gave us,
// then assigns the leftover numeric labels according to that type.
func finalizeItem(item *Item, pageType, videoType string) {
	finalizeKnown(item, resolveType(item, pageType, videoType))
}

// finalizeKnown completes an item whose type is already known, which is the
// case for headers: the browse id we asked for already says what it is.
func finalizeKnown(item *Item, kind string) {
	item.Type = kind

	if len(item.looseLabels) > 0 {
		item.Count = item.looseLabels[0]
	}
	item.looseLabels = nil

	item.DurationSec = durationSeconds(item.Duration)
	item.ID = itemID(*item)
	item.URL = itemURL(*item)
	// An owner-less playlist still lists its author as an "artist" run; surface
	// it under the field the playlist output actually prints.
	if item.Type == "playlist" && item.Owner == "" && len(item.Artists) > 0 {
		item.Owner = strings.Join(item.Artists, ", ")
	}
}

func resolveType(item *Item, pageType, videoType string) string {
	switch pageType {
	case "MUSIC_PAGE_TYPE_ALBUM":
		return "album"
	case "MUSIC_PAGE_TYPE_ARTIST", "MUSIC_PAGE_TYPE_USER_CHANNEL":
		return "artist"
	case "MUSIC_PAGE_TYPE_PLAYLIST":
		return "playlist"
	case "MUSIC_PAGE_TYPE_PODCAST_SHOW_DETAIL_PAGE":
		return "podcast"
	}
	switch videoType {
	case "MUSIC_VIDEO_TYPE_ATV":
		return "song"
	case "MUSIC_VIDEO_TYPE_PODCAST_EPISODE":
		return "episode"
	}
	switch {
	case strings.HasPrefix(item.BrowseID, "MPRE"):
		return "album"
	case strings.HasPrefix(item.BrowseID, "MPLA"), strings.HasPrefix(item.BrowseID, "UC"):
		return "artist"
	case strings.HasPrefix(item.BrowseID, "MPSP"):
		return "podcast"
	case strings.HasPrefix(item.BrowseID, "MPED"):
		return "episode"
	case strings.HasPrefix(item.BrowseID, "VL"), strings.HasPrefix(item.BrowseID, "PL"),
		strings.HasPrefix(item.BrowseID, "RD"), strings.HasPrefix(item.BrowseID, "VM"):
		return "playlist"
	case item.VideoID != "":
		return "video"
	case item.PlaylistID != "":
		return "playlist"
	}
	return "item"
}

func itemID(item Item) string {
	switch item.Type {
	case "song", "video", "episode":
		if item.VideoID != "" {
			return item.VideoID
		}
	case "playlist":
		if id := strings.TrimPrefix(item.BrowseID, "VL"); id != "" {
			return id
		}
		if item.PlaylistID != "" {
			return item.PlaylistID
		}
	}
	return firstNonEmpty(item.BrowseID, item.VideoID, item.PlaylistID)
}

func itemURL(item Item) string {
	switch item.Type {
	case "song", "video", "episode":
		if item.VideoID != "" {
			return "https://music.youtube.com/watch?v=" + item.VideoID
		}
	case "playlist":
		if id := itemID(item); id != "" {
			return "https://music.youtube.com/playlist?list=" + id
		}
	}
	if item.BrowseID != "" {
		return "https://music.youtube.com/browse/" + item.BrowseID
	}
	return ""
}

func hasExplicitBadge(r map[string]any) bool {
	for _, badge := range findRenderers(r, "musicInlineBadgeRenderer") {
		if navString(badge, "icon", "iconType") == "MUSIC_EXPLICIT_BADGE" {
			return true
		}
	}
	return false
}

func largestThumbnail(node any) string {
	list, _ := node.([]any)
	best := ""
	bestWidth := -1
	for _, entry := range list {
		width := navInt(entry, "width")
		if width > bestWidth {
			bestWidth = width
			best = navString(entry, "url")
		}
	}
	return best
}

func flexRuns(r map[string]any, column int) []any {
	return navList(r, "flexColumns", column, "musicResponsiveListItemFlexColumnRenderer", "text", "runs")
}

func flexRun(r map[string]any, column, index int) any {
	return nav(r, "flexColumns", column, "musicResponsiveListItemFlexColumnRenderer", "text", "runs", index)
}

func flexText(r map[string]any, column int) string {
	return runsText(r, "flexColumns", column, "musicResponsiveListItemFlexColumnRenderer", "text", "runs")
}

// subtitleTypeLabels are the words a subtitle can start with when it labels the
// item's kind ("Album • Artist • 2020") instead of naming a person; mistaking
// one for an artist would put types in the artist column.
var subtitleTypeLabels = map[string]bool{
	"album": true, "single": true, "ep": true, "song": true, "video": true,
	"playlist": true, "podcast": true, "episode": true, "artist": true,
	"channel": true, "mix": true, "radio": true, "live": true, "remix": true,
}

// leadingPlainTextRun returns the first subtitle run when it is an unlinked
// piece of text — the shape YouTube uses for an artist it has no channel for.
// Durations, years, bare numbers, statistics and type labels are rejected so
// only a name gets through.
func leadingPlainTextRun(runs []any) string {
	if len(runs) == 0 {
		return ""
	}
	first := runs[0]
	if nav(first, "navigationEndpoint") != nil {
		return ""
	}
	text := strings.TrimSpace(navString(first, "text"))
	if text == "" || text == "•" || text == "·" {
		return ""
	}
	if durationPattern.MatchString(text) || yearPattern.MatchString(text) {
		return ""
	}
	if strings.IndexFunc(text, unicode.IsLetter) < 0 {
		return ""
	}
	words := strings.Fields(strings.ToLower(text))
	if countSuffixes[words[len(words)-1]] {
		return ""
	}
	if subtitleTypeLabels[strings.ToLower(text)] {
		return ""
	}
	return text
}

// countSuffixes end a statistic ("4.4M plays") rather than naming a person.
var countSuffixes = map[string]bool{
	"plays": true, "views": true, "subscribers": true, "likes": true,
	"songs": true, "videos": true, "tracks": true, "episodes": true,
}

func concatRuns(lists ...[]any) []any {
	out := []any{}
	for _, list := range lists {
		out = append(out, list...)
	}
	return out
}

func durationSeconds(duration string) int {
	if duration == "" {
		return 0
	}
	parts := strings.Split(duration, ":")
	total := 0
	for _, part := range parts {
		value, err := strconv.Atoi(strings.TrimSpace(part))
		if err != nil {
			return 0
		}
		total = total*60 + value
	}
	return total
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}
