//go:build darwin || linux

package setup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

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
	publish := func(path string, content []byte) (*os.File, error) {
		publishCalls++
		return nil, publishFreshMenubarPlistWithSync(path, content, func(int) error { return syncErr })
	}
	first := installMenubarWithPublisher(probe, bootstrap, publish)
	if first.Status != StatusFailed || !strings.Contains(first.Message, "durability unknown") || bootstrapCalls != 0 || publishCalls != 1 {
		t.Fatalf("first=%+v bootstrap=%d publish=%d", first, bootstrapCalls, publishCalls)
	}
	if _, err := os.Stat(menubarPlistPath()); err != nil {
		t.Fatalf("published plist missing: %v", err)
	}
	second := installMenubarWithPublisher(probe, bootstrap, publish)
	if second.Status != StatusSkipped || second.IntentionalSkip || bootstrapCalls != 0 || publishCalls != 1 {
		t.Fatalf("replayed uncertain publication: second=%+v bootstrap=%d publish=%d", second, bootstrapCalls, publishCalls)
	}
}

func TestInstallMenubarRejectsChangedPlistBeforeBootstrap(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("LaunchAgent is macOS only")
	}
	for _, change := range []string{"replace-with-same-content", "modify-in-place", "symlink"} {
		t.Run(change, func(t *testing.T) {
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
			var pinned *os.File
			publish := func(path string, content []byte) (*os.File, error) {
				identity, err := publishFreshMenubarPlistWithIdentity(path, content)
				if err != nil {
					return nil, err
				}
				pinned = identity
				if change == "modify-in-place" {
					if err := os.WriteFile(path, []byte("changed"), 0644); err != nil {
						_ = identity.Close()
						return nil, err
					}
				} else {
					if err := os.Rename(path, path+".original"); err != nil {
						_ = identity.Close()
						return nil, err
					}
					switch change {
					case "replace-with-same-content":
						err = os.WriteFile(path, content, 0644)
					case "fifo":
						err = unix.Mkfifo(path, 0600)
					case "symlink":
						err = os.Symlink(path+".original", path)
					}
					if err != nil {
						_ = identity.Close()
						return nil, err
					}
				}
				return identity, nil
			}
			calls := 0
			res := installMenubarWithPublisher(fixtureFreshMenubarState, func(string) error { calls++; return nil }, publish)
			if res.Status != StatusFailed || !strings.Contains(res.Message, "no load attempted") || calls != 0 {
				t.Fatalf("result=%+v bootstrap calls=%d", res, calls)
			}
			if pinned == nil {
				t.Fatal("publication did not provide identity")
			}
			if _, err := pinned.Stat(); !errors.Is(err, os.ErrClosed) {
				t.Fatalf("identity descriptor remains open: %v", err)
			}
		})
	}
}

func TestMenubarPublicationIdentityIsCloseOnExec(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent.plist")
	identity, err := publishFreshMenubarPlistWithIdentity(path, []byte("fixture"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = identity.Close() }()
	flags, err := unix.FcntlInt(identity.Fd(), unix.F_GETFD, 0)
	if err != nil || flags&unix.FD_CLOEXEC == 0 {
		t.Fatalf("descriptor flags=%d err=%v", flags, err)
	}
}

func TestMenubarVerificationRejectsFIFOWithoutWaiting(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent.plist")
	identity, err := publishFreshMenubarPlistWithIdentity(path, []byte("fixture"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = identity.Close() }()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mkfifo(path, 0600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- verifyPublishedMenubarPlist(path, identity, []byte("fixture")) }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("FIFO accepted")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("verification blocked on FIFO")
	}
}

func TestInstallMenubarClosesPublicationIdentity(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("LaunchAgent is macOS only")
	}
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprintf("publisher-error=%t", fail), func(t *testing.T) {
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
			var pinned *os.File
			publish := func(path string, b []byte) (*os.File, error) {
				f, err := publishFreshMenubarPlistWithIdentity(path, b)
				if err != nil {
					return nil, err
				}
				pinned = f
				if fail {
					return f, errors.New("fixture publisher error")
				}
				return f, nil
			}
			calls, observations := 0, 0
			probe := func() (MenubarLifecycleState, error) {
				observations++
				state, err := fixtureFreshMenubarState()
				if observations >= 3 {
					state.Canonical.Loaded = "running"
					state.Canonical.PlistPresent = true
					state.Canonical.LoadedPlistPath = menubarPlistPath()
					state.Canonical.LoadedProgram = exe
				}
				return state, err
			}
			res := installMenubarWithPublisher(probe, func(string) error { calls++; return nil }, publish)
			if (!fail && (res.Status != StatusOK || calls != 1)) || (fail && (res.Status != StatusFailed || calls != 0)) {
				t.Fatalf("result=%+v bootstrap=%d", res, calls)
			}
			if pinned == nil {
				t.Fatal("missing identity")
			}
			if _, err := pinned.Stat(); !errors.Is(err, os.ErrClosed) {
				t.Fatalf("identity descriptor remains open: %v", err)
			}
		})
	}
}

