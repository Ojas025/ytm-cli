package auth

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
)

// TestSAPISIDHashKnownVector pins the signature against a value computed
// OUTSIDE the code under test:
//
//	printf '%s' "1700000000 test-sapisid-secret https://music.youtube.com" | sha1sum
//	→ 7d454cfed801255f93186eacb9c501bc48dd0d30
//
// The hash is never recomputed with the implementation here.
func TestSAPISIDHashKnownVector(t *testing.T) {
	const (
		wantDigest = "7d454cfed801255f93186eacb9c501bc48dd0d30"
		secret     = "test-sapisid-secret"
		origin     = "https://music.youtube.com"
	)
	now := time.Unix(1700000000, 0)

	got := SAPISIDHash(now, "SAPISIDHASH", secret, origin)
	want := "SAPISIDHASH 1700000000_" + wantDigest
	if got != want {
		t.Errorf("SAPISIDHash = %q, want %q", got, want)
	}
}

func TestAuthorization(t *testing.T) {
	now := time.Unix(1700000000, 0)
	const origin = "https://music.youtube.com"

	t.Run("all three schemes, web client order", func(t *testing.T) {
		jar := []*http.Cookie{
			{Name: "__Secure-3PAPISID", Value: "third"},
			{Name: "SAPISID", Value: "test-sapisid-secret"}, // known-vector secret
			{Name: "__Secure-1PAPISID", Value: "second"},
			{Name: "unrelated", Value: "x"},
		}
		got, err := Authorization(now, jar, origin)
		if err != nil {
			t.Fatalf("Authorization: %v", err)
		}
		parts := strings.Split(got, " ")
		if len(parts) != 6 { // three "scheme ts_hash" tokens
			t.Fatalf("got %d tokens, want 3 tokens (6 fields): %q", len(parts), got)
		}
		wantSchemes := []string{"SAPISIDHASH", "SAPISID1PHASH", "SAPISID3PHASH"}
		for i, scheme := range wantSchemes {
			if parts[i*2] != scheme {
				t.Errorf("token %d starts with %q, want %q", i, parts[i*2], scheme)
			}
			if !strings.HasPrefix(parts[i*2+1], "1700000000_") {
				t.Errorf("token %d digest %q lacks the timestamp prefix", i, parts[i*2+1])
			}
		}
		// First token must be the independently computed vector.
		wantFirst := "SAPISIDHASH 1700000000_7d454cfed801255f93186eacb9c501bc48dd0d30"
		if parts[0]+" "+parts[1] != wantFirst {
			t.Errorf("first token = %q %q, want %q", parts[0], parts[1], wantFirst)
		}
	})

	t.Run("single available scheme still signs", func(t *testing.T) {
		jar := []*http.Cookie{{Name: "__Secure-3PAPISID", Value: "third"}}
		got, err := Authorization(now, jar, origin)
		if err != nil {
			t.Fatalf("Authorization: %v", err)
		}
		if !strings.HasPrefix(got, "SAPISID3PHASH 1700000000_") {
			t.Errorf("got %q, want a SAPISID3PHASH token", got)
		}
	})

	t.Run("no APISID cookie is an error", func(t *testing.T) {
		jar := []*http.Cookie{{Name: "SID", Value: "x"}}
		_, err := Authorization(now, jar, origin)
		if !errors.Is(err, ErrMissingAuthCookie) {
			t.Fatalf("Authorization = %v, want ErrMissingAuthCookie", err)
		}
		for _, name := range []string{"SAPISID", "__Secure-1PAPISID", "__Secure-3PAPISID"} {
			if !strings.Contains(err.Error(), name) {
				t.Errorf("error %q does not name missing cookie %s", err, name)
			}
		}
	})
}

func TestRequireAuthCookies(t *testing.T) {
	tests := []struct {
		name    string
		jar     []*http.Cookie
		wantErr bool
	}{
		{name: "empty jar", wantErr: true},
		{name: "sapisid only", jar: []*http.Cookie{{Name: "SAPISID", Value: "v"}}},
		{name: "third-party only", jar: []*http.Cookie{{Name: "__Secure-3PAPISID", Value: "v"}}},
		{name: "first-party only", jar: []*http.Cookie{{Name: "__Secure-1PAPISID", Value: "v"}}},
		{name: "unrelated cookies only", jar: []*http.Cookie{{Name: "VISITOR_INFO1_LIVE", Value: "v"}}, wantErr: true},
		{name: "nil cookie entries ignored", jar: []*http.Cookie{nil, {Name: "SID", Value: "v"}}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := RequireAuthCookies(tt.jar)
			if tt.wantErr && !errors.Is(err, ErrMissingAuthCookie) {
				t.Errorf("RequireAuthCookies = %v, want ErrMissingAuthCookie", err)
			}
			if !tt.wantErr && err != nil {
				t.Errorf("RequireAuthCookies = %v, want nil", err)
			}
		})
	}
}
