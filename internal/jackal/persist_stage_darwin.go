//go:build darwin

package jackal

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"syscall"

	"golang.org/x/sys/unix"
)

// cloneACL is CLONE_ACL from the macOS sys/clonefile.h.
const cloneACL = 0x0004

// createReplacementScan clones the old metadata into a private staging directory.
func createReplacementScan(src, dst string, original os.FileInfo) (*os.File, error) {
	return createReplacementScanWith(src, dst, original, unix.Clonefile)
}

func createReplacementScanWith(src, dst string, original os.FileInfo, cloneFile func(string, string, int) error) (*os.File, error) {
	st, ok := original.Sys().(*syscall.Stat_t)
	if !ok || st.Nlink != 1 {
		return nil, fmt.Errorf("scan target must have exactly one link")
	}
	if err := cloneFile(src, dst, unix.CLONE_NOFOLLOW|cloneACL); err != nil {
		if !errors.Is(err, unix.ENOTSUP) && !errors.Is(err, unix.ENOSYS) && !errors.Is(err, unix.EXDEV) {
			return nil, fmt.Errorf("clone scan metadata: %w", err)
		}
		// macOS cp -p preserves ACLs and extended attributes on filesystems
		// without clone support. Ownership is checked below, not inferred.
		cmd := exec.Command("/bin/cp", "-p", "--", src, dst)
		cmd.Env = []string{"PATH=/usr/bin:/bin", "LC_ALL=C"}
		if out, copyErr := cmd.CombinedOutput(); copyErr != nil {
			return nil, fmt.Errorf("copy scan metadata: %w: %s", copyErr, out)
		}
	}
	staged, err := os.Lstat(dst)
	if err != nil {
		return nil, err
	}
	clone, ok := staged.Sys().(*syscall.Stat_t)
	if !ok || !staged.Mode().IsRegular() || clone.Uid != st.Uid || clone.Gid != st.Gid {
		return nil, fmt.Errorf("scan ownership or type cannot be preserved")
	}
	current, err := os.Lstat(src)
	if err != nil || !os.SameFile(original, current) {
		return nil, fmt.Errorf("scan target changed during staging")
	}
	return os.OpenFile(dst, os.O_WRONLY|os.O_TRUNC, 0)
}

func saveScan(path string, data []byte) error {
	return withScanLock(path, func() error {
		return writeScanAtomically(path, data, func(f *os.File, b []byte) error {
			n, err := f.Write(b)
			if err == nil && n != len(b) {
				return io.ErrShortWrite
			}
			return err
		})
	})
}

// withScanLock serializes cooperating writers; the findings directory remains
// an owner-controlled boundary. Never unlink the lock file while writers run.
func withScanLock(path string, fn func() error) error {
	fd, err := unix.Open(path+".lock", unix.O_CREAT|unix.O_RDWR|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		return fmt.Errorf("open scan lock: %w", err)
	}
	f := os.NewFile(uintptr(fd), "scan lock")
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("inspect scan lock: %w", err)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || st.Uid != uint32(os.Geteuid()) || st.Nlink != 1 {
		return fmt.Errorf("scan lock is not a private owned file")
	}
	if err := unix.Flock(fd, unix.LOCK_EX); err != nil {
		return fmt.Errorf("acquire scan lock: %w", err)
	}
	defer func() { _ = unix.Flock(fd, unix.LOCK_UN) }()
	return fn()
}

// cleanupScanStage removes only our private staged copy. A copied deny-delete
// ACL can require clearing that copy's ACL before it can be removed.
func cleanupScanStage(name, dir string) error {
	err := os.Remove(name)
	if err != nil && !os.IsNotExist(err) {
		if chmodErr := exec.Command("/bin/chmod", "-N", name).Run(); chmodErr != nil {
			return fmt.Errorf("remove private staged scan %s: %w (clear copied ACL: %v)", name, err, chmodErr)
		}
		if err = os.Remove(name); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("remove private staged scan %s: %w", name, err)
		}
	}
	if err := os.Remove(dir); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove private scan staging directory %s: %w", dir, err)
	}
	return nil
}
