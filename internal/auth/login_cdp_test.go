package auth

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/network"
)

// writeCookieDB creates a Chromium-layout cookie DB (Default/Network/
// Cookies) holding the given cookie NAMES. Values are dummy strings:
// phase 1 only ever reads the name column, and so does this fixture.
func writeCookieDB(t *testing.T, profileDir string, names ...string) string {
	t.Helper()
	dbPath := filepath.Join(profileDir, "Default", "Network", "Cookies")
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE cookies (name TEXT PRIMARY KEY, value TEXT)`); err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		if _, err := db.Exec(`INSERT INTO cookies (name, value) VALUES (?, ?)`, n, "dummy"); err != nil {
			t.Fatal(err)
		}
	}
	return dbPath
}

func TestWatchSignInDetectsSAPISID(t *testing.T) {
	dir := t.TempDir()
	writeCookieDB(t, dir, "SID", "SAPISID", "LOGIN_INFO")

	start := time.Now()
	// Generous timeout: detection must happen on the FIRST poll, so any
	// value far below it proves the watch fired rather than timed out.
	err := watchSignIn(context.Background(), dir, 30*time.Second, 5*time.Millisecond,
		func() bool { return true })
	if err != nil {
		t.Fatalf("watchSignIn = %v, want nil", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("detection took %s; expected first-poll detection", elapsed)
	}
}

func TestWatchSignInIgnoresNonSapisidCookies(t *testing.T) {
	dir := t.TempDir()
	writeCookieDB(t, dir, "SID", "HSID", "SSID") // signed out: no SAPISID family

	err := watchSignIn(context.Background(), dir, 150*time.Millisecond, 10*time.Millisecond,
		func() bool { return true })
	if !errors.Is(err, ErrSignInTimeout) {
		t.Fatalf("watchSignIn = %v, want ErrSignInTimeout", err)
	}
}

func TestWatchSignInTimesOutWhenDBMissing(t *testing.T) {
	dir := t.TempDir() // fresh profile: cookie DB does not exist yet

	start := time.Now()
	err := watchSignIn(context.Background(), dir, 120*time.Millisecond, 10*time.Millisecond,
		func() bool { return true })
	if !errors.Is(err, ErrSignInTimeout) {
		t.Fatalf("watchSignIn = %v, want ErrSignInTimeout", err)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Errorf("timeout path took %s, want ~120ms", elapsed)
	}
	// The typed message must carry the --warm fallback: the undetectable
	// "browser may not be secure" interstitial is the usual cause.
	if !strings.Contains(err.Error(), "--warm") {
		t.Errorf("timeout error %q should mention the --warm fallback", err)
	}
}

func TestWatchSignInWindowClosed(t *testing.T) {
	dir := t.TempDir()
	err := watchSignIn(context.Background(), dir, 30*time.Second, 10*time.Millisecond,
		func() bool { return false })
	if !errors.Is(err, ErrSignInClosed) {
		t.Fatalf("watchSignIn = %v, want ErrSignInClosed", err)
	}
}

func TestWatchSignInHonorsContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := watchSignIn(ctx, t.TempDir(), 30*time.Second, 10*time.Millisecond,
		func() bool { return true })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("watchSignIn = %v, want context.Canceled", err)
	}
}

func TestCookieDBPathPreference(t *testing.T) {
	dir := t.TempDir()
	wantNew := filepath.Join(dir, "Default", "Network", "Cookies")
	wantOld := filepath.Join(dir, "Default", "Cookies")

	// Neither exists yet: poll the expected new location.
	if got := cookieDBPath(dir); got != wantNew {
		t.Errorf("cookieDBPath(empty) = %q, want %q", got, wantNew)
	}

	// Only the legacy layout exists.
	if err := os.MkdirAll(filepath.Dir(wantOld), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wantOld, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := cookieDBPath(dir); got != wantOld {
		t.Errorf("cookieDBPath(legacy) = %q, want %q", got, wantOld)
	}

	// M117+ layout wins when both exist.
	if err := os.MkdirAll(filepath.Dir(wantNew), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wantNew, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := cookieDBPath(dir); got != wantNew {
		t.Errorf("cookieDBPath(both) = %q, want %q", got, wantNew)
	}
}

func TestReadCookieNamesMissingDB(t *testing.T) {
	_, err := readCookieNames(filepath.Join(t.TempDir(), "nope"))
	if !errors.Is(err, errNoSuchDB) {
		t.Fatalf("readCookieNames = %v, want errNoSuchDB", err)
	}
}

func TestReadCookieNamesReturnsWatchedNames(t *testing.T) {
	dir := t.TempDir()
	dbPath := writeCookieDB(t, dir, "SAPISID", "LOGIN_INFO", "UNRELATED")

	names, err := readCookieNames(dbPath)
	if err != nil {
		t.Fatalf("readCookieNames: %v", err)
	}
	// Only the watch list is queried; UNRELATED must not come back.
	want := map[string]bool{"SAPISID": true, "LOGIN_INFO": true}
	if !reflect.DeepEqual(names, want) {
		t.Errorf("names = %v, want %v", names, want)
	}
}

func TestQuoteListEscapes(t *testing.T) {
	got := quoteList([]string{"a", "b'b"})
	want := "'a', 'b''b'"
	if got != want {
		t.Errorf("quoteList = %q, want %q", got, want)
	}
}

// --- profile-cleanup decision table (plan §1 finding 1) ---

func TestShouldRemoveProfile(t *testing.T) {
	tests := []struct {
		name string
		opts LoginOptions
		want bool
	}{
		{name: "created by us", opts: LoginOptions{}, want: true},
		{name: "keep-profile", opts: LoginOptions{KeepProfile: true}, want: false},
		{name: "explicit profile-dir", opts: LoginOptions{ProfileDir: "/tmp/some-profile"}, want: false},
		{
			name: "explicit profile-dir plus keep-profile",
			opts: LoginOptions{ProfileDir: "/tmp/some-profile", KeepProfile: true},
			want: false,
		},
		{
			name: "warm copy we created is still disposable",
			opts: LoginOptions{Warm: true},
			want: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := shouldRemoveProfile(tt.opts); got != tt.want {
				t.Errorf("shouldRemoveProfile(%+v) = %v, want %v", tt.opts, got, tt.want)
			}
		})
	}
}

func TestCleanupProfileRemovesOnlyCreatedProfiles(t *testing.T) {
	newProfile := func(t *testing.T) string {
		t.Helper()
		dir := filepath.Join(t.TempDir(), "profile")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "marker"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		return dir
	}

	created := newProfile(t)
	removed, err := CleanupProfile(LoginOptions{}, created)
	if err != nil || !removed {
		t.Fatalf("CleanupProfile(created) = %v, %v; want true, nil", removed, err)
	}
	if _, err := os.Stat(created); !os.IsNotExist(err) {
		t.Errorf("created profile still exists after cleanup")
	}

	explicit := newProfile(t)
	removed, err = CleanupProfile(LoginOptions{ProfileDir: explicit}, explicit)
	if err != nil || removed {
		t.Fatalf("CleanupProfile(explicit) = %v, %v; want false, nil", removed, err)
	}
	if _, err := os.Stat(explicit); err != nil {
		t.Errorf("explicit profile was deleted: %v", err)
	}

	kept := newProfile(t)
	removed, err = CleanupProfile(LoginOptions{KeepProfile: true}, kept)
	if err != nil || removed {
		t.Fatalf("CleanupProfile(keep) = %v, %v; want false, nil", removed, err)
	}
	if _, err := os.Stat(kept); err != nil {
		t.Errorf("kept profile was deleted: %v", err)
	}

	// Empty dir (caller never got a profile) is a no-op, not an error.
	if removed, err := CleanupProfile(LoginOptions{}, ""); err != nil || removed {
		t.Errorf("CleanupProfile(\"\") = %v, %v; want false, nil", removed, err)
	}
}

// --- warm copy exclusions ---

func TestWarmExclusionLists(t *testing.T) {
	// Caches dwarf a real profile and hold no session state; locks must
	// not carry over. The list is a contract with REPORT.md §3, so every
	// entry is asserted rather than spot-checked.
	wantDirs := []string{
		"Cache", "Code Cache", "GPUCache", "Service Worker",
		"GrShaderCache", "ShaderCache", "DawnGraphiteCache", "DawnWebGPUCache",
	}
	for _, d := range wantDirs {
		if !warmExcludedDirs[d] {
			t.Errorf("warmExcludedDirs missing %q", d)
		}
	}
	wantFiles := []string{"SingletonLock", "SingletonSocket", "SingletonCookie", "DevToolsActivePort"}
	for _, f := range wantFiles {
		if !warmExcludedFiles[f] {
			t.Errorf("warmExcludedFiles missing %q", f)
		}
	}
}

func TestCopyProfileSkipsCachesAndLocks(t *testing.T) {
	src := t.TempDir()
	write := func(rel string) {
		t.Helper()
		p := filepath.Join(src, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(rel), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("Default/Cookies")
	write(filepath.Join("Cache", "junk"))
	write(filepath.Join("Code Cache", "junk"))
	write("SingletonLock")
	write("DevToolsActivePort")
	// A stale symlink must not survive into the copied profile.
	if err := os.Symlink("/nonexistent", filepath.Join(src, "Default", "Local Storage")); err != nil {
		t.Fatal(err)
	}

	dst := filepath.Join(t.TempDir(), "dst")
	files, err := copyProfile(src, dst)
	if err != nil {
		t.Fatalf("copyProfile: %v", err)
	}
	// 3 real files (Cookies + two cache files are excluded, locks and
	// symlink skipped): only Default/Cookies survives.
	if files != 1 {
		t.Errorf("copied %d files, want 1", files)
	}
	if b, err := os.ReadFile(filepath.Join(dst, "Default", "Cookies")); err != nil || string(b) != "Default/Cookies" {
		t.Errorf("kept file missing or corrupted: %v %q", err, b)
	}
	for _, rel := range []string{
		filepath.Join("Cache", "junk"),
		filepath.Join("Code Cache", "junk"),
		"SingletonLock",
		"DevToolsActivePort",
		filepath.Join("Default", "Local Storage"),
	} {
		if _, err := os.Stat(filepath.Join(dst, rel)); !os.IsNotExist(err) {
			t.Errorf("%s should not have been copied (err=%v)", rel, err)
		}
	}
}

// --- process liveness (spike's zombie-aware /proc probe) ---

func TestPidAliveSelfAndMissing(t *testing.T) {
	if !pidAlive(os.Getpid()) {
		t.Error("own pid reported dead")
	}
	// A pid far above any plausible /proc/sys/kernel/pid_max allocation
	// and not currently running: must report dead.
	if pidAlive(1 << 22) {
		t.Error("bogus pid reported alive")
	}
}

func TestPidAliveZombieIsDead(t *testing.T) {
	// The spike's central bug: /usr/bin/brave execs, so closing the
	// window leaves an unreaped zombie that kill(pid,0) calls report as
	// alive — phase 1 would then never notice the window closed.
	cmd := exec.Command("true")
	if err := cmd.Start(); err != nil {
		t.Skipf("cannot spawn true: %v", err)
	}
	pid := cmd.Process.Pid
	deadline := time.Now().Add(5 * time.Second)
	for pidAlive(pid) && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if pidAlive(pid) {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatal("exited child still reported alive after 5s (zombie not detected)")
	}
	// Reap so the test binary does not leak the zombie.
	_ = cmd.Wait()
}

func TestLockPID(t *testing.T) {
	dir := t.TempDir()
	if _, ok := lockPID(dir); ok {
		t.Error("no lock, want not-ok")
	}
	// Chromium's SingletonLock is a symlink named <hostname>-<pid>.
	if err := os.Symlink("host-4242", filepath.Join(dir, "SingletonLock")); err != nil {
		t.Fatal(err)
	}
	pid, ok := lockPID(dir)
	if !ok || pid != 4242 {
		t.Errorf("lockPID = %d, %v; want 4242, true", pid, ok)
	}
	// A malformed target must not panic or mislead.
	if err := os.Remove(filepath.Join(dir, "SingletonLock")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("no-dashes-here", filepath.Join(dir, "SingletonLock")); err != nil {
		t.Fatal(err)
	}
	if _, ok := lockPID(dir); ok {
		t.Error("malformed lock target should not parse")
	}
}

// --- browser resolution ---

func TestResolveCDPBrowser(t *testing.T) {
	// Fake executables on an isolated PATH: no real browser needed.
	binDir := t.TempDir()
	for _, name := range []string{"brave", "chromium", "google-chrome"} {
		if err := os.WriteFile(filepath.Join(binDir, name), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", binDir)

	tests := []struct {
		input    string
		wantBin  string
		wantName string
		wantErr  error
	}{
		{input: "", wantBin: "brave", wantName: "brave"},
		{input: "Brave", wantBin: "brave", wantName: "brave"},
		{input: "chrome", wantBin: "google-chrome", wantName: "chrome"},
		{input: "chromium", wantBin: "chromium", wantName: "chromium"},
		{input: "edge", wantErr: ErrBrowserNotFound},
		{input: "netscape", wantErr: ErrUnknownBrowser},
	}
	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			bin, name, err := resolveCDPBrowser(tt.input)
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("resolveCDPBrowser(%q) = %v, want %v", tt.input, err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("resolveCDPBrowser(%q): %v", tt.input, err)
			}
			if filepath.Base(bin) != tt.wantBin {
				t.Errorf("bin = %q, want %q", bin, tt.wantBin)
			}
			if name != tt.wantName {
				t.Errorf("name = %q, want %q", name, tt.wantName)
			}
		})
	}
}

// --- cookie projection (names/booleans only) ---

func TestFilterCookiesAndNames(t *testing.T) {
	cookies := []*network.Cookie{
		{Name: "SAPISID", Domain: ".google.com"},
		{Name: "SID", Domain: "youtube.com"},
		{Name: "VISITOR_INFO1_LIVE", Domain: ".youtube.com"},
		{Name: "tracking", Domain: "example.com"},
	}
	filtered := filterCookies(cookies, "google.com", "youtube.com")
	if len(filtered) != 3 {
		t.Fatalf("filterCookies kept %d, want 3", len(filtered))
	}
	names := cookieNames(filtered)
	want := []string{"SAPISID", "SID", "VISITOR_INFO1_LIVE"}
	if !reflect.DeepEqual(names, want) {
		t.Errorf("cookieNames = %v, want %v", names, want)
	}
}

func TestDomainMatches(t *testing.T) {
	tests := []struct {
		cookieDomain string
		domain       string
		want         bool
	}{
		{".youtube.com", "youtube.com", true},
		{"youtube.com", "youtube.com", true},
		{"music.youtube.com", "youtube.com", true}, // suffix on a dot boundary counts
		{".notyoutube.com", "youtube.com", false},
		{".google.com", "youtube.com", false},
	}
	for _, tt := range tests {
		if got := domainMatches(tt.cookieDomain, tt.domain); got != tt.want {
			t.Errorf("domainMatches(%q, %q) = %v, want %v", tt.cookieDomain, tt.domain, got, tt.want)
		}
	}
}

func TestJarFromCookies(t *testing.T) {
	in := []*network.Cookie{
		{Name: "SAPISID", Value: "secret", Domain: ".youtube.com", Path: "/", Secure: true, HTTPOnly: true},
		{Name: "", Value: "no-name-skipped"},
	}
	jar := jarFromCookies(in)
	if len(jar) != 1 {
		t.Fatalf("jar has %d cookies, want 1", len(jar))
	}
	ck := jar[0]
	if ck.Name != "SAPISID" || ck.Value != "secret" {
		t.Errorf("unexpected cookie %s", ck.Name)
	}
	if ck.Domain != "youtube.com" {
		t.Errorf("domain = %q, want youtube.com (leading dot stripped)", ck.Domain)
	}
	if !ck.Secure || !ck.HttpOnly || ck.Path != "/" {
		t.Errorf("attributes lost: %+v", ck)
	}
}

// TestProfileHasAuthCookies pins the pre-flight probe's name signal:
// fresh profile → false, signed-out cookie set → false, SAPISID family →
// true. (Liveness itself is Verify's job in loginCDP; this only decides
// whether a probe is worth running.)
func TestProfileHasAuthCookies(t *testing.T) {
	if profileHasAuthCookies(t.TempDir()) {
		t.Error("fresh profile (no cookie DB) reported auth cookies")
	}

	signedOut := t.TempDir()
	writeCookieDB(t, signedOut, "SID", "HSID", "SSID")
	if profileHasAuthCookies(signedOut) {
		t.Error("profile without SAPISID family reported auth cookies")
	}

	signedIn := t.TempDir()
	writeCookieDB(t, signedIn, "SID", "LOGIN_INFO", "__Secure-1PAPISID")
	if !profileHasAuthCookies(signedIn) {
		t.Error("profile with __Secure-1PAPISID not detected")
	}
}

// TestAwaitConfirmationAcceptsEnter: the stale-session path succeeds only
// when the human confirms on stdin.
func TestAwaitConfirmationAcceptsEnter(t *testing.T) {
	start := time.Now()
	err := awaitConfirmation(context.Background(), strings.NewReader("done\n"),
		func() bool { return true }, 30*time.Second, 5*time.Millisecond)
	if err != nil {
		t.Fatalf("awaitConfirmation = %v, want nil", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("confirmation took %s; must fire on first read", elapsed)
	}
}

// TestAwaitConfirmationNonInteractiveFailsFast: EOF on stdin (piped or
// closed) can never confirm — the wait must abort immediately with a
// rerun hint instead of burning the full timeout.
func TestAwaitConfirmationNonInteractiveFailsFast(t *testing.T) {
	start := time.Now()
	err := awaitConfirmation(context.Background(), strings.NewReader(""),
		func() bool { return true }, 30*time.Second, 5*time.Millisecond)
	if !errors.Is(err, ErrSignInTimeout) {
		t.Fatalf("awaitConfirmation = %v, want ErrSignInTimeout", err)
	}
	if !strings.Contains(err.Error(), "not interactive") {
		t.Errorf("error %q should say stdin is not interactive", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("EOF path took %s, want immediate failure", elapsed)
	}
}

// TestAwaitConfirmationWindowClosed: closing the window before pressing
// Enter is ErrSignInClosed, same contract as watchSignIn.
func TestAwaitConfirmationWindowClosed(t *testing.T) {
	r, w := io.Pipe()
	defer r.Close()
	defer w.Close() // nobody ever writes: only the alive() check can end this

	err := awaitConfirmation(context.Background(), r,
		func() bool { return false }, 30*time.Second, 5*time.Millisecond)
	if !errors.Is(err, ErrSignInClosed) {
		t.Fatalf("awaitConfirmation = %v, want ErrSignInClosed", err)
	}
}

// TestAwaitConfirmationHonorsContext: Ctrl-C interrupts the wait.
func TestAwaitConfirmationHonorsContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r, w := io.Pipe()
	defer r.Close()
	defer w.Close()

	err := awaitConfirmation(ctx, r, func() bool { return true },
		30*time.Second, 5*time.Millisecond)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("awaitConfirmation = %v, want context.Canceled", err)
	}
}
