# Spike T04: YouTube InnerTube `VISIONOS` Client Probe

**Date:** 2026-12-09  
**Scope:** `/home/ojas/projects/musicli/spike/visionos/`  
**Script:** [probe.py](file:///home/ojas/projects/musicli/spike/visionos/probe.py)

## 1. Test Inputs

- **Search command:** `yt-dlp --flat-playlist -j "ytsearch1:lofi hip hop"`
  - Returned `rFZHOHl-L8A` (`"lofi hip hop radio 📚 beats to relax/study to"`, `live_status: "is_live"`, `duration: null`).
- **Additional VOD IDs from `ytsearch5:lofi hip hop`:**
  - `n61ULEU7CO0` (`"Best of lofi hip hop 2021 ✨ [beats to relax/study to]"`, `duration: 22258`, non-live VOD)
  - `lTRiuFIWV54` (`"1 A.M Study Session 📚 [lofi hip hop]"`, `duration: 3674`, non-live VOD)
- **Endpoint:** `POST https://www.youtube.com/youtubei/v1/player?prettyPrint=false`
- **Headers:**
  - `Content-Type: application/json`
  - `User-Agent: Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36`
  - `Origin: https://www.youtube.com`

---

## 2. Raw-ish Response Summaries

### A. `VISIONOS` (exact requested context, `platform: "VISIONOS"`)
Tested on `rFZHOHl-L8A` and `n61ULEU7CO0`:

- **HTTP status:** `400 Bad Request`
- **Error body summary:**
  ```json
  {
    "error": {
      "code": 400,
      "message": "Invalid value at 'context.client.platform' (type.googleapis.com/youtube.api.pfiinnertube.YoutubeApiInnertube.HardwarePlatform), \"VISIONOS\"",
      "status": "INVALID_ARGUMENT"
    }
  }
  ```

### B. `VISIONOS` (`platform` omitted, or set to `"MOBILE"` / `"DESKTOP"`)
Tested on `n61ULEU7CO0` (and `rFZHOHl-L8A`, `lTRiuFIWV54` with `platform` omitted):

- **HTTP status:** `200 OK`
- **a) `playabilityStatus`:**
  - `status`: `"LOGIN_REQUIRED"`
  - `reason`: `"Sign in to confirm you’re not a bot"`
- **b) `streamingData`:** absent (`keys: []`, `formats: 0`, `adaptiveFormats: 0`) — no plain `url` or `signatureCipher` entries.
- **c) `mimeType` of audio entries:** N/A (none returned).
- **d) `contentLength`:** N/A (none returned).
- **Follow-up check (no `Origin` header):** Still returned `200 OK` with `LOGIN_REQUIRED` / `"Sign in to confirm you’re not a bot"` and 0 formats.

### C. `ANDROID_VR` comparison
Context: `clientName: "ANDROID_VR"`, `clientVersion: "1.60.19"`, `deviceMake: "Google"`, `deviceModel: "Pico A8110"`, `hl: "en"`, `gl: "US"`, `request.useSsl: true`.  
Tested on `n61ULEU7CO0` (plus `rFZHOHl-L8A` and `lTRiuFIWV54`):

- **HTTP status:** `200 OK`
- **`playabilityStatus`:**
  - `status`: `"LOGIN_REQUIRED"`
  - `reason`: `"Sign in to confirm you’re not a bot"`
- **`streamingData`:** absent (`formats: 0`, `adaptiveFormats: 0`).
- **Follow-up check (no `Origin` header + native Oculus VR `User-Agent`):** Still returned `200 OK` with `LOGIN_REQUIRED` / `"Sign in to confirm you’re not a bot"` and 0 formats.

### D. Range GET Checks (e–g)
- **e) `curl -r 0-1048575`:** Not executed — no plain audio `url` was returned by either `VISIONOS` or `ANDROID_VR`.
- **f) `curl -r 1048576-2097151`:** Not executed — no plain audio `url` was returned.
- **g) `Content-Length` on `200` vs `206`:** N/A.

*(Sanity check: `yt-dlp -j --no-warnings "https://www.youtube.com/watch?v=n61ULEU7CO0"` on this same host did return format metadata, confirming the host IP is not globally blocked; rather, unauthenticated bare InnerTube `player` requests for `VISIONOS` and `ANDROID_VR` without PO tokens / session state are gated by `LOGIN_REQUIRED`.)*

---

## 3. Verdict

**Do `VISIONOS` plain URLs work for audio range GETs past 1 MiB?**  
**No.** The `VISIONOS` InnerTube `player` request does not return any `streamingData` or plain audio URLs at all without a PO token / authentication:
1. Passing `platform: "VISIONOS"` is rejected at schema validation with HTTP `400 INVALID_ARGUMENT`.
2. Omitting `platform` (or using `MOBILE`/`DESKTOP`) yields `playabilityStatus.status = "LOGIN_REQUIRED"` (`"Sign in to confirm you’re not a bot"`) with zero formats, matching `ANDROID_VR` under the same conditions.

---

## 4. Recommendation

**Is a native resolver based on this client viable as Milestone 6?**  
**No.** A zero-PO-token native resolver built on the `VISIONOS` InnerTube client (or `ANDROID_VR`) is **not viable** — both are blocked at the `/youtubei/v1/player` stage with `LOGIN_REQUIRED` before any stream URLs are issued. Milestone 6 should not rely on an unauthenticated `VISIONOS` InnerTube resolver; continue using `yt-dlp` (or an architecture that supports PO-token / authenticated resolution).
