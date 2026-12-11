package tui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/ojas/musicli/internal/player"
)

// Layout policy. The plan's reference grid (≥120 cols) is a 40/60 split with
// a one-column gutter; narrower terminals keep the sidebar readable by
// clamping its width instead of letting the Songs list collapse. Every number
// here is a named constant so the snapshot tests can reason about them.
const (
	panelGutterCols  = 1
	leftColPercent   = 40
	leftColMinWidth  = 28
	leftColMaxWidth  = 48
	songsColMinWidth = 16

	// Vertical budget: the key-hint bar and the status line sit under the grid.
	bottomBarLines = 2
	borderLines    = 2 // top + bottom of every panel box
	minInnerLines  = 1

	// Fixed panel heights in the left column; the Queue panel absorbs the rest
	// so it grows on tall terminals, exactly as in the plan's sketch.
	nowPlayingInner = 3
	playlistsInner  = 3

	defaultWidth  = 80
	defaultHeight = 24
)

// Colour roles. NO_COLOR swaps the whole palette for identity styles (and
// ASCII box characters), so these only ever apply when colour is allowed.
// The light set is darker-on-purpose: it is drawn against a light terminal
// background, so the roles keep their relative weight but sit lower in the
// 256-colour ramp (highlight 24 is a deep blue, accent 161 a deep pink).
const (
	colorAccent    = "212" // focused border + cursor marker (dark bg)
	colorBorder    = "240" // idle panel border (dark bg)
	colorText      = "252"
	colorDim       = "244" // key hint bar, secondary rows
	colorHighlight = "81"  // current track / selected row
	colorWarn      = "203" // sticky banner (session-expiry notices)

	colorAccentLight    = "161"
	colorBorderLight    = "244"
	colorTextLight      = "235"
	colorDimLight       = "242"
	colorHighlightLight = "24"
	colorWarnLight      = "160"
)

// Progress bar glyphs. All are single-cell so the bar's width arithmetic holds
// on every terminal.
const (
	barFilled = "━"
	barEmpty  = "─"
	barKnob   = "●"
	// minProgressBarWidth is the point where the time labels crowd the bar out;
	// below it the line degrades to times only.
	minProgressBarWidth = 4
)

// State icons for the Now Playing header (▶/⏸/■), from the plan's sketch.
const (
	iconPlaying = "▶"
	iconPaused  = "⏸"
	iconIdle    = "■"
)

// Songs row geometry: the duration column collapses first on narrow panels,
// then the artist column, so the title always keeps a usable width.
const (
	songCursorWidth          = 2
	songIndexMinWidth        = 2
	songArtistColWidth       = 19 // leading space + 18 cells of artist
	songDurationWidth        = 5  // "m:ss", or "h:mm:ss" truncated
	songDurationColWidth     = 6  // leading space + duration
	songRowMinWidthForDur    = 40
	songRowMinWidthForArtist = 30
	minTitleWidth            = 8
	queueRowMinWidthForDur   = 24
	helpBoxMaxWidth          = 72
	helpBoxInnerPad          = 2
	helpTitle                = " Help "
)

// boxChars are the six glyphs of a panel frame. NO_COLOR switches to ASCII so
// the output stays copy-paste safe in any terminal.
type boxChars struct{ tl, tr, bl, br, h, v string }

// palette groups every style the renderer applies. Keeping them in one struct
// is what makes NO_COLOR a single swap instead of a condition at each site.
type palette struct {
	noColor     bool
	border      lipgloss.Style
	borderFocus lipgloss.Style
	text        lipgloss.Style
	dim         lipgloss.Style
	highlight   lipgloss.Style
	warn        lipgloss.Style
}

// newPalette builds the style set for the terminal theme. "light" swaps in
// darker foregrounds that stay legible on light backgrounds; anything else
// ("dark", "") selects the default scheme for dark backgrounds.
func newPalette(noColor bool, theme string) palette {
	fg := func(c string) lipgloss.Style {
		return lipgloss.NewStyle().Foreground(lipgloss.Color(c))
	}
	if noColor {
		return palette{
			noColor:     true,
			border:      lipgloss.NewStyle(),
			borderFocus: lipgloss.NewStyle(),
			text:        lipgloss.NewStyle(),
			dim:         lipgloss.NewStyle(),
			highlight:   lipgloss.NewStyle(),
			warn:        lipgloss.NewStyle(),
		}
	}
	if theme == "light" {
		return palette{
			border:      fg(colorBorderLight),
			borderFocus: fg(colorAccentLight),
			text:        fg(colorTextLight),
			dim:         fg(colorDimLight),
			highlight:   fg(colorHighlightLight),
			warn:        fg(colorWarnLight),
		}
	}
	return palette{
		border:      fg(colorBorder),
		borderFocus: fg(colorAccent),
		text:        fg(colorText),
		dim:         fg(colorDim),
		highlight:   fg(colorHighlight),
		warn:        fg(colorWarn),
	}
}

