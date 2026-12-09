package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

// TestFilterTracks covers the local fuzzy matcher on its own: case-insensitive
// substring hits, gap-tolerant subsequence hits, CJK needles and misses.
func TestFilterTracks(t *testing.T) {
	tests := []struct {
		name   string
		needle string
		want   int
	}{
		{"empty needle keeps everything", "", len(testTracks)},
		{"substring of title", "midnight", 1},
		{"substring of artist, case-insensitive", "FOXGLOVES", 2},
		{"subsequence across words", "dcf", 1}, // C(offee)… F(oxgloves) — only Cold Coffee
		{"cjk needle", "晴天", 1},
		{"cjk substring", "叶惠美", 1},
		{"no match", "zzz", 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := filterTracks(testTracks, tc.needle)
			if len(got) != tc.want {
				t.Errorf("filterTracks(%q) = %d rows, want %d", tc.needle, len(got), tc.want)
			}
		})
	}
}

// TestFilterModeNarrowsRows drives the `/` mode end to end: type a needle, the
// visible rows narrow inline (no Cmd — matching is pure local data), and an
// impossible needle renders the empty state the plan requires.
func TestFilterModeNarrowsRows(t *testing.T) {
	m := newTestModel(t)
	press(m, keyRune('/'))
	if m.mode != modeFilter {
		t.Fatalf("mode = %v, want filter", m.mode)
	}

	typeText(m, "fox")
	if got := len(m.songs.visible); got != 2 {
		t.Fatalf("visible rows = %d, want 2 (both Foxgloves tracks)", got)
	}
	view := renderAt(m, 80, 24)
	songs := songsColumn(m, view)
	if !strings.Contains(songs, "filter> fox") {
		t.Errorf("filter prompt missing from the panel:\n%s", songs)
	}
	if !strings.Contains(songs, "Paper Planes") || !strings.Contains(songs, "Cold Coffee") {
		t.Errorf("narrowed rows missing:\n%s", songs)
	}
	if strings.Contains(songs, "Midnight Signal") {
		t.Errorf("unmatched row still rendered:\n%s", songs)
	}

	// Nothing matches → the empty state, not a blank panel.
	typeText(m, "zzz")
	if got := len(m.songs.visible); got != 0 {
		t.Fatalf("visible rows = %d, want 0", got)
	}
	songs = songsColumn(m, renderAt(m, 80, 24))
	if !strings.Contains(songs, `no matches for "foxzzz"`) {
		t.Errorf("empty state missing:\n%s", songs)
	}
}

// TestFilterPersistsAfterEscape checks that leaving filter mode keeps the
// narrowing (the user sees what they filtered), and esc from normal mode
// clears it.
func TestFilterPersistsAfterEscape(t *testing.T) {
	m := newTestModel(t)
	press(m, keyRune('/'))
	typeText(m, "fox")
	press(m, keyType(tea.KeyEsc))

	if m.mode != modeNormal {
		t.Fatalf("mode = %v, want normal", m.mode)
	}
	if got := len(m.songs.visible); got != 2 {
		t.Errorf("visible rows = %d, want the filter to persist", got)
	}

	press(m, keyType(tea.KeyEsc))
	if got := len(m.songs.visible); got != len(testTracks) {
		t.Errorf("visible rows = %d, want all rows after clearing the filter", got)
	}
}
