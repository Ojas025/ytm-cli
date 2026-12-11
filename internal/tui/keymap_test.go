package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/ojas/musicli/internal/player"
)

// testTracks is a small deterministic row set shared by the TUI tests. It
// deliberately includes a CJK title so row rendering is exercised everywhere,
// not only in the dedicated width tests.
var testTracks = []player.Track{
	{VideoID: "v1", Title: "Midnight Signal", Artist: "Neon Harbor", Album: "Afterglow", DurationS: 222},
	{VideoID: "v2", Title: "Paper Planes", Artist: "The Foxgloves", Album: "Kitchen Table", DurationS: 187},
	{VideoID: "v3", Title: "Cold Coffee", Artist: "The Foxgloves", Album: "Kitchen Table", DurationS: 176},
	{VideoID: "v4", Title: "晴天", Artist: "周杰伦", Album: "叶惠美", DurationS: 269},
	{VideoID: "v5", Title: "Analog Heart", Artist: "Vera Lin", Album: "Static Bloom", DurationS: 245},
}

// newTestModel builds a model on mock backends with the Songs panel already
// populated, so key tests start from a known state instead of racing the
// initial load commands.
func newTestModel(t *testing.T) *Model {
	t.Helper()
	deps, cleanup := NewMockDeps()
	t.Cleanup(cleanup)
	m, err := newModel(deps, Options{NoColor: true})
	if err != nil {
		t.Fatal(err)
	}
	m.setSongs(testTracks, "test")
	return m
}

// keyRune builds a rune key press, the shape bubbletea delivers for printable
// keys (including `?`, `/` and space on most layouts).
func keyRune(r rune) tea.KeyMsg {
	return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}}
}

// keyType builds a non-rune key press (tab, enter, arrows…).
func keyType(t tea.KeyType) tea.KeyMsg {
	return tea.KeyMsg{Type: t}
}

// press feeds one key into the model and returns the command it produced.
func press(m *Model, k tea.KeyMsg) tea.Cmd {
	_, cmd := m.Update(k)
	return cmd
}

// typeText presses a sequence of runes, as a user typing into a modal input.
func typeText(m *Model, s string) tea.Cmd {
	var cmd tea.Cmd
	for _, r := range s {
		cmd = press(m, keyRune(r))
	}
	return cmd
}

// feed injects a message (usually a command's result) back into Update.
func feed(m *Model, msg tea.Msg) tea.Cmd {
	_, cmd := m.Update(msg)
	return cmd
}

// runCmd executes a command once. Batches are returned as tea.BatchMsg
// without running their children, so tests never sleep on toast timers.
func runCmd(t *testing.T, cmd tea.Cmd) tea.Msg {
	t.Helper()
	if cmd == nil {
		return nil
	}
	return cmd()
}

