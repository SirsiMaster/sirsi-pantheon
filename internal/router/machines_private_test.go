package router

import (
	"os"
	"path/filepath"
	"testing"
)

// Addresses are filled from the private peer file, which wins over machines.json. Without a usable
// file, identity still works and an addressless registry renders no allowlist.
func TestLoadMachinesPrivateAddresses(t *testing.T) {
	root := t.TempDir()
	const registry = `{"machines":[
		{"id":"M1","model":"model-1","tailscale":"100.64.0.1","lan":"old-lan","registered_at":"t","admitted_by":"ra"},
		{"id":"M5","model":"model-5","registered_at":"t","admitted_by":"ra"}]}`
	if err := os.WriteFile(filepath.Join(root, "machines.json"), []byte(registry), 0o600); err != nil {
		t.Fatal(err)
	}
	peers := filepath.Join(t.TempDir(), peerFleetFileName)
	old := peerFleetPathFn
	peerFleetPathFn = func() (string, error) { return peers, nil }
	t.Cleanup(func() { peerFleetPathFn = old })

	load := func() []Machine {
		t.Helper()
		ms, err := LoadMachines(root)
		if err != nil {
			t.Fatal(err)
		}
		return ms
	}
	check := func(state string, ms []Machine, id, tail, lan string) {
		t.Helper()
		m := machineByID(ms, id)
		if m == nil || m.Tailscale != tail || m.LAN != lan {
			t.Fatalf("%s: %s = %+v, want tailscale %q lan %q", state, id, m, tail, lan)
		}
	}

	// Negative control: no file, then an invalid one (group-readable).
	for _, state := range []string{"missing", "invalid"} {
		if state == "invalid" {
			if err := os.WriteFile(peers, []byte(`{"peers":{"M5":{"dest":"u@a","alias":"a","hosts":["100.64.0.5"]}}}`), 0o644); err != nil {
				t.Fatal(err)
			}
			// The negative control must really be group-readable even when the
			// supervisor launches tests with a restrictive umask.
			if err := os.Chmod(peers, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		ms := load()
		check(state, ms, "M1", "100.64.0.1", "old-lan")
		check(state, ms, "M5", "", "")
		if id, why := recognizeSelf(ms, "model-5", "", ""); id != "M5" {
			t.Fatalf("%s: identity by model: %q (%s)", state, id, why)
		}
		if got, err := machineTailnetDomains(ms[1:]); err == nil {
			t.Fatalf("%s: addressless registry rendered %q", state, got)
		}
	}

	if err := os.Chmod(peers, 0o600); err != nil {
		t.Fatal(err)
	}
	ms := load()
	check("valid", ms, "M5", "100.64.0.5", "")
	check("valid, not listed", ms, "M1", "100.64.0.1", "old-lan")

	const both = `{"peers":{"M1":{"dest":"u@a","alias":"a","hosts":["100.64.1.1","a.local"]},
		"M5":{"dest":"u@b","alias":"b","hosts":["100.64.0.5","b.local"]}}}`
	if err := os.WriteFile(peers, []byte(both), 0o600); err != nil {
		t.Fatal(err)
	}
	ms = load()
	check("preferred", ms, "M1", "100.64.1.1", "old-lan")
	check("filled", ms, "M5", "100.64.0.5", "b.local")
	got, err := machineTailnetDomains(ms)
	if want := `"100.64.1.1"="allow","100.64.0.5"="allow"`; err != nil || got != want {
		t.Fatalf("allowlist = %q, %v", got, err)
	}
}
