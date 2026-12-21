//go:build darwin || linux

package routeroutcome

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func openTest(t *testing.T) (*Store, string) {
	t.Helper()
	d := t.TempDir()
	if err := os.Chmod(d, 0700); err != nil {
		t.Fatal(err)
	}
	s, err := Open(d)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s, d
}

func TestFencedStatesAndGeneration(t *testing.T) {
	s, _ := openTest(t)
	if _, err := s.Read(); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("empty: %v", err)
	}
	a, err := s.Prepare("a", "")
	if err != nil || a.Sequence != 1 || a.State != Prepared {
		t.Fatalf("prepare: %+v %v", a, err)
	}
	if _, err = s.Transition("a", Prepared, Completed, nil); err == nil {
		t.Fatal("invented completion")
	}
	if _, err = s.Transition("a", Prepared, Running, nil); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Transition("a", Running, Unknown, nil); err != nil {
		t.Fatal(err)
	}
	got, err := s.Read()
	if err != nil || got.State != Unknown || got.ExitCode != nil {
		t.Fatalf("unknown: %+v %v", got, err)
	}
	code := 7
	if _, err = s.Transition("a", Unknown, Completed, &code); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Prepare("b", "a"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Transition("a", Completed, Unknown, nil); err == nil {
		t.Fatal("terminal transition accepted")
	}
	if _, err = s.Transition("a", Running, Completed, &code); !errors.Is(err, ErrStale) {
		t.Fatalf("stale write: %v", err)
	}
	if _, err = s.Prepare("c", "a"); !errors.Is(err, ErrStale) {
		t.Fatalf("stale prepare: %v", err)
	}
	if _, err = s.Prepare("a", "b"); !errors.Is(err, ErrGenerationUsed) {
		t.Fatalf("reused ID: %v", err)
	}
	got, err = s.Read()
	if err != nil || got.Generation != "b" || got.Sequence != 2 || got.State != Prepared {
		t.Fatalf("new generation: %+v %v", got, err)
	}
}

func TestPublicationFailures(t *testing.T) {
	for _, stage := range []string{"marker-sync", "marker-dir-sync", "write", "short-write", "receipt-sync", "rename", "rename-after", "publish-dir-sync"} {
		t.Run(stage, func(t *testing.T) {
			s, _ := openTest(t)
			if _, err := s.Prepare("a", ""); err != nil {
				t.Fatal(err)
			}
			originalSync, originalRename := s.syncFile, s.rename
			originalWrite := s.writeFile
			s.writeFile = func(f *os.File, b []byte) (int, error) {
				if stage == "write" {
					return 0, errors.New("injected write")
				}
				if stage == "short-write" {
					return 0, nil
				}
				return originalWrite(f, b)
			}
			count := 0
			s.syncFile = func(f *os.File) error {
				count++
				if (stage == "marker-sync" && count == 1) || (stage == "marker-dir-sync" && count == 2) || (stage == "receipt-sync" && count == 3) || (stage == "publish-dir-sync" && count == 4) {
					return errors.New("injected sync")
				}
				return originalSync(f)
			}
			s.rename = func(a int, b string, c int, d string) error {
				if stage == "rename" {
					return errors.New("injected rename")
				}
				if stage == "rename-after" {
					if err := originalRename(a, b, c, d); err != nil {
						return err
					}
					return errors.New("injected after rename")
				}
				return originalRename(a, b, c, d)
			}
			_, err := s.Prepare("b", "a")
			if err == nil {
				t.Fatal("expected failure")
			}
			uncertain := stage == "rename" || stage == "rename-after" || stage == "publish-dir-sync"
			if errors.Is(err, ErrUncertain) != uncertain {
				t.Fatalf("classification: %v", err)
			}
			s.syncFile, s.rename, s.writeFile = originalSync, originalRename, originalWrite
			got, err := s.Read()
			if err != nil {
				t.Fatal(err)
			}
			want := "a"
			if stage == "rename-after" || stage == "publish-dir-sync" {
				want = "b"
			}
			if got.Generation != want {
				t.Fatalf("got %+v want %s", got, want)
			}
			if _, err = s.Prepare("b", got.Generation); !errors.Is(err, ErrGenerationUsed) {
				t.Fatalf("failed attempt must burn ID: %v", err)
			}
		})
	}
}

