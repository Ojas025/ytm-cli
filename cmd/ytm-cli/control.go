// Playback control command tree: thin clients over the control socket.
// `ytm-cli play` resumes; its subcommands (pause/now/seek/…) are one dial
// each against a running TUI instance.
//
// Topology note: main.go's root.AddCommand block gives this file exactly
// one root entry, so the control verbs live under `play` as subcommands
// (ytm-cli play pause, ytm-cli play now, …) rather than as ten separate
// top-level commands.
package main

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/ojas/musicli/internal/ctlsocket"
	"github.com/ojas/musicli/internal/playback"
	"github.com/ojas/musicli/internal/player"
	"github.com/spf13/cobra"
)

// newControlClient builds the socket client. Package var so tests can point
// it at a temp-dir socket without touching the XDG runtime path.
var newControlClient = func() *ctlsocket.Client {
	return ctlsocket.NewClient("")
}

// controlSpec describes one control subcommand: what it sends and whether
// its result is printed (only data-bearing commands are).
type controlSpec struct {
	name    string
	short   string
	args    cobra.PositionalArgs
	example string
	display bool
}

// controlSubcommands is the protocol surface, minus `play` (the parent's
// own RunE). Kept as data so help text, arg validation and dispatch can
// never drift apart from each other.
var controlSubcommands = []controlSpec{
	{"pause", "Pause playback", cobra.NoArgs, "  ytm-cli play pause", false},
	{"toggle", "Toggle pause/resume", cobra.NoArgs, "  ytm-cli play toggle", false},
	{"next", "Skip to the next queue entry", cobra.NoArgs, "  ytm-cli play next", false},
	{"prev", "Go back to the previous queue entry", cobra.NoArgs, "  ytm-cli play prev", false},
	{"stop", "Stop playback and clear the player", cobra.NoArgs, "  ytm-cli play stop", false},
	// Negative deltas need "--" so cobra does not read "-15" as flags.
	{"seek", "Seek by a delta in seconds (negative rewinds)",
		cobra.ExactArgs(1), "  ytm-cli play seek -- -15\n  ytm-cli play seek -- 30", false},
	{"vol", "Set absolute volume (0-100)",
		cobra.ExactArgs(1), "  ytm-cli play vol 40", false},
	{"now", "Show the current track and position",
		cobra.NoArgs, "  ytm-cli play now\n  ytm-cli play now --json", true},
	{"queue", "Show the queue",
		cobra.NoArgs, "  ytm-cli play queue\n  ytm-cli play queue --plain", true},
	{"like", "Like the current track (or a given video id)",
		cobra.MaximumNArgs(1), "  ytm-cli play like\n  ytm-cli play like dQw4w9WgXcQ", false},
}

func newControlCmd() *cobra.Command {
	root := &cobra.Command{
		Use:   "play",
		Short: "Control playback in a running ytm-cli instance",
		Long: `Control a running ytm-cli instance (the TUI) over its local control socket.

Every subcommand dials $XDG_RUNTIME_DIR/ytm-cli.sock once. If no instance
is running the command fails with a clear message instead of a raw socket
error. Use --json/--plain for machine-readable output where applicable.`,
		Example: `  ytm-cli play                # resume
  ytm-cli play pause
  ytm-cli play next
  ytm-cli play now
  ytm-cli play seek -- -15
  ytm-cli play vol 40
  ytm-cli play queue --json`,
		Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, args []string) error {
			return runControl(c, playback.CmdPlay, nil)
		},
	}
	for _, spec := range controlSubcommands {
		spec := spec // capture: the loop variable is shared pre-Go1.22 semantics
		cmd := &cobra.Command{
			Use:     spec.name,
			Short:   spec.short,
			Args:    spec.args,
			Example: spec.example,
			RunE: func(c *cobra.Command, args []string) error {
				return runControl(c, spec.name, args)
			},
		}
		root.AddCommand(cmd)
	}
	return root
}

