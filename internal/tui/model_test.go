package tui

import (
	"errors"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/ojas/musicli/internal/player"
)

// TestStatusExpiresOnlyForLatestMessage pins the toast generation guard: a
// tick scheduled by an older message must not clear a newer one.
func TestStatusExpiresOnlyForLatestMessage(t *testing.T) {
	m := newTestModel(t)
	m.toast("first")
	if m.status != "first" {
		t.Fatalf("status = %q, want first", m.status)
	}
	m.toast("second")

	// The stale expiry arrives late — the newer message must survive.
	next, _ := m.Update(statusExpireMsg{seq: 1})
	if got := next.(*Model).status; got != "second" {
		t.Errorf("stale expiry cleared the status: %q", got)
	}

	next, _ = m.Update(statusExpireMsg{seq: 2})
	if got := next.(*Model).status; got != "" {
		t.Errorf("status = %q, want it cleared after the real expiry", got)
	}
}

// TestNoticeBecomesStickyBanner pins I4: background-service notices (session
// expiry) render as a sticky banner that outranks toasts and expires only on
// its own generation — never on an older tick's schedule.
func TestNoticeBecomesStickyBanner(t *testing.T) {
	m := newTestModel(t)
	next, cmd := m.Update(noticeMsg{text: "session expired — run auth login"})
	model := next.(*Model)
	if model.banner != "session expired — run auth login" {
		t.Fatalf("banner = %q, want the notice text", model.banner)
	}
	if cmd == nil {
		t.Fatal("notice did not schedule a banner expiry")
	}

	// A toast arriving while the banner is live must not displace it.
	model.toast("queued 3 tracks")
	if got := model.statusLine(); !strings.Contains(got, "session expired") {
		t.Fatalf("statusLine during banner = %q, want the banner", got)
	}

	// Stale expiry: an older banner's tick must not clear a newer one.
	model.setBanner("second notice")
	next, _ = model.Update(bannerExpireMsg{seq: 1})
	if got := next.(*Model).banner; got != "second notice" {
		t.Fatalf("stale expiry cleared the banner: %q", got)
	}
	next, _ = model.Update(bannerExpireMsg{seq: 2})
	if got := next.(*Model).banner; got != "" {
		t.Fatalf("banner = %q after its own expiry, want cleared", got)
	}

	// The toast set meanwhile is still intact underneath.
	if got := next.(*Model).statusLine(); !strings.Contains(got, "queued 3 tracks") {
		t.Fatalf("statusLine after banner expiry = %q, want the toast back", got)
	}
}

// TestPlaybackEventRearmsSubscription checks the classic Bubble Tea event
// loop: every playback event both refreshes the render cache and returns a
// command that waits for the next one, so the stream is never dropped.
func TestPlaybackEventRearmsSubscription(t *testing.T) {
	m := newTestModel(t)
	before := m.deps.Playback.Snapshot()

	next, cmd := m.Update(playbackEventMsg{ev: player.Event{Kind: player.EventTimePos, Position: 42}})
	model := next.(*Model)
	if cmd == nil {
		t.Fatal("playback event did not re-arm waitForEvent — the stream would stop")
	}
	if model.lastTick.IsZero() {
		t.Error("lastTick was not refreshed, so the progress bar cannot extrapolate")
	}
	after := model.deps.Playback.Snapshot()
	if after.Position != before.Position {
		t.Logf("position advanced to %v", after.Position)
	}
}

// TestPlaybackErrorToasts covers the plan's error state: a backend failure
// surfaces in the status line instead of being swallowed.
func TestPlaybackErrorToasts(t *testing.T) {
	m := newTestModel(t)
	next, cmd := m.Update(playbackEventMsg{ev: player.Event{
		Kind: player.EventError,
		Err:  errors.New("stream died"),
	}})
	model := next.(*Model)
	if !strings.Contains(model.status, "stream died") {
		t.Errorf("status = %q, want the backend error", model.status)
	}
	if cmd == nil {
		t.Error("error path did not schedule the status expiry")
	}
}

// TestInitSubscribesAndLoads checks that startup arms the event subscription
// plus the two list loads — the loading states the panels show depend on it.
func TestInitSubscribesAndLoads(t *testing.T) {
	m := newTestModel(t)
	cmd := m.Init()
	if cmd == nil {
		t.Fatal("Init returned no command")
	}
	// Batch of 3 non-nil commands: executing it yields a BatchMsg of cmds.
	raw := runCmd(t, cmd)
	batch, ok := raw.(tea.BatchMsg)
	if !ok || len(batch) != 3 {
		t.Fatalf("Init produced %T (%d cmds), want a 3-command batch", raw, len(batch))
	}
}

// TestNowIsUsedForProgressExtrapolation keeps the Deps.Now contract honest:
// the playhead shown is the backend position plus the wall-clock time since
// the last event while playing.
func TestNowIsUsedForProgressExtrapolation(t *testing.T) {
	fixed := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	m := newTestModel(t)
	m.deps.Now = func() time.Time { return fixed }

	snap := player.Snapshot{State: player.StatePlaying, Position: 10}
	m.snapshot = snap
	m.lastTick = fixed

	if got := m.displayPosition(); got != 10 {
		t.Errorf("displayPosition at the tick = %v, want 10", got)
	}
	m.deps.Now = func() time.Time { return fixed.Add(5 * time.Second) }
	if got := m.displayPosition(); got != 15 {
		t.Errorf("displayPosition after 5s = %v, want 15", got)
	}

	// A paused player must not drift.
	snap.State = player.StatePaused
	m.snapshot = snap
	if got := m.displayPosition(); got != 10 {
		t.Errorf("paused displayPosition = %v, want the frozen backend value 10", got)
	}
}
