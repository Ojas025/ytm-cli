package tui

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/key"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/ojas/musicli/internal/player"
	"github.com/ojas/musicli/internal/ytmusic"
)

// Panel indices. The plan numbers the focus keys0-3; these constants are the
// single source of truth for both the keymap and the focus model.
const (
	panelSongs      = 0
	panelNowPlaying = 1
	panelPlaylists  = 2
	panelQueue      = 3
	panelCount      = 4
)

// Timing and payload budgets, all named so the tests and the help text can
// quote them instead of restating literals.
const (
	// searchDebounce is the plan's 250 ms: fast enough to feel instant, slow
	// enough that a keystroke burst costs one request.
	searchDebounce = 250 * time.Millisecond
	// backendTimeout bounds every Library/queue call made from a tea.Cmd so a
	// hung network can never leak a goroutine behind the UI.
	backendTimeout = 10 * time.Second
	// statusTTL is how long a transient toast stays on the status line.
	statusTTL = 3 * time.Second
	// bannerTTL is how long a sticky banner (session-expiry notices) stays.
	// It outlives toasts because the user must have time to act on it —
	// a 3-second window to read "run auth login" is not a window at all.
	bannerTTL = 15 * time.Second

	seekStepSeconds = 5.0
	volumeStepPct   = 5
	volumeMaxPct    = 100

	librarySongsLimit     = 100
	libraryPlaylistsLimit = 50
	playlistFetchLimit    = 100
	searchLimit           = 20
	ratingLike            = "LIKE"

	// noCursor marks a row list that has no cursor (search results).
	noCursor = -1
)

// searchKindTabs is the tab order inside search mode. Label goes in the panel
// header; Kind is passed to ytmusic.SearchOptions unchanged.
var searchKindTabs = []struct {
	Label string
	Kind  string
}{
	{"Songs", "song"},
	{"Albums", "album"},
	{"Playlists", "playlist"},
}

// Playlist fetch actions: `enter` opens the playlist in the Songs panel,
// `a` enqueues it.
const (
	actionOpen  = "open"
	actionQueue = "queue"
)

// mode is the root interaction mode. Only one modal at a time keeps the key
// dispatcher a flat switch instead of a precedence puzzle.
type mode int

const (
	modeNormal mode = iota
	modeFilter
	modeSearch
	modeHelp
)

func (m mode) String() string {
	switch m {
	case modeFilter:
		return "filter"
	case modeSearch:
		return "search"
	case modeHelp:
		return "help"
	default:
		return "normal"
	}
}

// songsState is the Songs panel. `all` is the unfiltered row set (library,
// playlist or search); `visible` is what the local filter leaves behind.
type songsState struct {
	all     []player.Track
	visible []player.Track
	source  string
	filter  string
	cursor  int
	scroll  int
	loading bool
	err     error
}

// listState is a single-cursor list panel (Playlists today, any shelf later).
type listState struct {
	items   []ytmusic.Item
	cursor  int
	scroll  int
	loading bool
	err     error
}

// queueState holds only the cursor/scroll: queue rows are re-read from
// QueueView.Snapshot on every render so auto-advance that happens outside the
// TUI still shows up.
type queueState struct {
	cursor int
	scroll int
}

// searchState is the `s` mode. seq is a generation counter: each keystroke
// bumps it, and a response carrying an older seq is dropped as stale.
type searchState struct {
	query   string
	kindIdx int
	results []player.Track
	loading bool
	err     error
	seq     int
}

// Model is the root Bubble Tea model: panel focus, mode, per-panel cursors and
// the cached playback snapshot.
type Model struct {
	deps Deps
	keys keymap
	opts Options
	pal  palette

	width, height int
	focused       int
	mode          mode

	songs     songsState
	playlists listState
	queue     queueState
	search    searchState

	snapshot player.Snapshot
	// lastTick is when the snapshot was refreshed; the progress bar
	// extrapolates from it between backend events.
	lastTick time.Time
	// localShuffle/localRepeat mirror queue settings for backends that do not
	// implement QueueSettings, so the indicators never go blank.
	localShuffle bool
	localRepeat  string

	status    string
	statusSeq int

	// banner is the sticky status message (I4): background-service notices
	// such as session expiry render here with bannerTTL instead of the 3s
	// toast window, and outrank m.status while set.
	banner    string
	bannerSeq int
}

