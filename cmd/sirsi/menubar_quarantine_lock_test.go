//go:build darwin || linux

package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/liveness"
)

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
	dir := t.TempDir()
	path := filepath.Join(dir, "marker")
	if err := publishMenubarQuarantineMarker(path, []byte("complete\n")); err != nil {
		t.Fatal(err)
	}
	if err := publishMenubarQuarantineMarker(path, []byte("replacement\n")); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "complete\n" {
		t.Fatalf("marker changed: %q %v", got, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != "marker" {
		t.Fatalf("unexpected staged files: %v %v", entries, err)
	}
}
