//go:build linux

package player

import "syscall"

// mpvSysProcAttr asks the kernel to SIGKILL mpv if our process dies
// (crash, exec, panic) so no orphaned audio process outlives the TUI.
func mpvSysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
}