func (p palette) chars() boxChars {
	if p.noColor {
		return boxChars{"+", "+", "+", "+", "-", "|"}
	}
	return boxChars{"┌", "┐", "└", "┘", "─", "│"}
}

// wrapBorder colours a border glyph or a whole frame line; focused panels get
// the accent so the current panel is unmistakable.
func (p palette) wrapBorder(s string, focused bool) string {
	if focused {
		return p.borderFocus.Render(s)
	}
	return p.border.Render(s)
}

// layout is the computed geometry for one render pass. View and the tests
// both read it, so the numbers can never disagree.
type layout struct {
	width, height            int
	leftW, rightW            int
	contentH                 int
	nowH, playlistsH, queueH int
	showPlaylists            bool
}

// computeLayout derives every panel box from the terminal size. It is a pure
// function so the snapshot tests can assert on it directly.
func computeLayout(w, h int) layout {
	l := layout{width: w, height: h}
	if w <= 0 || h <= 0 {
		return l
	}
	l.contentH = h - bottomBarLines
	if l.contentH < minInnerLines {
		l.contentH = minInnerLines
	}

	usable := w - panelGutterCols
	left := usable * leftColPercent / 100
	if left < leftColMinWidth {
		left = leftColMinWidth
	}
	if left > leftColMaxWidth {
		left = leftColMaxWidth
	}
	if left > usable-songsColMinWidth {
		left = usable - songsColMinWidth
	}
	if left < 4 {
		left = 4
	}
	l.leftW = left
	l.rightW = usable - left
	if l.rightW < 1 {
		l.rightW = 1
	}

	minBox := minInnerLines + borderLines
	nowH := nowPlayingInner + borderLines
	plH := playlistsInner + borderLines
	switch {
	case l.contentH >= nowH+plH+minBox:
		l.showPlaylists = true
		l.nowH, l.playlistsH, l.queueH = nowH, plH, l.contentH-nowH-plH
	case l.contentH >= nowH+minBox+minBox:
		// Short terminal: keep Now Playing intact, shrink Playlists, give the
		// Queue at least one row.
		l.showPlaylists = true
		l.nowH = nowH
		l.playlistsH = l.contentH - nowH - minBox
		l.queueH = minBox
	default:
		// Pathological height: drop Playlists entirely rather than render a
		// frame with no body.
		l.showPlaylists = false
		l.playlistsH = 0
		l.nowH = nowH
		if l.nowH > l.contentH-minBox {
			l.nowH = l.contentH - minBox
		}
		if l.nowH < minBox {
			l.nowH = minBox
		}
		l.queueH = l.contentH - l.nowH
		if l.queueH < minBox {
			l.queueH = minBox
		}
	}
	return l
}

// View renders the whole screen. It is pure: no I/O, no channel reads — the
// only inputs are model state and the window size.
func (m *Model) View() string {
	if m.width <= 0 || m.height <= 0 {
		return ""
	}
	l := computeLayout(m.width, m.height)

	if m.mode == modeHelp {
		// The overlay splices cells out of the base render, so the base must
		// be ANSI-free or the cut would leave an unterminated colour. Render
		// it with the plain palette, then restore for the help box itself.
		saved := m.pal
		m.pal = newPalette(true, "")
		base := strings.Join(m.renderScreen(l), "\n")
		m.pal = saved
		return m.overlayHelp(base, l)
	}
	return strings.Join(m.renderScreen(l), "\n")
}

// renderScreen builds the panel grid plus the two bottom bars.
func (m *Model) renderScreen(l layout) []string {
	left := padColumn(m.renderLeft(l), l.contentH, l.leftW)
	right := padColumn(m.renderSongs(l), l.contentH, l.rightW)
	gutter := repeat(" ", panelGutterCols)
	lines := make([]string, 0, l.contentH+bottomBarLines)
	for i := 0; i < l.contentH; i++ {
		lines = append(lines, left[i]+gutter+right[i])
	}
	lines = append(lines, m.hintsLine(), m.statusLine())
	if len(lines) > m.height {
		lines = lines[:m.height]
	}
	return lines
}

