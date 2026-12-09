package ytmusic

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// TestAPIErrorFromResponse checks the typed error an HTTP failure becomes:
// status, YouTube's message, the raw body and the Retry-After hint.
func TestAPIErrorFromResponse(t *testing.T) {
	cases := []struct {
		name        string
		status      int
		statusLine  string
		body        string
		retryAfter  string
		wantMessage string
		wantRetry   time.Duration
	}{
		{
			name:        "json error body",
			status:      403,
			statusLine:  "403 Forbidden",
			body:        `{"error":{"code":403,"message":"The request is missing a valid API key.","status":"PERMISSION_DENIED"}}`,
			wantMessage: "The request is missing a valid API key.",
		},
		{
			name:        "empty body falls back to the status line",
			status:      500,
			statusLine:  "500 Internal Server Error",
			body:        ``,
			wantMessage: "500 Internal Server Error",
		},
		{
			name:        "retry-after in seconds",
			status:      429,
			statusLine:  "429 Too Many Requests",
			body:        `{"error":{"code":429,"message":"rate limited","status":"RESOURCE_EXHAUSTED"}}`,
			retryAfter:  "7",
			wantMessage: "rate limited",
			wantRetry:   7 * time.Second,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp := &http.Response{
				StatusCode: tc.status,
				Status:     tc.statusLine,
				Header:     http.Header{},
				Body:       io.NopCloser(strings.NewReader(tc.body)),
			}
			if tc.retryAfter != "" {
				resp.Header.Set("Retry-After", tc.retryAfter)
			}
			err := apiErrorFromResponse(resp)
			apiErr, ok := err.(APIError)
			if !ok {
				t.Fatalf("error type = %T, want APIError", err)
			}
			if apiErr.Status != tc.status {
				t.Errorf("Status = %d, want %d", apiErr.Status, tc.status)
			}
			if apiErr.Message != tc.wantMessage {
				t.Errorf("Message = %q, want %q", apiErr.Message, tc.wantMessage)
			}
			if apiErr.RetryAfter != tc.wantRetry {
				t.Errorf("RetryAfter = %s, want %s", apiErr.RetryAfter, tc.wantRetry)
			}
			if apiErr.Body != tc.body {
				t.Errorf("Body not preserved")
			}
			if !strings.Contains(apiErr.Error(), tc.wantMessage) {
				t.Errorf("Error() = %q, missing message", apiErr.Error())
			}
			if tc.wantRetry > 0 && !strings.Contains(apiErr.Error(), "retry-after hint") {
				t.Errorf("Error() = %q, missing the retry hint", apiErr.Error())
			}
		})
	}
}

// TestAPIErrorWithoutMessage keeps the status-only wording stable, since the
// CLI matches on error text for its exit codes.
func TestAPIErrorWithoutMessage(t *testing.T) {
	if got := (APIError{Status: 503}).Error(); got != "youtube music api error (503)" {
		t.Errorf("Error() = %q", got)
	}
	if got := (APIError{}).Error(); got != "youtube music api error" {
		t.Errorf("Error() = %q", got)
	}
}

// TestRetryAfterAcceptsHTTPDates covers the other Retry-After spelling.
func TestRetryAfterAcceptsHTTPDates(t *testing.T) {
	resp := &http.Response{Header: http.Header{}}
	resp.Header.Set("Retry-After", time.Now().Add(90*time.Second).UTC().Format(http.TimeFormat))
	got := retryAfterFromResponse(resp)
	if got <= 60*time.Second || got > 95*time.Second {
		t.Errorf("RetryAfter = %s, want roughly 90s", got)
	}

	// A date in the past carries no cooldown.
	resp.Header.Set("Retry-After", time.Now().Add(-time.Minute).UTC().Format(http.TimeFormat))
	if got := retryAfterFromResponse(resp); got != 0 {
		t.Errorf("past Retry-After = %s, want 0", got)
	}

	// Nonsense must not panic or produce a negative duration.
	resp.Header.Set("Retry-After", "soon")
	if got := retryAfterFromResponse(resp); got != 0 {
		t.Errorf("unparseable Retry-After = %s, want 0", got)
	}
	resp.Header.Set("Retry-After", "99999999999999999999")
	if got := retryAfterFromResponse(resp); got != 0 {
		t.Errorf("overflowing Retry-After = %s, want 0", got)
	}
	if got := retryAfterFromResponse(nil); got != 0 {
		t.Errorf("nil response Retry-After = %s, want 0", got)
	}
}

// TestGatedErrorWording pins both spellings: a gated write must say the account
// may be restricted, and name the dialog when YouTube provided one.
func TestGatedErrorWording(t *testing.T) {
	cases := []struct {
		name     string
		err      GatedError
		contains []string
	}{
		{
			name:     "tagged",
			err:      GatedError{Tag: "BAD_WORDS"},
			contains: []string{"BAD_WORDS", "restricted"},
		},
		{
			name:     "untagged",
			err:      GatedError{},
			contains: []string{"interactive dialog"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			message := tc.err.Error()
			for _, want := range tc.contains {
				if !strings.Contains(message, want) {
					t.Errorf("Error() = %q, missing %q", message, want)
				}
			}
		})
	}
}

// TestApiErrorFromNilResponse documents the defensive branch.
func TestApiErrorFromNilResponse(t *testing.T) {
	err := apiErrorFromResponse(nil)
	if _, ok := err.(APIError); !ok {
		t.Fatalf("error type = %T, want APIError", err)
	}
}
