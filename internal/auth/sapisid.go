package auth

import (
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// ErrMissingAuthCookie reports that the jar has no APISID-family cookie to
// sign requests with; the message names the absent cookies so the user
// knows what a broken import dropped.
var ErrMissingAuthCookie = errors.New("missing auth cookie")

// sapisidSchemes pairs each APISID cookie with the authorization scheme
// Google expects for it, in the order the web client sends them. The
// first-party and third-party cookies are not interchangeable: signing a
// __Secure-3PAPISID value as plain SAPISIDHASH is silently treated as
// anonymous.
var sapisidSchemes = []struct {
	Cookie string
	Scheme string
}{
	{Cookie: "SAPISID", Scheme: "SAPISIDHASH"},
	{Cookie: "__Secure-1PAPISID", Scheme: "SAPISID1PHASH"},
	{Cookie: "__Secure-3PAPISID", Scheme: "SAPISID3PHASH"},
}

// SAPISIDHash builds one authorization token the way every Google web
// client does: scheme, then unix seconds, then SHA-1 over
// "<seconds> <secret> <origin>". Exported so callers that must sign raw
// HTTP requests (and the known-vector tests) share this one definition.
func SAPISIDHash(now time.Time, scheme, secret, origin string) string {
	timestamp := strconv.FormatInt(now.Unix(), 10)
	sum := sha1.Sum([]byte(timestamp + " " + secret + " " + origin))
	return scheme + " " + timestamp + "_" + hex.EncodeToString(sum[:])
}

// Authorization joins one token per APISID cookie present — browsers send
// every scheme they have — and fails with ErrMissingAuthCookie when none
// exists, because a request without a signature is answered as anonymous.
func Authorization(now time.Time, jar []*http.Cookie, origin string) (string, error) {
	values := map[string]string{}
	for _, cookie := range jar {
		if cookie != nil && cookie.Name != "" {
			if _, seen := values[cookie.Name]; !seen {
				values[cookie.Name] = cookie.Value
			}
		}
	}
	parts := make([]string, 0, len(sapisidSchemes))
	for _, scheme := range sapisidSchemes {
		if secret := values[scheme.Cookie]; secret != "" {
			parts = append(parts, SAPISIDHash(now, scheme.Scheme, secret, origin))
		}
	}
	if len(parts) == 0 {
		return "", RequireAuthCookies(jar)
	}
	return strings.Join(parts, " "), nil
}

// RequireAuthCookies is the pre-flight check before any authenticated
// call: name exactly which APISID-family cookies are absent instead of
// letting the request fail anonymously with a confusing error later.
func RequireAuthCookies(jar []*http.Cookie) error {
	values := map[string]bool{}
	for _, cookie := range jar {
		if cookie != nil {
			values[cookie.Name] = true
		}
	}
	var absent []string
	for _, scheme := range sapisidSchemes {
		if !values[scheme.Cookie] {
			absent = append(absent, scheme.Cookie)
		}
	}
	if len(absent) == len(sapisidSchemes) {
		return fmt.Errorf("%w: none of %s present",
			ErrMissingAuthCookie, strings.Join(absent, ", "))
	}
	return nil
}