func TestNoSymlinkFIFOOrOversizedRecord(t *testing.T) {
	for _, kind := range []string{"symlink", "fifo", "oversized"} {
		t.Run(kind, func(t *testing.T) {
			s, d := openTest(t)
			p := filepath.Join(d, "current.json")
			switch kind {
			case "symlink":
				if err := os.Symlink("/dev/null", p); err != nil {
					t.Fatal(err)
				}
			case "fifo":
				if err := unix.Mkfifo(p, 0600); err != nil {
					t.Fatal(err)
				}
			case "oversized":
				if err := os.WriteFile(p, make([]byte, 1025), 0600); err != nil {
					t.Fatal(err)
				}
			}
			done := make(chan error, 1)
			go func() { _, err := s.Read(); done <- err }()
			select {
			case err := <-done:
				if err == nil {
					t.Fatal("accepted unsafe entry")
				}
			case <-time.After(2 * time.Second):
				t.Fatal("blocked on unsafe entry")
			}
		})
	}
	t.Run("root symlink", func(t *testing.T) {
		d := t.TempDir()
		p := filepath.Join(t.TempDir(), "link")
		if err := os.Symlink(d, p); err != nil {
			t.Fatal(err)
		}
		if s, err := Open(p); err == nil {
			_ = s.Close()
			t.Fatal("accepted symlink")
		}
	})
}

func TestUnsafeLockDoesNotBlock(t *testing.T) {
	for _, kind := range []string{"fifo", "symlink"} {
		t.Run(kind, func(t *testing.T) {
			s, d := openTest(t)
			p := filepath.Join(d, ".lock")
			var err error
			if kind == "fifo" {
				err = unix.Mkfifo(p, 0600)
			} else {
				err = os.Symlink("/dev/null", p)
			}
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { _, err := s.Read(); done <- err }()
			select {
			case err := <-done:
				if err == nil {
					t.Fatal("accepted unsafe lock")
				}
			case <-time.After(2 * time.Second):
				t.Fatal("blocked on lock entry")
			}
		})
	}
}

func TestIndependentProcessWriters(t *testing.T) {
	if os.Getenv("OUTCOME_CHILD") == "1" {
		s, err := Open(os.Getenv("OUTCOME_DIR"))
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		_, err = s.Prepare(os.Getenv("OUTCOME_ID"), "base")
		if err == nil {
			fmt.Print("WIN")
			return
		}
		if errors.Is(err, ErrStale) {
			fmt.Print("STALE")
			return
		}
		t.Fatal(err)
	}
	s, d := openTest(t)
	if _, err := s.Prepare("base", ""); err != nil {
		t.Fatal(err)
	}
	const n = 8
	results := make([]string, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			cmd := exec.Command(os.Args[0], "-test.run=^TestIndependentProcessWriters$")
			cmd.Env = append(os.Environ(), "OUTCOME_CHILD=1", "OUTCOME_DIR="+d, fmt.Sprintf("OUTCOME_ID=child%d", i))
			b, err := cmd.CombinedOutput()
			results[i] = string(b)
			errs[i] = err
		}(i)
	}
	wg.Wait()
	wins, stale := 0, 0
	for i := range results {
		if errs[i] != nil {
			t.Fatalf("child %d: %v %s", i, errs[i], results[i])
		}
		if len(results[i]) >= 3 && results[i][:3] == "WIN" {
			wins++
		} else if len(results[i]) >= 5 && results[i][:5] == "STALE" {
			stale++
		} else {
			t.Fatalf("unexpected %q", results[i])
		}
	}
	if wins != 1 || stale != n-1 {
		t.Fatalf("wins=%d stale=%d", wins, stale)
	}
	r, err := s.Read()
	if err != nil || r.Sequence != 2 {
		t.Fatalf("final: %+v %v", r, err)
	}
}