// TestKeymapActions walks every key documented in PLAN.md §2 and asserts the
// observable effect it must have. This is the contract between the help
// overlay and the dispatcher.
func TestKeymapActions(t *testing.T) {
	tests := []struct {
		name  string
		key   tea.KeyMsg
		setup func(m *Model)
		check func(t *testing.T, m *Model, cmd tea.Cmd)
	}{
		{
			name:  "j moves the cursor down",
			key:   keyRune('j'),
			setup: func(m *Model) { m.songs.cursor = 0 },
			check: func(t *testing.T, m *Model, cmd tea.Cmd) {
				if m.songs.cursor != 1 {
					t.Errorf("cursor = %d, want 1", m.songs.cursor)
				}
				if cmd != nil {
					t.Errorf("expected no command, got %v", cmd)
				}
			},
		},
		{
			name:  "k moves the cursor up",
			key:   keyRune('k'),
			setup: func(m *Model) { m.songs.cursor = 1 },
			check: func(t *testing.T, m *Model, cmd tea.Cmd) {
				if m.songs.cursor != 0 {
					t.Errorf("cursor = %d, want 0", m.songs.cursor)
				}
			},
		},
		{
			name:  "down arrow also moves the cursor",
			key:   keyType(tea.KeyDown),
			setup: func(m *Model) { m.songs.cursor = 0 },
			check: func(t *testing.T, m *Model, cmd tea.Cmd) {
				if m.songs.cursor != 1 {
					t.Errorf("cursor = %d, want 1", m.songs.cursor)
				}
			},
		},
		{
			name:  "0 focuses the Songs panel",
			key:   keyRune('0'),
			setup: func(m *Model) { m.focused = panelQueue },
			check: func(t *testing.T, m *Model, cmd tea.Cmd) {
				if m.focused != panelSongs {
					t.Errorf("focused = %d, want panelSongs", m.focused)
				}
			},
		},
		{
			name:  "1 focuses Now Playing",
			key:   keyRune('1'),
			setup: func(m *Model) { m.focused = panelSongs },
			check: func(t *testing.T, m *Model, cmd tea.Cmd) {
				if m.focused != panelNowPlaying {
					t.Errorf("focused = %d, want panelNowPlaying", m.focused)
				}
			},
		},
		{
			name:  "2 focuses Playlists",
			key:   keyRune('2'),
			setup: func(m *Model) {},
			check: func(t *testing.T, m *Model, cmd tea.Cmd) {
				if m.focused != panelPlaylists {
					t.Errorf("focused = %d, want panelPlaylists", m.focused)
				}
			},
		},
		{
			name:  "3 focuses Queue",
			key:   keyRune('3'),
			setup: func(m *Model) {},
			check: func(t *testing.T, m *Model, cmd tea.Cmd) {
				if m.focused != panelQueue {
					t.Errorf("focused = %d, want panelQueue", m.focused)
				}
			},
		},
		{
			name:  "tab cycles focus forward",
			key:   keyType(tea.KeyTab),
			setup: func(m *Model) { m.focused = panelSongs },
			check: func(t *testing.T, m *Model, cmd tea.Cmd) {
				if m.focused != panelNowPlaying {
					t.Errorf("focused = %d, want panelNowPlaying", m.focused)
				}
			},
		},
		{
			name:  "shift+tab cycles focus backward",
			key:   keyType(tea.KeyShiftTab),
			setup: func(m *Model) { m.focused = panelSongs },
			check: func(t *testing.T, m *Model, cmd tea.Cmd) {
				if m.focused != panelQueue {
					t.Errorf("focused = %d, want panelQueue", m.focused)
				}
			},
		},
		{
			name:  "enter plays the selected track and takes queue context",
			key:   keyType(tea.KeyEnter),
			setup: func(m *Model) { m.songs.cursor = 1 },
			check: func(t *testing.T, m *Model, cmd tea.Cmd) {
				raw := runCmd(t, cmd)
				msg, ok := raw.(opResultMsg)
				if !ok {
					t.Fatalf("got %T, want opResultMsg", raw)
				}
				if msg.err != nil {
					t.Fatalf("unexpected error: %v", msg.err)
				}
				if want := `playing "Paper Planes"`; msg.success != want {
					t.Errorf("success = %q, want %q", msg.success, want)
				}
				if got := m.deps.Queue.Len(); got != len(testTracks) {
					t.Errorf("queue len = %d, want %d (enter replaces context)", got, len(testTracks))
				}
			},
		},
		{
			name:  "a queues the selected track",
			key:   keyRune('a'),
			setup: func(m *Model) {},
			check: func(t *testing.T, m *Model, cmd tea.Cmd) {
				raw := runCmd(t, cmd)
				msg, ok := raw.(opResultMsg)
				if !ok {
					t.Fatalf("got %T, want opResultMsg", raw)
				}
				if msg.err != nil {
					t.Fatalf("unexpected error: %v", msg.err)
				}
				if want := `queued "Midnight Signal"`; msg.success != want {
					t.Errorf("success = %q, want %q", msg.success, want)
				}
				if got, want := m.deps.Queue.Len(), mockSongCount+1; got != want {
					t.Errorf("queue len = %d, want %d", got, want)
				}
			},
		},
		{
			name:  "A queues the selected track to play next",
			key:   keyRune('A'),
			setup: func(m *Model) {},
			check: func(t *testing.T, m *Model, cmd tea.Cmd) {
				raw := runCmd(t, cmd)
				msg, ok := raw.(opResultMsg)
				if !ok {
					t.Fatalf("got %T, want opResultMsg", raw)
				}
				if msg.err != nil {
					t.Fatalf("unexpected error: %v", msg.err)
				}
				rows := m.deps.Queue.Snapshot()
				if rows[1].Title != "Midnight Signal" {
					t.Errorf("play-next landed at %q, want it right after the current track", rows[1].Title)
				}
			},
		},
		{
			name:  "space toggles playback",
			key:   keyType(tea.KeySpace),
			setup: func(m *Model) {},
			check: func(t *testing.T, m *Model, cmd tea.Cmd) {
				raw := runCmd(t, cmd)
				msg, ok := raw.(opResultMsg)
				if !ok {
					t.Fatalf("got %T, want opResultMsg", raw)
				}
				if msg.err != nil {
					t.Fatalf("unexpected error: %v", msg.err)
				}
				if got := m.deps.Playback.Snapshot().State; got != player.StatePaused {
					t.Errorf("state = %v, want paused", got)
				}
			},
		},
		{
			name:  "n advances the queue and loads the new current track",
			key:   keyRune('n'),
			setup: func(m *Model) {},
			check: func(t *testing.T, m *Model, cmd tea.Cmd) {
				if msg := runCmd(t, cmd); msg.(opResultMsg).err != nil {
					t.Fatalf("unexpected error: %v", msg.(opResultMsg).err)
				}
				if got := m.deps.Queue.CurrentIndex(); got != 1 {
					t.Errorf("current index = %d, want 1", got)
				}
				snap := m.deps.Playback.Snapshot()
				if want := mockSongSpecs[1].title; snap.Track.Title != want {
					t.Errorf("playing %q, want %q", snap.Track.Title, want)
				}
			},
		},
		{
			name:  "p goes back to the previous track",
			key:   keyRune('p'),
			setup: func(m *Model) { m.deps.Queue.(*mockQueue).PlayAt(1) },
			check: func(t *testing.T, m *Model, cmd tea.Cmd) {
				if msg := runCmd(t, cmd); msg.(opResultMsg).err != nil {
					t.Fatalf("unexpected error: %v", msg.(opResultMsg).err)
				}
				if got := m.deps.Queue.CurrentIndex(); got != 0 {
					t.Errorf("current index = %d, want 0", got)
				}
			},
		},
		{
			name:  "right arrow seeks forward 5s",
			key:   keyType(tea.KeyRight),
			setup: func(m *Model) { m.snapshot.Position = 10 },
			check: func(t *testing.T, m *Model, cmd tea.Cmd) {
				if got := m.snapshot.Position; got != 15 {
					t.Errorf("position = %v, want 15", got)
				}
				if msg := runCmd(t, cmd); msg.(opResultMsg).err != nil {
					t.Fatalf("unexpected error: %v", msg.(opResultMsg).err)
				}
			},
		},
		{
			name:  "left arrow seeks back 5s and never below zero",
			key:   keyType(tea.KeyLeft),
			setup: func(m *Model) { m.snapshot.Position = 3 },
			check: func(t *testing.T, m *Model, cmd tea.Cmd) {
				if got := m.snapshot.Position; got != 0 {
					t.Errorf("position = %v, want 0 (clamped)", got)
				}
			},
		},
		{
			name:  "+ raises the volume",
			key:   keyRune('+'),
			setup: func(m *Model) { m.snapshot.Volume = 70 },
			check: func(t *testing.T, m *Model, cmd tea.Cmd) {
				if got := m.snapshot.Volume; got != 75 {
					t.Errorf("volume = %d, want 75", got)
				}
				if msg := runCmd(t, cmd); msg.(opResultMsg).err != nil {
					t.Fatalf("unexpected error: %v", msg.(opResultMsg).err)
				}
			},
		},
		{
			name:  "- lowers the volume",
			key:   keyRune('-'),
			setup: func(m *Model) { m.snapshot.Volume = 70 },
			check: func(t *testing.T, m *Model, cmd tea.Cmd) {
				if got := m.snapshot.Volume; got != 65 {
					t.Errorf("volume = %d, want 65", got)
				}
			},
		},
		{
			name:  "z toggles shuffle",
			key:   keyRune('z'),
			setup: func(m *Model) {},
			check: func(t *testing.T, m *Model, cmd tea.Cmd) {
				raw := runCmd(t, cmd)
				if msg, ok := raw.(opResultMsg); !ok || msg.err != nil {
					t.Fatalf("got %#v, want a successful opResultMsg", raw)
				}
				feed(m, raw)
				if !m.shuffle() {
					t.Error("shuffle = off, want on")
				}
				if want := "shuffle on"; m.status != want {
					t.Errorf("status = %q, want %q", m.status, want)
				}
			},
		},
		{
			name:  "r cycles repeat off to all",
			key:   keyRune('r'),
			setup: func(m *Model) {},
			check: func(t *testing.T, m *Model, cmd tea.Cmd) {
				raw := runCmd(t, cmd)
				if msg, ok := raw.(opResultMsg); !ok || msg.err != nil {
					t.Fatalf("got %#v, want a successful opResultMsg", raw)
				}
				feed(m, raw)
				if got := m.repeat(); got != "all" {
					t.Errorf("repeat = %q, want all", got)
				}
				if want := "repeat all"; m.status != want {
					t.Errorf("status = %q, want %q", m.status, want)
				}
			},
		},
		{
			name:  "L likes the selected track",
			key:   keyRune('L'),
			setup: func(m *Model) {},
			check: func(t *testing.T, m *Model, cmd tea.Cmd) {
				raw := runCmd(t, cmd)
				msg, ok := raw.(opResultMsg)
				if !ok {
					t.Fatalf("got %T, want opResultMsg", raw)
				}
				if msg.err != nil {
					t.Fatalf("unexpected error: %v", msg.err)
				}
				if want := `liked "Midnight Signal"`; msg.success != want {
					t.Errorf("success = %q, want %q", msg.success, want)
				}
				if got, ok := m.deps.Library.(*mockLibrary).Rating("v1"); !ok || got != ratingLike {
					t.Errorf("rating = %q (found=%v), want %q", got, ok, ratingLike)
				}
			},
		},
		{
			name: "d removes the highlighted queue row",
			key:  keyRune('d'),
			setup: func(m *Model) {
				m.focused = panelQueue
				m.queue.cursor = 0
			},
			check: func(t *testing.T, m *Model, cmd tea.Cmd) {
				raw := runCmd(t, cmd)
				msg, ok := raw.(opResultMsg)
				if !ok {
					t.Fatalf("got %T, want opResultMsg", raw)
				}
				if msg.err != nil {
					t.Fatalf("unexpected error: %v", msg.err)
				}
				if got, want := m.deps.Queue.Len(), mockSongCount-1; got != want {
					t.Errorf("queue len = %d, want %d", got, want)
				}
				feed(m, msg)
				if !strings.Contains(m.status, "removed") {
					t.Errorf("status = %q, want it to mention the removal", m.status)
				}
			},
		},
		{
			name:  "/ enters filter mode",
			key:   keyRune('/'),
			setup: func(m *Model) {},
			check: func(t *testing.T, m *Model, cmd tea.Cmd) {
				if m.mode != modeFilter {
					t.Errorf("mode = %v, want filter", m.mode)
				}
			},
		},
		{
			name:  "s enters search mode",
			key:   keyRune('s'),
			setup: func(m *Model) {},
			check: func(t *testing.T, m *Model, cmd tea.Cmd) {
				if m.mode != modeSearch {
					t.Errorf("mode = %v, want search", m.mode)
				}
			},
		},
		{
			name:  "? opens the help overlay",
			key:   keyRune('?'),
			setup: func(m *Model) {},
			check: func(t *testing.T, m *Model, cmd tea.Cmd) {
				if m.mode != modeHelp {
					t.Errorf("mode = %v, want help", m.mode)
				}
			},
		},
		{
			name:  "esc exits filter mode",
			key:   keyType(tea.KeyEsc),
			setup: func(m *Model) { m.mode = modeFilter },
			check: func(t *testing.T, m *Model, cmd tea.Cmd) {
				if m.mode != modeNormal {
					t.Errorf("mode = %v, want normal", m.mode)
				}
			},
		},
		{
			name:  "esc clears an active filter from normal mode",
			key:   keyType(tea.KeyEsc),
			setup: func(m *Model) { m.songs.filter = "fox" },
			check: func(t *testing.T, m *Model, cmd tea.Cmd) {
				if m.songs.filter != "" {
					t.Errorf("filter = %q, want cleared", m.songs.filter)
				}
				if len(m.songs.visible) != len(testTracks) {
					t.Errorf("visible rows = %d, want all %d", len(m.songs.visible), len(testTracks))
				}
			},
		},
		{
			name:  "q quits",
			key:   keyRune('q'),
			setup: func(m *Model) {},
			check: func(t *testing.T, m *Model, cmd tea.Cmd) {
				raw := runCmd(t, cmd)
				if _, ok := raw.(tea.QuitMsg); !ok {
					t.Fatalf("got %T, want tea.QuitMsg", raw)
				}
			},
		},
		{
			name:  "ctrl+c quits from any mode",
			key:   keyType(tea.KeyCtrlC),
			setup: func(m *Model) { m.mode = modeSearch },
			check: func(t *testing.T, m *Model, cmd tea.Cmd) {
				raw := runCmd(t, cmd)
				if _, ok := raw.(tea.QuitMsg); !ok {
					t.Fatalf("got %T, want tea.QuitMsg", raw)
				}
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			m := newTestModel(t)
			tc.setup(m)
			tc.check(t, m, press(m, tc.key))
		})
	}
}

