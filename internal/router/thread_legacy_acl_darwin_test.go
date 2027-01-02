//go:build darwin

package router

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func TestLegacySaveRefusesDarwinACL(t *testing.T) {
	for _, inherited := range []bool{false, true} {
		name := "explicit"
		if inherited {
			name = "inherited-temp"
		}
		t.Run(name, func(t *testing.T) {
			t.Setenv("SIRSI_ROUTER_STORE_WAKE", "0")
			root := t.TempDir()
			path := filepath.Join(root, "threads.json")
			original := []byte(`{"threads":{}}`)
			if err := os.WriteFile(path, original, 0644); err != nil {
				t.Fatal(err)
			}
			reg, err := LoadThreadRegistry(root)
			if err != nil {
				t.Fatal(err)
			}
			target, rule := path, "everyone allow read"
			if inherited {
				target, rule = root, "everyone allow list,search,readattr,readextattr,readsecurity,file_inherit,directory_inherit"
			}
			if out, err := exec.Command("/bin/chmod", "+a", rule, target).CombinedOutput(); err != nil {
				t.Fatalf("set disposable ACL: %v: %s", err, out)
			}
			if err := SaveThreadRegistry(root, reg); err == nil || !strings.Contains(err.Error(), "ACL present or unverifiable") {
				t.Fatalf("save did not refuse ACL: %v", err)
			}
			got, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(got, original) {
				t.Fatalf("refusal changed file: %v", err)
			}
			entries, err := os.ReadDir(root)
			if err != nil || len(entries) != 1 || entries[0].Name() != "threads.json" {
				t.Fatalf("temporary file remained: %v %v", entries, err)
			}
		})
	}
}

func TestLegacySaveRefusesDarwinACLWithXattr(t *testing.T) {
	t.Setenv("SIRSI_ROUTER_STORE_WAKE", "0")
	root := t.TempDir()
	path := filepath.Join(root, "threads.json")
	original := []byte(`{"threads":{}}`)
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	reg, err := LoadThreadRegistry(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := unix.Setxattr(path, "com.sirsi.fixture", []byte("fixture"), 0); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("/bin/chmod", "+a", "everyone allow read", path).CombinedOutput(); err != nil {
		t.Fatalf("set disposable ACL: %v: %s", err, out)
	}
	if err := SaveThreadRegistry(root, reg); err == nil || !strings.Contains(err.Error(), "ACL present or unverifiable") {
		t.Fatalf("save did not refuse ACL with xattr: %v", err)
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, original) {
		t.Fatalf("refusal changed file: %v", err)
	}
}

func TestLegacySaveInheritedACLBeforeWrite(t *testing.T) {
	t.Setenv("SIRSI_ROUTER_STORE_WAKE", "0")
	root := t.TempDir()
	path := filepath.Join(root, "threads.json")
	original := []byte(`{"threads":{},"future":"sensitive-fixture"}`)
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	reg, err := LoadThreadRegistry(root)
	if err != nil {
		t.Fatal(err)
	}
	rule := "everyone allow list,search,readattr,readextattr,readsecurity,file_inherit,directory_inherit"
	if out, err := exec.Command("/bin/chmod", "+a", rule, root).CombinedOutput(); err != nil {
		t.Fatalf("set disposable inherited ACL: %v: %s", err, out)
	}
	var sawStage bool
	var stagedSize int64 = -1
	probe := func(f *os.File) bool {
		allowed := legacyNoExtendedACL(f)
		if strings.HasPrefix(filepath.Base(f.Name()), ".threads.json-") && !sawStage {
			sawStage = true
			info, err := f.Stat()
			if err != nil {
				t.Errorf("stat staged fixture: %v", err)
			} else {
				stagedSize = info.Size()
			}
			if allowed {
				t.Error("fixture did not produce the intended inherited ACL")
			}
		}
		return allowed
	}
	if err := saveLegacyThreadRegistryWithACL(root, reg, probe); err == nil || !strings.Contains(err.Error(), "temp threads.json ACL") {
		t.Fatalf("save did not refuse inherited staged ACL: %v", err)
	}
	if !sawStage || stagedSize != 0 {
		t.Fatalf("ACL was checked after sensitive bytes: seen=%v size=%d", sawStage, stagedSize)
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, original) {
		t.Fatalf("refusal changed original: %v", err)
	}
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 1 || entries[0].Name() != "threads.json" {
		t.Fatalf("staged fixture remained: %v %v", entries, err)
	}
}

func TestLegacySaveRefusesDarwinXattrAndSpecialMode(t *testing.T) {
	for _, kind := range []string{"xattr-only", "special-mode"} {
		t.Run(kind, func(t *testing.T) {
			t.Setenv("SIRSI_ROUTER_STORE_WAKE", "0")
			root := t.TempDir()
			path := filepath.Join(root, "threads.json")
			original := []byte(`{"threads":{}}`)
			if err := os.WriteFile(path, original, 0600); err != nil {
				t.Fatal(err)
			}
			if kind == "xattr-only" {
				if err := unix.Setxattr(path, "com.sirsi.fixture", []byte("fixture"), 0); err != nil {
					t.Fatal(err)
				}
			} else if err := os.Chmod(path, 0644|os.ModeSetuid); err != nil {
				t.Fatal(err)
			}
			before, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			reg, err := LoadThreadRegistry(root)
			if err != nil {
				t.Fatal(err)
			}
			want := "extended attributes present or unverifiable"
			if kind == "special-mode" {
				want = "special mode bits cannot be preserved"
				if before.Mode()&os.ModeSetuid == 0 {
					t.Fatal("fixture did not retain its set-user-ID bit")
				}
			}
			if err := SaveThreadRegistry(root, reg); err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("save did not refuse %s: %v", kind, err)
			}
			after, err := os.Stat(path)
			if err != nil || after.Mode() != before.Mode() {
				t.Fatalf("refusal changed mode: %v", err)
			}
			if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, original) {
				t.Fatalf("refusal changed file: %v", err)
			}
			if kind == "xattr-only" {
				value := make([]byte, 32)
				n, err := unix.Getxattr(path, "com.sirsi.fixture", value)
				if err != nil || string(value[:n]) != "fixture" {
					t.Fatalf("refusal changed xattr: %v", err)
				}
			}
		})
	}
}
