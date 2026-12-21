package verdict

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type failingScanDir struct{ err error }

func (d failingScanDir) ReadDir(int) ([]os.DirEntry, error) { return nil, d.err }
func (d failingScanDir) Close() error                       { return nil }

type partialScanDir struct{ entries []os.DirEntry }

func (d partialScanDir) ReadDir(int) ([]os.DirEntry, error) { return d.entries, os.ErrPermission }
func (d partialScanDir) Close() error                       { return nil }

func TestRecentWriteDeepFixture(t *testing.T) {
	root := t.TempDir()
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
	p.Resolve = func(string) (string, error) { return root, nil }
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
	root := t.TempDir()
	now := time.Now
	open := func(p string) (scanDir, error) { return os.Open(p) }
	tests := []struct {
		name string
		stat func(string) (os.FileInfo, error)
		open func(string) (scanDir, error)
		now  func() time.Time
		max  int
	}{
		{"stat denied", func(string) (os.FileInfo, error) { return nil, os.ErrPermission }, open, now, 10},
		{"open denied", os.Lstat, func(string) (scanDir, error) { return nil, os.ErrPermission }, now, 10},
		{"read denied", os.Lstat, func(string) (scanDir, error) { return failingScanDir{os.ErrPermission}, nil }, now, 10},
		{"read stalled", os.Lstat, func(string) (scanDir, error) { return failingScanDir{nil}, nil }, now, 10},
		{"entry limit", os.Lstat, open, now, 1},
		{"timeout", os.Lstat, open, func() func() time.Time { n := 0; return func() time.Time { n++; return time.Unix(int64(n), 0) } }(), 10},
	}
	if err := os.WriteFile(filepath.Join(root, "child"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := newestWriteWith(root, tt.stat, tt.open, tt.now, tt.max, time.Second)
			if err == nil {
				t.Fatal("incomplete scan was accepted")
			}
			if tt.name == "read denied" && !errors.Is(err, os.ErrPermission) {
				t.Fatal(err)
			}
		})
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	_, err = newestWriteWith(root, os.Lstat, func(string) (scanDir, error) {
		return partialScanDir{entries}, nil
	}, time.Now, 10, time.Second)
	if !errors.Is(err, os.ErrPermission) {
		t.Fatalf("partial read must refuse: %v", err)
	}
}

func TestRecentWriteRejectsNestedSymlink(t *testing.T) {
	root := t.TempDir()
	if err := os.Symlink("missing", filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	if _, err := newestWrite(root); err == nil {
		t.Fatal("nested symlink accepted")
	}
}