// newModel wires a model around the supplied backends. Deps.Now is defaulted
// so callers may leave it nil. It fails when opts.Keybinds names an unknown
// action, so a config typo surfaces as an error instead of a dead key.
func newModel(deps Deps, opts Options) (*Model, error) {
	if deps.Now == nil {
		deps.Now = time.Now
	}
	keys, err := newKeymap().withOverrides(opts.Keybinds)
	if err != nil {
		return nil, err
	}
	m := &Model{
		deps:        deps,
		keys:        keys,
		opts:        opts,
		pal:         newPalette(opts.NoColor, opts.Theme),
		width:       defaultWidth,
		height:      defaultHeight,
		focused:     panelSongs,
		songs:       songsState{loading: true, source: "library"},
		playlists:   listState{loading: true},
		localRepeat: "off",
	}
	m.refreshSnapshot()
	if qs := m.queueSettings(); qs != nil {
		m.localShuffle = qs.Shuffle()
		m.localRepeat = qs.Repeat()
	}
	return m, nil
}

// Init starts the event/notice subscriptions and the two initial loads;
// everything that touches the network or a backend runs as a tea.Cmd.
func (m *Model) Init() tea.Cmd {
	return tea.Batch(m.waitForEvent(), m.waitNotice(), m.loadPlaylists(), m.loadLibrarySongs())
}

// --- messages --------------------------------------------------------------

type (
	playbackEventMsg   struct{ ev player.Event }
	playbackClosedMsg  struct{}
	noticeMsg          struct{ text string }
	statusExpireMsg    struct{ seq int }
	bannerExpireMsg    struct{ seq int }
	playlistsLoadedMsg struct {
		items []ytmusic.Item
		err   error
	}
	songsLoadedMsg struct {
		tracks []player.Track
		source string
		err    error
	}
	playlistFetchedMsg struct {
		name   string
		tracks []player.Track
		queued int
		action string
		err    error
	}
	searchDebounceMsg struct{ seq int }
	searchResultMsg   struct {
		seq    int
		tracks []player.Track
		err    error
	}
	opResultMsg struct {
		op      string
		success string
		err     error
	}
)

// waitForEvent is the classic Bubble Tea subscription loop: it blocks on the
// playback channel and Update re-arms it, which guarantees the single consumer
// that player.Events documents.
func (m *Model) waitForEvent() tea.Cmd {
	if m.deps.Playback == nil {
		return nil
	}
	ch := m.deps.Playback.Events()
	return func() tea.Msg {
		ev, ok := <-ch
		if !ok {
			return playbackClosedMsg{}
		}
		return playbackEventMsg{ev: ev}
	}
}

// waitNotice is the twin subscription for background-service messages: it
// blocks on the notices channel and Update re-arms it, so the rotation
// loop's expiry signal reaches the status line without the TUI ever
// polling auth (and without auth code touching Bubble Tea).
func (m *Model) waitNotice() tea.Cmd {
	if m.deps.Notices == nil {
		return nil
	}
	ch := m.deps.Notices
	return func() tea.Msg {
		text, ok := <-ch
		if !ok {
			return nil
		}
		return noticeMsg{text: text}
	}
}

// Update is the single state transition point. No method it calls performs I/O:
// side effects are always wrapped in a returned tea.Cmd.
func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmds []tea.Cmd
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height

	case tea.KeyMsg:
		return m.handleKey(msg)

	case playbackEventMsg:
		m.refreshSnapshot()
		if msg.ev.Kind == player.EventError && msg.ev.Err != nil {
			cmds = append(cmds, m.toast("playback error: "+msg.ev.Err.Error()))
		}
		cmds = append(cmds, m.waitForEvent())

	case playbackClosedMsg:
		cmds = append(cmds, m.toast("playback event stream closed"))

	case noticeMsg:
		// Notices are the important channel (session expiry, control-socket
		// takeover) — they get the sticky banner, not the 3s toast.
		if msg.text != "" {
			cmds = append(cmds, m.setBanner(msg.text))
		}
		cmds = append(cmds, m.waitNotice())

	case statusExpireMsg:
		if msg.seq == m.statusSeq {
			m.status = ""
		}

	case bannerExpireMsg:
		if msg.seq == m.bannerSeq {
			m.banner = ""
		}

	case playlistsLoadedMsg:
		m.playlists.loading = false
		if msg.err != nil {
			m.playlists.err = msg.err
			cmds = append(cmds, m.toast("playlists failed: "+msg.err.Error()))
		} else {
			m.playlists.err = nil
			m.playlists.items = msg.items
			m.playlists.cursor = 0
			m.playlists.scroll = 0
		}

	case songsLoadedMsg:
		if msg.err != nil {
			m.songs.loading = false
			m.songs.err = msg.err
			cmds = append(cmds, m.toast("songs failed: "+msg.err.Error()))
		} else {
			m.setSongs(msg.tracks, msg.source)
		}

	case playlistFetchedMsg:
		if msg.err != nil {
			cmds = append(cmds, m.toast(fmt.Sprintf("%s failed: %v", msg.action, msg.err)))
			break
		}
		if msg.action == actionQueue {
			cmds = append(cmds, m.toast(fmt.Sprintf("queued %d tracks from %s", msg.queued, msg.name)))
			break
		}
		m.setSongs(msg.tracks, msg.name)
		cmds = append(cmds, m.toast(fmt.Sprintf("loaded %d tracks from %s", len(msg.tracks), msg.name)))

	case searchDebounceMsg:
		// A newer keystroke already superseded this tick.
		if msg.seq != m.search.seq {
			break
		}
		if strings.TrimSpace(m.search.query) == "" {
			m.search.results, m.search.loading, m.search.err = nil, false, nil
			break
		}
		m.search.loading = true
		m.search.err = nil
		cmds = append(cmds, m.runSearch())

	case searchResultMsg:
		if msg.seq != m.search.seq {
			break // stale response for an older query
		}
		m.search.loading = false
		if msg.err != nil {
			m.search.err = msg.err
			m.search.results = nil
			break
		}
		m.search.err = nil
		m.search.results = msg.tracks

	case opResultMsg:
		switch {
		case msg.err != nil:
			cmds = append(cmds, m.toast(fmt.Sprintf("%s failed: %v", msg.op, msg.err)))
		case msg.success != "":
			cmds = append(cmds, m.toast(msg.success))
		}
	}
	return m, tea.Batch(cmds...)
}

