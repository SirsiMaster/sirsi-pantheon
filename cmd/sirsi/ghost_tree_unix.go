//go:build darwin || linux

package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"golang.org/x/sys/unix"
)

const ghostReviewMaxDepth = 24
const ghostReviewDirectoryFlags = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_NONBLOCK | unix.O_CLOEXEC

func ghostUnixIdentity(st *unix.Stat_t) ghostIdentity {
	return ghostIdentity{Device: uint64(st.Dev), Inode: st.Ino, UID: st.Uid, Mode: uint32(st.Mode), Size: st.Size, MtimeNS: st.Mtim.Nano(), CtimeNS: st.Ctim.Nano()}
}

// Inspect only the exact directory opened without following its last component.
// Descendants are relative to retained directory descriptors and never follow
// symlinks. The result is a bounded observation, not an atomic rename guard.
func ghostDescendants(root string, expected ghostIdentity, limit int, validText func(string) bool) ([]ghostReviewMember, error) {
	fd, err := unix.Open(root, ghostReviewDirectoryFlags, 0)
	if err != nil {
		return nil, fmt.Errorf("open reviewed directory: %w", err)
	}
	members := make([]ghostReviewMember, 0)
	var walk func(int, string, ghostIdentity, int) error
	walk = func(fd int, path string, expected ghostIdentity, depth int) error {
		file := os.NewFile(uintptr(fd), "ghost reviewed directory")
		if file == nil {
			_ = unix.Close(fd)
			return fmt.Errorf("open reviewed directory failed")
		}
		defer func() { _ = file.Close() }()
		if depth > ghostReviewMaxDepth {
			return fmt.Errorf("ghost review exceeds nesting limit")
		}
		var before unix.Stat_t
		if err := unix.Fstat(fd, &before); err != nil || ghostUnixIdentity(&before) != expected {
			return fmt.Errorf("reviewed directory changed while opening")
		}
		var names []string
		for {
			remaining := limit - len(members) - len(names)
			if remaining < 0 {
				return fmt.Errorf("ghost review exceeds finding limit")
			}
			n := 64
			if n > remaining+1 {
				n = remaining + 1
			}
			chunk, readErr := file.Readdirnames(n)
			names = append(names, chunk...)
			if len(names)+len(members) > limit {
				return fmt.Errorf("ghost review exceeds finding limit")
			}
			if readErr == io.EOF {
				break
			}
			if readErr != nil {
				return fmt.Errorf("read reviewed directory: %w", readErr)
			}
			if len(chunk) == 0 {
				return fmt.Errorf("reviewed directory read made no progress")
			}
		}
		sort.Strings(names)
		for _, name := range names {
			if name == "" || name == "." || name == ".." || strings.ContainsRune(name, '/') {
				return fmt.Errorf("invalid reviewed directory member")
			}
			child := filepath.Join(path, name)
			if !validText(child) {
				return fmt.Errorf("invalid or oversized reviewed directory member")
			}
			var st unix.Stat_t
			if err := unix.Fstatat(fd, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
				return fmt.Errorf("reviewed directory member unavailable: %w", err)
			}
			identity := ghostUnixIdentity(&st)
			kind := st.Mode & unix.S_IFMT
			if identity.Inode == 0 || identity.Device != expected.Device || identity.UID != uint32(os.Geteuid()) || (kind != unix.S_IFREG && kind != unix.S_IFDIR && kind != unix.S_IFLNK) {
				return fmt.Errorf("unsupported or unowned reviewed directory member")
			}
			members = append(members, ghostReviewMember{Path: child, Identity: identity})
			if len(members) > limit {
				return fmt.Errorf("ghost review exceeds finding limit")
			}
			if kind == unix.S_IFDIR {
				childFD, err := unix.Openat(fd, name, ghostReviewDirectoryFlags, 0)
				if err != nil {
					return fmt.Errorf("open reviewed child directory: %w", err)
				}
				if err := walk(childFD, child, identity, depth+1); err != nil {
					return err
				}
			}
		}
		var after unix.Stat_t
		if err := unix.Fstat(fd, &after); err != nil || ghostUnixIdentity(&after) != expected {
			return fmt.Errorf("reviewed directory changed during inspection")
		}
		return nil
	}
	if err := walk(fd, root, expected, 0); err != nil {
		return nil, err
	}
	sort.Slice(members, func(i, j int) bool { return members[i].Path < members[j].Path })
	return members, nil
}
