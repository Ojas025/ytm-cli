package player

// cookiejar_test.go round-trips WriteNetscapeJar through a small parser in
// the test itself: the file on disk is the contract, not the writer's
// internals.

import (
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// parsedJar is one decoded cookies.txt line.
type parsedJar struct {
	Domain     string
	IncludeSub bool
	Path       string
	Secure     bool
	Expires    int64 // -1 for session cookies
	Name       string
	Value      string
}

// parseNetscapeJar is a deliberately strict test-side reader: it mirrors
// what yt-dlp does (skip comments, split on tabs) and fails on shape.
func parseNetscapeJar(t *testing.T, data string) []parsedJar {
	t.Helper()
	lines := strings.Split(strings.TrimSuffix(data, "\n"), "\n")
	if len(lines) == 0 || lines[0] != netscapeHeader {
		t.Fatalf("missing header, first line = %q", lines[0])
	}
	var out []parsedJar
	for _, line := range lines[1:] {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Split(line, "\t")
		if len(f) != 7 {
			t.Fatalf("line has %d fields, want 7: %q", len(f), line)
		}
		exp, err := strconv.ParseInt(f[4], 10, 64)
		if err != nil {
			t.Fatalf("bad expires %q: %v", f[4], err)
		}
		out = append(out, parsedJar{
			Domain:     f[0],
			IncludeSub: f[1] == "TRUE",
			Path:       f[2],
			Secure:     f[3] == "TRUE",
			Expires:    exp,
			Name:       f[5],
			Value:      f[6],
		})
	}
	return out
}

func TestWriteNetscapeJarRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "cookies.txt")

	exp := time.Date(2030, 6, 1, 12, 0, 0, 0, time.UTC)
	cookies := []*http.Cookie{
		{
			// Domain cookie: leading dot must survive and mark subdomains.
			Domain:  ".youtube.com",
			Path:    "/music",
			Secure:  true,
			Expires: exp,
			Name:    "SID",
			// Special chars that must survive byte-for-byte: separators,
			// quotes, backslash, '#' (comment marker), spaces, unicode.
			Value: `a=b; c="d" 'e' \f#g h 日本語`,
		},
		{
			// Host-only session cookie: no leading dot, no expiry, no path.
			Domain: "example.com",
			Name:   "session",
			Value:  "xyz|123\t456", // tab must be rejected, see below
		},
	}

	// The second cookie is intentionally invalid: tabs corrupt the format.
	if err := WriteNetscapeJar(path, cookies); err == nil {
		t.Fatal("WriteNetscapeJar with tab in value: want error, got nil")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("failed write must not leave a jar behind")
	}
	cookies = cookies[:1]

	if err := WriteNetscapeJar(path, cookies); err != nil {
		t.Fatalf("WriteNetscapeJar: %v", err)
	}

	// Mode must be owner-only.
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if perm := fi.Mode().Perm(); perm != jarFileMode {
		t.Fatalf("jar mode = %o, want %o", perm, jarFileMode)
	}

	parsed := parseNetscapeJar(t, mustRead(t, path))
	if len(parsed) != 1 {
		t.Fatalf("parsed %d cookies, want 1", len(parsed))
	}
	got := parsed[0]
	want := parsedJar{
		Domain:     ".youtube.com",
		IncludeSub: true,
		Path:       "/music",
		Secure:     true,
		Expires:    exp.Unix(),
		Name:       "SID",
		Value:      `a=b; c="d" 'e' \f#g h 日本語`,
	}
	if got != want {
		t.Fatalf("parsed = %+v, want %+v", got, want)
	}
}

func TestWriteNetscapeJarSessionAndHostOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cookies.txt")
	cookies := []*http.Cookie{
		{Domain: "example.com", Name: "session", Value: "abc"},
		{Domain: ".google.com", Name: "NID", Value: "1", Secure: true},
		nil, // tolerated: auth may hand us sparse slices
	}
	if err := WriteNetscapeJar(path, cookies); err != nil {
		t.Fatalf("WriteNetscapeJar: %v", err)
	}
	parsed := parseNetscapeJar(t, mustRead(t, path))
	if len(parsed) != 2 {
		t.Fatalf("parsed %d cookies, want 2 (nil skipped)", len(parsed))
	}

	s := parsed[0]
	if s.Domain != "example.com" || s.IncludeSub {
		t.Errorf("host-only cookie: domain=%q includeSub=%v, want example.com/false", s.Domain, s.IncludeSub)
	}
	if s.Expires != -1 {
		t.Errorf("session expires = %d, want -1", s.Expires)
	}
	if s.Path != jarDefaultPath {
		t.Errorf("empty path = %q, want %q", s.Path, jarDefaultPath)
	}
	if s.Secure {
		t.Error("insecure cookie marked secure")
	}

	d := parsed[1]
	if d.Domain != ".google.com" || !d.IncludeSub || !d.Secure {
		t.Errorf("domain cookie = %+v, want .google.com/secure", d)
	}
}

func TestWriteNetscapeJarEmptyDomainRejected(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cookies.txt")
	err := WriteNetscapeJar(path, []*http.Cookie{{Name: "x", Value: "y"}})
	if err == nil || !strings.Contains(err.Error(), "Domain") {
		t.Fatalf("empty Domain: want descriptive error, got %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("rejected write must not create a file")
	}
}

func mustRead(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(b)
}