// refreshSnapshot re-reads the backend and stamps the extrapolation clock.
func (m *Model) refreshSnapshot() {
	if m.deps.Playback == nil {
		return
	}
	m.snapshot = m.deps.Playback.Snapshot()
	m.lastTick = m.deps.Now()
}

// toast posts a transient status line and schedules its expiry. The sequence
// number stops an older tick from clearing a newer message.
func (m *Model) toast(text string) tea.Cmd {
	m.statusSeq++
	seq := m.statusSeq
	m.status = text
	return tea.Tick(statusTTL, func(time.Time) tea.Msg {
		return statusExpireMsg{seq: seq}
	})
}

// setBanner posts a sticky status message that outlives ordinary toasts.
// The sequence number stops an older tick from clearing a newer banner,
// exactly as toast/statusExpireMsg do for the transient line.
func (m *Model) setBanner(text string) tea.Cmd {
	m.bannerSeq++
	seq := m.bannerSeq
	m.banner = text
	return tea.Tick(bannerTTL, func(time.Time) tea.Msg {
		return bannerExpireMsg{seq: seq}
	})
}

// --- key handling ----------------------------------------------------------

func (m *Model) handleKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if msg.String() == "ctrl+c" {
		return m, tea.Quit
	}
	switch m.mode {
	case modeHelp:
		return m.handleHelpKey(msg)
	case modeFilter:
		return m.handleFilterKey(msg)
	case modeSearch:
		return m.handleSearchKey(msg)
	}
	return m.handleNormalKey(msg)
}

// handleHelpKey: ? or esc closes the overlay, q still quits from anywhere in
// normal-ish contexts so the user is never trapped behind help.
func (m *Model) handleHelpKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch {
	case key.Matches(msg, m.keys.help), key.Matches(msg, m.keys.back):
		m.mode = modeNormal
	case key.Matches(msg, m.keys.quit):
		return m, tea.Quit
	}
	return m, nil
}

// handleNormalKey dispatches the plan's full keymap. Order matters: modal
// entries (quit/help/search/filter) are checked before focus keys so `q` never
// quits while the user is reaching for something else.
func (m *Model) handleNormalKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	k := &m.keys
	switch {
	case key.Matches(msg, k.quit):
		return m, tea.Quit
	case key.Matches(msg, k.help):
		m.mode = modeHelp
		return m, nil
	case key.Matches(msg, k.search):
		m.mode = modeSearch
		m.focused = panelSongs
		return m, nil
	case key.Matches(msg, k.filter):
		m.mode = modeFilter
		m.focused = panelSongs
		return m, nil
	case key.Matches(msg, k.back):
		if m.songs.filter != "" {
			m.songs.filter = ""
			m.recomputeSongs()
			return m, m.toast("filter cleared")
		}
		return m, nil

	case key.Matches(msg, k.focusSongs):
		m.focused = panelSongs
	case key.Matches(msg, k.focusNow):
		m.focused = panelNowPlaying
	case key.Matches(msg, k.focusPlaylists):
		m.focused = panelPlaylists
	case key.Matches(msg, k.focusQueue):
		m.focused = panelQueue
	case key.Matches(msg, k.nextPanel):
		m.focused = (m.focused + 1) % panelCount
	case key.Matches(msg, k.prevPanel):
		m.focused = (m.focused + panelCount - 1) % panelCount

	case key.Matches(msg, k.up):
		m.moveCursor(-1)
	case key.Matches(msg, k.down):
		m.moveCursor(1)

	case key.Matches(msg, k.play):
		return m, m.playSelected()
	case key.Matches(msg, k.queue):
		return m, m.queueSelected(false)
	case key.Matches(msg, k.playNext):
		return m, m.queueSelected(true)
	case key.Matches(msg, k.remove):
		return m, m.removeSelected()
	case key.Matches(msg, k.like):
		return m, m.likeSelected()

	case key.Matches(msg, k.toggle):
		return m, m.togglePlayback()
	case key.Matches(msg, k.nextTrack):
		return m, m.advanceTrack(1)
	case key.Matches(msg, k.prevTrack):
		return m, m.advanceTrack(-1)
	case key.Matches(msg, k.seekFwd):
		return m, m.seekBy(seekStepSeconds)
	case key.Matches(msg, k.seekBack):
		return m, m.seekBy(-seekStepSeconds)
	case key.Matches(msg, k.volUp):
		return m, m.volumeBy(volumeStepPct)
	case key.Matches(msg, k.volDown):
		return m, m.volumeBy(-volumeStepPct)
	case key.Matches(msg, k.shuffle):
		return m, m.toggleShuffle()
	case key.Matches(msg, k.repeat):
		return m, m.cycleRepeat()
	}
	return m, nil
}

