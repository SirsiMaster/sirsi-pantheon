//go:build darwin && !cgo

package router

import (
	"os"
	"path/filepath"
	"testing"
	"unsafe"
)

func TestLegacyNoCGOACLABIAndInvalidFD(t *testing.T) {
	if unsafe.Sizeof(legacyACLAttrList{}) != 24 || unsafe.Offsetof(legacyACLAttrList{}.common) != 4 || unsafe.Sizeof(legacyACLResult{}) != 12 {
		t.Fatal("unexpected Darwin fgetattrlist structure layout")
	}
	f, err := os.Create(filepath.Join(t.TempDir(), "fixture"))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if legacyNoExtendedACL(f) {
		t.Fatal("closed descriptor accepted")
	}
}

func TestLegacyNoCGOLifecycle(t *testing.T) {
	t.Setenv("SIRSI_ROUTER_STORE_WAKE", "0")
	t.Setenv("SIRSI_ROUTER_URL", "")
	t.Setenv("SIRSI_ROUTER_TOKEN", "")
	root := t.TempDir()
	path := filepath.Join(root, "threads.json")
	thread, err := RegisterThread(root, &Thread{AgentID: "fixture-lane", Surface: "fixture", MachineID: "fixture-machine"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Heartbeat(root, thread.ThreadID, HeartbeatUpdate{Status: ThreadStatusIdle}); err != nil {
		t.Fatal(err)
	}
	if _, err := CloseThread(root, thread.ThreadID); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("new registry mode: %v %v", info, err)
	}
	reg, err := LoadThreadRegistry(root)
	if err != nil || reg.Threads[thread.ThreadID] == nil || reg.Threads[thread.ThreadID].Status != ThreadStatusClosed {
		t.Fatalf("lifecycle did not persist: %v", err)
	}
}

func BenchmarkLegacyNoCGOSave(b *testing.B) {
	b.Setenv("SIRSI_ROUTER_STORE_WAKE", "0")
	root := b.TempDir()
	reg := &ThreadRegistry{Threads: map[string]*Thread{}}
	if err := SaveThreadRegistry(root, reg); err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := SaveThreadRegistry(root, reg); err != nil {
			b.Fatal(err)
		}
	}
}
