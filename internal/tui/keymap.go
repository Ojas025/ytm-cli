package tui

import (
	"fmt"
	"sort"
	"strings"

	"github.com/charmbracelet/bubbles/key"
)

// keymap holds every binding from PLAN.md §2. Both the Update dispatcher and
// the `?` help overlay read from this one table, so a documented key can never
// drift from the key that actually works.
type keymap struct {
	up, down             key.Binding
	focusSongs           key.Binding // 0
	focusNow             key.Binding // 1
	focusPlaylists       key.Binding // 2
	focusQueue           key.Binding // 3
	nextPanel, prevPanel key.Binding // tab / shift+tab
	play                 key.Binding // enter
	queue, playNext      key.Binding // a / A
	toggle               key.Binding // space
	nextTrack, prevTrack key.Binding // n / p
	seekBack, seekFwd    key.Binding // ← / →
	volDown, volUp       key.Binding // - / +
	shuffle, repeat      key.Binding // z / r
	like, remove         key.Binding // L / d
	filter, search       key.Binding // / / s
	back, help, quit     key.Binding // esc / ? / q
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

// withOverrides returns a copy of k with the configured bindings replaced.
// Each value is split on whitespace, so `quit = "q Q"` binds both keys.
// Unknown action names and empty key lists are errors: a typo in the config
// file must not silently do nothing. Later entries win if two actions claim
// the same key.
func (k keymap) withOverrides(overrides map[string]string) (keymap, error) {
	if len(overrides) == 0 {
		return k, nil
	}
	// Sorted so the reported error is deterministic regardless of map order.
	actions := make([]string, 0, len(overrides))
	for a := range overrides {
		actions = append(actions, a)
	}
	sort.Strings(actions)

	for _, action := range actions {
		keys := strings.Fields(overrides[action])
		if len(keys) == 0 {
			return keymap{}, fmt.Errorf("keybinds: %q has no keys", action)
		}
		b := key.NewBinding(key.WithKeys(keys...))
		switch action {
		case "up":
			k.up = b
		case "down":
			k.down = b
		case "focusSongs":
			k.focusSongs = b
		case "focusNow":
			k.focusNow = b
		case "focusPlaylists":
			k.focusPlaylists = b
		case "focusQueue":
			k.focusQueue = b
		case "nextPanel":
			k.nextPanel = b
		case "prevPanel":
			k.prevPanel = b
		case "play":
			k.play = b
		case "queue":
			k.queue = b
		case "playNext":
			k.playNext = b
		case "toggle":
			k.toggle = b
		case "nextTrack":
			k.nextTrack = b
		case "prevTrack":
			k.prevTrack = b
		case "seekBack":
			k.seekBack = b
		case "seekFwd":
			k.seekFwd = b
		case "volDown":
			k.volDown = b
		case "volUp":
			k.volUp = b
		case "shuffle":
			k.shuffle = b
		case "repeat":
			k.repeat = b
		case "like":
			k.like = b
		case "remove":
			k.remove = b
		case "filter":
			k.filter = b
		case "search":
			k.search = b
		case "back":
			k.back = b
		case "help":
			k.help = b
		case "quit":
			k.quit = b
		default:
			return keymap{}, fmt.Errorf("keybinds: unknown action %q", action)
		}
	}
	return k, nil
}

// keyLabel maps a bubbletea key name to its help-strip spelling; unmapped
// names pass through unchanged.
func keyLabel(k string) string {
	switch k {
	case " ":
		return "space"
	case "left":
		return "←"
	case "right":
		return "→"
	case "up":
		return "↑"
	case "down":
		return "↓"
	}
	return k
}

// firstKey is the label shown for a binding in the help and hint strips: its
// first configured key (the one new users should press), rendered by
// keyLabel.
func firstKey(b key.Binding) string {
	ks := b.Keys()
	if len(ks) == 0 {
		return ""
	}
	return keyLabel(ks[0])
}

// helpRow is one line of the `?` overlay.
type helpRow struct {
	keys string
	desc string
}

// helpRows is the full keymap rendered for the `?` overlay, in the order the
// plan lists it. Key labels are derived from the live bindings, so a
// configured override can never be documented with the wrong key.
func (k keymap) helpRows() []helpRow {
	label := func(bs ...key.Binding) string {
		labels := make([]string, 0, len(bs))
		for _, b := range bs {
			if s := firstKey(b); s != "" {
				labels = append(labels, s)
			}
		}
		return strings.Join(labels, " / ")
	}
	return []helpRow{
		{label(k.down, k.up), "move cursor"},
		{label(k.focusSongs, k.focusNow, k.focusPlaylists, k.focusQueue), "focus Songs / Now Playing / Playlists / Queue"},
		{label(k.nextPanel, k.prevPanel), "cycle panel focus"},
		{label(k.play), "play selected (replaces queue with list context)"},
		{label(k.queue, k.playNext), "queue / play next"},
		{label(k.toggle), "pause or resume"},
		{label(k.nextTrack, k.prevTrack), "next / previous track"},
		{label(k.seekBack, k.seekFwd), "seek ±5s"},
		{label(k.volDown, k.volUp), "volume down / up"},
		{label(k.shuffle), "shuffle on/off"},
		{label(k.repeat), "repeat cycle (off → all → one)"},
		{label(k.like), "like track"},
		{label(k.remove), "remove from queue"},
		{label(k.filter), "local filter"},
		{label(k.search), "search YouTube Music · tab: Songs/Albums/Playlists"},
		{label(k.back), "back"},
		{label(k.help), "close this help"},
		{label(k.quit), "quit"},
	}
}

// hintsBar is the one-line key hint strip under the panels, verbatim from
// the plan's reference layout — built from the live bindings so a rebind
// updates the strip too.
func (k keymap) hintsBar() string {
	return " " + firstKey(k.play) + " play · " + firstKey(k.toggle) +
		" pause · " + firstKey(k.nextTrack) + "/" + firstKey(k.prevTrack) +
		" next · " + firstKey(k.queue) + " queue · " + firstKey(k.filter) +
		" filter · " + firstKey(k.search) + " search · " + firstKey(k.help) + " help"
}