// handleFilterKey: `/` mode edits the local filter over the current Songs
// rows. It is pure local matching, so the rows narrow inline in Update.
func (m *Model) handleFilterKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch {
	case key.Matches(msg, m.keys.back), key.Matches(msg, m.keys.play):
		m.mode = modeNormal
		return m, nil
	case msg.String() == "ctrl+u":
		m.songs.filter = ""
		m.recomputeSongs()
		return m, nil
	case msg.Type == tea.KeyBackspace:
		if r := []rune(m.songs.filter); len(r) > 0 {
			m.songs.filter = string(r[:len(r)-1])
		}
		m.recomputeSongs()
		return m, nil
	case msg.Type == tea.KeyRunes, msg.Type == tea.KeySpace:
		m.songs.filter += filterKeyText(msg)
		m.recomputeSongs()
		return m, nil
	}
	// j/k and friends are deliberately swallowed: while the filter line is
	// focused every printable key is text, not a command.
	return m, nil
}

// handleSearchKey drives `s` mode: input, debounce, tab filter cycling, esc.
func (m *Model) handleSearchKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	k := &m.keys
	switch {
	case key.Matches(msg, k.back), key.Matches(msg, k.play):
		return m, m.exitSearch()
	case key.Matches(msg, k.nextPanel):
		m.search.kindIdx = (m.search.kindIdx + 1) % len(searchKindTabs)
		return m, m.searchNow()
	case msg.String() == "ctrl+u":
		m.search.query = ""
		return m, m.scheduleSearch()
	case msg.Type == tea.KeyBackspace:
		if r := []rune(m.search.query); len(r) > 0 {
			m.search.query = string(r[:len(r)-1])
		}
		return m, m.scheduleSearch()
	case msg.Type == tea.KeyRunes, msg.Type == tea.KeySpace:
		m.search.query += filterKeyText(msg)
		return m, m.scheduleSearch()
	}
	return m, nil
}

// filterKeyText extracts the printable text of a key event. IMEs may deliver
// several runes at once, so the whole slice is appended, not just Runes[0].
func filterKeyText(msg tea.KeyMsg) string {
	if msg.Type == tea.KeySpace {
		return " "
	}
	return string(msg.Runes)
}

// --- focus and cursors -----------------------------------------------------

// moveCursor nudges the focused panel's cursor and keeps it inside the scroll
// window. Panels without a cursor (Now Playing) ignore it.
func (m *Model) moveCursor(delta int) {
	l := computeLayout(m.width, m.height)
	// The Songs panel spends one row on the filter/search prompt line when a
	// modal input owns it, so its window shrinks to match.
	songsH := l.contentH - borderLines
	if m.mode == modeFilter || m.mode == modeSearch {
		songsH--
	}
	switch m.focused {
	case panelSongs:
		m.songs.cursor = clampInt(m.songs.cursor+delta, 0, len(m.songs.visible)-1)
		m.songs.scroll = keepVisible(m.songs.cursor, m.songs.scroll, songsH)
	case panelPlaylists:
		m.playlists.cursor = clampInt(m.playlists.cursor+delta, 0, len(m.playlists.items)-1)
		m.playlists.scroll = keepVisible(m.playlists.cursor, m.playlists.scroll, l.playlistsH-borderLines)
	case panelQueue:
		rows := len(m.queueRows())
		m.queue.cursor = clampInt(m.queue.cursor+delta, 0, rows-1)
		m.queue.scroll = keepVisible(m.queue.cursor, m.queue.scroll, l.queueH-borderLines)
	}
}

