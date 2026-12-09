package auth

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ojas/musicli/internal/ytmusic"
)

const (
	// defaultRotateInterval is how often the keep-alive loop asks Google
	// to refresh the session's cookies — the cadence of an open YouTube
	// tab (ytm-rs keep_signed_in: every 10 minutes).
	defaultRotateInterval = 10 * time.Minute
	// defaultMinRotateGap is the ≥60s spacing Google's 429s enforce
	// between RotateCookies calls (plan §1 finding 2).
	defaultMinRotateGap = time.Minute
	// defaultRecheckDelay spaces the two expiry checks; ytm-rs waits a
	// minute so a throttled first answer can recover.
	defaultRecheckDelay = time.Minute

	// rotateURL/rotateBody mirror the exact request an open YouTube tab
	// makes (ytm-rs webmusic.rs::rotate): POST accounts.youtube.com with
	// this opaque body. The endpoint answers only with Set-Cookie headers.
	rotateURL     = "https://accounts.youtube.com/RotateCookies"
	rotateBody    = `[000,"-0000000000000000000"]`
	rotateHost    = "https://accounts.youtube.com"
	rotateTimeout = 15 * time.Second
	// rotateUA has to look like a desktop browser or Google refuses the
	// call the way it refuses a bare Go client.
	rotateUA = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0.0.0 Safari/537.36"

	// Backoff after refused (401/403) signed-in requests: a few in a row
	// are normal; from the 6th consecutive refusal rotation pauses,
	// doubling 5s → 10s → 20s → 40s (ytm-rs ytmapi.rs::refused: RUN=6,
	// 5_000ms << min(n-RUN, 3)).
	refusalRun      = 6
	backoffBase     = 5 * time.Second
	maxBackoffShift = 3 // 5s << 3 = 40s ceiling

	// expiredMessage is what the CLI/TUI surfaces when the session is
	// declared dead after two failed verifications a minute apart.
	expiredMessage = "session expired: run `ytm-cli auth refresh`"
)

// RotationStatus is a snapshot of keep-alive health for `auth status`.
// Error strings never contain cookie values — only names and statuses.
type RotationStatus struct {
	// LastRotate is the last rotation ATTEMPT (success or refusal); the
	// ≥60s gap is measured from it so a refused call also cools down.
	LastRotate time.Time `json:"last_rotate,omitempty"`
	// LastRotateError names why the last attempt failed, if it did.
	LastRotateError string `json:"last_rotate_error,omitempty"`
	// LastVerify is the last identity-check attempt.
	LastVerify time.Time `json:"last_verify,omitempty"`
	// LastVerifyError names why the last identity check failed, if it did.
	LastVerifyError string `json:"last_verify_error,omitempty"`
	// Refusals counts consecutive 401/403 answers since the last success;
	// Refusals >= refusalRun pauses rotation (see PausedUntil).
	Refusals int `json:"consecutive_refusals"`
	// PausedUntil is when rotation may resume after backoff.
	PausedUntil time.Time `json:"paused_until,omitempty"`
	// Expired latches once two verifications fail back to back.
	Expired bool `json:"expired"`
}

// RotationOptions tunes the keep-alive loop. Zero values resolve to the
// production cadences; tests inject short intervals, a fake clock, a
// stub Verify, and a local RotateURL.
type RotationOptions struct {
	Interval     time.Duration // rotation + verification tick; default 10 min
	MinGap       time.Duration // minimum spacing between RotateCookies calls; default 60s
	RecheckDelay time.Duration // spacing of the two expiry checks; default 60s
	HTTPClient   *http.Client
	RotateURL    string // test seam; default accounts.youtube.com/RotateCookies
	// Verify replaces the identity call (test seam). When nil the stored
	// session's cookies drive one real ytmusic Account() call.
	Verify func(ctx context.Context) error
	// Now replaces time.Now for deterministic backoff tests.
	Now func() time.Time
	// OnExpired is called with expiredMessage when the session dies, so a
	// caller can banner it without polling the channel.
	OnExpired func(message string)
}

