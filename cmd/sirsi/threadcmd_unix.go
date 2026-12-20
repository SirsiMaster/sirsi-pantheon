//go:build !windows

package main

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
)

// processOwnedByCurrentUser reports whether pid runs as the current user
// (false when it cannot be determined).
func processOwnedByCurrentUser(pid int) bool {
	out, err := exec.Command("ps", "-o", "uid=", "-p", strconv.Itoa(pid)).Output()
	uid, perr := strconv.Atoi(strings.TrimSpace(string(out)))
	return err == nil && perr == nil && uid == os.Getuid()
}

// pidfileTrusted reports whether path is a regular file (never a symlink)
// owned by the current user. /tmp is sticky, so such a file cannot be swapped
// by anyone else between this check and the read.
func pidfileTrusted(path string) bool {
	fi, err := os.Lstat(path)
	if err != nil || !fi.Mode().IsRegular() {
		return false
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Getuid()
}

// processAlive reports whether a process with the given PID is alive
// (responds to signal 0). Used for fs-watcher pidfile dedup + parent-PID
// liveness ticking in spawnRouterWatcher / watchRouterCmd.
func processAlive(pid int) bool {
	return pid > 0 && syscall.Kill(pid, 0) == nil
}

// terminateProcess sends SIGTERM to the given PID (graceful stop).
// Used by killRouterWatcher to retire an existing fs-watcher.
func terminateProcess(pid int) error {
	return syscall.Kill(pid, syscall.SIGTERM)
}

// detachedSysProcAttr returns the SysProcAttr that detaches a child process
// from this controlling terminal/session (Setsid on Unix) so it survives
// our exit. Returned value is passed to (*exec.Cmd).SysProcAttr.
func detachedSysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setsid: true}
}
