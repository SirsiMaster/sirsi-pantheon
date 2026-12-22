//go:build darwin

package platform

import (
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// Every test here runs against a temporary HOME, never the real Trash.
func tempTrashHome(t *testing.T) (home, trash string) {
	t.Helper()
	home = t.TempDir()
	t.Setenv("HOME", home)
	return home, filepath.Join(home, ".Trash")
}

func seed(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// trashedBodies returns the sorted contents of every regular file in the Trash.
func trashedBodies(t *testing.T, trash string) []string {
	t.Helper()
	entries, err := os.ReadDir(trash)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		if e.Type().IsRegular() {
			b, err := os.ReadFile(filepath.Join(trash, e.Name()))
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, string(b))
		}
	}
	sort.Strings(out)
	return out
}

// Same-named files trashed within one second must all survive.
func TestDarwinMoveToTrash_SameNameSameSecond(t *testing.T) {
	home, trash := tempTrashHome(t)
	d := &Darwin{}
	var want []string
	for i := 0; i < 4; i++ {
		body := strconv.Itoa(i)
		src := filepath.Join(home, body, "x.log")
		seed(t, src, body)
		if err := d.MoveToTrash(src); err != nil {
			t.Fatalf("MoveToTrash %d: %v", i, err)
		}
		want = append(want, body)
	}
	if got := trashedBodies(t, trash); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("Trash holds %v, want %v", got, want)
	}
	names, _ := filepath.Glob(filepath.Join(trash, "x*.log"))
	if len(names) != len(want) {
		t.Errorf("extension not kept: %v", names)
	}
}

func TestDarwinMoveToTrash_Concurrent(t *testing.T) {
	home, trash := tempTrashHome(t)
	d := &Darwin{}
	const n = 50
	var want []string
	for i := 0; i < n; i++ {
		want = append(want, strconv.Itoa(i))
		seed(t, filepath.Join(home, want[i], "x.log"), want[i])
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	for _, body := range want {
		wg.Add(1)
		go func(src string) {
			defer wg.Done()
			<-start
			if err := d.MoveToTrash(src); err != nil {
				t.Errorf("MoveToTrash: %v", err)
			}
		}(filepath.Join(home, body, "x.log"))
	}
	close(start)
	wg.Wait()
	sort.Strings(want)
	if got := trashedBodies(t, trash); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("Trash holds %d of %d files: %v", len(got), n, got)
	}
}

// Existing items of every kind count as taken: a file, an empty directory
// (which a plain rename would silently replace), and a dangling symlink.
func TestDarwinMoveToTrash_ExistingItemsUntouched(t *testing.T) {
	home, trash := tempTrashHome(t)
	seed(t, filepath.Join(trash, "file.txt"), "old")
	if err := os.Mkdir(filepath.Join(trash, "dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/nonexistent/target", filepath.Join(trash, "link")); err != nil {
		t.Fatal(err)
	}
	seed(t, filepath.Join(home, "file.txt"), "new")
	seed(t, filepath.Join(home, "dir", "inner"), "inner")
	seed(t, filepath.Join(home, "link"), "plain")

	d := &Darwin{}
	for _, name := range []string{"file.txt", "dir", "link"} {
		if err := d.MoveToTrash(filepath.Join(home, name)); err != nil {
			t.Fatalf("MoveToTrash %s: %v", name, err)
		}
	}

	if b, _ := os.ReadFile(filepath.Join(trash, "file.txt")); string(b) != "old" {
		t.Errorf("existing file overwritten: %q", b)
	}
	if left, err := os.ReadDir(filepath.Join(trash, "dir")); err != nil || len(left) != 0 {
		t.Errorf("existing directory replaced: %v %v", left, err)
	}
	if target, err := os.Readlink(filepath.Join(trash, "link")); err != nil || target != "/nonexistent/target" {
		t.Errorf("existing dangling symlink replaced: %q %v", target, err)
	}
	if m, _ := filepath.Glob(filepath.Join(trash, "dir *", "inner")); len(m) != 1 {
		t.Errorf("trashed directory not found: %v", m)
	}
	if got := trashedBodies(t, trash); strings.Join(got, ",") != "new,old,plain" {
		t.Errorf("Trash files = %v", got)
	}
}

// A failed move leaves the source in place.
func TestDarwinMoveToTrash_FailureKeepsSource(t *testing.T) {
	home, trash := tempTrashHome(t)
	seed(t, trash, "not a directory")
	src := filepath.Join(home, "keep.txt")
	seed(t, src, "keep")
	if err := (&Darwin{}).MoveToTrash(src); err == nil {
		t.Fatal("expected an error")
	}
	if b, _ := os.ReadFile(src); string(b) != "keep" {
		t.Errorf("source lost: %q", b)
	}
}