// Rotation keeps a stored session alive: it rotates Google-side cookies on
// a timer, absorbs the Set-Cookie headers back into the vault, and watches
// for expiry with a two-strike rule.
type Rotation struct {
	vault *Vault
	opts  RotationOptions

	mu      sync.Mutex
	status  RotationStatus
	expired chan string
	wg      sync.WaitGroup // tracks Start/Watch goroutines for clean shutdown
}

// NewRotation builds a rotation loop over vault with production defaults
// for every unset option.
func NewRotation(vault *Vault, opts RotationOptions) *Rotation {
	if opts.Interval <= 0 {
		opts.Interval = defaultRotateInterval
	}
	if opts.MinGap <= 0 {
		opts.MinGap = defaultMinRotateGap
	}
	if opts.RecheckDelay <= 0 {
		opts.RecheckDelay = defaultRecheckDelay
	}
	if opts.RotateURL == "" {
		opts.RotateURL = rotateURL
	}
	if opts.HTTPClient == nil {
		opts.HTTPClient = &http.Client{}
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	return &Rotation{
		vault:   vault,
		opts:    opts,
		expired: make(chan string, 1),
	}
}

// Start launches the rotation goroutine: every Interval it rotates the
// stored session's cookies (never closer than MinGap apart), absorbs the
// response's Set-Cookie headers into the stored session, and saves the
// vault. It stops when ctx is done. The immediate error means there is no
// stored session to keep alive.
func (r *Rotation) Start(ctx context.Context) error {
	if _, err := LoadSession(ctx, r.vault); err != nil {
		return err
	}
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		ticker := time.NewTicker(r.opts.Interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				r.rotateOnce(ctx)
			}
		}
	}()
	return nil
}

// Watch launches expiry-detection goroutine on the same tick. A single
// failed verification is treated as a hiccup: it is retried once after
// RecheckDelay, and only TWO consecutive failures declare the session
// expired and emit expiredMessage (ytm-rs: "one signed-out answer can be a
// hiccup").
func (r *Rotation) Watch(ctx context.Context) error {
	if _, err := LoadSession(ctx, r.vault); err != nil {
		return err
	}
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		ticker := time.NewTicker(r.opts.Interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				r.checkOnce(ctx)
			}
		}
	}()
	return nil
}

// Expired yields the one-shot expiry message (buffered; later sends are
// dropped — one banner is enough).
func (r *Rotation) Expired() <-chan string {
	return r.expired
}

// await blocks until every goroutine Start/Watch launched has exited, so a
// caller that cancelled the context can touch the vault without racing the
// loop's last iteration.
func (r *Rotation) await() {
	r.wg.Wait()
}

// Status returns a copy of the health snapshot for `auth status`.
func (r *Rotation) Status() RotationStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.status
}

// rotateOnce performs one rotation attempt: backoff and min-gap gating,
// load session, POST RotateCookies, absorb Set-Cookie headers, save.
func (r *Rotation) rotateOnce(ctx context.Context) {
	now := r.opts.Now()
	status := r.Status()
	if now.Before(status.PausedUntil) {
		return // waiting out a refusal backoff
	}
	if last := status.LastRotate; !last.IsZero() && now.Sub(last) < r.opts.MinGap {
		return // ≥60s spacing: Google 429s closer calls
	}
	session, err := LoadSession(ctx, r.vault)
	if err != nil {
		r.recordRotate(now, err)
		return
	}
	lines, err := r.postRotate(ctx, session.Cookies)
	r.recordRotate(now, err)
	if err != nil {
		var refused *refusalError
		if errors.As(err, &refused) {
			r.noteRefusal(now)
		}
		return
	}
	r.resetRefusals()
	absorbSetCookieLines(&session.Cookies, lines, now)
	session.LastRotated = now
	if err := SaveSession(ctx, r.vault, session); err != nil {
		r.setRotateError(err)
	}
}

// refusalError marks a 401/403 answer: YouTube refused a signed-in
// request, which is what the backoff counts.
type refusalError struct {
	status int
}

func (e *refusalError) Error() string {
	return fmt.Sprintf("rotate cookies: refused with HTTP %d", e.status)
}

