// Read-only library/search command tree: `search`, `playlists` and
// `playlist <id>`. All printing honors the global --json/--plain flags.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/ojas/musicli/internal/auth"
	"github.com/ojas/musicli/internal/ytmusic"
	"github.com/spf13/cobra"
)

// Defaults and formatting limits for the read commands. Named so tests and
// help text can reference the same numbers.
const (
	searchDefaultLimit  = 20
	libraryDefaultLimit = 500
	// playlistTrackLimit is generous on purpose: a playlist view that
	// silently cuts off at an arbitrary page boundary looks broken.
	playlistTrackLimit = 500
	// defaultTableWidth applies when the terminal width is unknown
	// (non-tty output, COLUMNS unset) — close to a standard 80-col window
	// with margin, wide enough for title+artist.
	defaultTableWidth = 100
	// minFlexibleColumnWidth keeps the truncated column readable even when
	// the terminal is very narrow; lines may then exceed the width.
	minFlexibleColumnWidth = 12
	// tableSeparator is the gap between aligned columns.
	tableSeparator = "  "
)

// searchKindAliases maps the user-facing --type values (plural, the way
// people type them) onto the fork's singular filter tokens (see
// ytmusic.searchFilters / SearchKinds). "all" disables the filter.
var searchKindAliases = map[string]string{
	"songs": "song", "song": "song",
	"videos": "video", "video": "video",
	"albums": "album", "album": "album",
	"artists": "artist", "artist": "artist",
	"playlists": "playlist", "playlist": "playlist",
	"podcasts": "podcast", "podcast": "podcast",
	"episodes": "episode", "episode": "episode",
	"all": "", "": "",
}

// itemHeaders are the human-table column titles shared by every listing
// command, so search, playlists and playlist output line up identically.
var itemHeaders = []string{"#", "TITLE", "ARTIST", "DUR"}

// staticSource serves a fixed cookie jar to the ytmusic client. The CLI is
// short-lived: it reads the stored session once instead of keeping a live
// vault handle like the TUI does.
type staticSource struct {
	cookies []*http.Cookie
}

// Cookies implements cookies.Source for the frozen jar.
func (s staticSource) Cookies(context.Context) ([]*http.Cookie, error) {
	return s.cookies, nil
}

// newAPIClient builds the API client for read commands. It is a package
// var as the standard test seam: tests swap it for a fake ytmusic.API.
//
// requireAuth distinguishes the two callers: library reads need a real
// session (anonymous answers with an empty list, which would silently look
// like "no playlists"), while search works anonymously.
var newAPIClient = func(ctx context.Context, requireAuth bool) (ytmusic.API, error) {
	vault := auth.NewVault()
	session, err := auth.LoadSession(ctx, vault)
	switch {
	case err == nil:
		cookies, perr := auth.ParseCookieHeader(session.Cookies)
		if perr != nil {
			return nil, fmt.Errorf("parse stored session: %w", perr)
		}
		client, cerr := ytmusic.NewClient(ytmusic.Options{Source: staticSource{cookies: cookies}})
		if cerr != nil {
			return nil, cerr
		}
		return client, nil
	case auth.IsNoSession(err):
		if requireAuth {
			// Distinguishable exit code: scripts can tell "log in first"
			// from a generic failure.
			return nil, errAuthRequired
		}
		// Anonymous mode: read-only calls work without a login, but the
		// client must be told so it does not demand a SAPISID.
		return ytmusic.NewClient(ytmusic.Options{Source: staticSource{}, Anonymous: true})
	default:
		return nil, err
	}
}

// mapAPIError translates the fork's auth error into the CLI's stable
// auth-required error, because main.go's exitCode switch only knows
// errAuthRequired (and main.go is not ours to extend for this case).
func mapAPIError(err error) error {
	if errors.Is(err, ytmusic.ErrNotAuthenticated) {
		return errAuthRequired
	}
	return err
}

// newAPICmd returns the `search` command.
func newAPICmd() *cobra.Command {
	var kind string
	var limit int
	cmd := &cobra.Command{
		Use:     "search <query>",
		Aliases: []string{"s"},
		Short:   "Search YouTube Music",
		Long: `Search YouTube Music and print the results.

Works without signing in (read-only); use --type to filter by result
kind and --json/--plain for machine-readable output.`,
		Example: `  ytm-cli search lofi
  ytm-cli search "tiny desk" --type albums --limit 5
  ytm-cli search radiohead --type playlists --json
  ytm-cli search "night drive" --plain`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			mapped, err := searchKind(kind)
			if err != nil {
				return err
			}
			client, err := newAPIClient(c.Context(), false)
			if err != nil {
				return err
			}
			result, err := client.Search(c.Context(), strings.Join(args, " "),
				ytmusic.SearchOptions{Kind: mapped, Limit: limit})
			if err != nil {
				return mapAPIError(err)
			}
			return printSearch(c, result)
		},
	}
	cmd.Flags().StringVar(&kind, "type", "songs",
		"result type: songs|albums|videos|artists|playlists|podcasts|episodes|all")
	cmd.Flags().IntVar(&limit, "limit", searchDefaultLimit, "maximum number of results")
	return cmd
}

