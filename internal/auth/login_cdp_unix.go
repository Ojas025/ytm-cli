//go:build !windows

package auth

// Process-control primitives for the CDP browser lifecycle on systems
// with signals and process groups. Windows has neither, so these live
// behind build tags (same split as player's mpv_linux/mpv_other).

import (
	"errors"
	"os/exec"
	"syscall"
)

// setupProcGroup puts the browser in its own process group so cleanup
// can kill the browser and all its children without touching our own
// group.
func setupProcGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// termPid asks pid to exit gracefully (SIGTERM).
func termPid(pid int) error {
	return syscall.Kill(pid, syscall.SIGTERM)
}

// killPid force-kills pid (SIGKILL).
func killPid(pid int) error {
	return syscall.Kill(pid, syscall.SIGKILL)
}

// signalBrowser signals the browser's whole process group — falling
// back to the process itself when group lookup fails — with SIGTERM,
// or SIGKILL when force is set.
func signalBrowser(cmd *exec.Cmd, force bool) error {
	sig := syscall.SIGTERM
	if force {
		sig = syscall.SIGKILL
	}
	pgid, err := syscall.Getpgid(cmd.Process.Pid)
	if err == nil {
		return syscall.Kill(-pgid, sig)
	}
	return cmd.Process.Signal(sig)
}

// probePid reports whether pid exists and is not a zombie: signal 0
// probe; EPERM means "exists, not ours" and counts as alive.
func probePid(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