// keepVisible returns the scroll offset that keeps cursor inside a window of
// `height` rows.
func keepVisible(cursor, scroll, height int) int {
	if height <= 0 {
		return 0
	}
	if cursor < scroll {
		return cursor
	}
	if cursor >= scroll+height {
		return cursor - height + 1
	}
	if scroll < 0 {
		return 0
	}
	return scroll
}

// --- playback commands -----------------------------------------------------

// op runs a side effect off the update loop and reports success or failure as
// a toast; `success` is empty for silent successes (volume, seek).
func (m *Model) op(op, success string, fn func() error) tea.Cmd {
	return func() tea.Msg {
		return opResultMsg{op: op, success: success, err: fn()}
	}
}

func (m *Model) togglePlayback() tea.Cmd {
	if m.deps.Playback == nil {
		return m.toast("playback not connected")
	}
	pb := m.deps.Playback
	return m.op("toggle", "", pb.Toggle)
}

// seekBy moves the playhead. The displayed position updates optimistically so
// the bar reacts instantly; the next backend event confirms it.
func (m *Model) seekBy(delta float64) tea.Cmd {
	if m.deps.Playback == nil {
		return m.toast("playback not connected")
	}
	pb := m.deps.Playback
	m.snapshot.Position = clampFloat(m.snapshot.Position+delta, 0, trackDuration(m.snapshot.Track))
	return m.op("seek", "", func() error { return pb.SeekBy(delta) })
}

// volumeBy adjusts volume 0-100, optimistically like seekBy.
func (m *Model) volumeBy(delta int) tea.Cmd {
	if m.deps.Playback == nil {
		return m.toast("playback not connected")
	}
	pb := m.deps.Playback
	m.snapshot.Volume = clampInt(m.snapshot.Volume+delta, 0, volumeMaxPct)
	vol := m.snapshot.Volume
	return m.op("volume", "", func() error { return pb.SetVolume(vol) })
}

// advanceTrack moves the queue cursor then loads the new current track. The
// queue methods are pure state (see QueueEditor), so this is the only place a
// track change reaches playback from `n`/`p`.
func (m *Model) advanceTrack(delta int) tea.Cmd {
	if m.deps.Queue == nil {
		return m.toast("queue not connected")
	}
	qe, ok := m.deps.Queue.(QueueEditor)
	if !ok {
		return m.toast("queue control not supported yet")
	}
	move := qe.Next
	op := "next"
	if delta < 0 {
		move, op = qe.Prev, "previous"
	}
	qv := m.deps.Queue
	return m.op(op, "", func() error {
		if err := move(); err != nil {
			return err
		}
		tracks := qv.Snapshot()
		idx := qv.CurrentIndex()
		if idx < 0 || idx >= len(tracks) {
			return errQueueEmpty
		}
		if err := m.loadTrack(tracks[idx]); err != nil {
			return err
		}
		// Report the title the move landed on for the status line.
		return nil
	})
}

// loadTrack pushes a track into the backend through the optional Loader
// capability; a state-only backend reports "not supported" instead of
// panicking.
func (m *Model) loadTrack(t player.Track) error {
	ld, ok := m.deps.Playback.(Loader)
	if !ok {
		return errUnsupported
	}
	ctx, cancel := context.WithTimeout(context.Background(), backendTimeout)
	defer cancel()
	return ld.Load(ctx, t)
}

// --- panel commands --------------------------------------------------------

// playSelected implements `enter`: Songs replaces the queue with the visible
// list context and loads the highlighted track; Queue jumps to the highlighted
// row; Playlists opens the playlist; Now Playing toggles.
func (m *Model) playSelected() tea.Cmd {
	switch m.focused {
	case panelSongs:
		rows := m.songs.visible
		if len(rows) == 0 {
			return m.toast("no tracks to play")
		}
		idx := clampInt(m.songs.cursor, 0, len(rows)-1)
		track := rows[idx]
		q := m.deps.Queue
		return m.op("play", fmt.Sprintf("playing %q", track.Title), func() error {
			if qe, ok := q.(QueueEditor); ok {
				if err := qe.SetContext(rows, idx); err != nil {
					return err
				}
			}
			return m.loadTrack(track)
		})

	case panelQueue:
		rows := m.queueRows()
		if len(rows) == 0 {
			return m.toast("queue is empty")
		}
		idx := clampInt(m.queue.cursor, 0, len(rows)-1)
		track := rows[idx]
		abs := m.deps.Queue.CurrentIndex() + idx
		qe, ok := m.deps.Queue.(QueueEditor)
		if !ok {
			return m.toast("queue control not supported yet")
		}
		return m.op("play", fmt.Sprintf("playing %q", track.Title), func() error {
			if err := qe.PlayAt(abs); err != nil {
				return err
			}
			return m.loadTrack(track)
		})

	case panelPlaylists:
		return m.fetchPlaylist(actionOpen)

	case panelNowPlaying:
		return m.togglePlayback()
	}
	return nil
}