// padColumn normalises a column to exactly height lines of exactly width
// cells, so the two columns always align row-for-row.
func padColumn(col []string, height, width int) []string {
	out := make([]string, height)
	for i := 0; i < height; i++ {
		line := ""
		if i < len(col) {
			line = col[i]
		}
		out[i] = padRight(line, width)
	}
	return out
}

// renderLeft stacks Now Playing, Playlists and Queue into the sidebar.
func (m *Model) renderLeft(l layout) []string {
	lines := m.renderNowPlaying(l.leftW, l.nowH)
	if l.showPlaylists {
		lines = append(lines, m.renderPlaylists(l.leftW, l.playlistsH)...)
	}
	return append(lines, m.renderQueue(l.leftW, l.queueH)...)
}

// renderBox frames `inner` in a bordered panel titled on the top edge, matching
// the plan's reference art ("┌─ [1] Now Playing ─────┐"). It always returns
// exactly height lines of exactly width cells.
func (m *Model) renderBox(title string, inner []string, width, height int, focused bool) []string {
	if width <= 0 || height <= 0 {
		return nil
	}
	p, ch := m.pal, m.pal.chars()
	innerW := width - 2

	lines := make([]string, 0, height)
	lines = append(lines, p.boxTop(ch, title, width, focused))
	for i := 0; i < height-borderLines && i >= 0; i++ {
		txt := ""
		if i < len(inner) {
			txt = inner[i]
		}
		body := padRight(truncate(txt, innerW), innerW)
		lines = append(lines, p.wrapBorder(ch.v, focused)+body+p.wrapBorder(ch.v, focused))
	}
	if height >= borderLines {
		lines = append(lines, p.boxBottom(ch, width, focused))
	}
	return lines
}

// boxTop lays the panel title into the top border, as in the plan sketch.
func (p palette) boxTop(ch boxChars, title string, width int, focused bool) string {
	if width <= 3 {
		return p.wrapBorder(repeat(ch.h, width), focused)
	}
	t := " " + title + " "
	if maxTitle := width - 3; cellWidth(t) > maxTitle {
		t = truncate(t, maxTitle)
	}
	fill := width - 3 - cellWidth(t)
	line := ch.tl + ch.h + t + repeat(ch.h, fill) + ch.tr
	return p.wrapBorder(line, focused)
}

// boxBottom closes the frame; height-2 is the inner width so the corners
// line up with the top border.
func (p palette) boxBottom(ch boxChars, width int, focused bool) string {
	if width <= 1 {
		return p.wrapBorder(repeat(ch.h, width), focused)
	}
	return p.wrapBorder(ch.bl+repeat(ch.h, width-2)+ch.br, focused)
}

// --- Now Playing -----------------------------------------------------------

func (m *Model) renderNowPlaying(width, height int) []string {
	inner := m.nowPlayingLines(width - borderLines)
	return m.renderBox(fmt.Sprintf("[%d] Now Playing", panelNowPlaying), inner, width, height,
		m.focused == panelNowPlaying)
}

// nowPlayingLines returns the three fixed rows of the panel: track line,
// progress bar with times, and the volume/shuffle/repeat indicators.
func (m *Model) nowPlayingLines(innerW int) []string {
	snap := m.snapshot
	title := snap.Track.Title
	if title == "" {
		title = "nothing playing"
	}
	line1 := stateIcon(snap.State) + " " + appendNonEmpty(title, snap.Track.Artist, snap.Track.Album)
	line2 := m.progressLine(innerW)
	line3 := fmt.Sprintf("vol %d%%  shuffle %s  repeat %s",
		snap.Volume, onOff(m.shuffle()), m.repeat())
	return []string{
		truncate(line1, innerW),
		truncate(line2, innerW),
		truncate(line3, innerW),
	}
}

// progressLine composes "bar 1:12 / 3:42", dropping the bar (not the times)
// when the panel is too narrow for both.
func (m *Model) progressLine(innerW int) string {
	pos := m.displayPosition()
	times := fmt.Sprintf("%s / %s", fmtDuration(pos), fmtDuration(trackDuration(m.snapshot.Track)))
	barW := innerW - cellWidth(times) - 1
	if barW < minProgressBarWidth {
		return times
	}
	return renderBar(pos, trackDuration(m.snapshot.Track), barW) + " " + times
}

