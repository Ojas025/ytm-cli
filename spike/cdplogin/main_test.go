// Tests for spike T02's pure logic: the warm-profile copy (which cannot be
// exercised live while the operator's Brave is running), cookie-DB path
// selection, domain matching, and the SAPISIDHASH primitive.
package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/chromedp/cdproto/network"
)

// TestCopyProfile verifies the warm-mode copy excludes caches and singleton
// locks while carrying over ordinary profile files — this is the piece of
// --warm that cannot be run against the real default profile in CI-like
// conditions (Brave is usually running).
func TestCopyProfile(t *testing.T) {
	src := t.TempDir()
	dst := t.TempDir()

	mustWrite := func(rel, content string) {
		t.Helper()
		p := filepath.Join(src, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	mustWrite("Default/Cookies", "cookie-db-placeholder")
	mustWrite("Default/Network/Cookies", "network-cookie-db")
	mustWrite("Local State", "{}")
	mustWrite("Default/Cache/should-not-copy", "big")
	mustWrite("Default/Code Cache/should-not-copy", "big")
	mustWrite("GPUCache/should-not-copy", "big")
	mustWrite("Default/Service Worker/should-not-copy", "big")
	// Singleton lock symlink must not carry over.
	if err := os.Symlink("host-1234", filepath.Join(src, "SingletonLock")); err != nil {
		t.Fatal(err)
	}

	files, err := copyProfile(src, dst)
	if err != nil {
		t.Fatalf("copyProfile: %v", err)
	}
	if files != 3 {
		t.Errorf("copied %d files, want 3 (caches and symlink excluded)", files)
	}

	for _, rel := range []string{"Default/Cookies", "Default/Network/Cookies", "Local State"} {
		if _, err := os.Stat(filepath.Join(dst, rel)); err != nil {
			t.Errorf("expected %s to be copied: %v", rel, err)
		}
	}
	for _, rel := range []string{
		"Default/Cache/should-not-copy",
		"Default/Code Cache/should-not-copy",
		"GPUCache/should-not-copy",
		"Default/Service Worker/should-not-copy",
		"SingletonLock",
	} {
		if _, err := os.Stat(filepath.Join(dst, rel)); err == nil {
			t.Errorf("%s must not be copied", rel)
		}
	}
}

// TestCookieDBPath checks the Chromium 158 layout (Default/Network/Cookies)
// wins when present, with the legacy location as fallback.
func TestCookieDBPath(t *testing.T) {
	profile := t.TempDir()

	// Neither exists yet: expect the modern location as the polling target.
	got := cookieDBPath(profile)
	want := filepath.Join(profile, "Default", "Network", "Cookies")
	if got != want {
		t.Errorf("no DB: got %s, want %s", got, want)
	}

	// Legacy layout present: it should be selected.
	legacy := filepath.Join(profile, "Default", "Cookies")
	if err := os.MkdirAll(filepath.Dir(legacy), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacy, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := cookieDBPath(profile); got != legacy {
		t.Errorf("legacy DB: got %s, want %s", got, legacy)
	}

	// Modern layout takes precedence when both exist.
	if err := os.MkdirAll(filepath.Dir(want), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(want, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := cookieDBPath(profile); got != want {
		t.Errorf("both present: got %s, want %s", got, want)
	}
}

// TestReadCookieNamesMissingDB covers the fresh-profile case: no DB yet is
// errNoSuchDB, not a hard error (phase 1 polls through it).
func TestReadCookieNamesMissingDB(t *testing.T) {
	_, err := readCookieNames(filepath.Join(t.TempDir(), "nope", "Cookies"))
	if err == nil {
		t.Fatal("want error for missing DB")
	}
	if err != errNoSuchDB {
		t.Errorf("got %v, want errNoSuchDB", err)
	}
}

// TestDomainMatches covers cookie domain-suffix matching on dot boundaries.
func TestDomainMatches(t *testing.T) {
	cases := []struct {
		cookieDomain, domain string
		want                 bool
	}{
		{".youtube.com", "youtube.com", true},
		{"music.youtube.com", "youtube.com", true},
		{"youtube.com", "youtube.com", true},
		{"notyoutube.com", "youtube.com", false},
		{".google.com", "google.com", true},
		{"accounts.google.com", "youtube.com", false},
	}
	for _, c := range cases {
		if got := domainMatches(c.cookieDomain, c.domain); got != c.want {
			t.Errorf("domainMatches(%q, %q) = %v, want %v", c.cookieDomain, c.domain, got, c.want)
		}
	}
}

// TestSapisidHash pins the SAPISIDHASH primitive: sha1("<ts> <sapisid>
// <scope>") over the documented constant inputs — a regression here would
// silently break every authenticated call.
func TestSapisidHash(t *testing.T) {
	got := sapisidHash(1700000000, "test-sapisid")
	// Precomputed independently: sha1("1700000000 test-sapisid https://music.youtube.com").
	want := "17d748c166afd876ceb872a291e5befdca771528"
	if got != want {
		t.Errorf("sapisidHash = %s, want %s", got, want)
	}
	if got == sapisidHash(1700000001, "test-sapisid") {
		t.Error("hash must change with the timestamp")
	}
}

// TestCookieNamesAndFilter keeps the names-only printing contract honest:
// names come back sorted and unique, filtering never leaks values into the
// result (values are simply not part of the projection).
func TestCookieNamesAndFilter(t *testing.T) {
	cookies := fakeCookies()
	filtered := filterCookies(cookies, "youtube.com", "google.com")
	names := cookieNames(filtered)
	want := []string{"SAPISID", "SID", "VISITOR_INFO1_LIVE", "other"} // sorted, unique
	if len(names) != len(want) {
		t.Fatalf("got %v, want %v", names, want)
	}
	for i, n := range want {
		if names[i] != n {
			t.Errorf("names[%d] = %q, want %q", i, names[i], n)
		}
	}
	// The unrelated domain must be filtered out.
	for _, c := range filterCookies(cookies, "youtube.com") {
		if c.Domain == "example.org" {
			t.Error("example.org cookie leaked into youtube filter")
		}
	}
}

func TestQuoteList(t *testing.T) {
	got := quoteList([]string{"A", "B'C"})
	want := "'A', 'B''C'"
	if got != want {
		t.Errorf("quoteList = %s, want %s", got, want)
	}
}

// fakeCookies returns a small mixed-domain cookie set for projection tests.
// Values are placeholder strings that never leave the test binary.
func fakeCookies() []*network.Cookie {
	return []*network.Cookie{
		{Name: "SAPISID", Value: "v1", Domain: ".youtube.com"},
		{Name: "VISITOR_INFO1_LIVE", Value: "v2", Domain: ".youtube.com"},
		{Name: "SID", Value: "v3", Domain: ".google.com"},
		{Name: "other", Value: "v4", Domain: ".google.com"},
		{Name: "leak-canary", Value: "v5", Domain: "example.org"},
	}
}
