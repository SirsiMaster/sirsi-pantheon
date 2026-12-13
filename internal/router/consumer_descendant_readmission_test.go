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

// The parent's exit must not be treated as proof that delegated work ended.
// Both scripts and the descendant are bounded synthetic fixture processes.
func TestConsumerDescendantBlocksReadmission(t *testing.T) {
	root := t.TempDir()
	childFile := filepath.Join(root, "descendant")
	release := filepath.Join(root, "release")
	first := admissionConsumer(t, fmt.Sprintf("sleep 5 </dev/null >/dev/null 2>&1 &\necho $! > %q\nwhile [ ! -e %q ]; do sleep 0.02; done\nexit 0", childFile, release))
	second := admissionConsumer(t, "sleep 1")
	t.Cleanup(func() { _ = os.WriteFile(release, []byte("go"), 0600); time.Sleep(5200 * time.Millisecond) })
	run, adopted, err := admitConsumer(root, "fixture", first)
	if err != nil || adopted {
		t.Fatalf("first admission: adopted=%v err=%v", adopted, err)
	}
	scheduleOwnedConsumerCleanup(root, "fixture", run)
	if err := sharedTestWait(childFile); err != nil {
		t.Fatal(err)
	}
	childBytes, err := os.ReadFile(childFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(childBytes)))
	if err != nil || pid < 2 {
		t.Fatalf("invalid descendant identity: %q", childBytes)
	}
	if err := os.WriteFile(release, []byte("go"), 0600); err != nil {
		t.Fatal(err)
	}
	select {
	case <-run.done:
	case <-time.After(3 * time.Second):
		t.Fatal("first direct child did not exit")
	}
	if err := syscall.Kill(pid, 0); err != nil {
		t.Fatalf("fixture descendant not live: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Lstat(consumerPIDFilePath(root, "fixture")); os.IsNotExist(err) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	replacement, _, nextErr := admitConsumer(root, "fixture", second)
	if replacement != nil && replacement.done != nil {
		t.Cleanup(func() {
			select {
			case <-replacement.done:
			case <-time.After(3 * time.Second):
				t.Error("fixture replacement did not exit")
			}
		})
	}
	if nextErr == nil {
		t.Fatal("second consumer admitted while the first descendant was still running")
	}
}
