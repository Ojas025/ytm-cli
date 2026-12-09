package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

// TestSearchDebounceThenResults walks the whole `s` flow: keystrokes arm the
// 250 ms debounce, the tick fires the only Library call, and the response
// lands in the panel. Executing the Tick cmd is what makes this a real test of
// the debounce rather than a sleep-free approximation.
func TestSearchDebounceThenResults(t *testing.T) {
	m := newTestModel(t)
	press(m, keyRune('s'))
	if m.mode != modeSearch {
		t.Fatalf("mode = %v, want search", m.mode)
	}

	// Type "fox"; only the final keystroke's debounce tick matters.
	var tick tea.Cmd
	for _, r := range "fox" {
		tick = press(m, keyRune(r))
	}
	if tick == nil {
		t.Fatal("typing did not arm a debounce command")
	}

	rawTick := runCmd(t, tick)
	debounce, ok := rawTick.(searchDebounceMsg)
	if !ok {
		t.Fatalf("debounce tick produced %T, want searchDebounceMsg", rawTick)
	}
	if debounce.seq != m.search.seq {
		t.Fatalf("debounce seq = %d, want %d", debounce.seq, m.search.seq)
	}

	searchCmd := feed(m, debounce)
	if searchCmd == nil {
		t.Fatal("debounce did not schedule a search")
	}
	raw := runCmd(t, searchCmd)
	result, ok := raw.(searchResultMsg)
	if !ok {
		t.Fatalf("search produced %T, want searchResultMsg", raw)
	}
	if result.err != nil {
		t.Fatalf("search failed: %v", result.err)
	}
	feed(m, result)

	if m.search.loading {
		t.Error("loading flag still set after the results arrived")
	}
	if got := len(m.search.results); got != 2 {
		t.Errorf("results = %d, want 2 (both Foxgloves tracks)", got)
	}

	songs := songsColumn(m, renderAt(m, 100, 30))
	if !strings.Contains(songs, "search> fox_") {
		t.Errorf("input line missing:\n%s", songs)
	}
	if !strings.Contains(songs, "Paper Planes") {
		t.Errorf("results missing from the panel:\n%s", songs)
	}
}

// TestSearchDropsStaleResults checks the seq guard: a response for a query
// the user has already typed past must be discarded.
func TestSearchDropsStaleResults(t *testing.T) {
	m := newTestModel(t)
	press(m, keyRune('s'))
	typeText(m, "fox")

	// Simulate a slow response that started before the last keystroke.
	stale := searchResultMsg{seq: m.search.seq - 1, tracks: testTracks[:1]}
	feed(m, stale)
	if len(m.search.results) != 0 {
		t.Fatalf("stale results were accepted: %d rows", len(m.search.results))
	}

	fresh := searchResultMsg{seq: m.search.seq, tracks: testTracks[:1]}
	feed(m, fresh)
	if len(m.search.results) != 1 {
		t.Fatalf("fresh results = %d, want 1", len(m.search.results))
	}
}

// TestSearchEmptyQueryClearsResults covers the reset path of the debounce.
func TestSearchEmptyQueryClearsResults(t *testing.T) {
	m := newTestModel(t)
	press(m, keyRune('s'))
	typeText(m, "fox")
	m.search.results = testTracks[:2]
	m.search.loading = true

	// Clearing the line arms a new debounce; running it must empty the panel.
	var tick tea.Cmd
	for range 3 {
		tick = press(m, keyType(tea.KeyBackspace))
	}
	debounce := runCmd(t, tick).(searchDebounceMsg)
	feed(m, debounce)

	if m.search.results != nil || m.search.loading {
		t.Errorf("results=%v loading=%v, want both cleared", m.search.results, m.search.loading)
	}
}

// TestExitSearchPromotesResultsIntoSongs is the hand-off the play/queue keys
// depend on: leaving search mode must put the results into the Songs panel.
func TestExitSearchPromotesResultsIntoSongs(t *testing.T) {
	m := newTestModel(t)
	press(m, keyRune('s'))
	typeText(m, "fox")
	feed(m, searchResultMsg{seq: m.search.seq, tracks: testTracks[1:3]})

	press(m, keyType(tea.KeyEsc))
	if m.mode != modeNormal {
		t.Fatalf("mode = %v, want normal", m.mode)
	}
	if got := len(m.songs.visible); got != 2 {
		t.Errorf("songs rows = %d, want the 2 search results", got)
	}
	if want := `search: fox`; m.songs.source != want {
		t.Errorf("source = %q, want %q", m.songs.source, want)
	}
	if !strings.Contains(m.status, "2 results") {
		t.Errorf("status = %q, want a result count", m.status)
	}
}
