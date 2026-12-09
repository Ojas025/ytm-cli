# Spike T02 REPORT — Google login → cookie capture → InnerTube verification

Date: 2026-12-09 · Status: **builds, unit-tested, machine-verified through all
automated paths; the real human sign-in (phase 1 with 2FA) and the successful
verification path still need a human with a Google account.**

## 1. Why the design changed: the observed Google error

The original single-phase harness (launch Brave **with** `--remote-debugging-port`,
let the human sign in under CDP) was run by the operator. Google displayed:

> **"This browser or app may not be secure. Learn more / Try using a different browser."**

During unattended runs of the same design, the login page also redirected
itself to `accounts.google.com/v3/signin/rejected` within ~30 s with no user
interaction.

Diagnosis: signing in while a CDP debug port is attached to a fresh, empty
profile trips Google's automation/risk engine (secondary suspect: zero-history
profile). We therefore **never sign in with debugging attached**:

- **Phase 1** — ordinary Brave window, *no* debug port, human signs in + 2FA.
  Completion is detected **without CDP** by reading cookie *names* from the
  profile's SQLite cookie DB (names are plaintext; values are os_crypt-encrypted).
- **Phase 2** — only *after* sign-in, relaunch the same profile **with**
  `--remote-debugging-port=0` and capture decrypted cookies over CDP. No Google
  login happens in this phase, so the debug port never observes credentials.

`--warm` is the fallback if phase 1 still hits the interstitial: copy the
operator's existing signed-in default Brave profile (Brave must be closed) and
go straight to capture.

## 2. Exact Brave flags

Phase 1 (sign-in window — deliberately minimal):

```
brave --user-data-dir=<dir> \
      --no-first-run --no-default-browser-check \
      --disable-features=DeviceBoundSessions,EnableBoundSessionCredentials \
      'https://accounts.google.com/ServiceLogin?service=youtube&continue=https%3A%2F%2Fmusic.youtube.com%2F'
```

Phase 2 (capture window): same, plus `--remote-debugging-port=0`, with
`https://music.youtube.com/` as the opened URL.

- **No `--enable-automation`** (or any automation flag): it sets
  `navigator.webdriver` / automation indicators Google's risk engine keys on —
  that is the suspected trigger for "may not be secure".
- **Never headless**: a human must interact in phase 1, and headless itself is
  a bot signal.
- **`DeviceBoundSessions,EnableBoundSessionCredentials` disabled**: stops
  Chromium from enrolling in Google's device-bound-session credentials so the
  captured cookie session stays usable from plain HTTP clients (see risks §6).
- Port discovery: parse `DevTools listening on ws://…` from stderr, with
  `<profile>/DevToolsActivePort` as fallback — the fallback is only trusted if
  a live `/json/version` probe answers, because Chromium can leave a *stale*
  port file from a previous run (observed: accepted a dead port once → fixed).

## 3. Cookie-capture mechanisms (and why)

| Phase | Mechanism | Why |
|---|---|---|
| 1 | Read-only SQLite query on `<profile>/Default/Network/Cookies` (fallback `<profile>/Default/Cookies` — Chromium 158 layout), `modernc.org/sqlite` with `file:…?mode=ro&_pragma=busy_timeout(2000)` | No CDP (by design). We only need the **`name` column**, which is plaintext even though values are encrypted — sufficient to detect `SAPISID`/`__Secure-1PAPISID`/`__Secure-3PAPISID` (+ `LOGIN_INFO` as secondary signal). Values are never read in phase 1. |
| 2 | CDP `Storage.getCookies` (browser-wide), fallback `Network.getCookies` with URL filters | **`Network.getAllCookies` no longer exists** in the current CDP protocol (cdproto v0.161.4) — `Storage.getCookies` is the replacement. CDP is mandatory for *values*: at rest they are os_crypt-encrypted (Brave may use the OS keyring), so direct DB reads cannot yield usable secrets. |

Success conditions (mirrors ytm-rs):

