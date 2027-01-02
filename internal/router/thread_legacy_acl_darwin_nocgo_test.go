//go:build darwin && !cgo

package router

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLegacySaveNoCGORefusesUnverifiableACL(t *testing.T) {
	t.Setenv("SIRSI_ROUTER_STORE_WAKE", "0")
	root := t.TempDir()
	path := filepath.Join(root, "threads.json")
	if err := os.WriteFile(path, []byte(`{"threads":{}}`), 0600); err != nil {
		t.Fatal(err)
	}
	reg, err := LoadThreadRegistry(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := SaveThreadRegistry(root, reg); err == nil || !strings.Contains(err.Error(), "ACL present or unverifiable") {
		t.Fatalf("unverifiable ACL was accepted: %v", err)
	}
	if b, err := os.ReadFile(path); err != nil || !bytes.Equal(b, []byte(`{"threads":{}}`)) {
		t.Fatalf("refusal changed original: %v", err)
	}
	newRoot := t.TempDir()
	if err := SaveThreadRegistry(newRoot, &ThreadRegistry{Threads: map[string]*Thread{}}); err == nil || !strings.Contains(err.Error(), "ACL present or unverifiable") {
		t.Fatalf("unverifiable new-file ACL was accepted: %v", err)
	}
	if _, err := os.Stat(filepath.Join(newRoot, "threads.json")); !os.IsNotExist(err) {
		t.Fatalf("refusal created a registry: %v", err)
	}
}
