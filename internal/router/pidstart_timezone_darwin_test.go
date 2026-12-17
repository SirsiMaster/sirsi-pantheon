//go:build darwin

package router

import (
	"os/exec"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// The child belongs to this test; only it is stopped by cleanup. No live
// service or shared registry is modified. time.Local is never assigned: the
// recorded start is rendered in a zone one hour off the process's local zone.
func TestRealOwnedProcessLegacyTimezoneAndExit(t *testing.T) {
	child := exec.Command("/bin/sleep", "10")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = child.Process.Kill(); _ = child.Wait() })
	info, err := unix.SysctlKinfoProc("kern.proc.pid", child.Process.Pid)
	if err != nil || info == nil || int(info.Proc.P_pid) != child.Process.Pid {
		t.Fatalf("owned PID start unavailable: %v", err)
	}
	start := time.Unix(info.Proc.P_starttime.Sec, 0)
	_, offset := start.Zone()
	recorded := start.In(time.FixedZone("other", offset-3600)).Format(time.ANSIC)
	if got := PIDStateOf(child.Process.Pid, recorded); got != PIDUnknown {
		t.Fatalf("live owned process with ambiguous timezone: got %s, want unknown", got)
	}
	if err := child.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = child.Wait()
	if got := PIDStateOf(child.Process.Pid, recorded); got != PIDGone {
		t.Fatalf("exited owned process: got %s, want gone", got)
	}
}
