# ytm-cli — Implementation Plan

Status: v2 (revised after source analysis of ytm-rs, ytmogo, ytmusicapi) · 2026-12-09

A terminal YouTube Music player with a lazygit/lazydocker-style TUI: now-playing, playlists,
queue, searchable track list. Audio only (no video/images). Structured CLI auth with seamless
Google sign-in. Built with AI assistance — target **2–3 hours** total execution.

---

## 0. Locked decisions

| Decision | Choice | Rationale |
|---|---|---|
| Language / TUI | Go + Bubble Tea + Lip Gloss + Bubbles | MIT-licensed prior art; lazygit lineage |
| InnerTube client | **Fork ytmogo** (MIT), vendor `internal/ytmusic` + `internal/cookies` | Assessed fork-worthy: defensive path-based parsers, 3-scheme SAPISIDHASH, `*SIDTS` cookies, typed errors, full API surface, unit tests |
| Binary name | `ytm-cli` | Avoids collision with PyPI `ytm` |
| Playback (v1) | `mpv` child over JSON IPC; stream resolution delegated to mpv's yt-dlp hook | Avoids owning JS-challenge/PO-token cat-and-mouse |
| Cookie extraction | `steipete/sweetcookie` (via ytmogo fork) | MIT, actively maintained, Chromium+Firefox+Safari, DB snapshotting, inline fallback |
| Credential storage | `zalando/go-keyring`, **chunked entries** (Windows 2560-byte cap), `0600` file fallback | ytm-rs evidence: Google cookie strings approach the Windows Credential Manager limit |
| Auth mechanism | Web-session reuse (cookies + SAPISIDHASH). **No OAuth** | No OAuth scope covers the Music library; confirmed by ytm-rs source (zero Google OAuth code) |
| License | MIT (only MIT-licensed code is taken) | ytm-rs is GPL-3.0 — ideas only, never code |

## 1. Source-analysis findings that shape the build

1. **Seamless login (from ytm-rs `login.rs`, adapted to CLI):** launch a Chromium-based browser
   with a dedicated `--user-data-dir` + `--remote-debugging-port` (localhost, random port), open
   `accounts.google.com/ServiceLogin?service=youtube&continue=music.youtube.com`, capture cookies
   over CDP once navigation lands on `music.youtube.com` and `SAPISID` is present, verify with one
   authenticated call, **delete the profile dir immediately** (a lingering session copy makes
   Google treat it as stale/stolen), store in keyring. On Windows pass
   `--disable-features=DeviceBoundSessions,EnableBoundSessionCredentials` (device-bound cookies
   die within hours). No `--enable-automation` flag — 2FA/passkey must work normally.
