//go:build unix

package routerstore

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Owned fixtures only: a temp "installed executable" stands in for the binary,
// the interval is milliseconds, and no process or service is ever signalled.

const refreshTick = 15 * time.Millisecond

func writeExe(t *testing.T, path, body string, mode os.FileMode) {
	t.Helper()
	tmp := path + ".new"
	if err := os.WriteFile(tmp, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(tmp, mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, path); err != nil { // installer-style atomic replace
		t.Fatal(err)
	}
}

type refreshRun struct {
	done   chan error
	cancel context.CancelFunc
}

func startRefreshing(t *testing.T, rl *Relay, exe string, drain time.Duration) *refreshRun {
	t.Helper()
	rl.maintenanceStartup = func(context.Context) (io.Closer, error) { return newDrainTestCloser(), nil }
	ctx, cancel := context.WithCancel(context.Background())
	r := &refreshRun{done: make(chan error, 1), cancel: cancel}
	go func() { r.done <- rl.ServeRefreshing(ctx, exe, refreshTick, drain) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-r.done:
		case <-time.After(3 * time.Second):
			t.Error("relay fixture did not exit")
		}
	})
	return r
}

// stillServing asserts the relay has not returned for a few intervals.
func (r *refreshRun) stillServing(t *testing.T, why string) {
	t.Helper()
	select {
	case err := <-r.done:
		r.done <- err
		t.Fatalf("%s: relay returned %v", why, err)
	case <-time.After(20 * refreshTick):
	}
}

func TestRelayRefreshReplacedExecutableDrainsAndExits(t *testing.T) {
	rl, spool, entered, release := newHeldDrainRelay(t, false)
	exe := filepath.Join(t.TempDir(), "sirsi")
	writeExe(t, exe, "v1", 0o755)
	r := startRefreshing(t, rl, exe, 5*time.Second)
	awaitDrainEntry(t, entered) // a request is admitted and held in flight
	writeExe(t, exe, "version-two", 0o755)

	select {
	case err := <-r.done:
		t.Fatalf("exited with an admitted request still in flight: %v", err)
	case <-time.After(20 * refreshTick):
	}
	// The held request must not have been cancelled or replayed.
	if _, err := os.Stat(filepath.Join(spool, "lane", "inflight", "held.json")); err != nil {
		t.Fatalf("in-flight custody lost during drain: %v", err)
	}
	release()
	select {
	case err := <-r.done:
		r.done <- err // for the cleanup wait
		if !errors.Is(err, ErrRelayImageReplaced) {
			t.Fatalf("want ErrRelayImageReplaced, got %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("replaced executable never drained and exited")
	}
	if _, err := os.Stat(filepath.Join(spool, "lane", "res", "held.json")); err != nil {
		t.Fatalf("response was not published before exit: %v", err)
	}
	if files, _ := filepath.Glob(filepath.Join(spool, "lane", "inflight", "*.json")); len(files) != 0 {
		t.Fatalf("in-flight custody left behind: %v", files)
	}
}

// The restarted process records the NEW file as its start identity, so the same
// file never triggers again: no restart loop.
func TestRelayRefreshNewImageDoesNotRestartAgain(t *testing.T) {
	rl, _, _, release := newHeldDrainRelay(t, false)
	release() // nothing held: the fixture request settles at once
	exe := filepath.Join(t.TempDir(), "sirsi")
	writeExe(t, exe, "v2-already-installed", 0o755)
	r := startRefreshing(t, rl, exe, time.Second)
	r.stillServing(t, "unchanged executable")
}

func TestRelayRefreshIgnoresUnsafeOrUnstableFiles(t *testing.T) {
	cases := map[string]func(t *testing.T, exe string){
		"missing": func(t *testing.T, exe string) {
			if err := os.Remove(exe); err != nil {
				t.Fatal(err)
			}
		},
		"group-writable": func(t *testing.T, exe string) { writeExe(t, exe, "new-bytes", 0o775) },
		"world-writable": func(t *testing.T, exe string) { writeExe(t, exe, "new-bytes", 0o757) },
		"not-executable": func(t *testing.T, exe string) { writeExe(t, exe, "new-bytes", 0o644) },
		"directory": func(t *testing.T, exe string) {
			if err := os.Remove(exe); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(exe, 0o755); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			rl, _, _, release := newHeldDrainRelay(t, false)
			release() // nothing held: the fixture request settles at once
			exe := filepath.Join(t.TempDir(), "sirsi")
			writeExe(t, exe, "v1", 0o755)
			r := startRefreshing(t, rl, exe, time.Second)
			mutate(t, exe)
			r.stillServing(t, name)
		})
	}
}

func TestRelayRefreshHalfWrittenInstallDoesNotTrigger(t *testing.T) {
	rl, _, _, release := newHeldDrainRelay(t, false)
	release() // nothing held: the fixture request settles at once
	exe := filepath.Join(t.TempDir(), "sirsi")
	writeExe(t, exe, "v1", 0o755)
	r := startRefreshing(t, rl, exe, time.Second)
	// An in-place write that keeps changing size faster than the interval.
	stop := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		body := "x"
		for {
			select {
			case <-stop:
				return
			default:
			}
			body += "x"
			_ = os.WriteFile(exe, []byte(body), 0o755)
			time.Sleep(refreshTick / 5)
		}
	}()
	defer func() { close(stop); <-finished }()
	r.stillServing(t, "file still being written")
}

