//go:build darwin || linux

package verdict

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// A change to an ancestor outside the tree must not make an otherwise stable
// tree unreadable, but replacing that ancestor must still fail closed.
func TestRecentWriteAncestorMetadataAndIdentity(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change string
	}{
		{"metadata only", "metadata"},
		{"replaced ancestor", "replace"},
		{"permissions changed", "permissions"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := canonicalTemp(t)
			ancestor := filepath.Join(root, "observed-ancestor")
			target := filepath.Join(ancestor, "target")
			if err := os.MkdirAll(target, 0700); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(ancestor, 0700) })
			changed := false
			hooks := scanHooks{openAt: func(fd int, name string, flags int, mode uint32) (int, error) {
				if name == "observed-ancestor" && !changed {
					changed = true
					if tc.change == "replace" {
						if err := os.Rename(ancestor, ancestor+"-old"); err != nil {
							t.Fatal(err)
						}
						if err := os.Mkdir(ancestor, 0700); err != nil {
							t.Fatal(err)
						}
					} else if tc.change == "permissions" {
						if err := os.Chmod(ancestor, 0500); err != nil {
							t.Fatal(err)
						}
					} else {
						old := time.Unix(1, 0)
						if err := os.Chtimes(ancestor, old, old); err != nil {
							t.Fatal(err)
						}
					}
				}
				return unix.Openat(fd, name, flags, mode)
			}}
			_, err := scanRecent(target, 10, 64, time.Second, hooks)
			if !changed {
				t.Fatal("test did not reach ancestor")
			}
			if tc.change != "metadata" {
				if err == nil || !strings.Contains(err.Error(), "directory changed: observed-ancestor") {
					t.Fatalf("replacement not rejected: %v", err)
				}
			} else if err != nil {
				t.Fatalf("unrelated ancestor metadata change rejected: %v", err)
			}
		})
	}
}

// An ancestor remains part of the trusted path after it has been opened.
func TestRecentWriteRejectsAncestorPermissionChangeDuringTraversal(t *testing.T) {
	root := canonicalTemp(t)
	ancestor := filepath.Join(root, "observed-ancestor")
	target := filepath.Join(ancestor, "target")
	if err := os.MkdirAll(target, 0700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(ancestor, 0700) })
	changed := false
	hooks := scanHooks{readDir: func(f *os.File, n int) ([]os.DirEntry, error) {
		if f.Name() == "target" && !changed {
			changed = true
			if err := os.Chmod(ancestor, 0500); err != nil {
				t.Fatal(err)
			}
		}
		return f.ReadDir(n)
	}}
	_, err := scanRecent(target, 10, 64, time.Second, hooks)
	if !changed || err == nil || !strings.Contains(err.Error(), "ancestor changed: observed-ancestor") {
		t.Fatalf("ancestor mutation not rejected: changed=%v err=%v", changed, err)
	}
}