// newLibraryCmd returns the `playlists` command.
func newLibraryCmd() *cobra.Command {
	var limit int
	cmd := &cobra.Command{
		Use:     "playlists",
		Aliases: []string{"pl"},
		Short:   "List your library playlists",
		Long: `List the playlists saved to your YouTube Music library.

Requires a signed-in session (ytm-cli auth login): the anonymous API
returns an empty list rather than an error, so a missing login would be
indistinguishable from an empty library.`,
		Example: `  ytm-cli playlists
  ytm-cli playlists --json
  ytm-cli playlists --limit 10 --plain`,
		Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, args []string) error {
			// requireAuth=true: no session → errAuthRequired (exit 2).
			client, err := newAPIClient(c.Context(), true)
			if err != nil {
				return err
			}
			items, err := client.LibraryPlaylists(c.Context(), limit, "")
			if err != nil {
				return mapAPIError(err)
			}
			return printItems(c, items, "no playlists")
		},
	}
	cmd.Flags().IntVar(&limit, "limit", libraryDefaultLimit, "maximum number of playlists")
	return cmd
}

// newPlaylistCmd returns the `playlist <id>` command. Wired into the root
// command from main.go's AddCommand block (authorized minimal diff — the
// root command is only reachable there).
func newPlaylistCmd() *cobra.Command {
	var limit int
	cmd := &cobra.Command{
		Use:   "playlist <id|url>",
		Short: "Show a playlist's tracks",
		Long: `Show the header and tracks of a playlist.

Accepts a bare playlist id or any music.youtube.com playlist URL.`,
		Example: `  ytm-cli playlist PLabc123
  ytm-cli playlist "https://music.youtube.com/playlist?list=PLabc123"
  ytm-cli playlist PLabc123 --json
  ytm-cli playlist PLabc123 --limit 50`,
		Args: cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			playlistID, err := ytmusic.PlaylistID(args[0])
			if err != nil {
				return err
			}
			client, err := newAPIClient(c.Context(), false)
			if err != nil {
				return err
			}
			header, tracks, err := client.Playlist(c.Context(), playlistID, limit)
			if err != nil {
				return mapAPIError(err)
			}
			return printPlaylist(c, header, tracks)
		},
	}
	cmd.Flags().IntVar(&limit, "limit", playlistTrackLimit, "maximum number of tracks")
	return cmd
}

// searchKind validates and normalizes --type against the fork's filters.
func searchKind(kind string) (string, error) {
	mapped, ok := searchKindAliases[strings.ToLower(strings.TrimSpace(kind))]
	if !ok {
		return "", fmt.Errorf("%w: unknown --type %q (use %s)", ytmusic.ErrInvalidInput,
			kind, strings.Join(sortKeys(searchKindAliases), ", "))
	}
	return mapped, nil
}

// sortKeys returns the alias list alphabetically for stable error text.
func sortKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		if k != "" {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	return keys
}

// printSearch renders a SearchResult in the selected output mode.
func printSearch(c *cobra.Command, result ytmusic.SearchResult) error {
	if g.json {
		return printJSON(c, result)
	}
	if len(result.Items) == 0 {
		c.Println("no results")
		return nil
	}
	return printRows(c, result.Items)
}

// printItems renders a plain listing (playlists).
func printItems(c *cobra.Command, items []ytmusic.Item, empty string) error {
	if g.json {
		return printJSON(c, items)
	}
	if len(items) == 0 {
		c.Println(empty)
		return nil
	}
	return printRows(c, items)
}

