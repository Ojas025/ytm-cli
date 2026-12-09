# Spike T03: mpv + yt-dlp Audio Playback over JSON IPC

**Environment**
- Go: `go1.27.4-X:nodwarf5 linux/amd64`
- mpv: `v0.42.0`
- yt-dlp: `2026.08.19`
- Spike implementation: [`main.go`](file:///home/ojas/projects/musicli/spike/mpv/main.go) (stdlib only, no external dependencies)

---

## 1. IPC Protocol Observations

### Transport & Startup
- `mpv --idle=yes --no-video --input-ipc-server=/tmp/ytm-spike.sock --msg-level=all=v` creates `/tmp/ytm-spike.sock` quickly (within ~50–100ms).
- Commands and events are newline-delimited JSON (`\n`-terminated) over the Unix domain socket.

### `request_id` Correlation & Unsolicited Events
- **Replies always include `request_id` and `error`:**
  - Sending `{"command":["get_property","mpv-version"]}` (without `request_id`) returned:
    ```json
    {"data":"mpv v0.42.0","request_id":0,"error":"success"}
    ```
    (`request_id` defaults to `0` when omitted).
  - Sending `{"command":["observe_property",1,"time-pos"],"request_id":101}` returned:
    ```json
    {"request_id":101,"error":"success"}
    ```
  - Sending `{"command":["loadfile","https://www.youtube.com/watch?v=rFZHOHl-L8A"],"request_id":200}` returned:
    ```json
    {"data":{"playlist_entry_id":1},"request_id":200,"error":"success"}
    ```
- **Surprise — Unsolicited `idle` event race on startup:**
  - In one run, immediately after sending `{"command":["get_property","mpv-version"]}`, the first line read from the socket was `{"event":"idle"}` rather than the `get_property` reply, which arrived right after.
  - **Takeaway:** A production IPC client must never assume a 1:1 synchronous request-response order on the socket. It must run a dedicated reader loop that routes messages with `"event"` to an event handler and correlates command replies by `"request_id"`.

### Observed Event Shapes
- **`observe_property` initial state dump:** Immediately upon registering `observe_property` for `time-pos` (id `1`), `duration` (id `2`), and `pause` (id `3`), mpv emits initial `property-change` events while idle:
  ```json
  {"event":"property-change","id":1,"name":"time-pos"}
  {"event":"property-change","id":2,"name":"duration"}
  {"event":"property-change","id":3,"name":"pause","data":false}
  ```
  Note that `data` is **omitted** (not `null`) when `time-pos` or `duration` is unavailable/idle.
- **`start-file`:**
  ```json
  {"event":"start-file","playlist_entry_id":1}
  ```
- **`file-loaded`:**
  ```json
  {"event":"file-loaded"}
  ```
- **`property-change` (`time-pos`):**
  ```json
  {"event":"property-change","id":1,"name":"time-pos","data":0.900825}
  ```
  Emitted at ~15–16 Hz during playback (934 events observed in 60s).
- **`property-change` (`duration`):**
  ```json
  {"event":"property-change","id":2,"name":"duration","data":4.970611}
  ```
- **`end-file`:** Not triggered during the 60s run because `ytsearch1:lofi hip hop radio` resolved to a 24/7 livestream (`https://www.youtube.com/watch?v=rFZHOHl-L8A`).

---

## 2. Measured Latency

From the 60s baseline run (`go run main.go`):
- **`yt-dlp --flat-playlist -j "ytsearch1:lofi hip hop radio"`:** `2.443s` (across all runs: `2.224s` – `2.607s`)
- **`loadfile` send → `start-file`:** `+2ms`
- **`loadfile` send → `file-loaded`:** `3.377s`
- **`loadfile` send → first `time-pos` (`0.000000`):** `3.378s` (across runs: `3.194s` – `4.429s`)
- **`loadfile` send → first non-zero `time-pos` (`0.001544`):** `5.148s` (across runs: `4.396s` – `5.723s`)
- **Total end-to-end (`yt-dlp` search + `loadfile` → first `time-pos > 0`):** ~`7.6s` (or ~`5.8s` to `file-loaded` / `time-pos = 0.0`).

---

## 3. Flag Testing Results

Tested on `mpv v0.42.0`:

| Flag | Status | Behavior / Notes |
|---|---|---|
| `--no-video` | **Required / Working** | Suppresses video output and signals `ytdl_hook` to prefer audio (`[ytdl_hook] Video disabled. Only using audio`, auto-passing `--format bestaudio/best` to `yt-dlp`). |
| `--ytdl-format=bestaudio/bestaudio` | **Accepted / Redundant with `--no-video`** | Overrides `ytdl_hook`'s default `--format bestaudio/best` with `--format bestaudio/bestaudio`. Because the fallback is identical (`bestaudio`), `--ytdl-format=bestaudio/best` is safer for streams that only offer muxed formats, or simply rely on `--no-video`'s built-in `bestaudio/best`. |
| `--audio-display=no` | **Accepted / Recommended** | Valid choice (`Choices: no embedded-first external-first`, default: `embedded-first`). Prevents mpv from opening a window to display embedded cover art on audio files (e.g. MP3/FLAC/M4A with album art). |
| `--no-audio-display` | **Accepted / Alias** | Standard mpv `--no-<opt>` alias for `--audio-display=no`; behaves identically. |

**Recommended mpv launch flags for headless audio playback:**
```text
mpv --idle=yes --no-video --audio-display=no --ytdl-format=bestaudio/best --input-ipc-server=/tmp/ytm-spike.sock
```

---

## 4. Surprises & Gotchas

1. **`time-pos` jitter at stream start:** In multiple runs, `time-pos` emitted `0.000000` right at `file-loaded` (+3.378s), briefly advanced to `0.001544` (+5.148s), then dropped back to `0.000000` (+5.198s) before steadily advancing (`0.012252` at +5.365s). UI progress bars should tolerate initial `0.0` resets or use `time-pos > 0` as the true playback-started signal.
2. **Livestream `duration` behavior:** Because `lofi hip hop radio` is a live stream, `duration` starts at `0.000000` and increases every ~5 seconds as HLS/DASH segments are buffered (reaching `2599.986311` by the end of the 60s run). For live streams, `duration` reflects buffered/available window rather than total track length.
3. **High `property-change` frequency:** Observing `time-pos` produces ~15–16 events/sec; in a TUI, UI redraws should be throttled or debounced rather than re-rendering on every IPC message.
4. **Property observation is opt-in:** `time-pos`, `duration`, and `pause` events are not emitted unless explicitly subscribed via `observe_property`.
5. **Clean shutdown:** Sending `{"command":["quit"]}` cleanly terminates `mpv` (exit code 0), though the Unix socket file `/tmp/ytm-spike.sock` should still be unlinked on startup/cleanup.