// TestHelpListsEveryDocumentedKey renders the `?` overlay and asserts that
// every key from the plan keymap is present, so the help can never drift from
// the dispatcher.
func TestHelpListsEveryDocumentedKey(t *testing.T) {
	m := newTestModel(t)
	press(m, keyRune('?'))
	view := renderAt(m, 100, 40)

	if !strings.Contains(view, "Help") {
		t.Fatalf("help overlay missing:\n%s", view)
	}
	documented := []string{
		"j", "k", "0", "1", "2", "3", "tab", "enter",
		"a", "A", "space", "n", "p", "←", "→", "-", "+",
		"z", "r", "L", "d", "/", "s", "esc", "?", "q",
	}
	for _, key := range documented {
		if !strings.Contains(view, key) {
			t.Errorf("help overlay does not document key %q", key)
		}
	}

	// ? closes the overlay again.
	press(m, keyRune('?'))
	if m.mode != modeNormal {
		t.Errorf("mode = %v, want normal after closing help", m.mode)
	}
}

// TestKeybindOverrides pins E4: a config-driven rebind changes the
// dispatcher, the help overlay and the hint strip together — and a typo'd
// action name is an error, never a silently dead key.
func TestKeybindOverrides(t *testing.T) {
	k, err := newKeymap().withOverrides(map[string]string{
		"quit":      "Q",
		"play":      "ctrl+p",
		"nextTrack": "f9",
	})
	if err != nil {
		t.Fatalf("withOverrides: %v", err)
	}
	if got := k.quit.Keys(); len(got) != 1 || got[0] != "Q" {
		t.Fatalf("quit keys = %v, want [Q]", got)
	}
	if got := k.play.Keys(); len(got) != 1 || got[0] != "ctrl+p" {
		t.Fatalf("play keys = %v, want [ctrl+p]", got)
	}
	// Untouched bindings keep their defaults.
	if got := k.toggle.Keys(); len(got) != 1 || got[0] != " " {
		t.Fatalf("toggle keys = %v, want default space", got)
	}

	// Help and hint strips derive from the live bindings.
	rows := k.helpRows()
	var playRow, quitRow string
	for _, r := range rows {
		switch r.desc {
		case "play selected (replaces queue with list context)":
			playRow = r.keys
		case "quit":
			quitRow = r.keys
		}
	}
	if playRow != "ctrl+p" || quitRow != "Q" {
		t.Fatalf("help rows = play %q, quit %q; want ctrl+p / Q", playRow, quitRow)
	}
	if h := k.hintsBar(); !strings.Contains(h, "ctrl+p play") {
		t.Fatalf("hintsBar = %q, want ctrl+p play", h)
	}

	// Errors: unknown action and empty key list.
	if _, err := newKeymap().withOverrides(map[string]string{"quitt": "Q"}); err == nil || !strings.Contains(err.Error(), "unknown action") {
		t.Errorf("unknown action error = %v, want 'unknown action'", err)
	}
	if _, err := newKeymap().withOverrides(map[string]string{"quit": "  "}); err == nil || !strings.Contains(err.Error(), "no keys") {
		t.Errorf("empty keys error = %v, want 'no keys'", err)
	}
}

