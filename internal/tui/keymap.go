package tui

import "github.com/charmbracelet/bubbles/key"

// keymap holds every binding from PLAN.md §2. Both the Update dispatcher and
// the `?` help overlay read from this one table, so a documented key can never
// drift from the key that actually works.
type keymap struct {
	up, down                 key.Binding
	focusSongs               key.Binding // 0
	focusNow                 key.Binding // 1
	focusPlaylists           key.Binding // 2
	focusQueue               key.Binding // 3
	nextPanel, prevPanel     key.Binding // tab / shift+tab
	play                     key.Binding // enter
	queue, playNext          key.Binding // a / A
	toggle                   key.Binding // space
	nextTrack, prevTrack     key.Binding // n / p
	seekBack, seekFwd        key.Binding // ← / →
	volDown, volUp           key.Binding // - / +
	shuffle, repeat          key.Binding // z / r
	like, remove             key.Binding // L / d
	filter, search           key.Binding // / / s
	back, help, quit         key.Binding // esc / ? / q
}

func newKeymap() keymap {
	return keymap{
		up:             key.NewBinding(key.WithKeys("k", "up")),
		down:           key.NewBinding(key.WithKeys("j", "down")),
		focusSongs:     key.NewBinding(key.WithKeys("0")),
		focusNow:       key.NewBinding(key.WithKeys("1")),
		focusPlaylists: key.NewBinding(key.WithKeys("2")),
		focusQueue:     key.NewBinding(key.WithKeys("3")),
		nextPanel:      key.NewBinding(key.WithKeys("tab")),
		prevPanel:      key.NewBinding(key.WithKeys("shift+tab")),
		play:           key.NewBinding(key.WithKeys("enter")),
		queue:          key.NewBinding(key.WithKeys("a")),
		playNext:       key.NewBinding(key.WithKeys("A")),
		toggle:         key.NewBinding(key.WithKeys(" ")),
		nextTrack:      key.NewBinding(key.WithKeys("n")),
		prevTrack:      key.NewBinding(key.WithKeys("p")),
		seekBack:       key.NewBinding(key.WithKeys("left")),
		seekFwd:        key.NewBinding(key.WithKeys("right")),
		volDown:        key.NewBinding(key.WithKeys("-")),
		// "=" is accepted alongside "+" because many layouts need Shift for
		// "+"; the help text still documents "+/-" as the plan does.
		volUp:   key.NewBinding(key.WithKeys("+", "=")),
		shuffle: key.NewBinding(key.WithKeys("z")),
		repeat:  key.NewBinding(key.WithKeys("r")),
		like:    key.NewBinding(key.WithKeys("L")),
		remove:  key.NewBinding(key.WithKeys("d")),
		filter:  key.NewBinding(key.WithKeys("/")),
		search:  key.NewBinding(key.WithKeys("s")),
		back:    key.NewBinding(key.WithKeys("esc")),
		help:    key.NewBinding(key.WithKeys("?")),
		quit:    key.NewBinding(key.WithKeys("q")),
	}
}

// helpRows is the full keymap rendered for the `?` overlay, in the order the
// plan lists it. Every binding in keymap must appear here — the keymap test
// asserts that too.
var helpRows = []struct {
	keys string
	desc string
}{
	{"j / k", "move cursor"},
	{"0 / 1 / 2 / 3", "focus Songs / Now Playing / Playlists / Queue"},
	{"tab / shift+tab", "cycle panel focus"},
	{"enter", "play selected (replaces queue with list context)"},
	{"a / A", "queue / play next"},
	{"space", "pause or resume"},
	{"n / p", "next / previous track"},
	{"← / →", "seek ±5s"},
	{"- / +", "volume down / up"},
	{"z", "shuffle on/off"},
	{"r", "repeat cycle (off → all → one)"},
	{"L", "like track"},
	{"d", "remove from queue"},
	{"/", "local filter"},
	{"s", "search YouTube Music · tab: Songs/Albums/Playlists"},
	{"esc", "back"},
	{"?", "close this help"},
	{"q", "quit"},
}

// hintsBar is the one-line key hint strip under the panels, verbatim from
// the plan's reference layout.
const hintsBar = " enter play · space pause · n/p next · a queue · / filter · s search · ? help"
