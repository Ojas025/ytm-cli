package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
	"github.com/ojas/musicli/internal/player"
)

// TestTruncateRespectsEastAsianWidth pins the width maths used by every
// panel: a CJK title is cut on a character boundary, never mid-glyph, and the
// result never exceeds the budget.
func TestTruncateRespectsEastAsianWidth(t *testing.T) {
	tests := []struct {
		name string
		in   string
		max  int
	}{
		{"wide title cut to even width", "月亮代表我的心", 6},
		{"two-char title", "晴天", 3},
		{"ascii cut", "Midnight Signal", 8},
		{"budget smaller than ellipsis", "ab", 1},
		{"already fits", "晴天", 4},
		{"zero budget", "anything", 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := truncate(tc.in, tc.max)
			if w := lipgloss.Width(got); w > tc.max {
				t.Errorf("truncate(%q, %d) = %q which is %d cells wide", tc.in, tc.max, got, w)
			}
			if cellWidth(tc.in) > tc.max && tc.max > 0 && !strings.HasSuffix(got, ellipsis) {
				t.Errorf("truncate(%q, %d) = %q, want an ellipsis marker", tc.in, tc.max, got)
			}
			// Nothing may be split: every output rune must come from the input.
			if !strings.Contains(tc.in, strings.TrimSuffix(got, ellipsis)) && got != ellipsis {
				t.Errorf("truncate(%q, %d) = %q produced text not present in the input", tc.in, tc.max, got)
			}
		})
	}
}

// TestPadRightCountsCellsNotBytes ensures padding uses display width, so a
// right-aligned column of CJK titles still lines up.
func TestPadRightCountsCellsNotBytes(t *testing.T) {
	got := padRight("晴天", 10)
	if w := lipgloss.Width(got); w != 10 {
		t.Errorf("padRight(%q, 10) is %d cells wide, want 10 (got %q)", "晴天", w, got)
	}
	if len("晴天") == 10 {
		t.Fatal("test is meaningless: byte length coincides with cell width")
	}
}

// TestSongRowsAlignWithCJKTitle renders the Songs panel with a CJK title in
// the mix and checks every row is exactly the panel's inner width, so the
// duration column cannot drift.
func TestSongRowsAlignWithCJKTitle(t *testing.T) {
	tracks := []player.Track{
		{VideoID: "c1", Title: "月亮代表我的心", Artist: "邓丽君", DurationS: 191},
		{VideoID: "c2", Title: "Short", Artist: "Someone", DurationS: 61},
	}
	m := newTestModel(t)
	m.setSongs(tracks, "cjk")

	innerW := computeLayout(80, 24).rightW - borderLines
	rows := m.songRows(tracks, 0, 0, innerW, 2)
	if len(rows) != 2 {
		t.Fatalf("got %d rows, want 2", len(rows))
	}
	for i, row := range rows {
		if w := lipgloss.Width(row); w != innerW {
			t.Errorf("row %d is %d cells, want exactly %d: %q", i+1, w, innerW, row)
		}
	}
}

// TestLayoutWithCJKTracksAt60Cols is the plan's narrow-terminal + CJK bar in
// one assertion: no line may exceed the terminal width when wide glyphs are
// in play.
func TestLayoutWithCJKTracksAt60Cols(t *testing.T) {
	tracks := []player.Track{
		{VideoID: "c1", Title: "月亮代表我的心月亮代表我的心月亮代表我的心", Artist: "邓丽君邓丽君邓丽君", DurationS: 191},
		{VideoID: "c2", Title: "日本語のとても長いタイトルの曲", Artist: "アーティスト名前の長い方", DurationS: 61},
	}
	m := newTestModel(t)
	m.setSongs(tracks, "cjk")

	view := renderAt(m, 60, 20)
	for i, line := range strings.Split(view, "\n") {
		if w := lipgloss.Width(line); w > 60 {
			t.Errorf("line %d is %d cells wide (max 60): %q", i+1, w, line)
		}
	}
	if !strings.Contains(view, "月亮代表我的心") {
		t.Errorf("CJK title missing entirely:\n%s", view)
	}
}
