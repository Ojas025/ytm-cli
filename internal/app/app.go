// Package app wires the real backends into the TUI's consumer contracts —
// the one place that knows about auth, the InnerTube client, mpv, the queue,
// the conductor, the control socket and the rotation loop at the same time.
// cmd/ytm-cli calls Build once and hands the result to tui.Run; nothing in
// this package imports Bubble Tea.
package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/ojas/musicli/internal/auth"
	"github.com/ojas/musicli/internal/ctlsocket"
	"github.com/ojas/musicli/internal/playback"
	"github.com/ojas/musicli/internal/player"
	"github.com/ojas/musicli/internal/queue"
	"github.com/ojas/musicli/internal/tui"
	"github.com/ojas/musicli/internal/ytmusic"
)

// Tuning constants, named so behaviour is greppable in one spot.
const (
	// eventBuffer sizes the brokered event channel handed to the TUI. The
	// backend emits ~15 time-pos events/s; 64 gives minutes of slack if
	// the UI stalls, and the broker drops rather than blocks when full
	// (the TUI re-reads Snapshot() on every render anyway).
	eventBuffer = 64
	// noticeBuffer sizes the auth-notice channel (expiry toasts). Small on
	// purpose: expiry happens at most once per session.
	noticeBuffer = 4
)

// App is the built wiring: what the TUI renders against, plus a cleanup that
// tears every background service down in dependency order.
type App struct {
	Deps    *tui.Deps
	Cleanup func()
	// SignedIn and Account mirror the vault so callers can greet the user
	// or explain degraded behaviour without reloading the session.
	SignedIn bool
	Account  string
}

// jarSource serves the session's frozen cookie jar to the ytmusic client.
// Mirrors staticSource in cmd/ytm-cli/api.go — package main cannot be
// imported, and the type is three lines.
type jarSource struct{ cookies []*http.Cookie }

// Cookies implements the ytmusic client's source contract.
func (s jarSource) Cookies(context.Context) ([]*http.Cookie, error) { return s.cookies, nil }

// fanoutPlayer re-exposes the backend's event stream as the brokered one.
// player.Player.Events documents single-consumer, but the conductor and the
// TUI are two consumers — so app owns the only real reader (the broker in
// Build) and hands everyone this view.
type fanoutPlayer struct {
	player.Player
	events <-chan player.Event
}

// Events returns the brokered stream, not the backend's.
func (p *fanoutPlayer) Events() <-chan player.Event { return p.events }

