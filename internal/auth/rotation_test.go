package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ojas/musicli/internal/ytmusic"
)

// testSession is a minimal stored session the rotation loop can load.
func testSession() Session {
	return Session{
		Source:  string(SourcePaste),
		Account: "Test User",
		Cookies: "SAPISID=secret; __Secure-1PSIDTS=stale; old=keep",
	}
}

// newRotationFixture wires a fake-keyring vault with a stored session.
func newRotationFixture(t *testing.T) *Vault {
	t.Helper()
	vault, _ := fakeKeyring(t)
	if err := SaveSession(context.Background(), vault, testSession()); err != nil {
		t.Fatalf("SaveSession: %v", err)
	}
	return vault
}

func TestRotationRotatesOnSchedule(t *testing.T) {
	var mu sync.Mutex
	var requests int
	var lastBody, lastCookie string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests++
		body := make([]byte, r.ContentLength)
		_, _ = r.Body.Read(body)
		lastBody = string(body)
		lastCookie = r.Header.Get("Cookie")
		mu.Unlock()
		if r.Method != http.MethodPost {
			t.Errorf("method = %s, want POST", r.Method)
		}
		if r.Header.Get("Origin") != rotateHost {
			t.Errorf("Origin = %q, want %q", r.Header.Get("Origin"), rotateHost)
		}
		w.Header().Add("Set-Cookie", "SIDCC=newtoken; Domain=.youtube.com; Path=/")
	}))
	// No defer: the schedule test closes the server explicitly before
	// asserting, so no handler can log after the test returns.

	vault := newRotationFixture(t)
	rotation := NewRotation(vault, RotationOptions{
		Interval:  20 * time.Millisecond,
		MinGap:    time.Millisecond,
		RotateURL: server.URL,
	})
	ctx, cancel := context.WithCancel(context.Background())
	if err := rotation.Start(ctx); err != nil {
		cancel()
		server.Close()
		t.Fatalf("Start: %v", err)
	}
	time.Sleep(150 * time.Millisecond)
	cancel()
	rotation.await()
	// Drain before asserting: Close waits for any in-flight handler, so no
	// t.Errorf can fire after the test returns.
	server.Close()

	mu.Lock()
	defer mu.Unlock()
	if requests < 3 {
		t.Errorf("rotation fired %d times in 150ms, want >= 3", requests)
	}
	if lastBody != rotateBody {
		t.Errorf("body = %q, want %q", lastBody, rotateBody)
	}
	if !strings.Contains(lastCookie, "SAPISID=secret") {
		t.Errorf("Cookie header %q missing the stored session", lastCookie)
	}
	if rotation.Status().LastRotate.IsZero() {
		t.Error("Status().LastRotate not stamped")
	}
}

func TestRotationAbsorbsSetCookie(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A rotated wide cookie, a host-only cookie (different jar — must
		// be ignored), a deletion (must not remove anything), and a new
		// wide cookie (must be appended).
		w.Header().Add("Set-Cookie", "__Secure-1PSIDTS=fresh; Domain=.youtube.com; Path=/")
		w.Header().Add("Set-Cookie", "local=skip; Path=/")
		w.Header().Add("Set-Cookie", "old=; Domain=.youtube.com; Path=/; Max-Age=0")
		w.Header().Add("Set-Cookie", "SIDCC=brandnew; Domain=youtube.com; Path=/")
	}))
	defer server.Close()

	vault := newRotationFixture(t)
	rotation := NewRotation(vault, RotationOptions{RotateURL: server.URL})
	rotation.rotateOnce(context.Background())

	session, err := LoadSession(context.Background(), vault)
	if err != nil {
		t.Fatalf("LoadSession: %v", err)
	}
	checks := []struct {
		cookie string
		want   bool
	}{
		{"__Secure-1PSIDTS=fresh", true},  // rotated in place
		{"SIDCC=brandnew", true},          // appended
		{"old=keep", true},                // deletion ignored
		{"SAPISID=secret", true},          // untouched
		{"__Secure-1PSIDTS=stale", false}, // replaced
		{"local=skip", false},             // host-only not absorbed
	}
	for _, check := range checks {
		got := strings.Contains(session.Cookies, check.cookie)
		if got != check.want {
			t.Errorf("session contains %q = %v, want %v (cookies: %s)",
				check.cookie, got, check.want, session.Cookies)
		}
	}
	if session.LastRotated.IsZero() {
		t.Error("LastRotated not stamped")
	}
	status := rotation.Status()
	if status.LastRotate.IsZero() || status.LastRotateError != "" {
		t.Errorf("status = %+v, want a clean attempt", status)
	}
}

