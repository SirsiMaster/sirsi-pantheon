//go:build !windows

package routerstore

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestLegacyCaptureLockAliasesAndCancellation(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "router.db")
	if err := os.WriteFile(db, nil, 0600); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(dir, "alias.db")
	if err := os.Symlink(db, alias); err != nil {
		t.Fatal(err)
	}
	first, err := lockLegacyCapture(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	second, err := lockLegacyCapture(ctx, alias)
	if second != nil {
		second.Close()
		first.Close()
		t.Fatal("alias acquired held lock")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		first.Close()
		t.Fatalf("contender: %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	second, err = lockLegacyCapture(context.Background(), alias)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	info, err := os.Stat(filepath.Join(dir, legacyCaptureLockName))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("lock mode: %v %v", info, err)
	}
}

func TestLegacyCaptureLockRejectsSymlinkAndHardlink(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "router.db")
	if err := os.WriteFile(db, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(db, filepath.Join(dir, legacyCaptureLockName)); err != nil {
		t.Fatal(err)
	}
	if lock, err := lockLegacyCapture(context.Background(), db); err == nil {
		lock.Close()
		t.Fatal("symlink lock accepted")
	}
	if err := os.Remove(filepath.Join(dir, legacyCaptureLockName)); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(db, filepath.Join(dir, "hardlink.db")); err != nil {
		t.Fatal(err)
	}
	if lock, err := lockLegacyCapture(context.Background(), db); err == nil {
		lock.Close()
		t.Fatal("multiply linked database accepted")
	}
}

func TestLegacyCaptureRejectsChangedLockBeforeApply(t *testing.T) {
	dir := t.TempDir()
	s, err := OpenPath(filepath.Join(dir, "router.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.InitLegacyFileAuthority(); err != nil {
		t.Fatal(err)
	}
	_, _, err = s.BackfillLegacyFromSource(func() ([]Item, error) {
		path := filepath.Join(dir, legacyCaptureLockName)
		if err := os.Remove(path); err != nil {
			return nil, err
		}
		if err := os.WriteFile(path, nil, 0600); err != nil {
			return nil, err
		}
		return []Item{{ID: "must-not-land", Status: StatusOpen}}, nil
	})
	if err == nil {
		t.Fatal("changed lock accepted")
	}
	if _, err := s.Get("must-not-land"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unexpected import: %v", err)
	}
}

func TestLegacyCaptureRejectsFIFO(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "router.db")
	if err := os.WriteFile(db, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mkfifo(filepath.Join(dir, legacyCaptureLockName), 0600); err != nil {
		t.Fatal(err)
	}
	if lock, err := lockLegacyCapture(context.Background(), db); err == nil {
		lock.Close()
		t.Fatal("FIFO lock accepted")
	}
}
