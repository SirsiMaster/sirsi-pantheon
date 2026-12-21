package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTailBoundaries(t *testing.T) {
	var tbuf tail
	for _, s := range []string{strings.Repeat("a", 900), strings.Repeat("b", 300), strings.Repeat("c", 1200), "end"} {
		if n, err := tbuf.Write([]byte(s)); n != len(s) || err != nil {
			t.Fatalf("write: %d %v", n, err)
		}
	}
	if got, want := string(tbuf.data), strings.Repeat("c", tailLimit-3)+"end"; got != want {
		t.Fatalf("incorrect tail: len=%d", len(got))
	}
}

func TestControllerDeathLeavesSupervisorToReapWorker(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "fixture")
	build := exec.Command("go", "build", "-o", binary, ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v: %s", err, out)
	}
	controller := exec.Command(binary, "controller", dir)
	if err := controller.Start(); err != nil {
		t.Fatal(err)
	}
	// Release the fixture on failure; never signal unrelated processes.
	t.Cleanup(func() {
		_ = os.WriteFile(filepath.Join(dir, "worker-release"), []byte("cleanup"), 0600)
		_ = controller.Process.Kill()
	})
	if err := waitFile(filepath.Join(dir, "controller-ready")); err != nil {
		t.Fatal(err)
	}
	var worker struct {
		PID       int
		ParentPID int
	}
	ready, err := os.ReadFile(filepath.Join(dir, "worker-ready"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(ready, &worker); err != nil {
		t.Fatal(err)
	}
	if worker.ParentPID == controller.Process.Pid || worker.ParentPID <= 1 {
		t.Fatalf("worker parent=%d controller=%d", worker.ParentPID, controller.Process.Pid)
	}
	if err := controller.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := controller.Wait(); err == nil {
		t.Fatal("killed controller reported success")
	}
	if err := os.WriteFile(filepath.Join(dir, "worker-release"), []byte("go"), 0600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "result.json")
	if err := waitFile(path); err != nil {
		t.Fatal(err)
	}
	var got result
	deadline := time.Now().Add(5 * time.Second)
	for {
		data, err := os.ReadFile(path)
		if err == nil && json.Unmarshal(data, &got) == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("result incomplete: %v %q", err, data)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got.SupervisorPID != worker.ParentPID || got.WorkerPID != worker.PID {
		t.Fatalf("parentage/result mismatch: %+v ready=%+v", got, worker)
	}
	if got.ExitCode != 7 || len(got.Tail) != tailLimit || !strings.HasSuffix(got.Tail, "-tail-marker\n") {
		t.Fatalf("bad result: exit=%d tail length=%d", got.ExitCode, len(got.Tail))
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("result mode %o", info.Mode().Perm())
	}
}