2. **Session maintenance (ytm-rs `webmusic.rs`):** proactive `POST accounts.youtube.com/RotateCookies`
   every 10 min (min 60s spacing or Google 429s), absorb `Set-Cookie` from every response, and
   declare expiry only after **two failed verifications a minute apart** ("one signed-out answer
   can be a hiccup"). 401/403 → exponential backoff; 6 consecutive refusals → pause 5s→40s.
3. **Request signing:** `Authorization: SAPISIDHASH <ts>_<sha1("<ts> <SAPISID|__Secure-1PAPISID|__Secure-3PAPISID> https://music.youtube.com")>` (all present schemes, space-joined), `Cookie`, `X-Goog-AuthUser` (from scraped `SESSION_INDEX`), `X-Goog-Visitor-Id`. Client `WEB_REMIX` (id 67); `INNERTUBE_CLIENT_VERSION` scraped live from music.youtube.com, cached 24h, fallback constant.
4. **Stream resolution reality (ytm-rs `backend.rs`/`innertube.rs`/`jsc.rs`):** working apps route *around* PO tokens — visionOS client returns plain URLs (refused past 1 MiB on some networks → HLS fallback), Premium signed-in web streams work without PO tokens, yt-dlp is the universal fallback (auto-fetches a JS runtime). **No code mints PO tokens.** Confirms v1: delegate to mpv+yt-dlp; native resolver is optional Milestone 6.
5. **Parser defensiveness (both ytm-rs and ytmogo):** path/index-based JSON access, missing key → null, missing row → silently dropped, hard errors only for critical fields (playability, auth). Fixture tests required.
6. **ytmogo fork notes:** `internal/` so vendoring is mandatory (keep MIT LICENSE + notice); uses kong (we build our own cobra surface on top); gaps to fix: no cookie tests, no httptest integration tests, silent `writeCache` error.

## 2. Architecture

```
ytm-cli (single binary: cobra CLI + Bubble Tea TUI)
├── vendor/ytm-go/            ← forked ytmogo internal/{ytmusic,cookies} (MIT notice preserved)
│   ├── client.go             InnerTube transport: WEB_REMIX ctx, SAPISIDHASH, retries, rate limits
│   ├── parse/nav/extract     renderer-tree parsers → domain types (defensive, fixture-tested)
│   └── cookies/              sweetcookie browser import + JSON cookie store (+ *SIDTS set)
├── internal/auth             CDP login, keyring vault (chunked), rotation loop, double-check
│                             expiry, paste / --cookies-file fallbacks, profile deletion
├── internal/player           Player interface + MPVPlayer (line-JSON IPC: socket / named pipe)
├── internal/queue            app-owned queue: shuffle, repeat, reorder, radio via `next`
├── internal/tui              Bubble Tea root model; lazygit-style panel grid; keymap
├── internal/ctlsocket        $XDG_RUNTIME_DIR/ytm-cli.sock JSON protocol (CLI ↔ running TUI)
└── internal/doctor           mpv / yt-dlp / JS runtime / yt-dlp-ejs / keyring / auth / network
```

Rules: no network or mpv calls inside TUI `Update`/`View` (everything is a `tea.Cmd`); app owns
the queue (mpv holds current+next only); temp Netscape cookie jar for yt-dlp written `0600` from
vault and deleted on exit; parsers return partial results + warnings, never panic.

### CLI surface

```
ytm-cli                            launch TUI
ytm-cli doctor                     dependency + auth + network checks
ytm-cli auth login                 primary: dedicated browser window → CDP capture → verify → vault
ytm-cli auth login --import [browser] [--profile P]   # sweetcookie DB import
ytm-cli auth login --paste         # cookie header / DevTools headers via stdin
ytm-cli auth login --cookies-file F# Netscape cookies.txt
ytm-cli auth status | refresh | logout
ytm-cli search <q> [--type songs|albums|playlists] [--limit N] [--json|--plain]
ytm-cli playlists [--json] · ytm-cli playlist <id> [--json]
ytm-cli now | play | pause | toggle | next | prev | stop | seek | vol | queue | like
ytm-cli completion bash|zsh|fish
```

Control subcommands are thin clients of the control socket; if no instance is running, exit with
a clear message. Stable exit codes: auth-required, not-found, network, dependency-missing.

### TUI layout (per reference screenshot)

```
┌─ [1] Now Playing ──────────────┐ ┌─ [0] Songs ─────────────────────┐
│ ▶ Title · Artist · Album       │ │ > 1  Song A    Artist    3:42  │
│ ━━━━●────── 1:12 / 3:42        │ │   2  Song B    Artist    4:01  │
│ vol 70%  shuffle off  repeat…  │ │   …                             │
├─ [2] Playlists ────────────────┤ │                                 │
│ > Liked Music · My Supermix …  │ │                                 │
├─ [3] Queue (7) ────────────────┤ │                                 │
│ ▶ current · next · …           │ │                                 │
└────────────────────────────────┘ └─────────────────────────────────┘
 enter play · space pause · n/p next · a queue · / filter · s search · ? help
```

Keymap: `j/k` move · `1-3`/`tab` panel focus · `enter` play (replaces queue with list context) ·
`a`/`A` queue/play-next · `space` pause · `n/p` · `←/→` seek ±5s · `+/-` volume · `z`/`r`
shuffle/repeat · `L` like · `d` remove from queue · `/` local fuzzy filter · `s` YT Music search
(250ms debounce, `tab` cycles Songs/Albums/Playlists) · `?` help · `q` quit.
Quality bar: resize <80 cols, CJK-safe borders, `NO_COLOR`, loading+error state on every list.

## 3. Task breakdown, dependencies, parallel waves

**Legend:** ⏱ = AI execution estimate · ⇄ = runs in parallel within its wave ·
**Deps** = must complete first.

### Wave 1 — Validation spikes (all parallel, no inter-dependencies)

| ID | Task | Deps | ⏱ | Exit criterion |
|---|---|---|---|---|
| T01 | Fork ytmogo: vendor `internal/ytmusic` + `internal/cookies` into repo, preserve MIT notice, make `go build` pass | — | 25m | Forked client compiles in our module |
| T02 | CDP login spike: script launches Chromium (`--user-data-dir` + random debug port), captures cookies after `SAPISID` appears, verifies via authenticated call — test with a **2FA account** | — | 35m | Account name printed from a Go script |
| T03 | mpv spike: spawn `mpv --idle --no-video --input-ipc-server=…`, play a YT Music track via yt-dlp, read `time-pos`/`duration` over IPC | — | 25m | Track plays; IPC round-trip works |
| T04 | Native resolver probe (VISIONOS `/player`, plain URL fetch, 403/1 MiB refusal behavior) — Milestone 6 go/no-go | — | 20m | Written probe report: works / refused |
| T05 | **Decision gate:** review T01–T03, adjust plan (fork health, auth viability, mpv flags) | T01 T02 T03 | 10m | Go/no-go recorded; stop condition: if no auth path works, halt |

### Wave 2 — Scaffold (sequential hub)

| ID | Task | Deps | ⏱ | Exit criterion |
|---|---|---|---|---|
| T06 | Repo scaffold: `go.mod`, cobra root + global flags (`--json/--plain/--no-color/-v`), directory layout, Makefile, lint+test CI stub | T05 | 15m | `ytm-cli --help` runs; CI green |

### Wave 3 — Four parallel tracks (each track is internally sequential)

**Track A — Auth** (Deps: T06, T02)

| ID | Task | Deps | ⏱ |
|---|---|---|---|
| A1 | Vault: go-keyring with 2560-byte chunking + `0600` file fallback + tmp/rename | T06 | 20m |
| A2 | `auth login` four sources: CDP window (delete profile after capture, Windows DBS flag), `--import` (sweetcookie), `--paste`, `--cookies-file` | A1 T02 | 40m |
| A3 | Rotation loop (10 min, ≥60s spacing, Set-Cookie absorption) + double-check expiry detection + 401/403 backoff banner | A1 | 25m |
| A4 | `auth status / refresh / logout` + account-name verification call | A2 | 20m |
| A5 | Auth tests: SAPISIDHASH known vectors, chunking round-trip, cookie-store fixtures | A1 A2 | 20m |

**Track B — Read API on fork** (Deps: T06, T01)

| ID | Task | Deps | ⏱ |
|---|---|---|---|
| B1 | Integrate forked client: live client-version scrape + 24h cache, headers, rate limit/retry config | T06 T01 | 25m |
| B2 | `search` + suggestions + filter params (Songs first; Albums/Playlists) | B1 | 25m |
| B3 | Library playlists, Liked Music, playlist tracks + continuation paging | B1 | 30m |
| B4 | `next` (radio/up-next), `like/removelike`, account menu | B1 | 20m |
| B5 | Fixture tests: scrubbed recorded responses for every parser + `--json` golden outputs | B2 B3 B4 | 30m |

**Track C — Playback core** (Deps: T06, T03)

| ID | Task | Deps | ⏱ |
|---|---|---|---|
| C1 | `Player` interface + `MPVPlayer`: JSON IPC client (request_id correlation, property/event observation, Pdeathsig, stale-socket cleanup) | T06 T03 | 35m |
| C2 | Queue model: add/remove/reorder/clear, shuffle, repeat modes, next/prev | C1 | 30m |
| C3 | Auto-advance on `end-file` + radio continuation via `next` (cap length, dedupe history) | C2 B4 | 25m |
| C4 | Prefetch next track + temp Netscape cookie jar (0600, delete on exit) | C1 A1 | 20m |
| C5 | Fake-mpv IPC test double + queue/radio unit tests | C1 C2 | 25m |

**Track D — TUI shell (mock data first)** (Deps: T06 — deliberately NOT waiting on A/B/C)

| ID | Task | Deps | ⏱ |
|---|---|---|---|
| D1 | Root model + lazygit panel grid (left column: Now Playing/Playlists/Queue; right: Songs), borders, resize | T06 | 30m |
| D2 | Panel focus (`1-3`/`tab`/`h-l`), keymap dispatch, help overlay `?` | D1 | 25m |
| D3 | Songs panel list + local fuzzy filter `/` | D1 | 20m |
| D4 | Search mode `s`: input, 250ms debounce, `tab` filter cycling (against `Searcher` interface + mock) | D2 | 25m |
| D5 | Now Playing + Queue panels bound to `Player`/`Queue` **interfaces** with mock impls | D2 | 30m |
| D6 | Loading/error/empty states, `NO_COLOR`, CJK width handling, snapshot tests at fixed sizes | D1–D5 | 25m |

### Wave 4 — Integration + CLI (two parallel streams)

**Track I — Integration** (Deps: A, B, C, D complete)

| ID | Task | Deps | ⏱ |
|---|---|---|---|
| I1 | Wire real API into TUI: library/playlists/search results populate Songs panel | B2 B3 D3 D4 | 30m |
| I2 | Wire real player: events → Now Playing; keys → player commands; first-track latency budget | C1 C3 D5 | 30m |
| I3 | Queue panel real ops (add `a`/`A`, remove `d`, reorder) + auto-advance display | C2 D5 | 25m |
| I4 | Like `L`, auth-expiry banner, session-expired recovery path | A3 B4 D5 | 20m |

**Track E — CLI + control** (Deps: A, C; parallel with I where possible)

| ID | Task | Deps | ⏱ |
|---|---|---|---|
| E1 | Control socket (JSON protocol) + thin clients: `now/play/pause/toggle/next/prev/stop/seek/vol/queue/like` | C1 C2 | 35m |
| E2 | `search/playlists/playlist --json` non-TUI output + exit codes | B2 B3 | 20m |
| E3 | `ytm-cli doctor` (mpv, yt-dlp, JS runtime, yt-dlp-ejs, keyring, auth, network) | A4 | 25m |
| E4 | Shell completions + config file (keybinds rebindable, light/dark) | T06 | 15m |

### Wave 5 — Release (parallel)

| ID | Task | Deps | ⏱ |
|---|---|---|---|
| F1 | goreleaser (Linux/macOS/Windows), Homebrew tap, AUR, `go install` | I1–I4, E1–E4 | 25m |
| F2 | Weekly canary CI: unauthenticated search + parse + resolve a known public track | B5 | 15m |
| F3 | README: dependency table, install per OS, honest unofficial/ToS note, license notices | all | 20m |
| F4 | *(Optional)* MPRIS + OS media keys; *(M6, only if T04 clean)* native resolver chain + bounded-range proxy + win-rate metrics | F1, T04 | 45m+ |

**Total: ≈ 2.5–3 h** across 5 waves; Waves 3 and 4 each run 2–4 subagents concurrently.

## 4. Dependency graph (sequential spine)

```
Wave1  T01 ⇄ T02 ⇄ T03 ⇄ T04  →  T05 (gate)
Wave2  T06
Wave3  A1→A2→A3→A4→A5   ⇄   B1→B2→B3→B4→B5   ⇄   C1→C2→C3→C4→C5   ⇄   D1→…→D6
                                    └──────────┐         └──────┐           │
Wave4  I1 ← (B,D)   I2 ← (C,D)   I3 ← (C,D)   I4 ← (A,B,D)    │           │
       E1 ← (C)      E2 ← (B)     E3 ← (A)     E4 ← (T06)      │           │
Wave5  F1 ← (I,E)    F2 ← (B5)    F3 ← (all)   F4 ← (T04)      │           │
```

Hard sequential constraints (cannot be parallelized):
1. **T05 → T06** — scaffold only after the gate (auth/mpv viability is the project's premise).
2. **A1 → A2 → A4** — vault before login before status/refresh.
3. **B1 → B2/B3/B4** — integrated client before endpoints.
4. **C1 → C2 → C3** — IPC before queue before auto-advance/radio.
5. **Wave 4 requires Wave 3** — integration needs real API + player + TUI shell.
6. **F1 requires Wave 4** — release after integration.

Everything else (Tracks A/B/C/D; I⇄E) is parallel-safe: tracks touch disjoint packages and are
separated by interfaces (`Searcher`, `Player`, `Queue`, `Vault`) that D builds against with mocks.

## 5. Testing strategy

- **Parser fixtures:** scrubbed real InnerTube responses (strip cookies/IDs/personal data) — one per parser, from forked ytmogo tests + new recordings.
- **Auth unit tests:** SAPISIDHASH vectors; vault chunking round-trip; cookie-store readers against fixture DBs (`sweetcookie` inline mode).
- **mpv IPC:** fake mpv speaking line-JSON over a socket (no real mpv in CI).
- **TUI:** Bubble Tea test helpers + layout snapshots at fixed widths (80/120/60).
- **Canary (weekly CI):** unauthenticated search + parse + resolve; fails loudly on YouTube drift. Authenticated tests manual only — no secrets in CI.
- **`ytm-cli doctor`** doubles as the user-facing diagnostic.

## 6. Risks

| Risk | Likelihood | Mitigation |
|---|---|---|
| Stream resolution breaks (JS challenge, PO token, SABR) | High, recurring | mpv+yt-dlp delegation; `doctor` pins min versions; weekly canary; optional native chain (M6) |
| InnerTube response drift | High, recurring | Forked defensive parsers + fixtures + canary |
| Cookie expiry / rotation failure | Medium | 10-min rotation + double-check expiry (ytm-rs-proven); `auth refresh`; Phase-0 lifetime measurement |
| CDP login blocked by Google (automation flags) | Medium | Only `--user-data-dir` + debug port; no `--enable-automation`; `--import`/`--paste` fallbacks |
| Cookie extraction fails on platform | Medium | sweetcookie covers Chromium/Firefox/Safari; `--paste` + `--cookies-file` fallbacks |
| Account/IP flagged for automation | Low–med | Rate limit + jitter (from fork); no background polling; unofficial disclaimer |
| Windows named-pipe + DeviceBoundSessions | Medium | Windows best-effort; DBS-disable flag in login; test in Wave 1 if Windows matters |
| Scope creep | High | Non-goals: lyrics, downloads, Last.fm/Discord, Spotify import, uploads, album art, themes, daemon split |
| License contamination | Low | MIT only; never copy ytm-rs (GPL-3.0); keep ytmogo/pixeltui notices |

## 7. Open questions (unanswered — do not block Wave 1)

1. Primary OS? (Windows work is flagged best-effort; affects named pipes + login flag testing)
2. Are mpv + yt-dlp + a JS runtime acceptable install deps? (If not: Rust native-decode path — a different plan.)
3. YouTube Premium available for testing? (Affects the signed-in WebMusic/high-quality path in M6.)
4. Quit-to-keep-playing wanted? (Daemon/client split moves into v1: +~1 week.)
5. License confirmation: MIT?

## 8. Execution log (Wave 1)

- **T01 ✅** — fork committed (`2ef7ea0`): `internal/ytmusic` + `internal/cookies` from ytmogo@a355dad, import paths rewritten, sweetcookie **v0.2.0**, all upstream tests pass. Module `github.com/ojas/musicli` (rename when a remote exists).
- **T04 ✅ (negative)** — visionOS/ANDROID_VR `/player` from this network returns `LOGIN_REQUIRED` ("Sign in to confirm you're not a bot") with **zero formats**; `platform:"VISIONOS"` is rejected outright (HTTP 400). No plain URLs to test → **unauthenticated native resolver is NOT viable from this IP**. Milestone 6 now requires either a signed-in session + PO-token story or stays dropped; mpv+yt-dlp remains the only resolution path for v1. Full report: `spike/visionos/REPORT.md`.
- **T02 ✅ — human sign-in PASSED (2026-12-09).** Two-phase harness works: Phase 1 ordinary Brave window (no debug port) accepted the real 2FA sign-in — the "browser may not be secure" interstitial did NOT appear, confirming the debug-port hypothesis. Profile `/tmp/cdplogin-profile-522710827` holds the live session (50 cookies; SAPISID, `__Secure-1P/3PAPISID`, LOGIN_INFO on youtube.com). **PRESERVE this profile until Track A's vault capture runs, then delete it** (ytm-rs evidence: lingering session copies get flagged). Remaining: Phase-2 `verified: OK` end-to-end + wire capture → vault (integration).
- **Track B ✅** (committed `7be673a`) — live-verified: unauth search 20/20, public playlist 20/20, client-version scrape works today (`1.20261206.14.00`); parser gap fixed (plain-text artists dropped); 2 scrubbed fixtures + 8 test files; additive `Options.Anonymous` (enables the weekly canary). Lead fixes on top: `ErrNotAuthenticated` branding, fallback version bump, UA Chrome/124→140.
- **Track A 🔄** — vault + tests in flight (2 failures visible mid-work).
- **Track C ✅** (committed `7be673a`) — MPVPlayer (request_id correlation, Pdeathsig, fake-mpv tests), Netscape jar writer, Queue with required `Snapshot/CurrentIndex/Len` API, Conductor (EOF→advance, RepeatOne reload, radio `NextFunc`, 3-fail cap). 32 tests, `-race` green. Notes: `Track.URL` added to contract; `os.UserRuntimeDir` missing in toolchain → local XDG lookup.
- **Track D ✅** (committed) — lazygit panel grid + full keymap, search (250ms debounce, tab filters), local filter, toasts, help overlay; consumer interfaces with compile-time assertions vs `*ytmusic.Client` and `player.Player`; mock deps → fully interactive demo today. 24 tests (layout snapshots, CJK, NO_COLOR, width asserts). **Smoke-tested in tmux 120×40: renders all panels, CJK aligned, alive.** Note: raw `script` pty without terminal-query responses appears to hang (termenv cursor-position query) — real terminals (tmux) answer it; watch for embedded-terminal cases. Reconciliation notes: `Loader`/`QueueEditor`/`QueueSettings` added TUI-side (pure queue mutations + explicit Load — matches Track C's pure `Queue.Next`); `go mod tidy` deferred to integration.
- **T03 ✅** — mpv IPC spike green (report: `spike/mpv/REPORT.md`). Measured: `loadfile` → `file-loaded` **3.4s**, → first audible `time-pos>0` **5.1s** (within the ~5s budget, tight — prefetch in C4 matters). Protocol notes for C1: unsolicited `idle` events race ahead of command replies → mandatory `request_id` correlation in a reader loop; `property-change` omits `data` when idle; `time-pos` ~15–16 Hz with an initial `0.0` blip. Flags: `--no-video` already makes ytdl_hook pick `bestaudio/best`; `--audio-display=no` accepted on mpv 0.42.
- **Wave 4 ✅ (2026-12-10)** — commits `12b107e` (two-phase CDP login + stale-session liveness probe), `ab3c2ba` (mpv IPC player, control socket, queue playhead, TUI notices), `075541d` (`app.Build` wiring, queue adapter, `play`/`doctor` commands), `3dc867b` (go mod tidy). `go build`/`vet`/`test` green across all 10 packages.
- **Login E2E findings (2026-12-10)** — (1) CDP profile's session was dead server-side (in-page `account_menu` → `logged_in:false` from the browser's own context; cookies structurally fine, expire 2027) → phase 1 now pre-flights liveness: live profile skips the window, dead profile demands explicit stdin confirmation instead of faking success at 0s. (2) Sign-in in a clean phase-1 window succeeds (SetSID issued) but Google reaps the session within ~2 min — **the imported daily-Brave cookies were likewise rejected by `account_menu` while the browser UI still showed signed in**; four request variants (flat/scoped jar × auth schemes) all fail identically → not a client bug. (3) **Working path: `auth login --paste` with ytm-rs's keyring session** (`service=ytm-rs`, JSON `{"cookie": ...}`) → `Verify` returned `Ojas` in 1.2s, vault stored via keyring. Session later confirmed alive: search, History (2 items), playlists, account menu all return data. Open question: why Google reaps fresh sign-ins from this machine (risk flag from the earlier interstitial episode?).
- **TUI + control E2E ✅ (2026-12-10, real account)** — tmux 120×40: panels render with real playlists (Liked Music, Favs); `Songs · Favs` loads 1 track; Enter plays (`▶ Theher Ja`, position advances); `ytm-cli play now/pause/toggle/stop` all work cross-shell via the control socket (`now` shows correct track/position/state, exit 0). Notes: (a) **Liked Music (`LM`) genuinely returns 0 tracks** — Google's own `emptyState` says "Nothing saved yet"; `LibrarySongs` = 0 under both default and `recently-added` sorts; `Favs` (1 track) and `History` (2 items) work → library really is nearly empty, not a parser bug; (b) `play resume` doesn't exist — it's `play toggle`.

- **Wave 5 ✅ (2026-12-10)** — C4/I4/E4 landed: `51210ff` prefetch (resolve next track during current playback; TTL cache primed on file-loaded), `84703ee` sticky banners (session-expiry notices outlive toasts, seq-guarded expiry), `2b0dd9c` config file (`~/.config/ytm-cli/config.toml`: theme + keybind overrides with line-numbered errors; help/hints derive from live bindings), `04b3ee8` gofmt. tmux smoke: light-theme ANSI renders, `q` no longer quits when rebound, `Q` exits, second instance shows the "another ytm-cli instance" banner.
- **F2 ✅ + live catch (2026-12-10)** — `12bcb7e`: weekly CI canary (schedule/dispatch only, never PRs) runs `YTM_CLI_LIVE=1 go test ./internal/ytmusic ./internal/player -run TestLive`; `TestLiveResolveKnownTrack` resolves "Me at the zoo" through the production StreamResolver (URL never printed). **First run caught a real C4 defect**: yt-dlp evaluates `%(url)s` to `NA` inside `--print` → fix `c85c8a0` (`-f bestaudio/best -g` + metadata-only template + multi-line parse). E2E proof: the resolved URL plays in mpv (loadfile accepted, time-pos advances, duration 19.02s); local canary PASS in 2.7s.
- **F1 ✅ (2026-12-10)** — `995701b`: `.goreleaser.yaml` v2 (`goreleaser check` green; CGO_ENABLED=0, linux/darwin/windows × amd64/arm64, -trimpath, `-s -w -X main.version`, tar.gz/zip, sha256 checksums; `homebrew_casks` since `brews` is deprecated in v2.20; AUR PKGBUILD; both `skip_upload` until tap/AUR repos exist; `release.github` pinned to ojas/musicli because there's no git remote yet), `release.yml` on `v*` tags, Makefile `release`/`snapshot`/`release-check`.
- **F3 ✅ (2026-12-10)** — `56f412d`: README (dependency table, install per OS, honest unofficial/ToS note, config example, testing + canary, license credits incl. ytmogo MIT notice) + root MIT LICENSE (`internal/YTMOGO-LICENSE` preserved per §1.6).
- **F1 snapshot E2E ✅ (2026-12-10)** — `goreleaser release --snapshot --clean` succeeded after `426b7db` fixed the first run: Windows targets failed on unix-only syscalls in `login_cdp.go` (`Setpgid`/`Kill`/`Getpgid`/`EPERM`) → five primitives split into `login_cdp_unix.go`/`login_cdp_windows.go` (following the `mpv_linux`/`mpv_other` pattern); `GOOS=windows/darwin/freebsd` all build now. Artifacts verified: linux binary prints the injected snapshot version, `PE32+` exe, `Mach-O arm64`, cask with per-arch sha256, 6 archives + checksums. `652bb44` = repo-wide gofmt.
- **F4 skipped** — T04 negative; per plan decision MPRIS/native-resolver chain stays out of v1.

## 9. Non-goals for v1

Lyrics · downloads · Last.fm/Discord/ListenBrainz · Spotify import · listen-together · podcasts ·
uploads · album art/images · themes beyond light/dark · daemon/client split · native audio decoding.
