package router

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDefaultAuthProbeDoesNotExecuteAgentCommands(t *testing.T) {
	for _, kind := range []string{"claude", "codex", "unknown"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			marker := filepath.Join(dir, "executed")
			t.Setenv("PANTHEON_TEST_NODE_PROBE_MARKER", marker)
			fake := filepath.Join(dir, "agent")
			script := "#!/bin/sh\nprintf invoked >> \"$PANTHEON_TEST_NODE_PROBE_MARKER\"\nprintf OK\\n\n"
			if err := os.WriteFile(fake, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			ok, needsLogin, detail := DefaultAuthProbe(fake, kind)
			if ok || needsLogin || !strings.Contains(detail, "not checked") {
				t.Errorf("metadata-only status must be inconclusive, got ok=%v needsLogin=%v detail=%q", ok, needsLogin, detail)
			}
			if _, err := os.Stat(marker); !os.IsNotExist(err) {
				t.Errorf("metadata-only status executed the agent command (stat error %v)", err)
			}
		})
	}
}

func TestCollectNodeStatusReportsAuthenticationUnverified(t *testing.T) {
	installFakeAgentCLIs(t)
	ns, err := CollectNodeStatus(setupNodeTestRouter(t), func(...string) error { return os.ErrNotExist })
	if err != nil {
		t.Fatal(err)
	}
	if len(ns.AgentHealth) != 2 {
		t.Fatalf("expected both agent entries, got %+v", ns.AgentHealth)
	}
	for _, health := range ns.AgentHealth {
		if !health.CLIFound || health.AuthOK || health.NeedsLogin || !health.Degraded || health.BlockedItems != 0 || !strings.Contains(health.AuthError, "not checked") {
			t.Errorf("presence must not become authentication or a login blocker: %+v", health)
		}
	}
}

func TestCollectNodeStatusPreservesInjectedInconclusiveEvidence(t *testing.T) {
	installFakeAgentCLIs(t)
	probe := mockAuthProbe(false, false, "fixture timeout")
	ns, err := CollectNodeStatus(setupNodeTestRouter(t), func(...string) error { return os.ErrNotExist }, probe)
	if err != nil {
		t.Fatal(err)
	}
	for _, health := range ns.AgentHealth {
		if health.AuthOK || health.NeedsLogin || !health.Degraded || health.BlockedItems != 0 || !strings.Contains(health.AuthError, "fixture timeout") {
			t.Errorf("inconclusive evidence must not become a logout: %+v", health)
		}
	}
}