// queueSelected implements `a` (enqueue list) and `A` (play next). From the
// Playlists panel it has to fetch the playlist first, which happens inside one
// cmd so ordering stays deterministic.
func (m *Model) queueSelected(next bool) tea.Cmd {
	if m.deps.Queue == nil {
		return m.toast("queue not connected")
	}
	qe, ok := m.deps.Queue.(QueueEditor)
	if !ok {
		return m.toast("queue control not supported yet")
	}

	switch m.focused {
	case panelPlaylists:
		// A playlist has to be fetched before it can be queued; both `a` and
		// `A` enqueue it (play-next of a whole list would need an insert-at-
		// front batch, which QueueEditor does not expose yet).
		return m.fetchPlaylist(actionQueue)

	case panelQueue:
		return m.toast("already in the queue")

	default:
		track, ok := m.selectedTrack()
		if !ok {
			return m.toast("nothing to queue")
		}
		if next {
			return m.op("queue next", fmt.Sprintf("play next: %q", track.Title), func() error {
				return qe.PlayNext(track)
			})
		}
		return m.op("queue", fmt.Sprintf("queued %q", track.Title), func() error {
			return qe.Enqueue(track)
		})
	}
}

// removeSelected implements `d`: only meaningful on the Queue panel, where the
// cursor addresses a real queue index.
func (m *Model) removeSelected() tea.Cmd {
	if m.focused != panelQueue {
		return m.toast("focus the Queue to remove a track")
	}
	if m.deps.Queue == nil {
		return m.toast("queue not connected")
	}
	qe, ok := m.deps.Queue.(QueueEditor)
	if !ok {
		return m.toast("queue control not supported yet")
	}
	rows := m.queueRows()
	if len(rows) == 0 {
		return m.toast("queue is empty")
	}
	idx := clampInt(m.queue.cursor, 0, len(rows)-1)
	abs := m.deps.Queue.CurrentIndex() + idx
	title := rows[idx].Title
	return m.op("remove", fmt.Sprintf("removed %q", title), func() error {
		return qe.Remove(abs)
	})
}

// likeSelected implements `L`. Rate lives on the optional Rater extension, so
// a backend without it gets the plan's "not supported yet" toast.
func (m *Model) likeSelected() tea.Cmd {
	track, ok := m.selectedTrack()
	if !ok {
		return m.toast("nothing to like")
	}
	rater, ok := m.deps.Library.(Rater)
	if !ok {
		return m.toast("not supported yet")
	}
	title := track.Title
	videoID := track.VideoID
	return m.op("like", fmt.Sprintf("liked %q", title), func() error {
		ctx, cancel := context.WithTimeout(context.Background(), backendTimeout)
		defer cancel()
		return rater.Rate(ctx, videoID, ratingLike)
	})
}

// selectedTrack resolves the row the cursor addresses for Songs, Queue and Now
// Playing; playlist panels have no track to act on.
func (m *Model) selectedTrack() (player.Track, bool) {
	switch m.focused {
	case panelSongs:
		rows := m.songs.visible
		if len(rows) == 0 {
			return player.Track{}, false
		}
		return rows[clampInt(m.songs.cursor, 0, len(rows)-1)], true
	case panelQueue:
		rows := m.queueRows()
		if len(rows) == 0 {
			return player.Track{}, false
		}
		return rows[clampInt(m.queue.cursor, 0, len(rows)-1)], true
	case panelNowPlaying:
		if m.snapshot.Track.Title == "" {
			return player.Track{}, false
		}
		return m.snapshot.Track, true
	}
	return player.Track{}, false
}

// fetchPlaylist loads a playlist from the Library inside one cmd; `action`
// decides whether the result opens in the Songs panel or lands in the queue.
func (m *Model) fetchPlaylist(action string) tea.Cmd {
	if m.deps.Library == nil {
		return m.toast("library not connected")
	}
	if len(m.playlists.items) == 0 {
		return m.toast("no playlist selected")
	}
	item := m.playlists.items[clampInt(m.playlists.cursor, 0, len(m.playlists.items)-1)]
	id := item.PlaylistID
	if id == "" {
		id = item.ID
	}
	name := item.Name
	lib := m.deps.Library
	qe, hasQueue := m.deps.Queue.(QueueEditor)

	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), backendTimeout)
		defer cancel()
		_, items, err := lib.Playlist(ctx, id, playlistFetchLimit)
		if err != nil {
			return playlistFetchedMsg{action: action, name: name, err: err}
		}
		tracks := itemsToTracks(items)
		if action == actionQueue {
			if !hasQueue {
				return playlistFetchedMsg{action: action, name: name, err: errUnsupported}
			}
			if err := qe.Enqueue(tracks...); err != nil {
				return playlistFetchedMsg{action: action, name: name, err: err}
			}
			return playlistFetchedMsg{action: action, name: name, tracks: tracks, queued: len(tracks)}
		}
		return playlistFetchedMsg{action: action, name: name, tracks: tracks}
	}
}

