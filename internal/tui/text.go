package tui

import (
	"strings"

	"github.com/rivo/uniseg"
)

const (
	// esc marks the start of an ANSI escape sequence; cell measurement must
	// skip these or colored lines would report wider than they render.
	esc = 0x1b
	// csiFinalMin/Max bracket the terminating byte of a CSI sequence, and
	// oscBel terminates an OSC sequence — the two forms this TUI emits.
	csiFinalMin = 0x40
	csiFinalMax = 0x7e
	oscBel      = 0x07
	// ellipsis is the truncation marker. It is one cell wide, which keeps the
	// width budgets in the layout arithmetic simple.
	ellipsis = "…"
)

// cellWidth returns the display width of s in terminal cells, ignoring ANSI
// escape sequences. lipgloss.Width (the layout contract the tests assert
// against) ignores them too, so both must agree or colored lines overflow.
func cellWidth(s string) int {
	width := 0
	for i := 0; i < len(s); {
		if s[i] == esc {
			i += ansiLen(s[i:])
			continue
		}
		j := i
		for j < len(s) && s[j] != esc {
			j++
		}
		width += uniseg.StringWidth(s[i:j])
		i = j
	}
	return width
}

// ansiLen returns the byte length of the escape sequence starting at s[0].
// It understands CSI ("ESC [ … final") and OSC ("ESC ] … BEL/ST") so a stray
// SGR sequence can never be cut in half by truncate.
func ansiLen(s string) int {
	if len(s) < 2 {
		return len(s)
	}
	switch s[1] {
	case '[':
		for i := 2; i < len(s); i++ {
			if s[i] >= csiFinalMin && s[i] <= csiFinalMax {
				return i + 1
			}
		}
		return len(s)
	case ']':
		for i := 2; i < len(s); i++ {
			if s[i] == oscBel {
				return i + 1
			}
			if s[i] == esc && i+1 < len(s) && s[i+1] == '\\' {
				return i + 2
			}
		}
		return len(s)
	default:
		return 2
	}
}

// truncate narrows s to at most max cells, marking the cut with an ellipsis.
// The cut lands on a grapheme boundary (uniseg), so a CJK title is never
// sliced through the middle of a character — the plan's "CJK-safe borders"
// quality bar.
func truncate(s string, max int) string {
	if max <= 0 {
		return ""
	}
	if cellWidth(s) <= max {
		return s
	}
	budget := max - cellWidth(ellipsis)
	if budget < 0 {
		budget = 0
	}
	var b strings.Builder
	width := 0
	rest := s
	for len(rest) > 0 {
		if rest[0] == esc {
			n := ansiLen(rest)
			b.WriteString(rest[:n])
			rest = rest[n:]
			continue
		}
		run := rest
		if idx := strings.IndexByte(rest, esc); idx >= 0 {
			run = rest[:idx]
		}
		g := uniseg.NewGraphemes(run)
		cut := false
		for g.Next() {
			gw := g.Width()
			if width+gw > budget {
				cut = true
				break
			}
			b.WriteString(g.Str())
			width += gw
		}
		if cut {
			break
		}
		rest = rest[len(run):]
	}
	b.WriteString(ellipsis)
	return b.String()
}

// padRight grows s with spaces to exactly w cells, truncating first when s is
// too wide. Panel bodies use it so every rendered row is exactly the inner
// width of its box, which makes the layout snapshot assertions trivial.
func padRight(s string, w int) string {
	if w <= 0 {
		return ""
	}
	cw := cellWidth(s)
	if cw > w {
		s = truncate(s, w)
		cw = cellWidth(s)
	}
	if cw < w {
		return s + strings.Repeat(" ", w-cw)
	}
	return s
}

// padLeft grows s on the left with spaces to exactly w cells. Right-aligned
// columns (queue durations, song indices) are built from it.
func padLeft(s string, w int) string {
	if w <= 0 {
		return ""
	}
	cw := cellWidth(s)
	if cw > w {
		s = truncate(s, w)
		cw = cellWidth(s)
	}
	if cw < w {
		return strings.Repeat(" ", w-cw) + s
	}
	return s
}

// sliceCells returns the part of s covering display cells [from, to). It is
// ANSI-aware: escape sequences are copied through when they fall inside the
// window and count as zero cells, and a wide cell straddling an edge is
// dropped rather than split.
func sliceCells(s string, from, to int) string {
	if from < 0 {
		from = 0
	}
	if to <= from {
		return ""
	}
	var b strings.Builder
	cell := 0
	i := 0
	for i < len(s) {
		if s[i] == esc {
			n := ansiLen(s[i:])
			if cell >= from && cell < to {
				b.WriteString(s[i : i+n])
			}
			i += n
			continue
		}
		j := i
		for j < len(s) && s[j] != esc {
			j++
		}
		g := uniseg.NewGraphemes(s[i:j])
		for g.Next() {
			gw := g.Width()
			if cell >= from && cell+gw <= to {
				b.WriteString(g.Str())
			}
			cell += gw
			if cell >= to {
				break
			}
		}
		i = j
		if cell >= to {
			break
		}
	}
	return b.String()
}

// repeat builds a run of the given grapheme-safe string, n times. Callers
// pass ASCII or box-drawing single-cell characters only.
func repeat(s string, n int) string {
	if n <= 0 {
		return ""
	}
	return strings.Repeat(s, n)
}
