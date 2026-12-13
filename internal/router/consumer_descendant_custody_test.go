//go:build unix

package router

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A direct-child Wait cannot prove a detached consumer's descendants finished.
func TestConsumerDirectExitLeavesSyntheticDescendant(t *testing.T) {
	pidPath := filepath.Join(t.TempDir(), "descendant.pid")
	rc := admissionConsumer(t, fmt.Sprintf("sleep 2 </dev/null >/dev/null 2>&1 &\necho $! > %q\nexit 0", pidPath))
	run, err := dispatchConsumer(rc)
	if err != nil {
		t.Fatal(err)
	}
	// The fixture descendant has a bounded lifetime and is allowed to finish;
	// no signal is sent to a PID after it could have been reused.
	t.Cleanup(func() { time.Sleep(2200 * time.Millisecond) })
	select {
	case <-run.done:
		if run.err != nil {
			t.Fatal(run.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("direct child did not exit")
	}
	raw, err := os.ReadFile(pidPath)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pid < 2 {
		t.Fatalf("invalid fixture descendant PID %q", raw)
	}
	if err := syscall.Kill(pid, 0); err != nil {
		t.Fatalf("fixture descendant was not live after direct-child exit: %v", err)
	}
}