// TestQuitRebindReachesDispatcher checks the wiring end to end: after a
// rebind, the old key stops quitting and the new one quits.
func TestQuitRebindReachesDispatcher(t *testing.T) {
	deps, cleanup := NewMockDeps()
	defer cleanup()
	m, err := newModel(deps, Options{Keybinds: map[string]string{"quit": "Q"}})
	if err != nil {
		t.Fatalf("newModel: %v", err)
	}
	if cmd := press(m, keyRune('q')); cmd != nil {
		t.Error("q still quits after quit was rebound to Q")
	}
	cmd := press(m, keyRune('Q'))
	if cmd == nil {
		t.Fatal("Q did not quit after the rebind")
	}
	if _, ok := runCmd(t, cmd).(tea.QuitMsg); !ok {
		t.Fatalf("Q produced %T, want tea.QuitMsg", runCmd(t, cmd))
	}
}

// TestNewModelRejectsBadKeybind pins the error path: a config typo must
// surface from newModel (and therefore tui.Run), not vanish.
func TestNewModelRejectsBadKeybind(t *testing.T) {
	deps, cleanup := NewMockDeps()
	defer cleanup()
	if _, err := newModel(deps, Options{Keybinds: map[string]string{"nope": "x"}}); err == nil {
		t.Fatal("newModel accepted an unknown action name")
	}
}

// TestSearchTabCyclesFilterKind checks the plan's tab order inside search mode
// and that the panel header names the active filter.
func TestSearchTabCyclesFilterKind(t *testing.T) {
	m := newTestModel(t)
	press(m, keyRune('s'))
	if got := searchKindTabs[m.search.kindIdx].Label; got != "Songs" {
		t.Fatalf("initial filter = %q, want Songs", got)
	}
	press(m, keyType(tea.KeyTab))
	if got := searchKindTabs[m.search.kindIdx].Label; got != "Albums" {
		t.Errorf("after one tab filter = %q, want Albums", got)
	}
	press(m, keyType(tea.KeyTab))
	press(m, keyType(tea.KeyTab))
	if got := searchKindTabs[m.search.kindIdx].Label; got != "Songs" {
		t.Errorf("after three tabs filter = %q, want Songs (wrapped)", got)
	}
	view := renderAt(m, 100, 30)
	if !strings.Contains(view, "Search · Songs") {
		t.Errorf("panel header does not name the search filter:\n%s", view)
	}
}
