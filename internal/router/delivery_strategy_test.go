package router

import "testing"

func TestDeliveryStrategyFor(t *testing.T) {
	tests := []struct {
		name    string
		cfg     AgentConfig
		want    string
		wantErr bool
	}{
		{"codex", AgentConfig{ID: "c", Type: "codex"}, StrategyFilesystemPush, false},
		{"codex spool-dir narrows", AgentConfig{ID: "c", Type: "codex", Delivery: &DeliveryConfig{Target: "spool-dir"}}, StrategyFilesystemPush, false},
		{"codex endpoint widens", AgentConfig{ID: "c", Type: "codex", Delivery: &DeliveryConfig{Target: "endpoint"}}, "", true},
		{"claude legacy default interactive", AgentConfig{ID: "c", Type: "claude"}, StrategySessionMessage, false},
		{"claude interactive", AgentConfig{ID: "c", Type: "claude", Wake: WakeConfig{SessionMode: "interactive"}}, StrategySessionMessage, false},
		{"claude headless", AgentConfig{ID: "c", Type: "claude", Wake: WakeConfig{SessionMode: "headless"}}, StrategyCLISpawn, false},
		{"claude headless with target refused", AgentConfig{ID: "c", Type: "claude", Wake: WakeConfig{SessionMode: "headless"}, Delivery: &DeliveryConfig{Target: "endpoint"}}, "", true},
		{"claude session-message target refused", AgentConfig{ID: "c", Type: "claude", Delivery: &DeliveryConfig{Target: "session-message"}}, "", true},
		{"gemma", AgentConfig{ID: "g", Type: "gemma"}, StrategyResidentNotify, false},
		{"qwen", AgentConfig{ID: "q", Type: " qwen "}, StrategyResidentNotify, false},
		{"blank target ignored", AgentConfig{ID: "c", Type: "codex", Delivery: &DeliveryConfig{Target: "  "}}, StrategyFilesystemPush, false},
		{"unknown type", AgentConfig{ID: "x", Type: "mystery"}, "", true},
		{"empty type", AgentConfig{ID: "x"}, "", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := DeliveryStrategyFor(tc.cfg)
			if (err != nil) != tc.wantErr || got != tc.want {
				t.Fatalf("got (%q, %v), want (%q, err=%v)", got, err, tc.want, tc.wantErr)
			}
		})
	}
}