// --- shuffle / repeat ------------------------------------------------------

// toggleShuffle and cycleRepeat flip the local mirror (the fallback the
// indicators use when a backend has no QueueSettings) and push the change to
// the queue. The success toast travels through opResultMsg like every other
// command, so there is exactly one async path for status messages.
func (m *Model) toggleShuffle() tea.Cmd {
	m.localShuffle = !m.localShuffle
	label := "shuffle " + onOff(m.localShuffle)
	if qs := m.queueSettings(); qs != nil {
		return m.op("shuffle", label, qs.ToggleShuffle)
	}
	return m.toast(label)
}

func (m *Model) cycleRepeat() tea.Cmd {
	m.localRepeat = nextRepeat(m.localRepeat)
	label := "repeat " + m.localRepeat
	if qs := m.queueSettings(); qs != nil {
		return m.op("repeat", label, qs.CycleRepeat)
	}
	return m.toast(label)
}

// nextRepeat walks off → all → one → off, the order the plan documents.
func nextRepeat(r string) string {
	switch r {
	case "off":
		return "all"
	case "all":
		return "one"
	default:
		return "off"
	}
}

// queueSettings returns the optional settings capability, or nil.
func (m *Model) queueSettings() QueueSettings {
	qs, _ := m.deps.Queue.(QueueSettings)
	return qs
}

// shuffle/repeat read the queue's live state when available so the indicators
// reflect reality rather than a stale mirror.
func (m *Model) shuffle() bool {
	if qs := m.queueSettings(); qs != nil {
		return qs.Shuffle()
	}
	return m.localShuffle
}

func (m *Model) repeat() string {
	if qs := m.queueSettings(); qs != nil {
		return qs.Repeat()
	}
	return m.localRepeat
}

// --- queue helpers ---------------------------------------------------------

// queueRows returns the queue from the current track onward — the window the
// Queue panel shows, with index 0 being the current track.
func (m *Model) queueRows() []player.Track {
	if m.deps.Queue == nil {
		return nil
	}
	tracks := m.deps.Queue.Snapshot()
	cur := m.deps.Queue.CurrentIndex()
	if cur < 0 || cur > len(tracks) {
		cur = 0
	}
	return tracks[cur:]
}

func (m *Model) queueLen() int {
	if m.deps.Queue == nil {
		return 0
	}
	return m.deps.Queue.Len()
}

// --- search ----------------------------------------------------------------

// scheduleSearch arms the 250 ms debounce. seq increments per keystroke so a
// slow response for an old query is discarded in the Update handler.
func (m *Model) scheduleSearch() tea.Cmd {
	m.search.seq++
	seq := m.search.seq
	return tea.Tick(searchDebounce, func(time.Time) tea.Msg {
		return searchDebounceMsg{seq: seq}
	})
}

// searchNow fires immediately (used when the tab filter changes), skipping the
// debounce because the query itself did not change.
func (m *Model) searchNow() tea.Cmd {
	m.search.seq++
	if strings.TrimSpace(m.search.query) == "" {
		m.search.loading, m.search.err = false, nil
		return nil
	}
	m.search.loading = true
	m.search.err = nil
	return m.runSearch()
}

// runSearch is the only place the TUI touches the network — inside a Cmd, with
// a bounded context.
func (m *Model) runSearch() tea.Cmd {
	lib := m.deps.Library
	query := m.search.query
	kind := searchKindTabs[m.search.kindIdx].Kind
	seq := m.search.seq
	if lib == nil {
		return func() tea.Msg {
			return searchResultMsg{seq: seq, err: errors.New("library not connected")}
		}
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), backendTimeout)
		defer cancel()
		res, err := lib.Search(ctx, query, ytmusic.SearchOptions{Kind: kind, Limit: searchLimit})
		if err != nil {
			return searchResultMsg{seq: seq, err: err}
		}
		return searchResultMsg{seq: seq, tracks: itemsToTracks(res.Items)}
	}
}

