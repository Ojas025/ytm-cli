package auth

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

// Session is the vault payload: everything needed to restore a login and to
// tell `auth status`/`auth refresh` how the session was obtained. The whole
// envelope — cookies included — is marshalled once and chunked through the
// vault, so metadata and cookies can never drift apart across entries.
type Session struct {
	// Source is the LoginOptions.Source that produced the cookies
	// (import|paste|file|cdp); refresh re-runs exactly that source.
	Source string `json:"source"`
	// Browser and Profile record the --import invocation for refresh.
	Browser string `json:"browser,omitempty"`
	Profile string `json:"profile,omitempty"`
	// Path records --cookies-file for refresh.
	Path string `json:"path,omitempty"`
	// Account is the display name returned by the verification call.
	Account string `json:"account"`
	// SavedAt is when the envelope was written (stamped by SaveSession).
	SavedAt time.Time `json:"saved_at"`
	// Cookies is the canonical Cookie request header for all requests.
	Cookies string `json:"cookies"`
	// LastValidated/LastRotated persist the keep-alive loop's health so a
	// later `auth status` (a fresh process) can still report it.
	LastValidated time.Time `json:"last_validated,omitempty"`
	LastRotated   time.Time `json:"last_rotated,omitempty"`
}

// SaveSession stamps SavedAt and stores the envelope in the vault. The
// caller passes the source metadata gathered at login time so a later
// `auth refresh` can re-run the same acquisition path.
func SaveSession(ctx context.Context, vault *Vault, session Session) error {
	if session.SavedAt.IsZero() {
		session.SavedAt = time.Now()
	}
	data, err := json.Marshal(session)
	if err != nil {
		return err
	}
	return vault.Save(ctx, data)
}

// LoadSession reads the envelope back. A missing vault or an unparseable
// one both collapse to ErrNoSession: from the caller's perspective there is
// no usable session either way.
func LoadSession(ctx context.Context, vault *Vault) (Session, error) {
	data, err := vault.Load(ctx)
	if err != nil {
		return Session{}, err
	}
	var session Session
	if err := json.Unmarshal(data, &session); err != nil {
		return Session{}, ErrNoSession
	}
	if session.Cookies == "" {
		return Session{}, ErrNoSession
	}
	return session, nil
}

// IsNoSession reports whether err means "nothing stored / nothing usable",
// the signal for `auth status` to exit with the auth-required code.
func IsNoSession(err error) bool {
	return errors.Is(err, ErrNoSession)
}