// runControl performs one request/response round trip and renders the
// result. A dead instance is translated into a friendly error; a live
// instance that rejects the command surfaces its message verbatim.
func runControl(c *cobra.Command, cmd string, args []string) error {
	result, err := newControlClient().Do(c.Context(), cmd, args...)
	if err != nil {
		if ctlsocket.IsNoInstance(err) {
			return fmt.Errorf("%w; start the TUI first (ytm-cli)", ctlsocket.ErrNoInstance)
		}
		return err
	}
	switch cmd {
	case playback.CmdNow:
		return printNow(c, result)
	case playback.CmdQueue:
		return printQueue(c, result)
	}
	return nil
}

// printNow renders the `now` payload in the selected output mode.
func printNow(c *cobra.Command, result ctlsocket.Result) error {
	var now playback.NowResult
	if err := result.Decode(&now); err != nil {
		return err
	}
	if g.json {
		return printJSON(c, now)
	}
	if g.plain {
		c.Println(strings.Join([]string{
			now.State,
			now.Track.Title,
			now.Track.Artist,
			formatSeconds(int(now.Track.DurationS)),
			formatSeconds(int(now.Position)),
			strconv.Itoa(now.Volume),
			strconv.Itoa(now.Index),
		}, "\t"))
		return nil
	}
	line := stateIcon(now.State) + " " + now.Track.Title
	if now.Track.Artist != "" {
		line += " — " + now.Track.Artist
	}
	c.Println(line)
	c.Printf("  %s / %s · vol %d%% · %s\n",
		formatSeconds(int(now.Position)),
		formatSeconds(int(now.Track.DurationS)),
		now.Volume, now.State)
	c.Printf("  queue %s\n", queuePosition(now.Index, len(now.Tracks)))
	return nil
}

// printQueue renders the `queue` payload as an aligned table with the
// current row marked.
func printQueue(c *cobra.Command, result ctlsocket.Result) error {
	var rows playback.QueueResult
	if err := result.Decode(&rows); err != nil {
		return err
	}
	if g.json {
		return printJSON(c, rows)
	}
	if len(rows.Tracks) == 0 {
		c.Println("queue is empty")
		return nil
	}
	base := trackRows(rows.Tracks)
	if rows.Index >= 0 && rows.Index < len(base) {
		base[rows.Index][0] = "▶" + base[rows.Index][0]
	}
	if g.plain {
		for _, row := range base {
			c.Println(strings.Join(row, "\t"))
		}
		return nil
	}
	for _, line := range renderTable(itemHeaders, base, outputWidth(), 1) {
		c.Println(line)
	}
	return nil
}

// trackRows mirrors itemRows for player.Track values: the control socket
// speaks the playback domain type, not the API domain type, so the shared
// #/title/artist/duration rendering needs a parallel mapper.
func trackRows(tracks []player.Track) [][]string {
	rows := make([][]string, 0, len(tracks))
	for i, t := range tracks {
		dur := "-"
		if t.DurationS > 0 {
			dur = formatSeconds(int(t.DurationS))
		}
		rows = append(rows, []string{
			strconv.Itoa(i + 1),
			t.Title,
			t.Artist,
			dur,
		})
	}
	return rows
}

// stateIcon maps the wire state onto a glyph for human output.
func stateIcon(state string) string {
	switch state {
	case "playing":
		return "▶"
	case "paused":
		return "⏸"
	default:
		return "·"
	}
}

// queuePosition renders "current/total" for human output; an empty queue
// shows a dash rather than "-1/0".
func queuePosition(index, total int) string {
	if index < 0 {
		return fmt.Sprintf("-/%d", total)
	}
	return fmt.Sprintf("%d/%d", index+1, total)
}

// errNoDisplay keeps the compiler honest about unused imports if the
// display switch ever shrinks; it documents that non-display commands
// intentionally produce no output.
var _ = errors.Is
