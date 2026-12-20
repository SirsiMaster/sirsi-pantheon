package main

import (
	"strings"
	"testing"
)

func TestRouterRelayGuardWarning(t *testing.T) {
	const token = "SIRSI_ROUTER_TOKEN => secret-value"
	for _, tc := range []struct {
		name         string
		relay, guard string // launchctl output; "" means not loaded
		want         string
	}{
		{name: "no system relay (user agent host)"},
		{name: "relay standard and guard loaded", relay: token + "\n\tspawn type = daemon (3)", guard: "x"},
		{name: "relay background", relay: token + "\n\tspawn type = background (1)", guard: "x", want: "spawn type background"},
		{name: "guard absent", relay: token + "\n\tspawn type = daemon (3)", want: "no relay guard"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old := relayJobEnvFn
			defer func() { relayJobEnvFn = old }()
			relayJobEnvFn = func(target string) (string, bool) {
				out := tc.relay
				if strings.HasSuffix(target, "relay-guard") {
					out = tc.guard
				}
				return out, out != ""
			}
			got := routerRelayGuardWarning()
			if (tc.want == "") != (got == "") || !strings.Contains(got, tc.want) {
				t.Fatalf("got %q, want substring %q", got, tc.want)
			}
			if strings.Contains(got, "secret-value") {
				t.Fatalf("warning leaked launchctl output: %q", got)
			}
		})
	}
}
