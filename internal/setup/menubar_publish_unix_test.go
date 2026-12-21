//go:build darwin || linux

package setup

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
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

func TestInstallMenubarSyncFailureDoesNotBootstrapOrReplay(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("LaunchAgent is macOS only")
	}
	home, apps := t.TempDir(), t.TempDir()
	old := installerAppsDir
	installerAppsDir = apps
	t.Cleanup(func() { installerAppsDir = old })
	t.Setenv("HOME", home)
	exe := filepath.Join(apps, "Pantheon.app", "Contents", "MacOS", "sirsi-menubar")
	if err := os.MkdirAll(filepath.Dir(exe), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, []byte("fixture"), 0755); err != nil {
		t.Fatal(err)
	}
	probe := func() (MenubarLifecycleState, error) {
		state, err := fixtureFreshMenubarState()
		if _, statErr := os.Lstat(menubarPlistPath()); statErr == nil {
			state.Canonical.PlistPresent = true
		}
		return state, err
	}
	syncErr := errors.New("fixture sync failed")
	bootstrapCalls, publishCalls := 0, 0
	bootstrap := func(string) error { bootstrapCalls++; return nil }
	publish := func(path string, content []byte) error {
		publishCalls++
		return publishFreshMenubarPlistWithSync(path, content, func(int) error { return syncErr })
	}
	first := installMenubarWithPublisher(probe, bootstrap, publish)
	if first.Status != StatusFailed || !strings.Contains(first.Message, "durability unknown") || bootstrapCalls != 0 || publishCalls != 1 {
		t.Fatalf("first=%+v bootstrap=%d publish=%d", first, bootstrapCalls, publishCalls)
	}
	if _, err := os.Stat(menubarPlistPath()); err != nil {
		t.Fatalf("published plist missing: %v", err)
	}
	second := installMenubarWithPublisher(probe, bootstrap, publish)
	if second.Status != StatusSkipped || bootstrapCalls != 0 || publishCalls != 1 {
		t.Fatalf("replayed uncertain publication: second=%+v bootstrap=%d publish=%d", second, bootstrapCalls, publishCalls)
	}
}