// printPlaylist renders the playlist header plus its track table.
func printPlaylist(c *cobra.Command, header ytmusic.Item, tracks []ytmusic.Item) error {
	if g.json {
		return printJSON(c, struct {
			Playlist ytmusic.Item   `json:"playlist"`
			Tracks   []ytmusic.Item `json:"tracks"`
		}{Playlist: header, Tracks: tracks})
	}
	c.Println(header.Name)
	detail := make([]string, 0, 2)
	if header.Owner != "" {
		detail = append(detail, "owner: "+header.Owner)
	}
	if header.Count != "" {
		detail = append(detail, header.Count)
	}
	if len(detail) > 0 {
		c.Println(strings.Join(detail, " · "))
	}
	if len(tracks) == 0 {
		c.Println("no tracks")
		return nil
	}
	return printRows(c, tracks)
}

// printRows dispatches rows to the selected output mode. Rows always carry
// the same four columns so --json, --plain and human output describe the
// same data.
func printRows(c *cobra.Command, items []ytmusic.Item) error {
	rows := itemRows(items)
	if g.plain {
		for _, row := range rows {
			c.Println(strings.Join(row, "\t"))
		}
		return nil
	}
	for _, line := range renderTable(itemHeaders, rows, outputWidth(), 1) {
		c.Println(line)
	}
	return nil
}

// itemRows maps items onto the shared #/title/artist/duration columns.
func itemRows(items []ytmusic.Item) [][]string {
	rows := make([][]string, 0, len(items))
	for i, item := range items {
		rows = append(rows, []string{
			strconv.Itoa(i + 1),
			item.Name,
			strings.Join(item.Artists, ", "),
			itemDuration(item),
		})
	}
	return rows
}

// itemDuration prefers the display string YouTube already localized; falls
// back to a computed mm:ss, then to a placeholder.
func itemDuration(item ytmusic.Item) string {
	if item.Duration != "" {
		return item.Duration
	}
	if item.DurationSec > 0 {
		return formatSeconds(item.DurationSec)
	}
	return "-"
}

// formatSeconds renders an integer second count as m:ss (or h:mm:ss).
func formatSeconds(total int) string {
	hours := total / 3600
	minutes := (total % 3600) / 60
	seconds := total % 60
	if hours > 0 {
		return fmt.Sprintf("%d:%02d:%02d", hours, minutes, seconds)
	}
	return fmt.Sprintf("%d:%02d", minutes, seconds)
}

// printJSON writes a single indented JSON document — the machine contract.
func printJSON(c *cobra.Command, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	c.Println(string(data))
	return nil
}

// renderTable pads rows into aligned columns. The flex column (usually
// the title) absorbs truncation when a line would exceed the terminal
// width, because a wrapped table is harder to read than a shortened one.
// Width measurement counts runes, not display cells — an approximation
// that is exact for ASCII and close enough for CJK-free music metadata.
func renderTable(headers []string, rows [][]string, width, flexCol int) []string {
	cols := len(headers)
	widths := make([]int, cols)
	for i, h := range headers {
		widths[i] = len([]rune(h))
	}
	for _, row := range rows {
		for i := 0; i < cols && i < len(row); i++ {
			if n := len([]rune(row[i])); n > widths[i] {
				widths[i] = n
			}
		}
	}
	// Fit: total = columns + separators; the flex column gives way first.
	total := (cols - 1) * len(tableSeparator)
	for _, w := range widths {
		total += w
	}
	if total > width && flexCol >= 0 && flexCol < cols {
		over := total - width
		allowed := widths[flexCol] - over
		if allowed < minFlexibleColumnWidth {
			allowed = minFlexibleColumnWidth
		}
		widths[flexCol] = allowed
	}
	lines := make([]string, 0, len(rows)+1)
	lines = append(lines, formatRow(headers, widths))
	for _, row := range rows {
		lines = append(lines, formatRow(row, widths))
	}
	return lines
}

// formatRow pads/truncates each cell to the column width and joins them.
func formatRow(row []string, widths []int) string {
	cells := make([]string, len(widths))
	for i := range widths {
		cell := ""
		if i < len(row) {
			cell = row[i]
		}
		runes := []rune(cell)
		if len(runes) > widths[i] {
			if widths[i] <= 1 {
				cell = string(runes[:widths[i]])
			} else {
				cell = string(runes[:widths[i]-1]) + "…"
			}
		}
		pad := widths[i] - len([]rune(cell))
		cells[i] = cell + strings.Repeat(" ", max(pad, 0))
	}
	return strings.TrimRight(strings.Join(cells, tableSeparator), " ")
}

// outputWidth reads the terminal width from COLUMNS when available. The
// ioctl path needs a syscall dependency; COLUMNS covers t-shells and is
// what scripts set when they care, so it is the only source here.
func outputWidth() int {
	if raw := os.Getenv("COLUMNS"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			return n
		}
	}
	return defaultTableWidth
}