func TestRotationMinGapEnforced(t *testing.T) {
	var mu sync.Mutex
	var requests int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests++
		mu.Unlock()
	}))
	defer server.Close()

	vault := newRotationFixture(t)
	rotation := NewRotation(vault, RotationOptions{
		MinGap:    time.Hour,
		RotateURL: server.URL,
	})
	ctx := context.Background()
	rotation.rotateOnce(ctx)
	rotation.rotateOnce(ctx)

	mu.Lock()
	defer mu.Unlock()
	if requests != 1 {
		t.Errorf("server saw %d requests, want 1 (second call inside the gap)", requests)
	}
}

func TestRotationRefusalBackoff(t *testing.T) {
	var mu sync.Mutex
	var requests int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests++
		mu.Unlock()
		w.WriteHeader(http.StatusForbidden)
	}))
	defer server.Close()

	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	vault := newRotationFixture(t)
	rotation := NewRotation(vault, RotationOptions{
		MinGap:    time.Millisecond,
		RotateURL: server.URL,
		Now:       func() time.Time { return now },
	})
	ctx := context.Background()

	// Five refusals are below the run threshold: no pause yet.
	for i := 0; i < 5; i++ {
		rotation.rotateOnce(ctx)
		now = now.Add(time.Second)
	}
	if status := rotation.Status(); !status.PausedUntil.IsZero() || status.Refusals != 5 {
		t.Fatalf("after 5 refusals: %+v, want Refusals=5 and no pause", status)
	}

	// The 6th consecutive refusal starts the pause at 5s.
	rotation.rotateOnce(ctx)
	status := rotation.Status()
	if status.Refusals != refusalRun {
		t.Fatalf("Refusals = %d, want %d", status.Refusals, refusalRun)
	}
	if want := now.Add(5 * time.Second); !status.PausedUntil.Equal(want) {
		t.Errorf("PausedUntil = %v, want %v (5s first pause)", status.PausedUntil, want)
	}

	// While paused, no request reaches Google.
	rotation.rotateOnce(ctx)
	mu.Lock()
	if requests != refusalRun {
		t.Errorf("saw %d requests while paused, want %d", requests, refusalRun)
	}
	mu.Unlock()

	// After the pause, the next refusal doubles: 10s.
	now = status.PausedUntil.Add(time.Second)
	rotation.rotateOnce(ctx)
	status = rotation.Status()
	if status.Refusals != refusalRun+1 {
		t.Errorf("Refusals = %d, want %d", status.Refusals, refusalRun+1)
	}
	if want := now.Add(10 * time.Second); !status.PausedUntil.Equal(want) {
		t.Errorf("PausedUntil = %v, want %v (10s second pause)", status.PausedUntil, want)
	}
}

// TestBackoffProgression pins the 5s→40s doubling curve directly.
func TestBackoffProgression(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	rotation := NewRotation(NewVault(), RotationOptions{Now: func() time.Time { return now }})
	wantDelays := []time.Duration{
		0, 0, 0, 0, 0, // refusals 1-5: no pause
		5 * time.Second, // 6th
		10 * time.Second,
		20 * time.Second,
		40 * time.Second,
		40 * time.Second, // ceiling: 5s << 3
		40 * time.Second,
	}
	for i, want := range wantDelays {
		got := rotation.noteRefusal(now)
		if got != want {
			t.Errorf("refusal %d: delay = %v, want %v", i+1, got, want)
		}
	}
	status := rotation.Status()
	if status.Refusals != len(wantDelays) {
		t.Errorf("Refusals = %d, want %d", status.Refusals, len(wantDelays))
	}
	if want := now.Add(40 * time.Second); !status.PausedUntil.Equal(want) {
		t.Errorf("PausedUntil = %v, want %v", status.PausedUntil, want)
	}
}

// signedOutError mirrors what Verify produces when Google no longer knows
// the session (ErrVerifyFailed wrapping ytmusic's signed-out causes).
func signedOutError() error {
	return fmt.Errorf("%w: %w", ErrVerifyFailed, ytmusic.ErrNotFound)
}

