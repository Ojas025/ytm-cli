#!/usr/bin/env python3
import json
import urllib.request
import urllib.error

UA = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
URL = "https://www.youtube.com/youtubei/v1/player?prettyPrint=false"


def call_player(video_id: str, client_ctx: dict, headers: dict | None = None) -> dict:
    payload = {
        "context": {
            "client": client_ctx,
            "request": {"useSsl": True},
        },
        "videoId": video_id,
    }
    hdrs = headers or {
        "Content-Type": "application/json",
        "User-Agent": UA,
        "Origin": "https://www.youtube.com",
    }
    req = urllib.request.Request(
        URL,
        data=json.dumps(payload).encode("utf-8"),
        headers=hdrs,
        method="POST",
    )
    try:
        with urllib.request.urlopen(req, timeout=20) as resp:
            return {"http_status": resp.status, "body": json.loads(resp.read().decode("utf-8"))}
    except urllib.error.HTTPError as e:
        raw = e.read().decode("utf-8", errors="replace")
        try:
            parsed = json.loads(raw)
        except json.JSONDecodeError:
            parsed = raw
        return {"http_status": e.code, "body": parsed}


def summarize_player(label: str, res: dict):
    print(f"\n=== {label} ===")
    print(f"HTTP status: {res['http_status']}")
    body = res["body"]
    if not isinstance(body, dict):
        print("Body:", str(body)[:500])
        return
    if "error" in body:
        err = body["error"]
        print(f"error.code: {err.get('code')}, error.status: {err.get('status')}")
        print(f"error.message: {err.get('message')}")
        return

    ps = body.get("playabilityStatus", {})
    print(f"playabilityStatus.status: {ps.get('status')}")
    print(f"playabilityStatus.reason: {ps.get('reason')}")
    sd = body.get("streamingData", {})
    formats = sd.get("formats", [])
    adaptive = sd.get("adaptiveFormats", [])
    print(f"streamingData keys: {list(sd.keys())}, formats={len(formats)}, adaptiveFormats={len(adaptive)}")


def main():
    cases = [
        (
            "VISIONOS (exact spec, platform=VISIONOS) on rFZHOHl-L8A",
            "rFZHOHl-L8A",
            {
                "clientName": "VISIONOS",
                "clientVersion": "1.02",
                "deviceMake": "Apple",
                "deviceModel": "RealityDevice17,1",
                "platform": "VISIONOS",
                "hl": "en",
                "gl": "US",
            },
        ),
        (
            "VISIONOS (exact spec, platform=VISIONOS) on n61ULEU7CO0",
            "n61ULEU7CO0",
            {
                "clientName": "VISIONOS",
                "clientVersion": "1.02",
                "deviceMake": "Apple",
                "deviceModel": "RealityDevice17,1",
                "platform": "VISIONOS",
                "hl": "en",
                "gl": "US",
            },
        ),
        (
            "VISIONOS (platform omitted) on n61ULEU7CO0",
            "n61ULEU7CO0",
            {
                "clientName": "VISIONOS",
                "clientVersion": "1.02",
                "deviceMake": "Apple",
                "deviceModel": "RealityDevice17,1",
                "hl": "en",
                "gl": "US",
            },
        ),
        (
            "ANDROID_VR on n61ULEU7CO0",
            "n61ULEU7CO0",
            {
                "clientName": "ANDROID_VR",
                "clientVersion": "1.60.19",
                "deviceMake": "Google",
                "deviceModel": "Pico A8110",
                "hl": "en",
                "gl": "US",
            },
        ),
    ]
    for label, vid, ctx in cases:
        summarize_player(label, call_player(vid, ctx))


if __name__ == "__main__":
    main()
