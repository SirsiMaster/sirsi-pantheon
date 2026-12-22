//go:build darwin || linux

package routerstore

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func frontierFixture(t *testing.T) string {
	t.Helper()
	p, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, 0700); err != nil {
		t.Fatal(err)
	}
	return p
}
func frontierRecord() spoolFrontierRecord {
	return spoolFrontierRecord{1, "request-1", strings.Repeat("a", 64), strings.Repeat("b", 64)}
}
func frontierLock(t *testing.T, p string) *spoolFrontierStore {
	t.Helper()
	s, err := lockSpoolFrontier(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestFrontierRoundTripAndAudit(t *testing.T) {
	p := frontierFixture(t)
	s := frontierLock(t, p)
	r := frontierRecord()
	if _, err := s.Load(); !errors.Is(err, errFrontierAbsent) {
		t.Fatalf("absence: %v", err)
	}
	if err := s.Begin(r); err != nil {
		t.Fatal(err)
	}
	if err := s.Begin(r); !errors.Is(err, errFrontierOccupied) {
		t.Fatalf("occupied: %v", err)
	}
	if got, err := s.Load(); err != nil || got != r {
		t.Fatalf("load: %+v %v", got, err)
	}
	if err := s.Resolve(r, "unknown", "parked in failed custody"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Load(); !errors.Is(err, errFrontierAbsent) {
		t.Fatalf("cleanup: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(p, frontierAuditName(r)))
	if err != nil {
		t.Fatal(err)
	}
	var a spoolFrontierResolution
	if err := json.Unmarshal(b, &a); err != nil || a.Original != r || a.Outcome != "unknown" {
		t.Fatalf("audit: %+v %v", a, err)
	}
	if err := s.Begin(r); !errors.Is(err, errFrontierOccupied) {
		t.Fatalf("reused attempt: %v", err)
	}
	r.Attempt = strings.Repeat("c", 64)
	if err := s.Begin(r); err != nil {
		t.Fatal(err)
	}
	if err := s.Resolve(r, "never-reached", "transport proof"); err != nil {
		t.Fatal(err)
	}
}

func TestFrontierBadFilesAndSymlinks(t *testing.T) {
	for _, data := range []string{"", `{}`, `{"version":1,"version":1}`, strings.Repeat("x", frontierLimit+1)} {
		t.Run("bad-"+string(rune(len(data)+65)), func(t *testing.T) {
			p := frontierFixture(t)
			if err := os.WriteFile(filepath.Join(p, frontierName), []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
			s := frontierLock(t, p)
			if _, err := s.Load(); !errors.Is(err, errFrontierInvalid) {
				t.Fatalf("bad record: %v", err)
			}
			if err := s.Begin(frontierRecord()); !errors.Is(err, errFrontierOccupied) {
				t.Fatalf("replaced: %v", err)
			}
		})
	}
	p := frontierFixture(t)
	target := filepath.Join(p, "other")
	if err := os.WriteFile(target, []byte("safe"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(p, frontierName)); err != nil {
		t.Fatal(err)
	}
	s := frontierLock(t, p)
	if _, err := s.Load(); err == nil || errors.Is(err, errFrontierAbsent) {
		t.Fatalf("symlink read: %v", err)
	}
	if err := s.Begin(frontierRecord()); !errors.Is(err, errFrontierOccupied) {
		t.Fatalf("symlink create: %v", err)
	}
	if b, _ := os.ReadFile(target); string(b) != "safe" {
		t.Fatal("target changed")
	}
	alias := filepath.Join(filepath.Dir(p), filepath.Base(p)+"-alias")
	if err := os.Symlink(p, alias); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(alias) })
	if x, err := lockSpoolFrontier(context.Background(), alias); err == nil {
		_ = x.Close()
		t.Fatal("accepted symlink directory")
	}
}

func TestFrontierPermissionAndIOFailures(t *testing.T) {
	p := frontierFixture(t)
	s := frontierLock(t, p)
	r := frontierRecord()
	s.sync = func(int) error { return unix.EIO }
	if err := s.Begin(r); !errors.Is(err, unix.EIO) {
		t.Fatalf("file sync: %v", err)
	}
	if _, err := s.Load(); err != nil {
		t.Fatalf("record retained: %v", err)
	}
	s.sync = unix.Fsync
	s.read = func(int, []byte) (int, error) { return 0, unix.EACCES }
	if _, err := s.Load(); !errors.Is(err, unix.EACCES) {
		t.Fatalf("read: %v", err)
	}
	s.read = unix.Read
	if err := os.Chmod(filepath.Join(p, frontierName), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Load(); !errors.Is(err, errFrontierInvalid) {
		t.Fatalf("mode: %v", err)
	}
	if err := os.Chmod(filepath.Join(p, frontierName), 0600); err != nil {
		t.Fatal(err)
	}
	calls := 0
	s.sync = func(fd int) error {
		calls++
		if calls == 2 {
			return unix.EIO
		}
		return unix.Fsync(fd)
	}
	if err := s.Resolve(r, "unknown", "parked"); !errors.Is(err, unix.EIO) {
		t.Fatalf("audit dir sync: %v", err)
	}
	if _, err := s.Load(); err != nil {
		t.Fatalf("frontier lost: %v", err)
	}
	s.sync = unix.Fsync
	if err := s.Resolve(r, "unknown", "parked"); err != nil {
		t.Fatalf("recover audit: %v", err)
	}
	if err := os.Chmod(p, 0755); err != nil {
		t.Fatal(err)
	}
	if x, err := lockSpoolFrontier(context.Background(), p); err == nil {
		_ = x.Close()
		t.Fatal("accepted nonprivate directory")
	}
}

func TestFrontierCompetingProcessesAndCrash(t *testing.T) {
	if p := os.Getenv("FRONTIER_CHILD_DIR"); p != "" {
		if os.Getenv("FRONTIER_CHILD_LOCK_ONLY") == "1" {
			ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
			defer cancel()
			s, err := lockSpoolFrontier(ctx, p)
			if s != nil {
				_ = s.Close()
			}
			if errors.Is(err, context.DeadlineExceeded) {
				os.Exit(0)
			}
			os.Exit(4)
		}
		s, err := lockSpoolFrontier(context.Background(), p)
		if err != nil {
			os.Exit(2)
		}
		if err = s.Begin(frontierRecord()); err != nil {
			_ = s.Close()
			os.Exit(3)
		}
		os.Exit(0) // abrupt exit while holding flock, leaving durable frontier
	}
	p := frontierFixture(t)
	cmd := exec.Command(os.Args[0], "-test.run=^TestFrontierCompetingProcessesAndCrash$")
	cmd.Env = append(os.Environ(), "FRONTIER_CHILD_DIR="+p)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("child: %v %s", err, out)
	}
	s := frontierLock(t, p)
	if got, err := s.Load(); err != nil || got != frontierRecord() {
		t.Fatalf("crash recovery: %+v %v", got, err)
	}
	blocked := exec.Command(os.Args[0], "-test.run=^TestFrontierCompetingProcessesAndCrash$")
	blocked.Env = append(os.Environ(), "FRONTIER_CHILD_DIR="+p, "FRONTIER_CHILD_LOCK_ONLY=1")
	if out, err := blocked.CombinedOutput(); err != nil {
		t.Fatalf("cross-process lock: %v %s", err, out)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()
	if other, err := lockSpoolFrontier(ctx, p); !errors.Is(err, context.DeadlineExceeded) {
		if other != nil {
			_ = other.Close()
		}
		t.Fatalf("lock: %v", err)
	}
}

func TestFrontierResolutionFailuresRemainConservative(t *testing.T) {
	p := frontierFixture(t)
	s := frontierLock(t, p)
	r := frontierRecord()
	if err := s.Begin(r); err != nil {
		t.Fatal(err)
	}
	bad := r
	bad.Digest = strings.Repeat("d", 64)
	if err := s.Resolve(bad, "delivered", "receipt"); !errors.Is(err, errFrontierInvalid) {
		t.Fatalf("mismatch: %v", err)
	}
	name := filepath.Join(p, frontierAuditName(r))
	if err := os.WriteFile(name, []byte("partial"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := s.Resolve(r, "delivered", "receipt"); !errors.Is(err, errFrontierInvalid) {
		t.Fatalf("partial audit: %v", err)
	}
	if _, err := s.Load(); err != nil {
		t.Fatalf("frontier lost: %v", err)
	}
}

func TestFrontierDirectorySyncFailureAfterRemoval(t *testing.T) {
	p := frontierFixture(t)
	s := frontierLock(t, p)
	r := frontierRecord()
	if err := s.Begin(r); err != nil {
		t.Fatal(err)
	}
	count := 0
	s.sync = func(fd int) error {
		count++
		if count == 3 {
			return unix.EIO
		}
		return unix.Fsync(fd)
	}
	if err := s.Resolve(r, "delivered", "receipt"); !errors.Is(err, unix.EIO) {
		t.Fatalf("cleanup sync: %v", err)
	}
	if _, err := os.Stat(filepath.Join(p, frontierAuditName(r))); err != nil {
		t.Fatalf("audit missing: %v", err)
	}
	if _, err := s.Load(); !errors.Is(err, errFrontierAbsent) {
		t.Fatalf("expected removed in this process: %v", err)
	}
}

func TestFrontierConcurrentAttempts(t *testing.T) {
	p := frontierFixture(t)
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s, e := lockSpoolFrontier(context.Background(), p)
			if e == nil {
				e = s.Begin(frontierRecord())
				_ = s.Close()
			}
			results <- e
		}()
	}
	wg.Wait()
	close(results)
	var ok, occupied int
	for e := range results {
		if e == nil {
			ok++
		} else if errors.Is(e, errFrontierOccupied) {
			occupied++
		} else {
			t.Fatal(e)
		}
	}
	if ok != 1 || occupied != 1 {
		t.Fatalf("success %d occupied %d", ok, occupied)
	}
}

func TestFrontierSharedAndExclusive(t *testing.T) {
	p := frontierFixture(t)
	a, err := lockSpoolFrontierShared(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b, err := lockSpoolFrontierShared(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if _, err := a.Load(); !errors.Is(err, errFrontierAbsent) {
		t.Fatalf("shared load: %v", err)
	}
	if err := a.Begin(frontierRecord()); !errors.Is(err, errFrontierExclusive) {
		t.Fatalf("shared begin: %v", err)
	}
	if err := b.Resolve(frontierRecord(), "unknown", "parked"); !errors.Is(err, errFrontierExclusive) {
		t.Fatalf("shared resolve: %v", err)
	}
	blocked := exec.Command(os.Args[0], "-test.run=^TestFrontierCompetingProcessesAndCrash$")
	blocked.Env = append(os.Environ(), "FRONTIER_CHILD_DIR="+p, "FRONTIER_CHILD_LOCK_ONLY=1")
	if out, err := blocked.CombinedOutput(); err != nil {
		t.Fatalf("exclusive did not wait for shared: %v %s", err, out)
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := lockSpoolFrontier(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()
	other, err := lockSpoolFrontierShared(ctx, p)
	if other != nil {
		_ = other.Close()
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("shared did not wait for exclusive: %v", err)
	}
}
