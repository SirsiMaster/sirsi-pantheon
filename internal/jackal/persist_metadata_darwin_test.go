//go:build darwin

package jackal

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestPersistPreservesExtendedAttributes(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if err := Persist(&ScanResult{}, 0); err != nil {
		t.Fatal(err)
	}
	const key = "org.sirsi.test"
	if err := unix.Setxattr(LatestScanPath(), key, []byte("retained"), 0); err != nil {
		t.Fatal(err)
	}
	if err := Persist(&ScanResult{RulesRan: 1}, 0); err != nil {
		t.Fatal(err)
	}
	data := make([]byte, 64)
	n, err := unix.Getxattr(LatestScanPath(), key, data)
	if err != nil {
		t.Fatal(err)
	}
	if string(data[:n]) != "retained" {
		t.Fatalf("xattr = %q", data[:n])
	}
}

func TestPersistPreservesACL(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if err := Persist(&ScanResult{}, 0); err != nil {
		t.Fatal(err)
	}
	path := LatestScanPath()
	if out, err := exec.Command("chmod", "+a", "everyone deny execute", path).CombinedOutput(); err != nil {
		t.Fatalf("set ACL: %v: %s", err, out)
	}
	readACL := func() string {
		out, err := exec.Command("ls", "-le", path).CombinedOutput()
		if err != nil {
			t.Fatalf("read ACL: %v: %s", err, out)
		}
		lines := strings.Split(string(out), "\n")
		return strings.Join(lines[1:], "\n")
	}
	before := readACL()
	if !strings.Contains(before, "deny execute") {
		t.Fatalf("missing ACL: %q", before)
	}
	if err := Persist(&ScanResult{RulesRan: 1}, 0); err != nil {
		t.Fatal(err)
	}
	if after := readACL(); after != before {
		t.Fatalf("ACL changed: before %q after %q", before, after)
	}
}

func TestDenyDeleteACLLeavesNoStagedScan(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if err := Persist(&ScanResult{RulesRan: 1}, 0); err != nil {
		t.Fatal(err)
	}
	path := LatestScanPath()
	if out, err := exec.Command("chmod", "+a", "everyone deny delete", path).CombinedOutput(); err != nil {
		t.Fatalf("set ACL: %v: %s", err, out)
	}
	t.Cleanup(func() { _ = exec.Command("chmod", "-N", path).Run() })
	writable, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatalf("previous in-place writer was not permitted: %v", err)
	}
	if err := writable.Close(); err != nil {
		t.Fatal(err)
	}
	if err := Persist(&ScanResult{RulesRan: 2}, 0); err == nil {
		t.Fatal("expected rename to be denied")
	}
	got, err := LoadLatest()
	if err != nil {
		t.Fatal(err)
	}
	if got.RulesRan != 1 {
		t.Fatalf("original scan changed: %d", got.RulesRan)
	}
	entries, err := os.ReadDir(FindingsDir())
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 || entries[0].Name() != "latest-scan.json" || entries[1].Name() != "latest-scan.json.lock" {
		t.Fatalf("staging leak: %v", entries)
	}
}

func TestScanLockSerializesWriters(t *testing.T) {
	path := filepath.Join(t.TempDir(), "latest-scan.json")
	entered := make(chan struct{})
	release := make(chan struct{})
	firstDone := make(chan error, 1)
	go func() { firstDone <- withScanLock(path, func() error { close(entered); <-release; return nil }) }()
	<-entered
	secondEntered := make(chan struct{})
	secondDone := make(chan error, 1)
	go func() { secondDone <- withScanLock(path, func() error { close(secondEntered); return nil }) }()
	select {
	case <-secondEntered:
		t.Fatal("second writer entered while first held lock")
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	if err := <-firstDone; err != nil {
		t.Fatal(err)
	}
	select {
	case <-secondEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("second writer did not acquire lock")
	}
	if err := <-secondDone; err != nil {
		t.Fatal(err)
	}
}

func TestCopyFallbackPreservesMetadata(t *testing.T) {
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "source"), filepath.Join(dir, "copy")
	if err := os.WriteFile(src, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := unix.Setxattr(src, "org.sirsi.test", []byte("retained"), 0); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("chmod", "+a", "everyone deny execute", src).CombinedOutput(); err != nil {
		t.Fatalf("set ACL: %v: %s", err, out)
	}
	info, err := os.Lstat(src)
	if err != nil {
		t.Fatal(err)
	}
	f, err := createReplacementScanWith(src, dst, info, func(string, string, int) error { return unix.ENOTSUP })
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	attr := make([]byte, 32)
	n, err := unix.Getxattr(dst, "org.sirsi.test", attr)
	if err != nil || string(attr[:n]) != "retained" {
		t.Fatalf("xattr %q: %v", attr[:n], err)
	}
	out, err := exec.Command("ls", "-le", dst).CombinedOutput()
	if err != nil || !strings.Contains(string(out), "deny execute") {
		t.Fatalf("ACL %s: %v", out, err)
	}
	got, err := os.Stat(dst)
	if err != nil {
		t.Fatal(err)
	}
	if got.Mode().Perm() != 0600 {
		t.Fatalf("mode %o", got.Mode().Perm())
	}
}
