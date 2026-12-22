package router

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// The duty reads only the machine registry (or the built-in table) and the thread rows; it uses no path of the
// running binary or of a checkout. So it behaves the same from a checkout, /Applications/Pantheon.app or
// /usr/local/libexec. This runs it with NO machines.json at all, as an app-bundle Horus with a bare router
// root would see it, as the M5 (hostname "Mac"), against the three real rows.
// useMadeUpBuiltinIDs swaps the built-in fingerprint table for the made-up rows' fingerprints, so the
// no-registry path can be exercised without any real id in the source.
func useMadeUpBuiltinIDs(t *testing.T) {
	t.Helper()
	old := builtinMachineIDs
	builtinMachineIDs = realRegistry()
	t.Cleanup(func() { builtinMachineIDs = old })
}

func TestRunPeerHealDutyWorksWithoutACheckoutRegistry(t *testing.T) {
	useMadeUpBuiltinIDs(t)
	useFleetPeers(t)
	root := newTestRouterRoot(t) // no machines.json here
	oldHW, oldHost := hwModelFn, hostnameFn
	oldID := getMachineIDFn()
	peerHealOnce, peerHealer = sync.Once{}, nil
	t.Cleanup(func() {
		hwModelFn, hostnameFn = oldHW, oldHost
		setMachineIDFn(oldID)
		peerHealOnce, peerHealer = sync.Once{}, nil
	})
	hwModelFn = func() string { return "Mac17,6" }
	hostnameFn = func() (string, error) { return "Mac", nil }
	setMachineIDFn(func() string { return realRows[1].MachineID })

	now := time.Now().UTC()
	reg := &ThreadRegistry{Threads: map[string]*Thread{}}
	for _, r := range realRows {
		reg.Threads[r.ThreadID] = &Thread{ThreadID: r.ThreadID, AgentID: SupervisorAgentID, Surface: SupervisorSurface,
			Status: ThreadStatusActive, StartedAt: now.Add(-time.Hour), LastSeenAt: now, Host: r.Host, MachineID: r.MachineID}
	}
	if err := SaveThreadRegistry(root, reg); err != nil {
		t.Fatal(err)
	}

	if err := RunPeerHealDuty(root, ""); err != nil {
		t.Fatalf("duty must pass without a registry file: %v", err)
	}
	b, err := os.ReadFile(peerStatePath(root))
	if err != nil {
		t.Fatalf("the duty must record its pass: %v", err)
	}
	var snap PeerSnapshot
	if err := json.Unmarshal(b, &snap); err != nil {
		t.Fatal(err)
	}
	if snap.Self != "M5" || len(snap.Peers) != 2 {
		t.Fatalf("snapshot = %+v, want self M5 and peers M1 and M5-Studio", snap)
	}

	// peer-status uses the same code path and shows the M5 row placed on M5
	st, err := CollectPeerStatus(context.Background(), root, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if st.Self != "M5" || !strings.Contains(st.RegistryNote, "built-in") || len(st.Unplaced) != 0 {
		t.Fatalf("status = %+v", st)
	}
	for _, m := range st.Macs {
		if m.Row == nil {
			t.Errorf("%s has no row placed", m.Machine)
		}
	}
	// the status JSON and the saved snapshot never carry a raw machine id
	out, _ := json.Marshal(st)
	for _, r := range realRows {
		if strings.Contains(string(out), r.MachineID) || strings.Contains(string(b), r.MachineID) {
			t.Fatalf("a raw machine id leaked into the status output or snapshot (row %s)", r.ThreadID)
		}
	}

	// kill switch
	t.Setenv(EnvPeerHeal, "0")
	if err := os.Remove(peerStatePath(root)); err != nil {
		t.Fatal(err)
	}
	if err := RunPeerHealDuty(root, ""); err != nil || fileExists(peerStatePath(root)) {
		t.Fatalf("SIRSI_PEER_HEAL=0 must make the duty a no-op (err %v)", err)
	}
}

func TestPeerStatusWouldActComesFromTheLastPass(t *testing.T) {
	useMadeUpBuiltinIDs(t)
	root := newTestRouterRoot(t)
	oldHW, oldHost := hwModelFn, hostnameFn
	oldID := getMachineIDFn()
	t.Cleanup(func() { hwModelFn, hostnameFn = oldHW, oldHost; setMachineIDFn(oldID) })
	hwModelFn = func() string { return "Mac17,6" }
	hostnameFn = func() (string, error) { return "Mac", nil }
	setMachineIDFn(func() string { return realRows[1].MachineID })
	now := time.Now().UTC()
	reg := &ThreadRegistry{Threads: map[string]*Thread{}}
	for _, r := range realRows {
		reg.Threads[r.ThreadID] = &Thread{ThreadID: r.ThreadID, AgentID: SupervisorAgentID, Status: ThreadStatusActive,
			StartedAt: now, LastSeenAt: now, Host: r.Host, MachineID: r.MachineID}
	}
	if err := SaveThreadRegistry(root, reg); err != nil {
		t.Fatal(err)
	}
	// no pass recorded yet: unknown, never a guess
	st, err := CollectPeerStatus(context.Background(), root, now)
	if err != nil || !strings.HasPrefix(st.Macs[0].WouldAct, "unknown") {
		t.Fatalf("before any pass: %+v %v", st, err)
	}
	writePeerSnapshot(root, PeerSnapshot{UpdatedAt: now, Self: "M5", Peers: map[string]PeerSnapshotPeer{
		"M1": {Verdict: "YES: silent and this Mac is next to act"}, "M5-Studio": {Verdict: "no: beating"}}})
	st, _ = CollectPeerStatus(context.Background(), root, now)
	got := map[string]string{}
	for _, m := range st.Macs {
		got[m.Machine] = m.WouldAct
	}
	if !strings.HasPrefix(got["M1"], "YES") || got["M5-Studio"] != "no: beating" || !strings.HasPrefix(got["M5"], "n/a") {
		t.Fatalf("would-act = %v", got)
	}
	// a pass older than 3 minutes is not shown as current
	st, _ = CollectPeerStatus(context.Background(), root, now.Add(10*time.Minute))
	if !strings.HasPrefix(st.Macs[0].WouldAct, "unknown") {
		t.Fatalf("stale pass shown as current: %v", st.Macs[0].WouldAct)
	}
}
