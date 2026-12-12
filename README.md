<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/readme/hero-dark.webp" />
  <img src="docs/assets/readme/hero.webp" alt="ytm-cli — YouTube Music in your terminal, above a violet-to-pink waveform" width="880" />
</picture>

[![License: MIT](https://img.shields.io/badge/license-MIT-7C3AED?style=flat-square)](LICENSE)
[![Go](https://img.shields.io/badge/Go-%E2%89%A5%201.27-EC4899?style=flat-square)](go.mod)
[![Platforms](https://img.shields.io/badge/platforms-linux%20%C2%B7%20macOS%20%C2%B7%20Windows-7C3AED?style=flat-square)](#install)

**ytm-cli** plays YouTube Music in your terminal: a lazygit-style TUI
(now-playing, playlists, songs and queue panels) plus structured CLI
commands for auth, search, library browsing and playback control — one
binary, both interfaces.

> **Unofficial.** ytm-cli is not affiliated with, endorsed by, or connected
> to Google or YouTube. It drives YouTube Music's private (undocumented)
> web API, which can change without notice and may break at any time. It is
> a personal tool — be mindful of YouTube's Terms of Service and use at
> your own risk.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/readme/tui-dark.webp" />
  <img src="docs/assets/readme/tui.webp" alt="The four-panel TUI: now-playing with a paused track, playlists, a 20-track queue, and live search results for “take five”" width="880" />
</picture>

*A real session, captured from a pty: debounced search returning 20 results,
the same results loaded as queue context, and a track paused in
now-playing. Light and dark are the app's own `theme` setting.*

```console
$ ytm-cli doctor
[ok  ] mpv                mpv v0.42.0 Copyright © 2000-2026 mpv/MPlayer/mplayer2 projects
[warn] yt-dlp             2026.08.19
       → update yt-dlp (yt-dlp -U) — older versions miss newer YouTube player changes
[ok  ] js-runtime         v26.14.0
[ok  ] session            signed in as Ojas (keyring)
[ok  ] music.youtube.com  reachable
[ok  ] instance           none running
```

<a name="what-it-does"></a>
<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/readme/heading-capabilities-dark.webp" />
  <img src="docs/assets/readme/heading-capabilities.webp" alt="Section heading: What it does" width="880" />
</picture>

### A panelled TUI you can drive blind

Four numbered panels — songs, now-playing, playlists, queue — with focus
marks instead of a mouse. `enter` plays, `space` pauses, `a` queues, `n`/`p`
skip, `←`/`→` seek, `/` filters, `s` searches, `?` shows every key, `q`
quits. The layout degrades to narrow terminals: panels stay reachable and
the duration column collapses before anything is hidden.

### One binary, two interfaces

The CLI does not stop at data commands — it reaches the running TUI over a
unix socket (`$XDG_RUNTIME_DIR/ytm-cli.sock`), so scripts and remote keys
can drive an interactive session:

```sh
ytm-cli play toggle | play next | play prev | play stop
ytm-cli play now | play queue | play seek -- -15 | play vol 40
ytm-cli search "kind of blue" --json
ytm-cli playlists
```

`ytm-cli doctor` reports whether an instance is listening, and a second
instance warns instead of stealing the socket.

### Sessions that maintain themselves

Sign in once — `auth login` opens a browser, `--paste` accepts a Cookie
header — and the session lives in your OS keyring (file fallback, `0600`).
A rotation loop keeps cookies fresh and only declares them expired after two
failed verifications a minute apart, so a flaky response does not sign you
out. `ytm-cli auth status` shows where things stand.

### A queue that stays ahead of playback

The queue is app-owned, not a side effect of the player: shuffle, repeat,
reorder and "play next" are pure state, while a conductor prefetches the
next track so skips resolve instantly. Prefetch is covered by its own tests
(`internal/queue/conductor_prefetch_test.go`,
`internal/player/prefetch_test.go`).

<a name="quick-start"></a>
<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/readme/heading-quickstart-dark.webp" />
  <img src="docs/assets/readme/heading-quickstart.webp" alt="Section heading: Quick start" width="880" />
</picture>

```sh
ytm-cli doctor                       # deps + session + network
ytm-cli auth login                   # browser sign-in (default)
ytm-cli auth login --paste           # or paste a Cookie header
ytm-cli auth status                  # who am I
ytm-cli                              # launch the TUI
```

<a href="#quick-start"><picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/readme/button-start-dark.webp" />
  <img src="docs/assets/readme/button-start.webp" alt="Button: Get started" width="284" />
</picture></a>

### Requirements

| Dependency | Why | Notes |
| --- | --- | --- |
| [mpv](https://mpv.io) | Audio playback | `doctor` prints the install hint if missing |
| [yt-dlp](https://github.com/yt-dlp/yt-dlp) | Stream URL resolution | Keep it recent; YouTube changes often |
| A JS runtime (`node`, `deno` or `quickjs`) | yt-dlp solves YouTube player challenges with it | Any one of the three |
| Go ≥ 1.27 | Building from source only | Not needed for prebuilt binaries |
| git | Building from source only | Not needed for prebuilt binaries |

Run `ytm-cli doctor` to check all of the above, your stored session and
network reachability.

### Install

**Prebuilt binaries (Linux / macOS / Windows)** — releases ship amd64 +
arm64 archives (`.tar.gz`, `.zip` on Windows) with a checksums file; grab
one from the releases page:

```sh
tar -xzf ytm-cli_<version>_linux_amd64.tar.gz
sudo mv ytm-cli /usr/local/bin/
```

**From source:**

```sh
git clone https://github.com/ojas/musicli.git
cd musicli
make build          # → bin/ytm-cli
```

or straight into `GOBIN`:

```sh
go install github.com/ojas/musicli/cmd/ytm-cli@latest
```

**Homebrew / AUR:** `make snapshot` generates a Homebrew cask and an AUR
PKGBUILD via [goreleaser](https://goreleaser.com); publishing to the tap and
the AUR is wired up but intentionally `skip_upload` until those repos exist.

## Configuration

Optional file at `~/.config/ytm-cli/config.toml` (or
`$XDG_CONFIG_HOME/ytm-cli/config.toml`). Missing file = defaults; a bad
file fails fast with a line-numbered error.

```toml
[appearance]
theme = "light"        # "dark" (default) or "light"

[keybinds]
quit = "Q"             # override any action below
nextTrack = "f9 space" # space-separated = multiple keys for one action
```

Bindable actions: `up down focusSongs focusNow focusPlaylists focusQueue
nextPanel prevPanel play queue playNext toggle nextTrack prevTrack seekBack
seekFwd volDown volUp shuffle repeat like remove filter search back help
quit`.

## Architecture

```mermaid
graph TD
    TUI["TUI — bubbletea panel grid"] --> APP["internal/app — the one place that wires everything"]
    CLI["CLI — cobra commands"] --> APP
    CLI -->|"JSON over unix socket"| SOCK["internal/ctlsocket"]
    SOCK --> TUI
    APP --> AUTH["internal/auth — keyring vault, CDP login, rotation loop"]
    APP --> API["internal/ytmusic — InnerTube client + defensive parsers"]
    APP --> PLAY["internal/player — mpv JSON IPC, cookie jar, prefetch"]
    APP --> QUEUE["internal/queue — queue, conductor, shuffle/repeat"]
    API --> YT["music.youtube.com"]
    PLAY --> MPV["mpv → yt-dlp → audio stream"]
    QUEUE --> PLAY
```

Design rules the code holds itself to: no network or mpv calls inside the
TUI's update loop (everything is a `tea.Cmd`), the TUI talks only to
consumer-side interfaces in `internal/tui/deps.go` (so tests and demos run
against mocks), and `internal/app` owns every background service and tears
them down in dependency order.

## Exit codes

Stable, so scripts can branch on them:

| Code | Meaning |
| --- | --- |
| 0 | success |
| 1 | generic error |
| 2 | not signed in — run `ytm-cli auth login` |
| 3 | not found |
| 4 | network error or timeout |
| 5 | missing dependency (e.g. mpv not installed) |

## Testing

```sh
go test ./...                       # full unit suite (offline)
make vet lint                       # static checks

# Live canary — real network + yt-dlp; never runs in the unit suite:
YTM_CLI_LIVE=1 go test ./internal/ytmusic ./internal/player -run TestLive -v
```

CI runs the offline suite on every push/PR and a weekly canary (unauthenticated
search + parse + stream resolve against a known public track) that fails
loudly when YouTube drifts. Authenticated tests are manual only — no
secrets in CI.

## Status and limitations

- **Implemented:** TUI, auth flows, search/library/playlist commands,
  playback control, queue + conductor, config, doctor, releases for
  three OSes.
- **Experimental / best-effort:** session rotation against a moving target,
  and everything that depends on YouTube's undocumented API.
- **Not a goal:** video, offline downloads, or any guarantee against API
  breakage — see the warning at the top.

## License & credits

- MIT — see [LICENSE](LICENSE).
- Vendored fork of [ytmogo](https://github.com/jadilson/ytmogo) under
  `internal/` (MIT, © Jadilson Guedes — see
  `internal/YTMOGO-LICENSE`).
- Design informed by ytm-rs (GPL-3.0): ideas only, no code was taken.
  Cookie handling, session rotation and the login flow were
  reverse-engineered from its behaviour.
