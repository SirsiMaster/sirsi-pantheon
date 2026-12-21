package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/maat"
	"golang.org/x/sys/unix"
)

// snapshotSyntheticStore compares names, content and stable metadata; it does
// not claim access-time or external filesystem durability verification.
func snapshotSyntheticStore(t *testing.T, root string) map[string]string {
	t.Helper()
	out := make(map[string]string)
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		entry := fmt.Sprintf("%s/%d/%d", info.Mode(), info.Size(), info.ModTime().UnixNano())
		if info.Mode().IsRegular() {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			entry += fmt.Sprintf("/%x", sha256.Sum256(data))
		}
		out[rel] = entry
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestMaatReceiptNoWaitRefusesBusyLocksAndPreservesReceipt(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	oldSHA, oldStore, oldNoWait, oldRecover, oldConfirm, oldPrepared, oldJSON, oldGlobal := maatMemoryReceiptSHA, maatMemoryReceiptStore, maatMemoryReceiptNoWait, maatMemoryReceiptRecover, maatMemoryReceiptConfirm, maatMemoryPreparedTarget, maatJSON, JsonOutput
	t.Cleanup(func() {
		maatMemoryReceiptSHA, maatMemoryReceiptStore, maatMemoryReceiptNoWait, maatMemoryReceiptRecover, maatMemoryReceiptConfirm, maatMemoryPreparedTarget, maatJSON, JsonOutput = oldSHA, oldStore, oldNoWait, oldRecover, oldConfirm, oldPrepared, oldJSON, oldGlobal
	})
	if _, err = maat.InitializeDefaultStore(); err != nil {
		t.Fatal(err)
	}
	store, err := maat.OpenDefaultStore()
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := store.Preflight(maat.Scope{Component: "pantheon", Profile: "local-macos", Operation: "inert-nowait-test"})
	if err != nil {
		t.Fatal(err)
	}
	retained, err := store.RetainPreflightReceipt(receipt)
	if err != nil {
		t.Fatal(err)
	}
	if err = store.Close(); err != nil {
		t.Fatal(err)
	}
	maatMemoryReceiptSHA, maatMemoryReceiptStore, maatMemoryReceiptNoWait = retained.Reference().ReceiptSHA256, "", true
	maatMemoryReceiptRecover, maatMemoryReceiptConfirm, maatMemoryPreparedTarget, maatJSON, JsonOutput = false, false, "", false, false
	root := filepath.Join(home, ".sirsi", "maat", "failure-memory")
	for _, fixture := range []struct{ path, store string }{
		{filepath.Join(home, ".sirsi", "maat", "failure-memory.bootstrap.lock"), ""},
		{filepath.Join(root, ".lock"), ""},
		{filepath.Join(root, ".lock"), root},
	} {
		path := fixture.path
		maatMemoryReceiptStore = fixture.store
		f, openErr := os.OpenFile(path, os.O_RDWR, 0)
		if openErr != nil {
			t.Fatal(openErr)
		}
		if lockErr := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); lockErr != nil {
			_ = f.Close()
			t.Fatal(lockErr)
		}
		before := snapshotSyntheticStore(t, filepath.Join(home, ".sirsi", "maat"))
		done := make(chan error, 1)
		go func() { done <- maatFailureMemoryReceiptCmd.RunE(maatFailureMemoryReceiptCmd, nil) }()
		select {
		case got := <-done:
			if got == nil {
				t.Fatalf("busy lock %s returned success", path)
			}
		case <-time.After(2 * time.Second):
			_ = unix.Flock(int(f.Fd()), unix.LOCK_UN)
			<-done
			_ = f.Close()
			t.Fatalf("no-wait blocked on %s", path)
		}
		after := snapshotSyntheticStore(t, filepath.Join(home, ".sirsi", "maat"))
		if !reflect.DeepEqual(before, after) {
			_ = unix.Flock(int(f.Fd()), unix.LOCK_UN)
			_ = f.Close()
			t.Fatal("busy read changed synthetic store bytes or stable metadata")
		}
		if unlockErr := unix.Flock(int(f.Fd()), unix.LOCK_UN); unlockErr != nil {
			_ = f.Close()
			t.Fatal(unlockErr)
		}
		if closeErr := f.Close(); closeErr != nil {
			t.Fatal(closeErr)
		}
	}
	maatMemoryReceiptStore = ""
	maatJSON = true
	var result maat.PreflightReceiptRead
	stdout := captureStdout(t, func() {
		if readErr := maatFailureMemoryReceiptCmd.RunE(maatFailureMemoryReceiptCmd, nil); readErr != nil {
			t.Fatal(readErr)
		}
	})
	if err = json.Unmarshal([]byte(stdout), &result); err != nil {
		t.Fatal(err)
	}
	if result.ReceiptSHA256 != retained.Reference().ReceiptSHA256 || result.Freshness != "historical" || result.ActionAuthorized {
		t.Fatalf("bad read after unlock: %+v", result)
	}
	maatMemoryReceiptRecover, maatMemoryReceiptConfirm = true, true
	maatMemoryReceiptStore = filepath.Join(home, "not-an-existing-store")
	if err = maatFailureMemoryReceiptCmd.RunE(maatFailureMemoryReceiptCmd, nil); err == nil || !strings.Contains(err.Error(), "no-wait is read-only") {
		t.Fatalf("no-wait recovery did not refuse before opening custody: %v", err)
	}
}
