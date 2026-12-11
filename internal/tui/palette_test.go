package tui

// palette_test.go pins the E4 theme switch: "light" picks the darker
// foregrounds for light terminal backgrounds, unknown themes fall back to
// dark, and NO_COLOR ignores the theme entirely.

import (
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
)

func TestPaletteThemeSwitchesColours(t *testing.T) {
	dark := newPalette(false, "")
	light := newPalette(false, "light")

	// Each theme renders its documented colour roles.
	if got := dark.text.GetForeground(); got != lipgloss.Color(colorText) {
		t.Errorf("dark text = %v, want %s", got, colorText)
	}
	if got := light.text.GetForeground(); got != lipgloss.Color(colorTextLight) {
		t.Errorf("light text = %v, want %s", got, colorTextLight)
	}
	// The switch must be real for every visible role, not just text.
	for _, tc := range []struct {
		name  string
		dark  lipgloss.Style
		light lipgloss.Style
	}{
		{"highlight", dark.highlight, light.highlight},
		{"warn", dark.warn, light.warn},
		{"borderFocus", dark.borderFocus, light.borderFocus},
	} {
		if tc.dark.GetForeground() == tc.light.GetForeground() {
			t.Errorf("%s identical in both themes (%v)", tc.name, tc.dark.GetForeground())
		}
	}

	// Unknown theme (and the zero value) falls back to dark.
	if got := newPalette(false, "neon").text.GetForeground(); got != lipgloss.Color(colorText) {
		t.Errorf("unknown theme text = %v, want dark default %s", got, colorText)
	}

	// NO_COLOR wins over any theme: identity styles emit no escapes.
	if s := newPalette(true, "light").text.Render("x"); strings.Contains(s, "\x1b") {
		t.Errorf("NO_COLOR palette emitted escapes: %q", s)
	}
}
