# Spike T02 — seamless Google login cookie-capture harness (two-phase)

Proves we can get a Google session usable against InnerTube **without ever
signing in while remote debugging is attached** (Google's risk engine rejects
that — see `REPORT.md`).

```
Phase 1  human signs in (+2FA) in a NORMAL Brave window   ← no debug port
         completion detected via cookie NAMES in the profile's SQLite DB
Phase 2  window closed → relaunch SAME profile WITH --remote-debugging-port=0
         capture decrypted cookies over CDP → SAPISIDHASH → InnerTube search
```

## Requirements

- Go 1.27+ (module uses `chromedp` + `modernc.org/sqlite`, both vendored in
  `go.mod`)
- `brave` on `PATH` (Chromium-based; tested against Brave 158)
- A graphical session (`DISPLAY`/`WAYLAND_DISPLAY`) — **never headless**,
  the human must interact with the window
- A Google account — the agent cannot do this part for you

## Run

```sh
cd spike/cdplogin
go build ./...
go test ./...        # unit tests (warm-copy, cookie-DB path, SAPISIDHASH, …)
./cdplogin           # or: go run .
```

The program blocks; that is expected.

### What you will see

1. **Phase 1** prints:

   ```
   Phase 1: complete Google sign-in + 2FA in the Brave window (no debugging attached). Waiting...
   ```

   A Brave window opens on the Google login page. **A human must complete
   sign-in + 2FA in that window.** The program polls the profile's cookie
   database every 2 s and prints `sapisid=… login_info=…` booleans
   (never cookie values). Default timeout is 10 min (`-wait`).

   - If Google shows **"This browser or app may not be secure"**, a hint is
     printed after 3 minutes: close the window and rerun with `--warm`
     (copies your existing signed-in default Brave profile instead).
   - On success the window is closed gracefully (SIGTERM → 5 s → SIGKILL)
     so the profile is unlocked for phase 2.

2. **Phase 2** relaunches the same profile with `--remote-debugging-port=0`,
   attaches over CDP, prints cookie **names** only, then verifies:

   ```
   [phase2] cookie names: SAPISID, SID, VISITOR_INFO1_LIVE, …
   [phase2] GET https://www.youtube.com/ -> status=200 user_session_id=true
   [phase2] SAPISIDHASH computed from cookie SAPISID (ts=…, value redacted)
   [phase2] POST …/youtubei/v1/search -> status=200 contents_present=true
   === SUMMARY ===
   verification (InnerTube search): verified: OK (HTTP 200)
   ```

### What to observe (spike checklist)

- Does phase 1 login complete normally with **2FA** in a window that has
  *no* debug port? (`sapisid=true` should appear right after 2FA.)
- Does the **"browser may not be secure"** error still appear with no
  debug port? (If yes → `--warm` fallback is the path.)
- Does phase 2 **verification pass** (`verified: OK`, HTTP 200)?
- Cookie names are printed; **no cookie value, SAPISID, or Authorization
  header is ever printed** — flag it if you ever see one.

## Flags

| Flag | Meaning |
|---|---|
| `-profile DIR` | Reuse a profile dir instead of a fresh temp dir (lets you resume a phase-1 session) |
| `-warm` | Skip phase 1: copy `~/.config/BraveSoftware/Brave-Browser` (Brave **must be closed**) and go straight to phase 2 |
| `-capture-only` | Skip phase 1 on an already signed-in profile dir |
| `-wait DUR` | Phase 1 timeout (default `10m`) |
| `-keep-browser` | Leave Brave running after phase 2 |

Typical recovery flows:

```sh
# Google showed "browser may not be secure" during phase 1:
#   close Brave, then
./cdplogin --warm

# You finished signing in later, window already closed:
./cdplogin -capture-only -profile /path/to/that/profile
```

## Exit codes

| Code | Meaning |
|---|---|
| 0 | Captured + InnerTube verification passed (`verified: OK`) |
| 1 | Capture/verification failed (see summary) |
| 2 | Phase 1 timeout — no sign-in within `-wait` |
| 3 | Phase 2 failed to launch / reach CDP |
| 4 | Phase 1: window closed before sign-in was detected |
| 5 | `--warm` precondition failed (Brave still running / no default profile) |
| 130 | Interrupted (Ctrl-C) |

## Security invariants

- Cookie values, the SAPISID secret, and the `Authorization` header live
  only in memory; logs print names, counts, booleans and HTTP statuses.
- Phase 1 opens the cookie DB **read-only** (`file:…?mode=ro`) and reads
  only the `name` column — values stay encrypted at rest.
