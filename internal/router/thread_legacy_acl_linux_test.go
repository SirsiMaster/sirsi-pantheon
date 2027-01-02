//go:build linux

package router

import (
	"bytes"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func TestLegacySaveRefusesLinuxACL(t *testing.T) {
	// Linux's POSIX ACL xattr uses little-endian version and entries. The
	// named user makes this an extended ACL even when its mask is restrictive.
	acl := make([]byte, 4+5*8)
	binary.LittleEndian.PutUint32(acl, 2)
	for i, e := range []struct {
		tag, perm uint16
		id        uint32
	}{
		{1, 6, ^uint32(0)}, {2, 4, 65534}, {4, 4, ^uint32(0)}, {16, 4, ^uint32(0)}, {32, 4, ^uint32(0)},
	} {
		off := 4 + i*8
		binary.LittleEndian.PutUint16(acl[off:], e.tag)
		binary.LittleEndian.PutUint16(acl[off+2:], e.perm)
		binary.LittleEndian.PutUint32(acl[off+4:], e.id)
	}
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
			target, attribute := path, "system.posix_acl_access"
			if inherited {
				target, attribute = root, "system.posix_acl_default"
			}
			if err := unix.Setxattr(target, attribute, acl, 0); err != nil {
				if errors.Is(err, unix.EOPNOTSUPP) {
					t.Skipf("fixture filesystem lacks ACL support: %v", err)
				}
				t.Fatalf("set disposable ACL: %v", err)
			}
			var stagedSize int64 = -1
			probe := func(f *os.File) bool {
				if inherited && strings.HasPrefix(filepath.Base(f.Name()), ".threads.json-") && stagedSize < 0 {
					if info, err := f.Stat(); err == nil {
						stagedSize = info.Size()
					} else {
						t.Errorf("stat staged fixture: %v", err)
					}
				}
				return legacyNoExtendedACL(f)
			}
			if err := saveLegacyThreadRegistryWithACL(root, reg, probe); err == nil || !strings.Contains(err.Error(), "ACL present or unverifiable") {
				t.Fatalf("save did not refuse ACL: %v", err)
			}
			if inherited && stagedSize != 0 {
				t.Fatalf("inherited ACL was checked after writing %d bytes", stagedSize)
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

func TestLegacySaveRefusesLinuxXattrAndSpecialMode(t *testing.T) {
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
				if err := unix.Setxattr(path, "user.sirsi_fixture", []byte("fixture"), 0); err != nil {
					if errors.Is(err, unix.EOPNOTSUPP) {
						t.Skipf("fixture filesystem lacks xattrs: %v", err)
					}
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
					t.Fatal("fixture did not retain set-user-ID bit")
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
				n, err := unix.Getxattr(path, "user.sirsi_fixture", value)
				if err != nil || string(value[:n]) != "fixture" {
					t.Fatalf("refusal changed xattr: %v", err)
				}
			}
		})
	}
}
