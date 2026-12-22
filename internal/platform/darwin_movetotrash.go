//go:build darwin

package platform

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// ponytail: linear probe, so n same-named items in one second cost O(n²)
// renames. Switch to a random suffix if that ever shows up in a profile.
const maxTrashNames = 10000

// moveIntoTrash renames src into trashDir under a name nothing else holds.
// RENAME_EXCL makes the kernel refuse a taken name (file, directory or symlink,
// dangling or not), so concurrent callers can never overwrite each other. On a
// clash it tries "name <time>.ext", then "name <time> 2.ext" and so on.
func moveIntoTrash(src, trashDir string) error {
	base := filepath.Base(src)
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	if stem == "" { // dotfile such as ".env": the whole name is the stem
		stem, ext = base, ""
	}
	stamp := time.Now().Format("2006-01-02 15.04.05")
	name := base
	for i := 1; i <= maxTrashNames; i++ {
		err := unix.RenamexNp(src, filepath.Join(trashDir, name), unix.RENAME_EXCL)
		if !errors.Is(err, fs.ErrExist) {
			return err
		}
		name = stem + " " + stamp + ext
		if i > 1 {
			name = fmt.Sprintf("%s %s %d%s", stem, stamp, i, ext)
		}
	}
	return fmt.Errorf("no free name for %q in Trash after %d tries", base, maxTrashNames)
}