// postRotate sends the exact RotateCookies request an open tab makes and
// returns the raw Set-Cookie header lines for absorption.
func (r *Rotation) postRotate(ctx context.Context, cookieHeader string) ([]string, error) {
	reqCtx, cancel := context.WithTimeout(ctx, rotateTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, r.opts.RotateURL, strings.NewReader(rotateBody))
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", rotateUA)
	req.Header.Set("Origin", rotateHost)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Cookie", cookieHeader)
	resp, err := r.opts.HTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, &refusalError{status: resp.StatusCode}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("rotate cookies: %s", resp.Status)
	}
	return resp.Header.Values("Set-Cookie"), nil
}

// absorbSetCookieLines merges Google's Set-Cookie headers into the stored
// Cookie header, mirroring ytm-rs webmusic.rs::updated: only youtube.com
// wide cookies count (host-only ones belong to a different jar), and
// deletions are skipped — a revoked session is noticed by failed
// verifications, not by cookie removal. Returns whether anything changed.
func absorbSetCookieLines(header *string, lines []string, now time.Time) bool {
	jar, _ := ParseCookieHeader(*header) // a torn header starts from empty
	index := map[string]int{}
	for i, cookie := range jar {
		if _, seen := index[cookie.Name]; !seen {
			index[cookie.Name] = i
		}
	}
	changed := false
	for _, line := range lines {
		name, value, attrs, ok := splitSetCookie(line)
		if !ok || name == "" {
			continue
		}
		wide := false
		if domain, hasDomain := attrs["domain"]; hasDomain {
			wide = strings.EqualFold(strings.TrimPrefix(strings.TrimSpace(domain), "."), "youtube.com")
		}
		gone := value == "" || setCookieDeleted(attrs, now)
		if !wide || gone {
			continue
		}
		if i, exists := index[name]; exists {
			if jar[i].Value != value {
				jar[i].Value = value
				changed = true
			}
		} else {
			jar = append(jar, &http.Cookie{Name: name, Value: value})
			index[name] = len(jar) - 1
			changed = true
		}
	}
	if changed {
		*header = headerFromJar(jar)
	}
	return changed
}

// splitSetCookie parses one Set-Cookie line into name, value, and its
// lower-cased attributes (the absorption rules only need domain/max-age/
// expires).
func splitSetCookie(line string) (name, value string, attrs map[string]string, ok bool) {
	parts := strings.Split(line, ";")
	name, value, found := strings.Cut(parts[0], "=")
	if !found {
		return "", "", nil, false
	}
	name = strings.TrimSpace(name)
	value = strings.TrimSpace(value)
	attrs = map[string]string{}
	for _, part := range parts[1:] {
		key, val, hasVal := strings.Cut(part, "=")
		key = strings.ToLower(strings.TrimSpace(key))
		if key == "" {
			continue
		}
		if hasVal {
			attrs[key] = strings.TrimSpace(val)
		} else {
			attrs[key] = ""
		}
	}
	return name, value, attrs, true
}

// setCookieDeleted applies ytm-rs's deletion heuristics: Max-Age <= 0 or
// an Expires year before the current year (Google sends far-past dates to
// delete cookies, and the value alone can't distinguish a real logout
// marker from a rotation).
func setCookieDeleted(attrs map[string]string, now time.Time) bool {
	if raw, ok := attrs["max-age"]; ok {
		if seconds, err := strconv.Atoi(raw); err == nil && seconds <= 0 {
			return true
		}
	}
	if raw, ok := attrs["expires"]; ok {
		for _, token := range strings.FieldsFunc(raw, func(r rune) bool { return !('0' <= r && r <= '9') }) {
			if len(token) == 4 {
				if year, err := strconv.Atoi(token); err == nil && year < now.Year() {
					return true
				}
				break
			}
		}
	}
	return false
}

// noteRefusal counts one 401/403: below refusalRun nothing happens
// (individual requests are retried); from refusalRun on, rotation pauses
// for 5s doubling to a 40s ceiling. Returns the applied delay (0 = none).
func (r *Rotation) noteRefusal(now time.Time) time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.status.Refusals++
	n := r.status.Refusals
	if n < refusalRun {
		return 0
	}
	shift := n - refusalRun
	if shift > maxBackoffShift {
		shift = maxBackoffShift
	}
	delay := backoffBase << shift
	if until := now.Add(delay); until.After(r.status.PausedUntil) {
		r.status.PausedUntil = until
	}
	return delay
}