// Build assembles the live wiring. parent governs the process; Build
// derives its own cancellable context so Cleanup can stop background work
// without touching the caller's. Build never returns a half-wired App: any
// fatal step (client, mpv) cancels and cleans up before returning.
func Build(parent context.Context) (*App, error) {
	ctx, cancel := context.WithCancel(parent)

	// --- 1. session → InnerTube client ---------------------------------
	vault := auth.NewVault()
	session, err := auth.LoadSession(ctx, vault)
	signedIn := false
	var jar []*http.Cookie
	switch {
	case err == nil:
		parsed, perr := auth.ParseCookieHeader(session.Cookies)
		if perr != nil {
			cancel()
			return nil, fmt.Errorf("parse stored session: %w", perr)
		}
		jar = parsed
		signedIn = true
	case auth.IsNoSession(err):
		// Anonymous mode still browses and searches (Track B verified this
		// live); library panels come back empty instead of erroring, which
		// is the graceful degradation ytm-rs shows before sign-in.
	default:
		cancel()
		return nil, err
	}
	client, err := ytmusic.NewClient(ytmusic.Options{
		Source:    jarSource{cookies: jar},
		Anonymous: !signedIn,
	})
	if err != nil {
		cancel()
		return nil, err
	}

	// --- 2. cookie jar for yt-dlp --------------------------------------
	// mpv/yt-dlp only ever read this file (0600, private temp dir), never
	// the raw header — same discipline as the spike and ytm-rs.
	var jarPath, jarDir string
	if signedIn {
		if dir, derr := os.MkdirTemp("", "ytm-cli-jar-*"); derr == nil {
			p := filepath.Join(dir, "cookies.txt")
			if werr := player.WriteNetscapeJar(p, jar); werr == nil {
				jarPath, jarDir = p, dir
			} else {
				_ = os.RemoveAll(dir)
			}
		}
		// Failure is non-fatal: yt-dlp then resolves anonymously, which
		// still plays most tracks; the vault stays authoritative and the
		// next start retries.
	}

	// --- 3. mpv --------------------------------------------------------
	// C4 prefetch: one resolver (yt-dlp + TTL cache, jar-authenticated when
	// signed in) shared by the player — Load peeks its cache — and the
	// conductor below, which primes the upcoming track on every file-loaded
	// event.
	prefetcher := player.NewStreamResolver("", 0)
	if jarPath != "" {
		prefetcher.CookieFile = jarPath
	}
	mpv, err := player.NewMPVPlayer(player.MPVOptions{
		CookieJarPath: jarPath,
		Prefetcher:    prefetcher,
	})
	if err != nil {
		if jarDir != "" {
			_ = os.RemoveAll(jarDir)
		}
		cancel()
		return nil, fmt.Errorf("start mpv: %w (install mpv, then run `ytm-cli doctor`)", err)
	}

	// --- 4. queue + conductor (radio continuation) ----------------------
	q := queue.New()
	next := func(ctx context.Context, cur player.Track) ([]player.Track, error) {
		if cur.VideoID == "" {
			return nil, nil
		}
		items, err := client.Queue(ctx, cur.VideoID, "", queue.MaxRadioFetch)
		if err != nil {
			return nil, err
		}
		tracks := make([]player.Track, 0, len(items))
		for _, it := range items {
			if it.VideoID == "" {
				continue // shelf buttons/albums are not playable rows
			}
			tracks = append(tracks, tui.ItemToTrack(it))
		}
		return tracks, nil
	}
	conductor := queue.NewConductor(mpv, q, next, nil)
	conductor.SetPrefetcher(prefetcher)

	// --- 5. event broker -----------------------------------------------
	// One reader of mpv's single-consumer stream: advance state first
	// (conductor may block on Load), then wake the TUI. Drops when the TUI
	// is behind — renders always re-read Snapshot(), so no state is lost.
	tuiEvents := make(chan player.Event, eventBuffer)
	go func() {
		for ev := range mpv.Events() {
			conductor.Handle(ctx, ev)
			select {
			case tuiEvents <- ev:
			default:
			}
		}
		close(tuiEvents)
	}()

	// --- 6. control socket ---------------------------------------------
	// `ytm-cli now/play/...` from other shells drive this process. Another
	// instance already owning the socket is worth a toast, not a failure:
	// the TUI still works, clients just reach the other instance.
	notices := make(chan string, noticeBuffer)
	like := func(ctx context.Context, videoID string) error {
		if !signedIn {
			return errors.New("not signed in: run `ytm-cli auth login`")
		}
		return client.Rate(ctx, videoID, ytmusic.RatingLike)
	}
	control := playback.New(mpv, q, like)
	srv := ctlsocket.NewServer("")
	go func() {
		if err := srv.Serve(ctx, control.Router().HandleFunc); err != nil &&
			errors.Is(err, ctlsocket.ErrAlreadyRunning) {
			select {
			case notices <- "another ytm-cli instance is running — control commands will reach it":
			default:
			}
		}
	}()

	// --- 7. session rotation (signed in only) ---------------------------
	// ytm-rs evidence: without the 10-minute RotateCookies loop a copied
	// session dies within hours. Expiry (double-verified, 60s apart by
	// auth.Rotation) surfaces as a TUI toast via notices.
	if signedIn {
		rot := auth.NewRotation(vault, auth.RotationOptions{
			Verify: func(ctx context.Context) error {
				_, err := client.Account(ctx)
				return err
			},
		})
		if err := rot.Start(ctx); err == nil {
			go func() {
				expired := rot.Expired()
				for {
					select {
					case msg, ok := <-expired:
						if !ok {
							return
						}
						select {
						case notices <- msg:
						default:
						}
					case <-ctx.Done():
						return
					}
				}
			}()
		}
	}

	// --- 8. deps + cleanup ----------------------------------------------
	account := ""
	if signedIn {
		account = session.Account
	}
	deps := &tui.Deps{
		Library:  client,
		Playback: &fanoutPlayer{Player: mpv, events: tuiEvents},
		Queue:    &queueAdapter{q: q},
		Now:      time.Now,
		Notices:  notices,
	}
	cleanup := func() {
		cancel() // stops rotation, socket serve, in-flight conductor loads
		_ = mpv.Close()
		// Closing mpv ends its event stream, which lets the broker exit and
		// close tuiEvents — the TUI's subscription loop observes the close
		// instead of hanging.
		if jarDir != "" {
			_ = os.RemoveAll(jarDir)
		}
	}
	return &App{Deps: deps, Cleanup: cleanup, SignedIn: signedIn, Account: account}, nil
}