// exitSearch promotes the results into the Songs panel so what was just found
// can be played or queued, then returns to normal mode.
func (m *Model) exitSearch() tea.Cmd {
	m.mode = modeNormal
	m.focused = panelSongs
	q := strings.TrimSpace(m.search.query)
	switch {
	case q == "":
		return nil
	case len(m.search.results) == 0:
		return m.toast(fmt.Sprintf("no results for %q", q))
	}
	count := len(m.search.results)
	m.setSongs(m.search.results, "search: "+q)
	return m.toast(fmt.Sprintf("%d results for %q", count, q))
}

// --- songs rows ------------------------------------------------------------

// setSongs replaces the row set, invalidating the filter and cursors that
// pointed into the old one.
func (m *Model) setSongs(tracks []player.Track, source string) {
	m.songs.all = tracks
	m.songs.source = source
	m.songs.loading = false
	m.songs.err = nil
	m.songs.filter = ""
	m.songs.cursor = 0
	m.songs.scroll = 0
	m.recomputeSongs()
}

// recomputeSongs applies the local filter. It is pure over model state, so it
// runs inline in Update — no tea.Cmd, no goroutine.
func (m *Model) recomputeSongs() {
	m.songs.visible = filterTracks(m.songs.all, m.songs.filter)
	m.songs.cursor = clampInt(m.songs.cursor, 0, len(m.songs.visible)-1)
	m.songs.scroll = clampInt(m.songs.scroll, 0, len(m.songs.visible)-1)
}

// filterTracks narrows rows with a case-insensitive fuzzy match: the needle
// must appear as an ordered subsequence of "title artist album". Every plain
// substring is also a subsequence, so this covers the plan's "fuzzy substring"
// requirement while tolerating gaps ("foxgtv" still finds "The Foxgloves").
func filterTracks(tracks []player.Track, needle string) []player.Track {
	n := strings.ToLower(strings.TrimSpace(needle))
	if n == "" {
		return tracks
	}
	out := make([]player.Track, 0, len(tracks))
	for _, t := range tracks {
		if fuzzyContains(strings.ToLower(t.Title+" "+t.Artist+" "+t.Album), n) {
			out = append(out, t)
		}
	}
	return out
}

// fuzzyContains reports whether needle is an ordered subsequence of hay. Both
// strings must already be lowercased; comparing runes (not bytes) keeps CJK
// needles working.
func fuzzyContains(hay, needle string) bool {
	if needle == "" {
		return true
	}
	nr := []rune(needle)
	i := 0
	for _, r := range hay {
		if r == nr[i] {
			i++
			if i == len(nr) {
				return true
			}
		}
	}
	return false
}

// --- loaders ---------------------------------------------------------------

func (m *Model) loadPlaylists() tea.Cmd {
	if m.deps.Library == nil {
		return func() tea.Msg {
			return playlistsLoadedMsg{err: errors.New("library not connected")}
		}
	}
	lib := m.deps.Library
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), backendTimeout)
		defer cancel()
		items, err := lib.LibraryPlaylists(ctx, libraryPlaylistsLimit, "")
		return playlistsLoadedMsg{items: items, err: err}
	}
}

func (m *Model) loadLibrarySongs() tea.Cmd {
	if m.deps.Library == nil {
		return func() tea.Msg {
			return songsLoadedMsg{err: errors.New("library not connected")}
		}
	}
	lib := m.deps.Library
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), backendTimeout)
		defer cancel()
		items, err := lib.LibrarySongs(ctx, librarySongsLimit, "")
		if err != nil {
			return songsLoadedMsg{err: err}
		}
		return songsLoadedMsg{tracks: itemsToTracks(items), source: "library"}
	}
}

// --- conversions -----------------------------------------------------------

// itemsToTracks flattens library/search items into display-ready tracks. Items
// that are not playable (albums, playlists) keep their name as the title so a
// mixed search result list still renders.
func itemsToTracks(items []ytmusic.Item) []player.Track {
	out := make([]player.Track, 0, len(items))
	for _, it := range items {
		out = append(out, itemToTrack(it))
	}
	return out
}

func itemToTrack(it ytmusic.Item) player.Track {
	id := it.VideoID
	if id == "" {
		id = it.ID
	}
	artist := strings.Join(it.Artists, ", ")
	if artist == "" {
		artist = it.Owner
	}
	return player.Track{
		VideoID:   id,
		Title:     it.Name,
		Artist:    artist,
		Album:     it.Album,
		DurationS: float64(it.DurationSec),
	}
}

// ItemToTrack exports the panel's Item→Track mapping for internal/app: the
// conductor's radio fetch must produce byte-identical tracks to what the
// Songs panel shows, so there is exactly one conversion in the codebase.
func ItemToTrack(it ytmusic.Item) player.Track { return itemToTrack(it) }