func TestRelayRefreshKillSwitch(t *testing.T) {
	t.Setenv(RelayRefreshEnv, "0")
	rl, _, _, release := newHeldDrainRelay(t, false)
	release() // nothing held: the fixture request settles at once
	exe := filepath.Join(t.TempDir(), "sirsi")
	writeExe(t, exe, "v1", 0o755)
	r := startRefreshing(t, rl, exe, time.Second)
	writeExe(t, exe, "version-two", 0o755)
	r.stillServing(t, "kill switch set")
}

func TestRelayRefreshDrainTimeoutKeepsServing(t *testing.T) {
	rl, spool, entered, release := newHeldDrainRelay(t, false)
	exe := filepath.Join(t.TempDir(), "sirsi")
	writeExe(t, exe, "v1", 0o755)
	r := startRefreshing(t, rl, exe, 30*time.Millisecond) // held request outlives the bound
	awaitDrainEntry(t, entered)
	writeExe(t, exe, "version-two", 0o755)
	r.stillServing(t, "drain bound exceeded")
	if _, err := os.Stat(filepath.Join(spool, "lane", "inflight", "held.json")); err != nil {
		t.Fatalf("refused drain lost the in-flight request: %v", err)
	}
	// Between retries admission is open again (a retry holds it closed only
	// while it waits); sample until we see it open.
	open := false
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end) && !open; time.Sleep(time.Millisecond) {
		if open = rl.beginDuty(); open {
			rl.endDuty()
		}
	}
	if !open {
		t.Fatal("refused drain left admission closed")
	}
	// Once the request settles, the retry succeeds and the relay exits cleanly.
	release()
	select {
	case err := <-r.done:
		r.done <- err
		if !errors.Is(err, ErrRelayImageReplaced) {
			t.Fatalf("retry after settlement: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("retry after the drain refusal never refreshed")
	}
}

// A drain already prepared by the root maintenance endpoint is not ours to
// undo: refuse, keep serving, and leave that pause in place.
func TestRelayRefreshYieldsToRootDrainInProgress(t *testing.T) {
	rl, _, _, release := newHeldDrainRelay(t, false)
	release() // nothing held: the fixture request settles at once
	exe := filepath.Join(t.TempDir(), "sirsi")
	writeExe(t, exe, "v1", 0o755)
	r := startRefreshing(t, rl, exe, time.Second)
	bounded, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	// Wait for the held request to settle so the root-style drain succeeds.
	deadline := time.Now().Add(3 * time.Second)
	for rl.prepareDrain(bounded) != nil {
		if time.Now().After(deadline) {
			t.Fatal("could not establish a root-style drain")
		}
		time.Sleep(refreshTick)
	}
	writeExe(t, exe, "version-two", 0o755)
	r.stillServing(t, "root refresh holds the drain")
	if rl.beginDuty() {
		rl.endDuty()
		t.Fatal("self-refresh reopened a drain it did not prepare")
	}
	rl.resumeAfterDrain()
}
