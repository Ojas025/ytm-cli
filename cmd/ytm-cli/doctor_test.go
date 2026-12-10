package main

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"testing"
)

// swapExec replaces the doctor's exec seams for one test and restores them
// afterwards — doctor must never touch real PATH or the network in CI.
func swapExec(t *testing.T, look func(string) (string, error), ver func(context.Context, string) (string, error)) {
	t.Helper()
	origLook, origVer := execLookPath, runVersion
	execLookPath, runVersion = look, ver
	t.Cleanup(func() { execLookPath, runVersion = origLook, origVer })
}

// TestDetectBinaryMissing asserts the failure path carries a remedy — the
// whole point of doctor is telling the user the exact next command.
func TestDetectBinaryMissing(t *testing.T) {
	swapExec(t,
		func(string) (string, error) { return "", exec.ErrNotFound },
		func(context.Context, string) (string, error) { return "", errors.New("unused") },
	)
	ck := detectBinary(context.Background(), "mpv", "install mpv")
	if ck.OK {
		t.Fatal("missing binary reported OK")
	}
	if !strings.Contains(ck.Remedy, "install mpv") {
		t.Fatalf("remedy = %q, want install hint", ck.Remedy)
	}
	if ck.Detail != "not found" {
		t.Fatalf("detail = %q", ck.Detail)
	}
}

// TestDetectBinaryFound: version string flows into the detail line.
func TestDetectBinaryFound(t *testing.T) {
	swapExec(t,
		func(name string) (string, error) { return "/usr/bin/" + name, nil },
		func(_ context.Context, _ string) (string, error) { return "mpv 0.42.0", nil },
	)
	ck := detectBinary(context.Background(), "mpv", "")
	if !ck.OK || ck.Detail != "mpv 0.42.0" {
		t.Fatalf("check = %+v", ck)
	}
}

// TestDetectYtdlpOldWarns: an outdated yt-dlp is a warning with an update
// remedy, not a hard failure (older releases still play most tracks).
func TestDetectYtdlpOldWarns(t *testing.T) {
	swapExec(t,
		func(name string) (string, error) { return "/usr/bin/" + name, nil },
		func(_ context.Context, _ string) (string, error) { return "2025.01.01", nil },
	)
	ck := detectYtdlp(context.Background())
	if !ck.OK {
		t.Fatalf("old yt-dlp must not FAIL: %+v", ck)
	}
	if !ck.Warn || !strings.Contains(ck.Remedy, "yt-dlp") {
		t.Fatalf("want warn + update remedy, got %+v", ck)
	}
}

// TestDetectYtdlpCurrentNoWarn: a version at/after the cutoff is clean.
func TestDetectYtdlpCurrentNoWarn(t *testing.T) {
	swapExec(t,
		func(name string) (string, error) { return "/usr/bin/" + name, nil },
		func(_ context.Context, _ string) (string, error) { return "2026.12.01", nil },
	)
	if ck := detectYtdlp(context.Background()); ck.Warn {
		t.Fatalf("current yt-dlp warned: %+v", ck)
	}
}

// TestFormatCheckLines: glyphs and the indented remedy line.
func TestFormatCheckLines(t *testing.T) {
	got := formatCheck(check{Name: "mpv", OK: true, Detail: "0.42.0"})
	if !strings.HasPrefix(got, "[ok  ]") || strings.Contains(got, "→") {
		t.Fatalf("ok line = %q", got)
	}
	got = formatCheck(check{Name: "mpv", Detail: "not found", Remedy: "install mpv"})
	if !strings.HasPrefix(got, "[FAIL]") || !strings.Contains(got, "→ install mpv") {
		t.Fatalf("fail line = %q", got)
	}
	got = formatCheck(check{Name: "yt-dlp", OK: true, Warn: true, Detail: "old", Remedy: "update"})
	if !strings.HasPrefix(got, "[warn]") {
		t.Fatalf("warn line = %q", got)
	}
}

// TestExitCodeStable pins the documented exit codes scripts branch on.
func TestExitCodeStable(t *testing.T) {
	cases := []struct {
		err  error
		want int
	}{
		{nil, 0},
		{errAuthRequired, 2},
		{errors.New("other"), 1},
	}
	for _, tc := range cases {
		if got := exitCode(tc.err); got != tc.want {
			t.Errorf("exitCode(%v) = %d, want %d", tc.err, got, tc.want)
		}
	}
}
