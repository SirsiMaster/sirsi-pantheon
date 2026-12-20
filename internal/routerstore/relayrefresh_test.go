//go:build unix

package routerstore

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Owned fixtures only: a temp "installed executable" stands in for the binary,
// the interval is milliseconds, and no process or service is ever signaled.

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
	// The held request must not have been canceled or replayed.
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
	// Deterministic writer: the stat seam reports a different size on every check
	// (the first call is the start identity and is real), so no clock is raced.
	var calls, steady atomic.Int64
	rl.imageStatFn = func(p string) (relayImage, bool, bool) {
		img, regular, trusted := relayImageStat(p)
		if n := calls.Add(1); n > 1 && steady.Load() == 0 {
			img.size += n
		} else if n > 1 {
			img.size += 1 << 20
		}
		return img, regular, trusted
	}
	r := startRefreshing(t, rl, exe, time.Second)
	for end := time.Now().Add(10 * time.Second); calls.Load() < 20; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("watch never ran its checks")
		}
	}
	r.stillServing(t, "file still being written")
	// Same fixture, size held steady: it must now drain and exit.
	steady.Store(1)
	select {
	case err := <-r.done:
		r.done <- err // for the cleanup wait
		if !errors.Is(err, ErrRelayImageReplaced) {
			t.Fatalf("want ErrRelayImageReplaced once stable, got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("stable replaced file never drained and exited")
	}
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

// countRefusals is a slog handler counting the "refresh drain refused" records.
type countRefusals struct{ n atomic.Int32 }

func (*countRefusals) Enabled(context.Context, slog.Level) bool { return true }
func (c *countRefusals) Handle(_ context.Context, r slog.Record) error {
	if strings.Contains(r.Message, "refresh drain refused") {
		c.n.Add(1)
	}
	return nil
}
func (c *countRefusals) WithAttrs([]slog.Attr) slog.Handler { return c }
func (c *countRefusals) WithGroup(string) slog.Handler      { return c }

func TestRelayRefreshDrainTimeoutKeepsServing(t *testing.T) {
	rl, spool, entered, release := newHeldDrainRelay(t, false)
	exe := filepath.Join(t.TempDir(), "sirsi")
	writeExe(t, exe, "v1", 0o755)
	refusals := &countRefusals{}
	rl.Log = slog.New(refusals)
	// Held request outlives the 30 ms bound; the backoff is 10 checks = 150 ms.
	r := startRefreshing(t, rl, exe, 30*time.Millisecond)
	awaitDrainEntry(t, entered)
	writeExe(t, exe, "version-two", 0o755)
	for end := time.Now().Add(3 * time.Second); refusals.n.Load() == 0; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("drain was never attempted")
		}
	}
	// Backoff window (150 ms; sample 100 ms of it): no second attempt, and
	// admission stays open on every sample, not just between retries.
	for end := time.Now().Add(100 * time.Millisecond); time.Now().Before(end); time.Sleep(time.Millisecond) {
		if !rl.beginDuty() {
			t.Fatal("admission closed during the backoff window")
		}
		rl.endDuty()
	}
	if n := refusals.n.Load(); n != 1 {
		t.Fatalf("%d drain attempts during the backoff window, want 1", n)
	}
	select {
	case err := <-r.done:
		t.Fatalf("relay exited during backoff: %v", err)
	default:
	}
	if _, err := os.Stat(filepath.Join(spool, "lane", "inflight", "held.json")); err != nil {
		t.Fatalf("refused drain lost the in-flight request: %v", err)
	}
	// Once the request settles and the backoff elapses, the retry succeeds and
	// the relay exits cleanly.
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
