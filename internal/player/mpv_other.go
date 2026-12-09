//go:build !linux

package player

import "syscall"

// mpvSysProcAttr is a no-op off Linux: Pdeathsig does not exist there, so
// Close remains the only shutdown path (mpv also dies with its parent's
// terminal in the common interactive case).
func mpvSysProcAttr() *syscall.SysProcAttr {
	return nil
}