func TestWatchDeclaresExpiredAfterTwoFailures(t *testing.T) {
	vault := newRotationFixture(t)
	var mu sync.Mutex
	var calls int
	rotation := NewRotation(vault, RotationOptions{
		Interval:     10 * time.Millisecond,
		RecheckDelay: 20 * time.Millisecond,
		Verify: func(context.Context) error {
			mu.Lock()
			calls++
			mu.Unlock()
			return signedOutError()
		},
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := rotation.Watch(ctx); err != nil {
		t.Fatalf("Watch: %v", err)
	}

	select {
	case msg := <-rotation.Expired():
		if msg != "session expired: run `ytm-cli auth refresh`" {
			t.Errorf("message = %q", msg)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no expiry message within 2s")
	}
	cancel()
	rotation.await()
	mu.Lock()
	got := calls
	mu.Unlock()
	if got < 2 {
		t.Errorf("verify ran %d times, want at least 2 (the double check)", got)
	}
	if !rotation.Status().Expired {
		t.Error("Status().Expired not latched")
	}
}

func TestWatchSingleFailureIsAHiccup(t *testing.T) {
	vault := newRotationFixture(t)
	var mu sync.Mutex
	var calls int
	rotation := NewRotation(vault, RotationOptions{
		Interval:     10 * time.Millisecond,
		RecheckDelay: 15 * time.Millisecond,
		Verify: func(context.Context) error {
			mu.Lock()
			defer mu.Unlock()
			calls++
			if calls == 1 {
				return signedOutError() // first answer is a hiccup
			}
			return nil
		},
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := rotation.Watch(ctx); err != nil {
		t.Fatalf("Watch: %v", err)
	}
	time.Sleep(120 * time.Millisecond)
	cancel()
	rotation.await()

	select {
	case msg := <-rotation.Expired():
		t.Fatalf("unexpected expiry after a recovered failure: %q", msg)
	default:
	}
	if rotation.Status().Expired {
		t.Error("one failure must not expire the session")
	}
	mu.Lock()
	got := calls
	mu.Unlock()
	if got < 3 {
		t.Errorf("verify ran %d times, want the loop to keep going", got)
	}
	// A successful verification stamps LastValidated for `auth status`.
	session, err := LoadSession(context.Background(), vault)
	if err != nil {
		t.Fatalf("LoadSession: %v", err)
	}
	if session.LastValidated.IsZero() {
		t.Error("LastValidated not stamped after a successful Verify")
	}
}

func TestWatchNetworkHiccupNeverExpires(t *testing.T) {
	vault := newRotationFixture(t)
	var mu sync.Mutex
	var calls int
	rotation := NewRotation(vault, RotationOptions{
		Interval:     10 * time.Millisecond,
		RecheckDelay: 10 * time.Millisecond,
		Verify: func(context.Context) error {
			mu.Lock()
			calls++
			mu.Unlock()
			// Two consecutive failures, but a timeout — not Google's
			// signed-out answer — so the session must survive.
			return fmt.Errorf("%w: %w", ErrVerifyFailed, context.DeadlineExceeded)
		},
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := rotation.Watch(ctx); err != nil {
		t.Fatalf("Watch: %v", err)
	}
	time.Sleep(100 * time.Millisecond)
	cancel()
	rotation.await()

	if rotation.Status().Expired {
		t.Error("network failures must not expire the session")
	}
	mu.Lock()
	got := calls
	mu.Unlock()
	if got < 2 {
		t.Errorf("verify ran %d times, want the double check to have run", got)
	}
}

func TestSessionLooksSignedOut(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{name: "nil", err: nil, want: false},
		{name: "verify wrapping not-found", err: signedOutError(), want: true},
		{
			name: "verify wrapping not-authenticated",
			err:  fmt.Errorf("%w: %w", ErrVerifyFailed, ytmusic.ErrNotAuthenticated),
			want: true,
		},
		{
			name: "verify wrapping 403",
			err:  fmt.Errorf("%w: %w", ErrVerifyFailed, ytmusic.APIError{Status: http.StatusForbidden}),
			want: true,
		},
		{
			name: "verify wrapping 500",
			err:  fmt.Errorf("%w: %w", ErrVerifyFailed, ytmusic.APIError{Status: http.StatusInternalServerError}),
			want: false,
		},
		{
			name: "verify wrapping timeout",
			err:  fmt.Errorf("%w: %w", ErrVerifyFailed, context.DeadlineExceeded),
			want: false,
		},
		{name: "missing local session", err: ErrNoSession, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := sessionLooksSignedOut(tt.err); got != tt.want {
				t.Errorf("sessionLooksSignedOut(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}

func TestRotationStartWithoutSession(t *testing.T) {
	vault, _ := fakeKeyring(t)
	rotation := NewRotation(vault, RotationOptions{})
	if err := rotation.Start(context.Background()); !errors.Is(err, ErrNoSession) {
		t.Errorf("Start = %v, want ErrNoSession", err)
	}
	if err := rotation.Watch(context.Background()); !errors.Is(err, ErrNoSession) {
		t.Errorf("Watch = %v, want ErrNoSession", err)
	}
}
