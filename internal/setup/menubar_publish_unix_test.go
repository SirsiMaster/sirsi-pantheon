//go:build darwin || linux

package setup

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func TestMenubarPlistPublicationRefusesLinkedParent(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	real := filepath.Join(root, "other")
	if err := os.Mkdir(real, 0700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(root, "agents")
	if err := os.Symlink(real, alias); err != nil {
		t.Fatal(err)
	}
	err = publishFreshMenubarPlist(filepath.Join(alias, "agent.plist"), []byte("fixture"))
	if err == nil {
		t.Fatal("publication followed a symlinked parent")
	}
	if _, err := os.Lstat(filepath.Join(real, "agent.plist")); !os.IsNotExist(err) {
		t.Fatalf("target was modified: %v", err)
	}
}

func TestMenubarPublicationDetectsDirectoryReplacement(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "agents")
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = unix.Close(fd) }()
	if err := menubarPublicationDirectoryMatches(fd, path); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path, path+"-original"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if err := menubarPublicationDirectoryMatches(fd, path); err == nil {
		t.Fatal("accepted replacement directory")
	}
}

func TestMenubarPlistSyncFailureReportsUnknownAfterPublication(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "agent.plist")
	syncErr := errors.New("fixture directory sync failed")
	err := publishFreshMenubarPlistWithSync(path, []byte("complete"), func(int) error { return syncErr })
	if !errors.Is(err, syncErr) || !strings.Contains(err.Error(), "durability unknown") {
		t.Fatalf("error=%v", err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "complete" {
		t.Fatalf("published content=%q err=%v", got, err)
	}
}
