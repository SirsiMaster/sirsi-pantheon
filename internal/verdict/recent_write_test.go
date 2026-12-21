//go:build darwin || linux

package verdict

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestRecentWriteDeepFixture(t *testing.T) {
	root := canonicalTemp(t)
	deep := filepath.Join(root, "one", "two", "three")
	if err := os.MkdirAll(deep, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(deep, "recent")
	if err := os.WriteFile(file, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-72 * time.Hour)
	for _, p := range []string{root, filepath.Join(root, "one"), filepath.Join(root, "one", "two"), deep} {
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}
	p := fakeProbe()
	p.Now = time.Now
	p.NewestWrite = newestWrite
	p.Resolve = func(path string) (string, error) { return path, nil }
	v := Weigh(root, authorized(root), p, false)
	if v.Action != NoGo || !strings.Contains(v.Reason, "written in the last 24 hours") {
		t.Fatalf("deep recent write returned %s: %s", v.Action, v.Reason)
	}
	if err := os.Chtimes(file, old, old); err != nil {
		t.Fatal(err)
	}
	newest, err := newestWrite(root)
	if err != nil || newest.After(old.Add(time.Second)) {
		t.Fatalf("old tree: %v, %v", newest, err)
	}
}

func TestRecentWriteIncompleteFails(t *testing.T) {
	root := canonicalTemp(t)
	if err := os.WriteFile(filepath.Join(root, "child"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name    string
		hooks   scanHooks
		max     int
		timeout time.Duration
		want    error
	}{
		{"stat denied", scanHooks{statAt: func(int, string, *unix.Stat_t, int) error { return os.ErrPermission }}, 10, time.Second, os.ErrPermission},
		{"open denied", scanHooks{openAt: func(int, string, int, uint32) (int, error) { return -1, os.ErrPermission }}, 10, time.Second, os.ErrPermission},
		{"read denied", scanHooks{readDir: func(*os.File, int) ([]os.DirEntry, error) { return nil, os.ErrPermission }}, 10, time.Second, os.ErrPermission},
		{"read stalled", scanHooks{readDir: func(*os.File, int) ([]os.DirEntry, error) { return nil, nil }}, 10, time.Second, nil},
		{"partial read", scanHooks{readDir: func(f *os.File, n int) ([]os.DirEntry, error) { e, _ := f.ReadDir(n); return e, os.ErrPermission }}, 10, time.Second, os.ErrPermission},
		{"entry limit", scanHooks{}, 1, time.Second, nil},
		{"timeout", scanHooks{now: func() func() time.Time { n := 0; return func() time.Time { n++; return time.Unix(int64(n), 0) } }()}, 10, time.Second, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := scanRecent(root, tt.max, 64, tt.timeout, tt.hooks)
			if err == nil || tt.want != nil && !errors.Is(err, tt.want) {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
	if _, err := scanRecent(root, 2, 64, time.Second, scanHooks{}); err != nil {
		t.Fatalf("exact entry limit: %v", err)
	}
	if _, err := scanRecent(root, 10, 1, time.Second, scanHooks{}); err == nil {
		t.Fatal("descriptor limit accepted")
	}
}
func canonicalTemp(t *testing.T) string {
	t.Helper()
	p, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestRecentWriteRejectsNestedSymlink(t *testing.T) {
	root := canonicalTemp(t)
	if err := os.Symlink("missing", filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	if _, err := newestWrite(root); err == nil {
		t.Fatal("nested symlink accepted")
	}
}

// A directory replaced after its metadata read must not redirect the scan to
// an unrelated tree and hide a recent file in the original directory.
func TestRecentWriteRejectsDirectoryReplacedBySymlink(t *testing.T) {
	root, outside := canonicalTemp(t), canonicalTemp(t)
	victim := filepath.Join(root, "victim")
	if err := os.Mkdir(victim, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(victim, "recent"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-72 * time.Hour)
	for _, path := range []string{root, victim, outside} {
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	swapped := false
	hooks := scanHooks{afterStat: func(name string) {
		if name != "victim" || swapped {
			return
		}
		swapped = true
		if err := os.Rename(victim, filepath.Join(root, "saved")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, victim); err != nil {
			t.Fatal(err)
		}
	}}
	_, err := scanRecent(root, 100, 64, time.Second, hooks)
	if !swapped || err == nil {
		t.Fatalf("directory replacement was not rejected: swapped=%v err=%v", swapped, err)
	}
}

func TestRecentWriteRejectsEnumerationMutation(t *testing.T) {
	root := canonicalTemp(t)
	if err := os.WriteFile(filepath.Join(root, "first"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	mutated := false
	hooks := scanHooks{readDir: func(f *os.File, n int) ([]os.DirEntry, error) {
		entries, err := f.ReadDir(n)
		if !mutated && len(entries) > 0 {
			mutated = true
			if e := os.WriteFile(filepath.Join(root, "new"), nil, 0600); e != nil {
				t.Fatal(e)
			}
		}
		return entries, err
	}}
	if _, err := scanRecent(root, 100, 64, time.Second, hooks); err == nil || !mutated {
		t.Fatalf("mutation accepted: %v", err)
	}
}

func TestRecentWriteRejectsReplacementAfterDirectoryOpen(t *testing.T) {
	root, outside := canonicalTemp(t), canonicalTemp(t)
	victim := filepath.Join(root, "victim")
	if err := os.Mkdir(victim, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(victim, "child"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	swapped := false
	hooks := scanHooks{readDir: func(f *os.File, n int) ([]os.DirEntry, error) {
		if f.Name() == "victim" && !swapped {
			swapped = true
			if err := os.Rename(victim, filepath.Join(root, "saved")); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, victim); err != nil {
				t.Fatal(err)
			}
		}
		return f.ReadDir(n)
	}}
	if _, err := scanRecent(root, 100, 64, time.Second, hooks); err == nil || !swapped {
		t.Fatalf("post-open replacement accepted: swapped=%v err=%v", swapped, err)
	}
}
func TestRecentWriteReadEOF(t *testing.T) {
	root := canonicalTemp(t)
	_, err := scanRecent(root, 1, 64, time.Second, scanHooks{readDir: func(*os.File, int) ([]os.DirEntry, error) { return nil, io.EOF }})
	if err != nil {
		t.Fatal(err)
	}
}

func TestRecentWriteExactDescriptorLimit(t *testing.T) {
	root := canonicalTemp(t)
	var minimum int
	for n := 1; n <= 64; n++ {
		if _, err := scanRecent(root, 1, n, time.Second, scanHooks{}); err == nil {
			minimum = n
			break
		}
	}
	if minimum < 2 {
		t.Fatalf("invalid descriptor minimum: %d", minimum)
	}
	if _, err := scanRecent(root, 1, minimum-1, time.Second, scanHooks{}); err == nil {
		t.Fatal("accepted below descriptor limit")
	}
	if _, err := scanRecent(root, 1, minimum, time.Second, scanHooks{}); err != nil {
		t.Fatalf("rejected exact descriptor limit: %v", err)
	}
}

func TestRecentWriteRejectsDirectoryReplacedByDirectory(t *testing.T) {
	root := canonicalTemp(t)
	victim := filepath.Join(root, "victim")
	if err := os.Mkdir(victim, 0700); err != nil {
		t.Fatal(err)
	}
	swapped := false
	h := scanHooks{afterStat: func(name string) {
		if name != "victim" || swapped {
			return
		}
		swapped = true
		if err := os.Rename(victim, filepath.Join(root, "saved")); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(victim, 0700); err != nil {
			t.Fatal(err)
		}
	}}
	if _, err := scanRecent(root, 100, 64, time.Second, h); err == nil || !swapped {
		t.Fatalf("replacement accepted: %v", err)
	}
}

func TestRecentWriteRejectsFileMutation(t *testing.T) {
	root := canonicalTemp(t)
	path := filepath.Join(root, "file")
	if err := os.WriteFile(path, []byte("a"), 0600); err != nil {
		t.Fatal(err)
	}
	changed := false
	h := scanHooks{afterStat: func(name string) {
		if name != "file" || changed {
			return
		}
		changed = true
		if err := os.WriteFile(path, []byte("longer"), 0600); err != nil {
			t.Fatal(err)
		}
	}}
	if _, err := scanRecent(root, 100, 64, time.Second, h); err == nil || !changed {
		t.Fatalf("mutation accepted: %v", err)
	}
}
