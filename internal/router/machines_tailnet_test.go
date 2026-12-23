package router

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The repository is public: the checked-in registry holds no address of any kind, and every
// machine in it gets its tailnet address from the private peer file.
func TestCheckedInRegistryHoldsNoAddresses(t *testing.T) {
	b, err := os.ReadFile("../../.agents/idea-router/machines.json")
	if err != nil {
		t.Fatal(err)
	}
	if regexp.MustCompile(`([0-9]{1,3}\.){3}[0-9]{1,3}|"(tailscale|lan)"|\.local\b`).Match(b) {
		t.Fatal("machines.json must not hold addresses; they belong in ~/.sirsi/fleet-peers.json")
	}
	ms, err := parseMachines(b)
	if err != nil {
		t.Fatal(err)
	}
	// Mercury reads these records too: one without the four fields invalidates its whole file.
	for _, m := range ms {
		if m.ID == "" || m.Model == "" || m.RegisteredAt == "" || m.AdmittedBy == "" || m.Tailscale != "" || m.LAN != "" {
			t.Fatalf("record %q must have id, model, registered_at and admitted_by, and no lan or tailscale", m.ID)
		}
	}
	usePeerFixture(t, ms)
	fillPrivateAddresses(ms)
	got, err := machineTailnetDomains(ms)
	if err != nil || strings.Count(got, `="allow"`) != len(ms) {
		t.Fatalf("every registered machine must render from the private file: %q, %v", got, err)
	}
}

// usePeerFixture gives every machine a made-up tailnet address in a private peer file for this test.
func usePeerFixture(t *testing.T, ms []Machine) {
	t.Helper()
	var peers []string
	for i, m := range ms {
		peers = append(peers, fmt.Sprintf(`%q:{"dest":"u@h%d","alias":"h%d","hosts":["100.64.0.%d"]}`, m.ID, i, i, i+1))
	}
	path := filepath.Join(t.TempDir(), peerFleetFileName)
	if err := os.WriteFile(path, []byte(`{"peers":{`+strings.Join(peers, ",")+`}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	old := peerFleetPathFn
	peerFleetPathFn = func() (string, error) { return path, nil }
	t.Cleanup(func() { peerFleetPathFn = old })
}

func TestMachineTailnetDomainsFailsClosed(t *testing.T) {
	m := func(id, ts string) Machine { return Machine{ID: id, Tailscale: ts} }
	for _, tc := range []struct {
		name string
		ms   []Machine
	}{
		{"none", []Machine{m("M1", "")}},
		{"wildcard", []Machine{m("M1", "*")}},
		{"table injection", []Machine{m("M1", `100.64.0.11"="allow","*`)}},
		{"outside tailnet", []Machine{m("M1", "8.8.8.8")}},
		{"lan address", []Machine{m("M1", "10.0.0.5")}},
		{"ipv6", []Machine{m("M1", "fd7a:115c:a1e0::1")}},
		{"claimed twice", []Machine{m("M1", "100.64.0.11"), m("M5", "100.64.0.11")}},
	} {
		if got, err := machineTailnetDomains(tc.ms); err == nil {
			t.Errorf("%s: rendered %q, want refusal", tc.name, got)
		}
	}
	got, err := machineTailnetDomains([]Machine{m("M1", "100.64.0.11"), m("Off", ""), m("M5", "100.64.0.12")})
	if err != nil || got != `"100.64.0.11"="allow","100.64.0.12"="allow"` {
		t.Fatalf("got %q, %v", got, err)
	}
}

// A lane that declares the placeholder on a host whose registry cannot render it
// must stay unspawned with a reason, never run with an empty allowlist.
func TestConsumerWithTailnetPlaceholderRefusesWithoutRegistry(t *testing.T) {
	root := t.TempDir()
	cfg := AgentConfig{ID: "codex-x", Consumer: ConsumerConfig{Command: []string{"/bin/echo", "{{agent}}", "domains={" + consumerTailnetPlaceholder + "}"}}}
	rc, why := ResolveConsumer(cfg, root)
	if rc != nil || !strings.Contains(why, "network allowlist") {
		t.Fatalf("rc=%v why=%q", rc, why)
	}
	if err := os.WriteFile(root+"/machines.json", []byte(`{"machines":[{"id":"M1","model":"m","tailscale":"100.64.0.11","registered_at":"t","admitted_by":"ra"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	rc, why = ResolveConsumer(cfg, root)
	if rc == nil {
		t.Fatalf("refused with registry present: %s", why)
	}
	if want := `domains={"100.64.0.11"="allow"}`; rc.Argv[2] != want {
		t.Fatalf("argv %q, want %q", rc.Argv[2], want)
	}
}
