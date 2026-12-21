package maat

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestTryReadPreflightReceiptRefusesBusyRegistry(t *testing.T) {
	root := privateMemoryStoreRoot(t)
	store, err := OpenStore(root)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	receipt, err := store.Preflight(testScope())
	if err != nil {
		t.Fatal(err)
	}
	retained, err := store.RetainPreflightReceipt(receipt)
	if err != nil {
		t.Fatal(err)
	}
	fd, err := unix.Open(filepath.Join(root, ".lock"), unix.O_RDWR|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd)
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	defer unix.Flock(fd, unix.LOCK_UN)
	done := make(chan error, 1)
	go func() {
		_, err := store.TryReadPreflightReceipt(retained.Reference().ReceiptSHA256)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("busy registry was accepted")
		}
	case <-time.After(2 * time.Second):
		_ = unix.Flock(fd, unix.LOCK_UN)
		<-done
		t.Fatal("read waited for a busy registry")
	}
	if err := unix.Flock(fd, unix.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	read, err := store.TryReadPreflightReceipt(retained.Reference().ReceiptSHA256)
	if err != nil || read.ReceiptSHA256 != retained.Reference().ReceiptSHA256 || read.ActionAuthorized {
		t.Fatalf("read after unlock: %+v %v", read, err)
	}
}

func TestTryOpenDefaultStoreRefusesBusyInitializationLock(t *testing.T) {
	home := defaultStoreTestHome(t)
	if err := os.Chmod(home, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := initializeDefaultStoreAt(home); err != nil {
		t.Fatal(err)
	}
	parentFD, err := openDefaultStoreParent(home, false)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(parentFD)
	fd, err := openBootstrapLock(parentFD, false)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd)
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	defer unix.Flock(fd, unix.LOCK_UN)
	done := make(chan error, 1)
	go func() {
		store, err := openDefaultStoreAtMode(home, unix.LOCK_SH|unix.LOCK_NB)
		if store != nil {
			_ = store.Close()
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("busy initialization lock was accepted")
		}
	case <-time.After(2 * time.Second):
		_ = unix.Flock(fd, unix.LOCK_UN)
		<-done
		t.Fatal("open waited for a busy initialization lock")
	}
	if err := unix.Flock(fd, unix.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	store, err := openDefaultStoreAtMode(home, unix.LOCK_SH|unix.LOCK_NB)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
}
