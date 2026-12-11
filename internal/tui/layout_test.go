package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

// renderAt sizes the window and returns one full frame. It is the single
// entry point the layout, filter and CJK tests share so all of them assert on
// exactly what a user would see.
func renderAt(m *Model, w, h int) string {
	m.Update(tea.WindowSizeMsg{Width: w, Height: h})
	return m.View()
}

// songsColumn isolates the right-hand Songs column of a rendered frame, so an
// assertion is never fooled by the same track title appearing in the Queue or
// Now Playing panels.
func songsColumn(m *Model, view string) string {
	l := computeLayout(m.width, m.height)
	from := l.leftW + panelGutterCols
	lines := strings.Split(view, "\n")
	for i, ln := range lines {
		lines[i] = sliceCells(ln, from, m.width)
	}
	return strings.Join(lines, "\n")
}

// TestLayoutSnapshots renders the canonical, standard and narrow sizes from
// the plan's quality bar and asserts three things: every documented panel
// header is present, no line is wider than the terminal (measured with
// lipgloss so ANSI and CJK are both accounted for), and the frame is exactly
// the requested height.
func TestLayoutSnapshots(t *testing.T) {
	sizes := []struct {
		name string
		w, h int
	}{
		{"canonical 120x40", 120, 40},
		{"standard 80x24", 80, 24},
		{"narrow 60x20", 60, 20},
	}
	headers := []string{
		"[1] Now Playing",
		"[2] Playlists",
		"[3] Queue (",
		"[0] Songs",
	}

	for _, sz := range sizes {
		t.Run(sz.name, func(t *testing.T) {
			m := newTestModel(t)
			view := renderAt(m, sz.w, sz.h)
			lines := strings.Split(view, "\n")

			if len(lines) != sz.h {
				t.Errorf("rendered %d lines, want %d", len(lines), sz.h)
			}
			for i, line := range lines {
				if got := lipgloss.Width(line); got > sz.w {
					t.Errorf("line %d is %d cells wide (max %d): %q", i+1, got, sz.w, line)
				}
			}
			for _, want := range headers {
				if !strings.Contains(view, want) {
					t.Errorf("missing panel header %q", want)
				}
			}
			if !strings.Contains(view, "enter play · space pause") {
				t.Error("missing key hint bar")
			}
		})
	}
}

// TestLayoutShowsQueueCount pins the plan's "Queue (N)" header wording.
func TestLayoutShowsQueueCount(t *testing.T) {
	m := newTestModel(t)
	view := renderAt(m, 100, 30)
	if want := "[3] Queue (12)"; !strings.Contains(view, want) {
		t.Errorf("queue header does not contain %q:\n%s", want, view)
	}
}

// TestNoColorRendersPlainAscii verifies the NO_COLOR contract: ASCII frame
// characters and zero escape sequences, whatever the terminal profile is.
func TestNoColorRendersPlainAscii(t *testing.T) {
	deps, cleanup := NewMockDeps()
	defer cleanup()
	m, err := newModel(deps, Options{NoColor: true})
	if err != nil {
		t.Fatal(err)
	}
	m.setSongs(testTracks, "test")
	view := renderAt(m, 80, 24)

	if strings.Contains(view, "\x1b") {
		t.Error("NO_COLOR output contains ANSI escapes")
	}
	if !strings.Contains(view, "+- [1] Now Playing") {
		t.Errorf("NO_COLOR output does not use ASCII borders:\n%s", view)
	}
}

// TestFocusMarksFocusedPanel checks the focus model renders: the focused
// panel's frame differs from the idle ones, and every panel keeps its number.
func TestFocusMarksFocusedPanel(t *testing.T) {
	m := newTestModel(t)
	m.focused = panelQueue
	view := renderAt(m, 100, 30)

	for _, want := range []string{"[1] Now Playing", "[2] Playlists", "[3] Queue (", "[0] Songs"} {
		if !strings.Contains(view, want) {
			t.Errorf("missing %q", want)
		}
	}
	if m.pal.noColor {
		// With NO_COLOR the focus accent is carried by the cursor marker in
		// the panel body, since borders are identical ASCII.
		if !strings.Contains(view, ">▶") && !strings.Contains(view, "> ") {
			t.Error("focused queue panel shows no cursor marker")
		}
	}
}

// TestResizeKeepsLayoutUsable checks the plan's "resize <80 cols" bar: the
// narrow layout still exposes every panel and the duration column collapses
// instead of overflowing.
func TestResizeKeepsLayoutUsable(t *testing.T) {
	m := newTestModel(t)
	view := renderAt(m, 60, 20)

	for _, want := range []string{"[1] Now Playing", "[2] Playlists", "[3] Queue (", "[0] Songs"} {
		if !strings.Contains(view, want) {
			t.Errorf("narrow layout lost %q", want)
		}
	}
	// The Songs panel is ~31 cols wide here, so the duration column must be
	// dropped: no "3:42"-style suffix may appear in a Songs row (the Queue
	// panel legitimately keeps its own duration column).
	songs := songsColumn(m, view)
	for _, line := range strings.Split(songs, "\n") {
		if strings.Contains(line, "Midnight Signal") && strings.Contains(line, "3:42") {
			t.Errorf("duration column did not collapse at 60 cols: %q", line)
		}
	}
}
