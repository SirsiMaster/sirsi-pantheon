package main

import (
	"strings"
	"testing"

	"github.com/SirsiMaster/sirsi-pantheon/internal/router"
)

func TestRenderNodeStatusDistinguishesUnverifiedFromUnavailable(t *testing.T) {
	ns := &router.NodeStatus{AgentHealth: []router.AgentHealthCheck{
		{AgentType: "codex", CLIFound: true, Degraded: true, AuthError: "authentication not checked by metadata-only node status"},
		{AgentType: "claude", CLIFound: true, NeedsLogin: true, AuthError: "authentication unavailable — inspect the configured authentication route"},
	}}
	out := captureStdout(t, func() { renderNodeStatus(ns) })
	for _, want := range []string{"codex: auth-unverified", "claude: auth-unavailable"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in node status: %s", want, out)
		}
	}
	if strings.Contains(out, "/login") {
		t.Fatalf("node status must not tell the owner to sign in: %s", out)
	}
}