// displayPosition extrapolates the playhead from the last backend event so the
// bar keeps moving between mpv's updates instead of stepping once per event.
func (m *Model) displayPosition() float64 {
	snap := m.snapshot
	if snap.State != player.StatePlaying || m.lastTick.IsZero() {
		return snap.Position
	}
	pos := snap.Position + m.deps.Now().Sub(m.lastTick).Seconds()
	if d := trackDuration(snap.Track); d > 0 && pos > d {
		pos = d
	}
	if pos < 0 {
		pos = 0
	}
	return pos
}

// renderBar draws the progress bar with a knob at the playhead. The knob
// clamps into the last cell so a finished track still shows a full bar.
func renderBar(pos, dur float64, w int) string {
	if w <= 0 {
		return ""
	}
	filled := 0
	if dur > 0 {
		filled = clampInt(int(pos/dur*float64(w)), 0, w)
	}
	knob := filled
	if knob >= w {
		knob = w - 1
	}
	var b strings.Builder
	for i := 0; i < w; i++ {
		switch {
		case i == knob:
			b.WriteString(barKnob)
		case i < filled:
			b.WriteString(barFilled)
		default:
			b.WriteString(barEmpty)
		}
	}
	return b.String()
}

// --- Playlists -------------------------------------------------------------

func (m *Model) renderPlaylists(width, height int) []string {
	innerW := width - borderLines
	innerH := height - borderLines
	var inner []string
	switch {
	case m.playlists.loading:
		inner = []string{"loading…"}
	case m.playlists.err != nil:
		inner = []string{"error: " + m.playlists.err.Error()}
	case len(m.playlists.items) == 0:
		inner = []string{"no playlists"}
	default:
		inner = make([]string, 0, innerH)
		end := clampInt(m.playlists.scroll+innerH, 0, len(m.playlists.items))
		for i := m.playlists.scroll; i < end; i++ {
			prefix := "  "
			// The cursor glyph only marks the row while its panel owns focus,
			// which is how NO_COLOR users tell panels apart.
			if i == m.playlists.cursor && m.focused == panelPlaylists {
				prefix = "> "
			}
			inner = append(inner, prefix+truncate(m.playlists.items[i].Name, innerW-songCursorWidth))
		}
	}
	return m.renderBox(fmt.Sprintf("[%d] Playlists", panelPlaylists), inner, width, height,
		m.focused == panelPlaylists)
}

// --- Queue -----------------------------------------------------------------

func (m *Model) renderQueue(width, height int) []string {
	innerW := width - borderLines
	innerH := height - borderLines
	title := fmt.Sprintf("[%d] Queue (%d)", panelQueue, m.queueLen())

	rows := m.queueRows()
	inner := make([]string, 0, innerH)
	if len(rows) == 0 {
		inner = append(inner, "queue empty")
	} else {
		end := clampInt(m.queue.scroll+innerH, 0, len(rows))
		for i := m.queue.scroll; i < end; i++ {
			cursored := i == m.queue.cursor && m.focused == panelQueue
			inner = append(inner, queueRowLine(rows[i], i == 0, cursored, innerW))
		}
	}
	return m.renderBox(title, inner, width, height, m.focused == panelQueue)
}

// queueRowLine renders "▶ current · 3:42" style rows: column0 is the cursor,
// column 1 marks the current track.
func queueRowLine(t player.Track, isCurrent, isCursor bool, innerW int) string {
	col0, col1 := " ", " "
	if isCursor {
		col0 = ">"
	}
	if isCurrent {
		col1 = "▶"
	}
	durReserve := 0
	if innerW >= queueRowMinWidthForDur {
		durReserve = songDurationColWidth
	}
	titleW := innerW - 3 - durReserve
	if titleW < 1 {
		titleW = 1
	}
	row := col0 + col1 + " " + padRight(truncate(t.Title, titleW), titleW)
	if durReserve > 0 {
		row += padLeft(truncate(fmtDuration(t.DurationS), songDurationWidth), songDurationWidth+1)
	}
	return row
}

// --- Songs -----------------------------------------------------------------

func (m *Model) renderSongs(l layout) []string {
	width, height := l.rightW, l.contentH
	innerW, innerH := width-borderLines, height-borderLines

	var inner []string
	switch m.mode {
	case modeSearch:
		inner = m.searchLines(innerW, innerH)
	case modeFilter:
		inner = m.filterLines(innerW, innerH)
	default:
		inner = m.songsLines(innerW, innerH)
	}
	return m.renderBox(m.songsTitle(), inner, width, height, m.focused == panelSongs)
}

