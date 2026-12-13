//go:build unix

package router

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A controller dying after Start but before marker publication must not permit
// a second worker. The child runs in an isolated fixture and exits on release
// or after a bounded timeout. The helper pauses at the real identity probe,
// which admitConsumer calls after starting the worker and before publishing.
func TestConsumerCrashBeforeMarkerPublication(t *testing.T) {
	if root := os.Getenv("SPAWN_CRASH_FIXTURE"); root != "" {
		setPIDStartFn(func(int) string {
			if err := os.WriteFile(filepath.Join(root, "probe-entered"), []byte("ready"), 0600); err != nil {
				panic(err)
			}
			select {}
		})
		_, _, _ = admitConsumer(root, "fixture", &ResolvedConsumer{Argv: []string{filepath.Join(root, "consumer.sh")}, Cwd: root})
		return
	}
	root := t.TempDir()
	started := filepath.Join(root, "started")
	finished := filepath.Join(root, "finished")
	release := filepath.Join(root, "release")
	body := "#!/bin/sh\ntrap 'echo done >> \"" + finished + "\"' 0\necho \"$$\" >> \"" + started + "\"\nn=0\nwhile [ $n -lt 160 ] && [ ! -e \"" + release + "\" ]; do sleep 0.05; n=$((n+1)); done\n"
	if err := os.WriteFile(filepath.Join(root, "consumer.sh"), []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	var replacement *consumerRun
	helper := exec.Command(os.Args[0], "-test.run=^TestConsumerCrashBeforeMarkerPublication$")
	helper.Env = append(os.Environ(), "SPAWN_CRASH_FIXTURE="+root)
	if err := helper.Start(); err != nil {
		t.Fatal(err)
	}
	helperWaited := false
	t.Cleanup(func() {
		if !helperWaited {
			_ = helper.Process.Kill()
			_ = helper.Wait()
		}
		_ = os.WriteFile(release, []byte("release"), 0600)
		if replacement != nil && replacement.done != nil {
			select {
			case <-replacement.done:
			case <-time.After(5 * time.Second):
				t.Error("replacement fixture worker did not exit")
			}
		}
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			s, _ := os.ReadFile(started)
			f, _ := os.ReadFile(finished)
			if len(strings.Fields(string(s))) > 0 && len(strings.Fields(string(f))) >= len(strings.Fields(string(s))) {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Error("fixture workers did not all finish")
	})
	for _, path := range []string{filepath.Join(root, "probe-entered"), started} {
		if err := sharedTestWait(path); err != nil {
			t.Fatal(err)
		}
	}
	if err := helper.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = helper.Wait()
	helperWaited = true
	var err error
	replacement, _, err = admitConsumer(root, "fixture", &ResolvedConsumer{Argv: []string{filepath.Join(root, "consumer.sh")}, Cwd: root})
	if !errors.Is(err, ErrConsumerSpawnUncertain) {
		t.Fatalf("replacement must report unknown spawn outcome, got %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		data, _ := os.ReadFile(started)
		if n := len(strings.Fields(string(data))); n > 1 {
			t.Fatalf("controller crash before marker publication admitted %d workers", n)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestConsumerFailedStartClearsSpawnIntent(t *testing.T) {
	root := t.TempDir()
	_, _, err := admitConsumer(root, "fixture", &ResolvedConsumer{Argv: []string{"true"}, Cwd: filepath.Join(root, "missing-directory")})
	if err == nil {
		t.Fatal("expected start failure")
	}
	if _, err := os.Lstat(consumerSpawnIntentPath(root, "fixture")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("known failed start left a spawn intent: %v", err)
	}
	if _, err := adoptRunningConsumer(root, "fixture"); err != nil {
		t.Fatalf("known failed start blocked subsequent admission: %v", err)
	}
}
