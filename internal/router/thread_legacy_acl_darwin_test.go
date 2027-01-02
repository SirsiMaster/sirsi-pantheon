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
