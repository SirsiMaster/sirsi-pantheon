package router

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLaneQuarantine(t *testing.T) {
	root := openGateEnv(t)
	home, _ := os.UserHomeDir()
	if err := os.WriteFile(filepath.Join(root, "agents.json"),
		[]byte(`{"agents":{"gate-agent":{"id":"gate-agent","type":"claude"},"other":{"id":"other","type":"claude"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", "nobody", "../x", "a/b"} {
		if QuarantineLane(root, home, bad, "why") == nil {
			t.Errorf("quarantine accepted bad id %q", bad)
		}
		if UnquarantineLane(home, bad) == nil {
			t.Errorf("unquarantine accepted bad id %q", bad)
		}
	}
	if QuarantineLane(root, home, "gate-agent", "  ") == nil {
		t.Error("quarantine accepted an empty reason")
	}

	var latch dispatchGateLatch
	gates := func() dispatchDecision { return dispatchGatesOpen(baseGateInput(root), &latch) }
	logs := captureLog(t)

	if err := QuarantineLane(root, home, "gate-agent", "owner approved"); err != nil {
		t.Fatal(err)
	}
	body, _ := os.ReadFile(LaneQuarantineMarkerPath(home, "gate-agent"))
	if !strings.HasSuffix(string(body), "Z\nowner approved\n") {
		t.Errorf("marker lacks time and reason: %q", body)
	}
	for range 2 {
		if d := gates(); d.Open || d.Reason != "lane quarantined" {
			t.Fatalf("held lane: open=%v reason=%q", d.Open, d.Reason)
		}
	}
	other := baseGateInput(root)
	other.AgentID = "other"
	if d := dispatchGatesOpen(other, &dispatchGateLatch{}); !d.Open {
		t.Errorf("another lane was affected: %q", d.Reason)
	}
	if IsFabricQuarantined(home) {
		t.Error("lane quarantine set the fabric marker")
	}
	if hold, _, scope := currentHoldWith(root, "gate-agent", 0, baseGateInput(root).NextDispatchAllowed,
		func(string, string) bool { return false }); hold != HoldQuarantine || scope != "lane" {
		t.Errorf("published hold = %q/%q", hold, scope)
	}
	if err := defaultWakeInvoke(AgentConfig{ID: "gate-agent", Command: []string{"/usr/bin/true"}}, WakeCLISpawn); err == nil {
		t.Error("wake pass spawned a held lane")
	}

	if err := UnquarantineLane(home, "gate-agent"); err != nil {
		t.Fatal(err)
	}
	if d := gates(); !d.Open {
		t.Fatalf("cleared lane still closed: %q", d.Reason)
	}
	if h, r := strings.Count(logs.String(), "lane HELD"), strings.Count(logs.String(), "RELEASED"); h != 1 || r != 1 {
		t.Errorf("held logged %d times, released %d; want 1 and 1", h, r)
	}

	// An unreadable marker counts as held: ~/.sirsi cannot be searched.
	dir := filepath.Join(home, ".sirsi")
	if err := os.Chmod(dir, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if !IsLaneQuarantined("gate-agent") {
		t.Error("unreadable marker did not hold")
	}
}

func TestKickstartHonorsLaneQuarantine(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := t.TempDir()
	writeAgentPlist(t, dir, "ai.sirsi.router.wake.held.plist")
	writeAgentPlist(t, dir, "ai.sirsi.router.wake.free.plist")
	if err := os.MkdirAll(filepath.Join(home, ".sirsi"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(LaneQuarantineMarkerPath(home, "held"), []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	revived, err := KickstartDeadLabels(dir, launchdDeps{
		listLabels:     func() (map[string]bool, error) { return map[string]bool{}, nil },
		disabledLabels: func() (map[string]bool, error) { return map[string]bool{}, nil },
		bootstrapPlist: func(string) error { return nil },
		uid:            func() int { return 501 },
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(revived) != 1 || revived[0] != "ai.sirsi.router.wake.free" {
		t.Fatalf("revived %v, want only the free lane", revived)
	}
}
