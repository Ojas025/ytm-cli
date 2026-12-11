//go:build windows

package auth

// Windows variants of the browser process-control primitives (see
// login_cdp_unix.go for the contract). Windows has no signals and no
// process groups: TerminateProcess is the only stop, and existence is
// probed through FindProcess, which fails when the process is gone
// (OpenProcess on a non-running pid returns an error).

import (
	"os"
	"os/exec"
)

// setupProcGroup is a no-op: Windows processes have no process groups
// to detach from.
func setupProcGroup(cmd *exec.Cmd) {}

// termPid has no graceful equivalent on Windows; terminate directly.
func termPid(pid int) error {
	return killPid(pid)
}

// killPid force-terminates pid.
func killPid(pid int) error {
	p, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	return p.Kill()
}

// signalBrowser terminates the browser process; force is meaningless
// here because TerminateProcess is always the hard stop.
func signalBrowser(cmd *exec.Cmd, force bool) error {
	_ = force
	return cmd.Process.Kill()
}

// probePid reports whether pid is still running.
func probePid(pid int) bool {
	_, err := os.FindProcess(pid)
	return err == nil
}
