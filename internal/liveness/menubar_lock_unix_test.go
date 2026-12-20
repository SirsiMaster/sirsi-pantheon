//go:build darwin || linux

package liveness

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestMenubarLockChild(t *testing.T) {
	home := os.Getenv("PANTHEON_LOCK_TEST_HOME")
	if home == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err := WithMenubarLifecycleLock(ctx, home, func() error {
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
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestMenubarLockAcrossProcesses(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	child := exec.Command(exe, "-test.run=^TestMenubarLockChild$")
	child.Env = append(os.Environ(), "PANTHEON_LOCK_TEST_HOME="+home)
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
			t.Fatal("child did not acquire lock")
		}
		time.Sleep(20 * time.Millisecond)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	called := false
	err = WithMenubarLifecycleLock(ctx, home, func() error { called = true; return nil })
	cancel()
	if !errors.Is(err, context.DeadlineExceeded) || called {
		t.Fatalf("contended lock = %v, operation called = %v", err, called)
	}
	if err := os.WriteFile(filepath.Join(home, "release"), []byte("release"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := child.Wait(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel = context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := WithMenubarLifecycleLock(ctx, home, func() error { called = true; return nil }); err != nil || !called {
		t.Fatalf("released lock = %v, operation called = %v", err, called)
	}
}

func TestMenubarLockRejectsSymlinksAndUnsafeMode(t *testing.T) {
	for _, which := range []string{"directory-symlink", "file-symlink", "file-mode"} {
		t.Run(which, func(t *testing.T) {
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(home, ".sirsi")
			if which == "directory-symlink" {
				if err := os.Symlink(t.TempDir(), dir); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := os.Mkdir(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				path := filepath.Join(dir, "menubar-lifecycle.lock")
				if which == "file-symlink" {
					if err := os.Symlink(filepath.Join(home, "target"), path); err != nil {
						t.Fatal(err)
					}
				} else {
					if err := os.WriteFile(path, nil, 0o600); err != nil {
						t.Fatal(err)
					}
					if err := os.Chmod(path, 0o644); err != nil {
						t.Fatal(err)
					}
				}
			}
			called := false
			err = WithMenubarLifecycleLock(context.Background(), home, func() error { called = true; return nil })
			if err == nil || called {
				t.Fatalf("unsafe lock = %v, operation called = %v", err, called)
			}
		})
	}
}

func TestMenubarLockCancelledBeforeCreation(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	called := false
	if err := WithMenubarLifecycleLock(ctx, home, func() error { called = true; return nil }); !errors.Is(err, context.Canceled) || called {
		t.Fatalf("canceled lock = %v, operation called = %v", err, called)
	}
	if _, err := os.Stat(filepath.Join(home, ".sirsi")); !os.IsNotExist(err) {
		t.Fatalf("canceled lock changed home: %v", err)
	}
}

func TestMenubarLockReleasedAfterChildCrash(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	child := exec.Command(exe, "-test.run=^TestMenubarLockChild$")
	child.Env = append(os.Environ(), "PANTHEON_LOCK_TEST_HOME="+home)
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
			t.Fatal("child did not acquire lock")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := child.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = child.Wait()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	called := false
	if err := WithMenubarLifecycleLock(ctx, home, func() error { called = true; return nil }); err != nil || !called {
		t.Fatalf("lock after child crash = %v, operation called = %v", err, called)
	}
}