- Phase 1: a SAPISID-family cookie name appears in the DB (poll every 2 s).
- Phase 2: `SAPISID` present → build `Cookie` header from youtube.com-scoped
  cookies → `Authorization: SAPISIDHASH <unixts>_<sha1("<ts> <sapisid> https://music.youtube.com")>`
  → `POST https://music.youtube.com/youtubei/v1/search?prettyPrint=false`
  with context `WEB_REMIX` / `1.20261006.10.00` / `hl=en` / `gl=US`, headers
  `Cookie`, `Authorization`, `Origin: https://music.youtube.com`,
  `X-Goog-AuthUser: 0`. **HTTP 200 with `contents` present = `verified: OK`.**
  A light `GET https://www.youtube.com/` (`USER_SESSION_ID` in body) is
  reported as a secondary signal.
- Logging invariant: cookie **names**, counts, booleans, HTTP statuses only —
  never values, SAPISID, or the Authorization header.

## 4. What was verified automatically (evidence)

- `go build ./...`, `go vet ./...`, `go test ./...` all pass (7 unit tests:
  warm-copy exclusions, cookie-DB path preference, missing-DB sentinel, domain
  matching, SAPISIDHASH pinned against an independently computed sha1,
  names-only projection, SQL quoting).
- **Phase 1 dry run** (`-wait 14s`): launched Brave with *exactly* the phase-1
  flags (verified from `/proc/<pid>/cmdline` — no debug port, no automation
  flags), instruction line printed, cookie DB watched `missing → ready`,
  timeout path closed the window and exited 2, zero stray processes.
- **Window-closed path** (`exit 4`): SIGTERM to the browser → detected within
  one 2 s poll, clear failure message, exit 4.
- **Phase 2 dry run** (`-capture-only` on the unsigned profile): relaunched
  with `--remote-debugging-port=0`, `/json/version` answered, attached to the
  `https://music.youtube.com/` target over CDP, captured cookies via
  `Storage.getCookies`, clean "not signed in" failure with summary, exit 1.
- **Warm precondition** (`--warm` while operator's Brave runs): correctly
  detected pid via `SingletonLock` and bailed with a clear message, exit 5.
- **Bug found & fixed during spike**: `/usr/bin/brave` `exec`s, so a closed
  window leaves an *unreaped zombie* child; `kill(pid,0)` reports zombies as
  alive, which made the "window closed" check dead code. Liveness is now
  `/proc/<pid>/stat`-state aware (Z/X = dead).

## 5. What remains untested (needs the human)

1. **The real phase-1 sign-in with 2FA** — no account available to the agent.
   Also unknown whether the "may not be secure" interstitial appears *without*
   the debug port (that is the central hypothesis of the two-phase split).
2. **End-to-end successful verification** (`verified: OK`) — requires a signed-in
   profile. All capture/verify plumbing is exercised; only the positive-cookie
   case is unrun.
3. **`--warm` copy of the real default profile** — skipped: the operator's
   Brave was running during the spike (bail path tested instead); the copy
   logic itself is covered by unit tests. Also untested whether a warm-copied
   session still verifies (Google may re-bind sessions to the old device).
4. Phase-2 behaviour with a *large* real cookie jar (only tiny fresh-profile
   jars observed).

## 6. Risks

- **Brave vs Chrome**: Brave Shields/fingerprinting differences could affect
  Google's trust decisions even without a debug port; UA reports `Chrome/158`
  (fine), but Brave-specific signals are untested against Google's risk engine.
- **DBS flag effect**: disabling `DeviceBoundSessions`/`EnableBoundSessionCredentials`
  avoids device-bound sessions, but if Google starts *requiring* them for
  YouTube Music sessions, captured cookie sessions may be short-lived or
  rejected — would show up as verification failures or sessions dying early.
- **Cookie DB layout**: Chromium has moved this file before; we poll both known
  locations, but a future layout change breaks phase-1 detection silently
  (mitigated: `cookie_db=missing` is logged every poll).
- **Phase separation assumption**: if Google ever flags sign-in even without a
  debug port (e.g. fresh-profile heuristics), phase 1 fails by design and the
  `--warm` fallback becomes the primary path — its real-profile copy has not
  been run yet.
- **Timeout leaves no session**: phase 1 on timeout closes the window; partial
  progress stays in the profile (`-profile` reuse / `-capture-only` to resume).

## 7. Repro

```sh
cd spike/cdplogin
go build ./... && go vet ./... && go test ./...
./cdplogin                 # full two-phase run (blocks for human sign-in)
./cdplogin -capture-only -profile DIR   # phase 2 only
./cdplogin --warm          # skip sign-in by copying default profile (Brave closed)
```
