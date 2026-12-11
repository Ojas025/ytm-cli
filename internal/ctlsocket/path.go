package ctlsocket

import (
	"fmt"
	"os"
	"path/filepath"
)

// Location inputs of the XDG cascade, named like internal/player's
// equivalents so the two lookups stay obviously in step.
const (
	xdgRuntimeDirEnv   = "XDG_RUNTIME_DIR"
	runtimeDirPattern  = "/run/user/%d"
	fallbackRuntimeDir = "/tmp"
)

// DefaultPath resolves the socket location with the XDG runtime-dir
// cascade: $XDG_RUNTIME_DIR → /run/user/<uid> when it exists → /tmp.
//
// This mirrors os.UserRuntimeDir semantics, but the lookup is local because
// the toolchain in use does not expose os.UserRuntimeDir (same rationale as
// internal/player's defaultSocketPath — see docs/PLAN.md Track C notes).
// The /tmp fallback guarantees a writable location even without XDG; the
// 0600 socket mode keeps other users on a shared box from talking to it.
func DefaultPath() string {
	dir := os.Getenv(xdgRuntimeDirEnv)
	if dir == "" {
		if uid := os.Getuid(); uid >= 0 {
			candidate := fmt.Sprintf(runtimeDirPattern, uid)
			if fi, err := os.Stat(candidate); err == nil && fi.IsDir() {
				dir = candidate
			}
		}
	}
	if dir == "" {
		dir = fallbackRuntimeDir
	}
	return filepath.Join(dir, SocketName)
}
