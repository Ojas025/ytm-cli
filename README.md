# ytm-cli

A terminal player for YouTube Music: a lazygit-style TUI (now-playing,
playlists, songs, queue panels) plus structured CLI commands for auth,
search, library browsing and playback control.

> **Unofficial.** ytm-cli is not affiliated with, endorsed by, or connected
> to Google or YouTube. It drives YouTube Music's private (undocumented)
> web API, which can change without notice and may break at any time. It is
> a personal tool — be mindful of YouTube's Terms of Service and use at
> your own risk.

## Requirements

| Dependency | Why | Notes |
| --- | --- | --- |
| [mpv](https://mpv.io) | Audio playback | `doctor` prints the install hint if missing |
| [yt-dlp](https://github.com/yt-dlp/yt-dlp) | Stream URL resolution | Keep it recent; YouTube changes often |
| A JS runtime (`node`, `deno` or `quickjs`) | yt-dlp solves YouTube player challenges with it | Any one of the three |
| Go ≥ 1.27 | Building from source only | Not needed for prebuilt binaries |
| git | Building from source only | Not needed for prebuilt binaries |

Run `ytm-cli doctor` to check all of the above, your stored session and
network reachability.

## Install

### Prebuilt binaries (Linux / macOS / Windows)

Releases ship amd64 + arm64 archives (`.tar.gz`, `.zip` on Windows) with a
checksums file — grab one from the releases page:

```sh
tar -xzf ytm-cli_<version>_linux_amd64.tar.gz
sudo mv ytm-cli /usr/local/bin/
```

### From source

```sh
git clone https://github.com/ojas/musicli.git
cd musicli
make build          # → bin/ytm-cli
```

or straight into `GOBIN`:

```sh
go install github.com/ojas/musicli/cmd/ytm-cli@latest
```

### Homebrew / AUR

`make snapshot` generates a Homebrew cask and an AUR PKGBUILD via
[goreleaser](https://goreleaser.com); publishing to the tap and the AUR is
wired up but intentionally `skip_upload` until those repos exist.

## Quick start

```sh
ytm-cli doctor                       # deps + session + network
ytm-cli auth login                   # browser sign-in (default)
ytm-cli auth login --paste           # or paste a Cookie header
ytm-cli auth status                  # who am I
ytm-cli                              # launch the TUI
```

Inside the TUI: `enter` plays, `space` pauses, `a` queues a song, `n`/`p`
skip, `←`/`→` seek, `/` filters, `s` searches, `?` shows every key, `q`
quits. The CLI can drive a running instance:

```sh
ytm-cli play toggle | play next | play prev | play stop
ytm-cli play now | play queue | play seek -- -15 | play vol 40
ytm-cli search "kind of blue" --json
ytm-cli playlists
```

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

## License & credits

- MIT — see [LICENSE](LICENSE).
- Vendored fork of [ytmogo](https://github.com/jadilson/ytmogo) under
  `internal/` (MIT, © Jadilson Guedes — see
  `internal/YTMOGO-LICENSE`).
- Design informed by ytm-rs (GPL-3.0): ideas only, no code was taken.
  Cookie handling, session rotation and the login flow were
  reverse-engineered from its behaviour.