func TestMenubarVerificationFIFOAfterPrecheckIsBounded(t *testing.T) {
	const childEnv = "PANTHEON_FIFO_RACE_FIXTURE"
	if os.Getenv(childEnv) != "1" {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestMenubarVerificationFIFOAfterPrecheckIsBounded$", "-test.count=1")
		cmd.Env = append(os.Environ(), childEnv+"=1")
		out, err := cmd.CombinedOutput()
		if ctx.Err() != nil {
			t.Fatalf("FIFO verification blocked: %v", ctx.Err())
		}
		if err != nil {
			t.Fatalf("FIFO child failed: %v\n%s", err, out)
		}
		return
	}
	path := filepath.Join(t.TempDir(), "agent.plist")
	identity, err := publishFreshMenubarPlistWithIdentity(path, []byte("fixture"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = identity.Close() }()
	swapped := false
	err = verifyPublishedMenubarPlistWithOpen(path, identity, []byte("fixture"), func(p string, flags int, mode uint32) (int, error) {
		if err := os.Rename(p, p+".original"); err != nil {
			return -1, err
		}
		if err := unix.Mkfifo(p, 0600); err != nil {
			return -1, err
		}
		swapped = true
		return unix.Open(p, flags, mode)
	})
	if err == nil || !swapped {
		t.Fatalf("FIFO accepted or not tested: err=%v swapped=%t", err, swapped)
	}
}

func TestMenubarIdentityPinsUnlinkedFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent.plist")
	identity, err := publishFreshMenubarPlistWithIdentity(path, []byte("fixture"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = identity.Close() }()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	pinned, err := identity.Stat()
	if err != nil || !pinned.Mode().IsRegular() {
		t.Fatalf("unlinked identity: %v", err)
	}
	if err := os.WriteFile(path, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	replacement, err := os.Stat(path)
	if err != nil || os.SameFile(pinned, replacement) {
		t.Fatalf("replacement reused live identity: %v", err)
	}
}

func TestMenubarIdentityClosedWhenSyncFailsAfterDup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent.plist")
	syncErr := errors.New("fixture sync failure")
	duplicated := -1
	var original unix.Stat_t
	err := publishFreshMenubarPlistWithOps(path, []byte("fixture"), func(int) error { return syncErr }, func(*os.File) { t.Error("identity transferred after failed sync") }, func(fd uintptr, cmd, arg int) (int, error) {
		out, err := unix.FcntlInt(fd, cmd, arg)
		duplicated = out
		if err == nil {
			if statErr := unix.Fstat(out, &original); statErr != nil {
				t.Errorf("stat duplicated descriptor: %v", statErr)
			}
		}
		return out, err
	})
	if !errors.Is(err, syncErr) || duplicated < 0 {
		t.Fatalf("error=%v duplicated=%d", err, duplicated)
	}
	var current unix.Stat_t
	if err := unix.Fstat(duplicated, &current); err == nil {
		// Another goroutine may reuse the descriptor number after close.
		if current.Dev == original.Dev && current.Ino == original.Ino {
			t.Fatal("duplicated descriptor still references the staged file")
		}
	} else if !errors.Is(err, unix.EBADF) {
		t.Fatalf("inspect duplicated descriptor: %v", err)
	}
}
