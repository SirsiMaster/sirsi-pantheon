//go:build darwin || linux

package main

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

	"github.com/SirsiMaster/sirsi-pantheon/internal/liveness"
	"github.com/SirsiMaster/sirsi-pantheon/internal/setup"
	"github.com/spf13/cobra"
)

func TestMenubarCommandsRejectMismatchedHomeBeforeMutation(t *testing.T) {
	if runtime.GOOS != "darwin" || os.Getuid() == 0 || os.Getuid() != os.Geteuid() {
		t.Skip("requires an ordinary macOS GUI user")
	}
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	marker := liveness.MenubarQuarantineMarkerPath(home)
	if err := os.MkdirAll(filepath.Dir(marker), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(marker, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	stopped := false
	cmd := &cobra.Command{}
	if err := runMenubarQuarantineWith(cmd, setup.CurrentMenubarAccountHome, func() error { stopped = true; return nil }); err == nil || stopped {
		t.Fatalf("mismatched quarantine: error=%v stop=%v", err, stopped)
	}
	if err := runMenubarUnquarantineWith(cmd, setup.CurrentMenubarAccountHome); err == nil {
		t.Fatal("mismatched unquarantine succeeded")
	}
	if b, err := os.ReadFile(marker); err != nil || string(b) != "fixture" {
		t.Fatalf("fixture marker changed: %q %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(home, ".sirsi", "menubar-lifecycle.lock")); !os.IsNotExist(err) {
		t.Fatalf("mismatched HOME created lifecycle lock: %v", err)
	}
	// The former entry point passed os.UserHomeDir straight to this primitive.
	// Reproduce that ordering only in this temporary home with an inert stop.
	if err := quarantineMenubar(context.Background(), home, func() error { stopped = true; return nil }); err != nil || !stopped {
		t.Fatalf("old-order negative control: error=%v stop=%v", err, stopped)
	}
}

func TestMenubarCommandWrappersOperateOnResolvedFixtureHome(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	resolve := func() (string, error) { return home, nil }
	cmd := &cobra.Command{}
	stopped := false
	if err := runMenubarQuarantineWith(cmd, resolve, func() error { stopped = true; return nil }); err != nil || !stopped {
		t.Fatalf("quarantine error=%v stop=%v", err, stopped)
	}
	marker := liveness.MenubarQuarantineMarkerPath(home)
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("fixture marker absent: %v", err)
	}
	if err := runMenubarUnquarantineWith(cmd, resolve); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("fixture marker remains: %v", err)
	}
}

func TestQuarantineLockHolderChild(t *testing.T) {
	home := os.Getenv("PANTHEON_QUARANTINE_LOCK_TEST_HOME")
	if home == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if os.Getenv("PANTHEON_QUARANTINE_LOCK_TEST_MODE") == "launch" {
		if err := os.WriteFile(filepath.Join(home, "attempting"), []byte("attempting"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := liveness.WithMenubarLifecycleLock(ctx, home, func() error {
			result := "launched"
			if _, err := os.Stat(liveness.MenubarQuarantineMarkerPath(home)); err == nil {
				result = "blocked"
			} else if !os.IsNotExist(err) {
				return err
			}
			return os.WriteFile(filepath.Join(home, "result"), []byte(result), 0o600)
		}); err != nil {
			t.Fatal(err)
		}
		return
	}
	if err := liveness.WithMenubarLifecycleLock(ctx, home, func() error {
		if err := os.WriteFile(filepath.Join(home, "ready"), []byte("ready"), 0o600); err != nil {
			return err
		}
		for {
			if _, err := os.Stat(filepath.Join(home, "release")); err == nil {
				return nil
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(20 * time.Millisecond):
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
}

func TestQuarantinePublishesBeforeAnotherProcessCanDecideToLaunch(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	child := exec.Command(exe, "-test.run=^TestQuarantineLockHolderChild$")
	child.Env = append(os.Environ(), "MAAT_SUBMIT_HELPER=1", "PANTHEON_QUARANTINE_LOCK_TEST_HOME="+home, "PANTHEON_QUARANTINE_LOCK_TEST_MODE=launch")
	started := false
	var callbackErr error
	t.Cleanup(func() {
		if started {
			_ = child.Process.Kill()
			_, _ = child.Process.Wait()
		}
	})
	err = quarantineMenubar(context.Background(), home, func() error {
		if err := child.Start(); err != nil {
			callbackErr = err
			return callbackErr
		}
		started = true
		deadline := time.Now().Add(5 * time.Second)
		for {
			if _, err := os.Stat(filepath.Join(home, "attempting")); err == nil {
				break
			}
			if time.Now().After(deadline) {
				callbackErr = errors.New("child did not attempt launch")
				return callbackErr
			}
			time.Sleep(20 * time.Millisecond)
		}
		if _, err := os.Stat(filepath.Join(home, "result")); !os.IsNotExist(err) {
			callbackErr = errors.New("child decided while quarantine held lock")
			return callbackErr
		}
		return nil
	})
	if err != nil || !started || callbackErr != nil {
		t.Fatalf("quarantine = %v, child started = %v, callback = %v", err, started, callbackErr)
	}
	if err := child.Wait(); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(home, "result")); err != nil || string(b) != "blocked" {
		t.Fatalf("post-quarantine decision = %q, %v", b, err)
	}
}

func TestQuarantineDoesNotMutateWhileAnotherProcessHoldsLock(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	child := exec.Command(exe, "-test.run=^TestQuarantineLockHolderChild$")
	// The child exercises only the lock helper and must not rebuild the full
	// integration binary in TestMain before entering this fixture.
	child.Env = append(os.Environ(), "MAAT_SUBMIT_HELPER=1", "PANTHEON_QUARANTINE_LOCK_TEST_HOME="+home)
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = child.Process.Kill(); _, _ = child.Process.Wait() })
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(home, "ready")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("child did not acquire lifecycle lock")
		}
		time.Sleep(20 * time.Millisecond)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	called := false
	err = quarantineMenubar(ctx, home, func() error { called = true; return nil })
	cancel()
	if !errors.Is(err, context.DeadlineExceeded) || called {
		t.Fatalf("contended quarantine = %v, stop called = %v", err, called)
	}
	if _, err := os.Stat(liveness.MenubarQuarantineMarkerPath(home)); !os.IsNotExist(err) {
		t.Fatalf("marker changed while lock held: %v", err)
	}
	if err := os.WriteFile(filepath.Join(home, "release"), []byte("release"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := child.Wait(); err != nil {
		t.Fatal(err)
	}
	if err := quarantineMenubar(context.Background(), home, func() error { called = true; return nil }); err != nil || !called {
		t.Fatalf("released quarantine = %v, stop called = %v", err, called)
	}
}

func TestQuarantineRecordsMarkerBeforeStop(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	called := false
	err = quarantineMenubar(context.Background(), home, func() error {
		called = true
		if _, err := os.Stat(liveness.MenubarQuarantineMarkerPath(home)); err != nil {
			t.Fatalf("stop called before marker exists: %v", err)
		}
		return errors.New("stop outcome unknown")
	})
	if err != nil || !called {
		t.Fatalf("quarantine = %v; stop called = %v", err, called)
	}
	if _, err := os.Stat(liveness.MenubarQuarantineMarkerPath(home)); err != nil {
		t.Fatalf("marker not retained after uncertain stop: %v", err)
	}
}

func TestQuarantineRejectsMarkerSymlinkWithoutStopping(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(home, ".sirsi"), 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(home, "unrelated")
	if err := os.WriteFile(target, []byte("preserve"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, liveness.MenubarQuarantineMarkerPath(home)); err != nil {
		t.Fatal(err)
	}
	called := false
	err = quarantineMenubar(context.Background(), home, func() error { called = true; return nil })
	if err == nil || called {
		t.Fatalf("symlink marker = %v; stop called = %v", err, called)
	}
	if b, err := os.ReadFile(target); err != nil || string(b) != "preserve" {
		t.Fatalf("symlink target changed: %q %v", b, err)
	}
}

func TestQuarantineDoesNotTruncateExistingHardlinkedMarker(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(home, ".sirsi"), 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(home, "unrelated")
	if err := os.WriteFile(target, []byte("preserve"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(target, liveness.MenubarQuarantineMarkerPath(home)); err != nil {
		t.Fatal(err)
	}
	called := false
	err = quarantineMenubar(context.Background(), home, func() error { called = true; return nil })
	if err != nil || !called {
		t.Fatalf("existing marker = %v; stop called = %v", err, called)
	}
	if b, err := os.ReadFile(target); err != nil || string(b) != "preserve" {
		t.Fatalf("hardlink target changed: %q %v", b, err)
	}
}

func TestQuarantineMarkerPublicationIsCompleteAndCreateOnly(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	err = liveness.WithMenubarLifecycleLockDir(context.Background(), home, func(lock *liveness.MenubarLifecycleLock) error {
		if err := publishMenubarQuarantineMarker(lock, []byte("complete\n")); err != nil {
			return err
		}
		return publishMenubarQuarantineMarker(lock, []byte("replacement\n"))
	})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(liveness.MenubarQuarantineMarkerPath(home)); err != nil || string(got) != "complete\n" {
		t.Fatalf("marker changed: %q %v", got, err)
	}
	entries, err := os.ReadDir(filepath.Join(home, ".sirsi"))
	if err != nil || len(entries) != 2 {
		t.Fatalf("unexpected staged files: %v %v", entries, err)
	}
}

func TestQuarantineRejectsReplacedDirectoryAndLock(t *testing.T) {
	for _, replace := range []string{"directory", "lock"} {
		t.Run(replace, func(t *testing.T) {
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			err = liveness.WithMenubarLifecycleLockDir(context.Background(), home, func(lock *liveness.MenubarLifecycleLock) error {
				dir := filepath.Join(home, ".sirsi")
				if replace == "directory" {
					if err := os.Rename(dir, dir+"-old"); err != nil {
						return err
					}
					if err := os.Mkdir(dir, 0700); err != nil {
						return err
					}
				} else {
					if err := os.Rename(filepath.Join(dir, "menubar-lifecycle.lock"), filepath.Join(dir, "old-lock")); err != nil {
						return err
					}
					if err := os.WriteFile(filepath.Join(dir, "menubar-lifecycle.lock"), nil, 0600); err != nil {
						return err
					}
				}
				if err := publishMenubarQuarantineMarker(lock, []byte("x")); err == nil {
					t.Error("publication accepted replacement")
				}
				called := false
				if err := quarantineMenubarLocked(lock, func() error { called = true; return nil }); err == nil || called {
					t.Errorf("quarantine accepted replacement: %v, stop called: %t", err, called)
				}
				if err := removeMenubarQuarantineMarker(lock); err == nil {
					t.Error("removal accepted replacement")
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := os.Lstat(liveness.MenubarQuarantineMarkerPath(home)); !os.IsNotExist(err) {
				t.Fatalf("replacement directory modified: %v", err)
			}
		})
	}
}

func TestQuarantineMarkerRemovalAndCollision(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	err = liveness.WithMenubarLifecycleLockDir(context.Background(), home, func(lock *liveness.MenubarLifecycleLock) error {
		if err := publishMenubarQuarantineMarker(lock, []byte("one")); err != nil {
			return err
		}
		if err := removeMenubarQuarantineMarker(lock); err != nil {
			return err
		}
		if err := removeMenubarQuarantineMarker(lock); err != nil {
			return err
		}
		return os.Mkdir(liveness.MenubarQuarantineMarkerPath(home), 0700)
	})
	if err != nil {
		t.Fatal(err)
	}
	called := false
	if err := quarantineMenubar(context.Background(), home, func() error { called = true; return nil }); err == nil || called {
		t.Fatalf("unsafe collision: %v, stop %v", err, called)
	}
}

func TestQuarantineRejectsReplacedHome(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(root, "home")
	if err := os.Mkdir(home, 0700); err != nil {
		t.Fatal(err)
	}
	err = liveness.WithMenubarLifecycleLockDir(context.Background(), home, func(lock *liveness.MenubarLifecycleLock) error {
		if err := os.Rename(home, home+"-old"); err != nil {
			return err
		}
		if err := os.Mkdir(home, 0700); err != nil {
			return err
		}
		called := false
		if err := quarantineMenubarLocked(lock, func() error { called = true; return nil }); err == nil || called {
			t.Errorf("replaced home accepted: error=%v stop=%t", err, called)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(liveness.MenubarQuarantineMarkerPath(home)); !os.IsNotExist(err) {
		t.Fatalf("replacement home modified: %v", err)
	}
	if _, err := os.Lstat(liveness.MenubarQuarantineMarkerPath(home + "-old")); !os.IsNotExist(err) {
		t.Fatalf("old home modified: %v", err)
	}
}

func TestQuarantineSyncFailureDoesNotRequestStop(t *testing.T) {
	for _, existing := range []bool{false, true} {
		t.Run(fmt.Sprintf("existing=%t", existing), func(t *testing.T) {
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			syncErr := errors.New("fixture directory sync failed")
			called, synced := false, false
			err = liveness.WithMenubarLifecycleLockDir(context.Background(), home, func(lock *liveness.MenubarLifecycleLock) error {
				if existing {
					if err := publishMenubarQuarantineMarker(lock, []byte("existing")); err != nil {
						return err
					}
				}
				return quarantineMenubarLockedWithPublisher(lock, func() error { called = true; return nil }, func(lock *liveness.MenubarLifecycleLock, b []byte) error {
					return publishMenubarQuarantineMarkerWithSync(lock, b, func(int) error { synced = true; return syncErr })
				})
			})
			if !errors.Is(err, syncErr) || !strings.Contains(err.Error(), "durability unknown") || !synced || called {
				t.Fatalf("err=%v synced=%t stop=%t", err, synced, called)
			}
			if _, err := os.Stat(liveness.MenubarQuarantineMarkerPath(home)); err != nil {
				t.Fatalf("expected marker after uncertain sync: %v", err)
			}
		})
	}
}

func TestUnquarantineSyncFailureReportsUnknownAfterRemoval(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	syncErr := errors.New("fixture directory sync failed")
	err = liveness.WithMenubarLifecycleLockDir(context.Background(), home, func(lock *liveness.MenubarLifecycleLock) error {
		if err := publishMenubarQuarantineMarker(lock, []byte("fixture")); err != nil {
			return err
		}
		return removeMenubarQuarantineMarkerWithSync(lock, func(int) error { return syncErr })
	})
	if !errors.Is(err, syncErr) || !strings.Contains(err.Error(), "durability unknown") {
		t.Fatalf("error=%v", err)
	}
	if _, err := os.Lstat(liveness.MenubarQuarantineMarkerPath(home)); !os.IsNotExist(err) {
		t.Fatalf("marker after unlink: %v", err)
	}
}
