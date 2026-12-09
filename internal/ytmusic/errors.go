package ytmusic

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"
)

var (
	// ErrNotAuthenticated means the request went through without a usable
	// SAPISID, so YouTube answered as if nobody was logged in.
	ErrNotAuthenticated = errors.New("not authenticated: no SAPISID cookie (run `ytm-cli auth login --import`)")
	ErrNotFound         = errors.New("not found")
	// ErrInvalidInput marks an argument the user could fix, which the CLI maps
	// to the usage exit code rather than a generic failure.
	ErrInvalidInput = errors.New("invalid input")
	ErrUnsupported  = errors.New("unsupported operation")
)

type APIError struct {
	Status  int
	Message string
	Body    string
	// RetryAfter is the cooldown YouTube advertised via the Retry-After header.
	// It is guidance for the earliest sensible retry, not a promise that the
	// next request will succeed.
	RetryAfter time.Duration
}

func (e APIError) Error() string {
	suffix := ""
	if e.RetryAfter > 0 {
		suffix = fmt.Sprintf(" (retry-after hint %s)", e.RetryAfter.Round(time.Second))
	}
	if e.Message != "" {
		return fmt.Sprintf("youtube music api error (%d): %s%s", e.Status, e.Message, suffix)
	}
	if e.Status != 0 {
		return fmt.Sprintf("youtube music api error (%d)%s", e.Status, suffix)
	}
	return "youtube music api error"
}

// GatedError is YouTube answering 200 while silently refusing to perform a
// write, asking the web client to show a dialog instead.
type GatedError struct {
	Tag string
}

func (e GatedError) Error() string {
	if e.Tag == "" {
		return "youtube music refused the write and asked for an interactive dialog"
	}
	return fmt.Sprintf("youtube music refused the write and asked for its %q dialog; the account may be restricted from this action", e.Tag)
}

func apiErrorFromResponse(resp *http.Response) error {
	if resp == nil {
		return APIError{Message: "nil response"}
	}
	body, _ := io.ReadAll(resp.Body)
	payload := struct {
		Error struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
			Status  string `json:"status"`
		} `json:"error"`
	}{}
	_ = json.Unmarshal(body, &payload)
	message := payload.Error.Message
	if message == "" {
		message = resp.Status
	}
	return APIError{
		Status:     resp.StatusCode,
		Message:    message,
		Body:       string(body),
		RetryAfter: retryAfterFromResponse(resp),
	}
}

func retryAfterFromResponse(resp *http.Response) time.Duration {
	if resp == nil {
		return 0
	}
	header := resp.Header.Get("Retry-After")
	if header == "" {
		return 0
	}
	if seconds, err := strconv.ParseInt(header, 10, 64); err == nil {
		const maxDurationSeconds = int64(^uint64(0)>>1) / int64(time.Second)
		if seconds <= 0 || seconds > maxDurationSeconds {
			return 0
		}
		return time.Duration(seconds) * time.Second
	}
	when, err := http.ParseTime(header)
	if err != nil {
		return 0
	}
	delay := time.Until(when)
	if delay <= 0 {
		return 0
	}
	return delay
}

// checkWriteResponse turns a silently-gated write into an error instead of a
// misleading success.
func checkWriteResponse(resp map[string]any) error {
	panelPath := nav(resp, "actions", 0, "showEngagementPanelEndpoint")
	if panelPath == nil {
		return nil
	}
	return GatedError{Tag: navString(panelPath, "identifier", "tag")}
}
