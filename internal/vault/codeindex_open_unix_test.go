//go:build darwin || linux

package vault

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestCodeIndexRejectsSourceSwappedAfterWalk(t *testing.T) {
	for _, replacement := range []string{"symlink", "fifo", "regular"} {
		t.Run(replacement, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "main.go")
			if err := os.WriteFile(path, []byte("original"), 0600); err != nil {
				t.Fatal(err)
			}
			observed, err := os.Lstat(path)
			if err != nil {
				t.Fatal(err)
			}
			// Rename preserves the original inode and prevents immediate reuse.
			if err := os.Rename(path, filepath.Join(dir, "old")); err != nil {
				t.Fatal(err)
			}
			switch replacement {
			case "symlink":
				err = os.Symlink("old", path)
			case "fifo":
				err = unix.Mkfifo(path, 0600)
			case "regular":
				err = os.WriteFile(path, []byte("replacement"), 0600)
			}
			if err != nil {
				t.Fatal(err)
			}
			f, err := openCodeSource(path, observed)
			if f != nil {
				_ = f.Close()
			}
			if err == nil {
				t.Fatal("substituted source accepted")
			}
		})
	}
}
