//go:build darwin

package jackal

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"
)

func TestAtomicScanWritePreservesPreviousOnFailure(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "latest-scan.json")
	if err := os.WriteFile(path, []byte("previous"), 0600); err != nil {
		t.Fatal(err)
	}
	injected := errors.New("injected disk failure")
	err := writeScanAtomically(path, []byte("replacement"), func(f *os.File, b []byte) error {
		if _, err := f.Write(b[:3]); err != nil {
			return err
		}
		return injected
	})
	if !errors.Is(err, injected) {
		t.Fatalf("got %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "previous" {
		t.Fatalf("previous scan changed: %q", got)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("temporary files remain: %v", entries)
	}
}

func TestPersistReplacesScan(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if err := Persist(&ScanResult{RulesRan: 1}, 0); err != nil {
		t.Fatal(err)
	}
	if err := Persist(&ScanResult{RulesRan: 2}, 0); err != nil {
		t.Fatal(err)
	}
	scan, err := LoadLatest()
	if err != nil {
		t.Fatal(err)
	}
	if scan.RulesRan != 2 {
		t.Fatalf("rules ran = %d", scan.RulesRan)
	}
}

// The menu bar watches the directory for Create or Write on the final name.
func TestPersistNotifiesDirectoryWatcher(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if err := Persist(&ScanResult{RulesRan: 1}, 0); err != nil {
		t.Fatal(err)
	}
	for i := 2; i <= 3; i++ {
		w, err := fsnotify.NewWatcher()
		if err != nil {
			t.Fatal(err)
		}
		if err := w.Add(FindingsDir()); err != nil {
			t.Fatal(err)
		}
		if err := Persist(&ScanResult{RulesRan: i}, 0); err != nil {
			t.Fatal(err)
		}
		timeout := time.After(3 * time.Second)
	wait:
		for {
			select {
			case event, ok := <-w.Events:
				if !ok {
					t.Fatal("watcher closed")
				}
				name := filepath.Clean(event.Name)
				if (name == filepath.Clean(LatestScanPath()) || (filepath.Dir(name) == filepath.Clean(FindingsDir()) && strings.HasPrefix(filepath.Base(name), ".latest-scan-"))) && event.Op&(fsnotify.Create|fsnotify.Write|fsnotify.Remove|fsnotify.Rename) != 0 {
					break wait
				}
			case err := <-w.Errors:
				t.Fatalf("watcher: %v", err)
			case <-timeout:
				t.Fatal("no scan change event")
			}
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		got, err := LoadLatest()
		if err != nil {
			t.Fatal(err)
		}
		if got.RulesRan != i {
			t.Fatalf("rules ran = %d, want %d", got.RulesRan, i)
		}
	}
}

func TestPersistPreservesPermissionsAndRejectsSymlink(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, mode := range []os.FileMode{0600, 0640, 0644} {
		if err := Persist(&ScanResult{}, 0); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(LatestScanPath(), mode); err != nil {
			t.Fatal(err)
		}
		if err := Persist(&ScanResult{}, 0); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(LatestScanPath())
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != mode {
			t.Fatalf("mode got %o want %o", info.Mode().Perm(), mode)
		}
	}
	target := filepath.Join(t.TempDir(), "target")
	if err := os.WriteFile(target, []byte("prior"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(LatestScanPath()); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, LatestScanPath()); err != nil {
		t.Fatal(err)
	}
	if err := Persist(&ScanResult{}, 0); err == nil {
		t.Fatal("accepted symlink target")
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "prior" {
		t.Fatalf("target changed: %q", got)
	}
}

func TestPublishedScanReportsCleanupFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "latest-scan.json")
	if err := os.WriteFile(path, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	injected := errors.New("cleanup failure")
	err := writeScanAtomicallyWithCleanup(path, []byte("new"), func(f *os.File, b []byte) error { _, e := f.Write(b); return e }, func(name, dir string) error {
		if e := cleanupScanStage(name, dir); e != nil {
			return e
		}
		return injected
	})
	if !errors.Is(err, injected) || !strings.Contains(err.Error(), "scan was saved") {
		t.Fatalf("error = %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "new" {
		t.Fatalf("saved = %q", got)
	}
}