// songsTitle shows the panel number plus context: the source list in normal
// mode, the active filter name in filter mode, and the tab filter in search
// mode (the plan requires the search filter name in the header).
func (m *Model) songsTitle() string {
	switch m.mode {
	case modeSearch:
		return fmt.Sprintf("[%d] Search · %s", panelSongs, searchKindTabs[m.search.kindIdx].Label)
	case modeFilter:
		return fmt.Sprintf("[%d] Songs · filter", panelSongs)
	}
	title := fmt.Sprintf("[%d] Songs", panelSongs)
	if m.songs.source != "" {
		title += " · " + m.songs.source
	}
	return title
}

// songsLines is the normal-mode body: loading, error, empty and row states,
// in that order, so every list has the states the plan's quality bar demands.
func (m *Model) songsLines(innerW, innerH int) []string {
	switch {
	case m.songs.loading:
		return []string{"loading…"}
	case m.songs.err != nil:
		return []string{"error: " + m.songs.err.Error()}
	case len(m.songs.visible) == 0:
		if m.songs.filter != "" {
			return []string{fmt.Sprintf("no matches for %q", m.songs.filter)}
		}
		return []string{"no songs"}
	}
	return m.songRows(m.songs.visible, m.songs.cursor, m.songs.scroll, innerW, innerH)
}

// filterLines prepends the live filter prompt to the narrowed rows and shows
// the empty state when nothing matches.
func (m *Model) filterLines(innerW, innerH int) []string {
	prompt := truncate("filter> "+m.songs.filter, innerW)
	if len(m.songs.visible) == 0 {
		return []string{prompt, fmt.Sprintf("no matches for %q", m.songs.filter)}
	}
	rows := m.songRows(m.songs.visible, m.songs.cursor, m.songs.scroll, innerW, innerH-1)
	return append([]string{prompt}, rows...)
}

// searchLines is the search-mode body: the input line first, then a status
// line, then the results.
func (m *Model) searchLines(innerW, innerH int) []string {
	lines := []string{truncate("search> "+m.search.query+"_", innerW)}
	switch {
	case m.search.loading:
		lines = append(lines, "searching…")
	case m.search.err != nil:
		lines = append(lines, "error: "+m.search.err.Error())
	case strings.TrimSpace(m.search.query) == "":
		lines = append(lines, "type to search YouTube Music")
	case len(m.search.results) == 0:
		lines = append(lines, fmt.Sprintf("no results for %q", m.search.query))
	default:
		lines = append(lines, m.songRows(m.search.results, noCursor, 0, innerW, innerH-len(lines))...)
	}
	return lines
}

// songRows renders track rows with a cursor and a scroll window. The index
// column is sized once from the row count so 9→10 does not shift the columns.
func (m *Model) songRows(tracks []player.Track, cursor, scroll, innerW, innerH int) []string {
	idxW := songIndexMinWidth
	if n := len(fmt.Sprintf("%d", len(tracks))); n > idxW {
		idxW = n
	}
	rows := make([]string, 0, innerH)
	end := clampInt(scroll+innerH, 0, len(tracks))
	for i := scroll; i < end; i++ {
		// The cursor glyph only shows while the Songs panel owns focus, so the
		// focused panel is always the one with a visible ">".
		cursored := i == cursor && m.focused == panelSongs && cursor != noCursor
		rows = append(rows, songRowLine(tracks[i], i+1, idxW, cursored, innerW))
	}
	return rows
}

// songRowLine lays out "▶ 1  Title…  Artist…  3:42". Columns are dropped from
// the right (duration first, then artist) as the panel narrows, and the title
// is ellipsised on a grapheme boundary so CJK titles stay aligned.
func songRowLine(t player.Track, idx, idxW int, isCursor bool, innerW int) string {
	showDur := innerW >= songRowMinWidthForDur
	showArtist := innerW >= songRowMinWidthForArtist

	durReserve, artistReserve := 0, 0
	if showDur {
		durReserve = songDurationColWidth
	}
	if showArtist {
		artistReserve = songArtistColWidth
	}
	titleW := innerW - songCursorWidth - idxW - 1 - durReserve - artistReserve
	if titleW < minTitleWidth {
		artistReserve, showArtist = 0, false
		titleW = innerW - songCursorWidth - idxW - 1 - durReserve
	}
	if titleW < minTitleWidth {
		durReserve, showDur = 0, false
		titleW = innerW - songCursorWidth - idxW - 1
	}
	if titleW < 1 {
		titleW = 1
	}

	marker := "  "
	if isCursor {
		marker = "> "
	}
	row := marker + fmt.Sprintf("%*d", idxW, idx) + " " + padRight(truncate(t.Title, titleW), titleW)
	if showArtist {
		artistW := songArtistColWidth - 1
		row += " " + padRight(truncate(t.Artist, artistW), artistW)
	}
	if showDur {
		row += padLeft(truncate(fmtDuration(t.DurationS), songDurationWidth), songDurationWidth+1)
	}
	return row
}