// resetRefusals clears the refusal streak after a success.
func (r *Rotation) resetRefusals() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.status.Refusals = 0
}

// recordRotate stamps the attempt time and error ("" on success).
func (r *Rotation) recordRotate(now time.Time, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.status.LastRotate = now
	if err != nil {
		r.status.LastRotateError = err.Error()
	} else {
		r.status.LastRotateError = ""
	}
}

// setRotateError records a post-success persistence failure.
func (r *Rotation) setRotateError(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.status.LastRotateError = err.Error()
}

// Verify performs one identity check against the stored session (or the
// injected stub) and records its outcome for `auth status`.
func (r *Rotation) Verify(ctx context.Context) error {
	var err error
	if r.opts.Verify != nil {
		err = r.opts.Verify(ctx)
	} else {
		err = r.verifyStored(ctx)
	}
	now := r.opts.Now()
	r.mu.Lock()
	r.status.LastVerify = now
	if err != nil {
		r.status.LastVerifyError = err.Error()
	} else {
		r.status.LastVerifyError = ""
	}
	refused := false
	r.mu.Unlock()
	if err == nil {
		r.stampValidated(ctx, now)
	} else {
		var apiErr ytmusic.APIError
		if errors.As(err, &apiErr) && (apiErr.Status == http.StatusUnauthorized || apiErr.Status == http.StatusForbidden) {
			refused = true
		}
	}
	if refused {
		r.noteRefusal(now)
	}
	return err
}

// verifyStored loads the session and makes the one real authenticated
// identity call through the forked ytmusic client.
func (r *Rotation) verifyStored(ctx context.Context) error {
	session, err := LoadSession(ctx, r.vault)
	if err != nil {
		return err
	}
	jar, err := ParseCookieHeader(session.Cookies)
	if err != nil {
		return err
	}
	_, err = Verify(ctx, jar)
	return err
}

// stampValidated persists LastValidated so a later `auth status` (a fresh
// process) can show it. Best-effort: failing to write a timestamp must not
// fail a verification that succeeded.
func (r *Rotation) stampValidated(ctx context.Context, at time.Time) {
	session, err := LoadSession(ctx, r.vault)
	if err != nil {
		return
	}
	session.LastValidated = at
	_ = SaveSession(ctx, r.vault, session)
}

// checkOnce runs the two-strike expiry rule: one failure → wait
// RecheckDelay → verify again; only a second failure that looks like
// Google saying "no such session" declares expiry. A failure that looks
// like a network hiccup (timeout, 5xx) learns nothing and the loop just
// waits for the next tick.
func (r *Rotation) checkOnce(ctx context.Context) {
	if err := r.Verify(ctx); err == nil {
		return
	}
	select {
	case <-ctx.Done():
		return
	case <-time.After(r.opts.RecheckDelay):
	}
	err := r.Verify(ctx)
	if err == nil || !sessionLooksSignedOut(err) {
		return // recovered, or the failure taught us nothing
	}
	r.markExpired()
}

// sessionLooksSignedOut distinguishes "Google no longer knows this
// session" from "the network was down": only the former may expire it.
func sessionLooksSignedOut(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrNoSession) {
		return false // local storage problem, not Google's answer
	}
	if errors.Is(err, ytmusic.ErrNotAuthenticated) {
		return true
	}
	if errors.Is(err, ytmusic.ErrNotFound) {
		return true // account menu had no signed-in identity
	}
	var apiErr ytmusic.APIError
	if errors.As(err, &apiErr) {
		return apiErr.Status == http.StatusUnauthorized || apiErr.Status == http.StatusForbidden
	}
	return false
}

// markExpired latches the expired state and emits the message once.
func (r *Rotation) markExpired() {
	r.mu.Lock()
	r.status.Expired = true
	r.mu.Unlock()
	select {
	case r.expired <- expiredMessage:
	default:
	}
	if r.opts.OnExpired != nil {
		r.opts.OnExpired(expiredMessage)
	}
}
