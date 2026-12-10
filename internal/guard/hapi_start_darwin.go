//go:build darwin

package guard

import (
	"fmt"

	"golang.org/x/sys/unix"
)

// processStartToken returns a stable per-incarnation identity for pid: the
// kernel's process start time (sec.usec). A reused PID gets a different token.
// ok=false when the process is gone or unreadable.
func processStartToken(pid int) (string, bool) {
	if pid <= 0 {
		return "", false
	}
	k, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil || k == nil || int(k.Proc.P_pid) != pid || k.Proc.P_starttime.Sec <= 0 {
		return "", false
	}
	return fmt.Sprintf("%d.%06d", k.Proc.P_starttime.Sec, k.Proc.P_starttime.Usec), true
}