// --- Bottom bars -----------------------------------------------------------

// hintsBarLine is the one-line key hint strip from the plan, dimmed so it
// reads as chrome rather than content.
func (m *Model) hintsLine() string {
	h := m.keys.hintsBar()
	if m.opts.Verbose {
		// Verbose mode earns its flag by showing live dispatch context.
		h += fmt.Sprintf(" · panel %d · mode %s", m.focused, m.mode)
	}
	return m.pal.dim.Render(truncate(h, m.width))
}

// statusLine carries transient messages ("queued 3 tracks") and sticky
// banners (session expiry). It is always rendered — as an empty line when
// idle — so the layout never shifts. While a banner is live it outranks the
// toast: the banner is the message that must not be missed.
func (m *Model) statusLine() string {
	switch {
	case m.banner != "":
		return m.pal.warn.Render(truncate(m.banner, m.width))
	case m.status != "":
		return m.pal.highlight.Render(truncate(m.status, m.width))
	}
	return ""
}

// --- Help overlay ----------------------------------------------------------

// overlayHelp centres the full keymap over the grid. The box is opaque and the
// base was rendered plain, so cell splicing cannot break an escape sequence.
func (m *Model) overlayHelp(base string, l layout) string {
	rows := m.keys.helpRows()
	keyW, descW := 0, 0
	for _, r := range rows {
		if w := cellWidth(r.keys); w > keyW {
			keyW = w
		}
		if w := cellWidth(r.desc); w > descW {
			descW = w
		}
	}
	boxW := helpBoxInnerPad + keyW + helpBoxInnerPad + descW + helpBoxInnerPad
	if max := l.width - 2; boxW > max {
		boxW = max
	}
	if boxW < 8 {
		boxW = 8
	}
	innerW := boxW - borderLines

	inner := make([]string, 0, len(rows))
	for _, r := range rows {
		row := repeat(" ", helpBoxInnerPad) + padRight(truncate(r.keys, keyW), keyW) +
			repeat(" ", helpBoxInnerPad) + truncate(r.desc, innerW-helpBoxInnerPad*2-keyW-helpBoxInnerPad)
		inner = append(inner, row)
	}
	boxH := len(inner) + borderLines
	if maxH := l.contentH; boxH > maxH {
		boxH = maxH
		inner = inner[:max(0, boxH-borderLines)]
	}
	box := m.renderBox(helpTitle, inner, boxW, boxH, true)

	y := (l.contentH - boxH) / 2
	if y < 0 {
		y = 0
	}
	x := (l.width - boxW) / 2
	if x < 0 {
		x = 0
	}

	lines := strings.Split(base, "\n")
	for i, bl := range box {
		row := y + i
		if row < 0 || row >= len(lines) {
			continue
		}
		lines[row] = sliceCells(lines[row], 0, x) + bl + sliceCells(lines[row], x+boxW, maxInt)
	}
	return strings.Join(lines, "\n")
}

// maxInt is the upper bound sliceCells uses to mean "to the end of the line".
const maxInt = int(^uint(0) >> 1)

func onOff(b bool) string {
	if b {
		return "on"
	}
	return "off"
}

// stateIcon maps player.State to the plan's ▶/⏸/■ glyphs.
func stateIcon(s player.State) string {
	switch s {
	case player.StatePlaying:
		return iconPlaying
	case player.StatePaused:
		return iconPaused
	default:
		return iconIdle
	}
}

// fmtDuration renders seconds as m:ss (or h:mm:ss), clamping negatives and
// NaN to a renderable zero so a bad backend value cannot corrupt a line.
func fmtDuration(sec float64) string {
	if sec < 0 || sec != sec {
		sec = 0
	}
	total := int(sec + 0.5)
	h, rem := total/3600, total%3600
	m, s := rem/60, rem%60
	if h > 0 {
		return fmt.Sprintf("%d:%02d:%02d", h, m, s)
	}
	return fmt.Sprintf("%d:%02d", m, s)
}
