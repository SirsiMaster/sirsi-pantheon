package router

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/work"
)

// A lane with wake.mechanism=none but a declared consumer.command is delivered
// by the wake loop: the pass must not call that an outage or spawn it.
func TestWakePassConsumerLaneIsNotReportedAsWakeDisabled(t *testing.T) {
	agent := AgentConfig{ID: "consumer-lane", Type: "codex", Wake: WakeConfig{Mechanism: WakeNone},
		Consumer: ConsumerConfig{Command: []string{"codex", "exec"}, Prompt: "work the inbox"}}
	root := wakeTestRoot(t, agent)
	id := sendItem(t, root, agent.ID, "consumer-path")
	calls, _ := withCountingInvoker(t)
	// Start from a FALSE earlier mark: a previous pass called this lane unavailable.
	if err := work.SetWake(root, id, work.WakeAnnotation{Status: WakeStatusUnavailable, Error: "wake disabled (mechanism: none)"}); err != nil {
		t.Fatalf("seed unavailable mark: %v", err)
	}

	if h := ProbeWakeReadiness(agent); !h.ConsumerDelivered || h.Ready {
		t.Fatalf("want ConsumerDelivered and not Ready, got %+v", h)
	}
	rep, err := WakePass(root, time.Now().UTC())
	if err != nil {
		t.Fatalf("WakePass: %v", err)
	}
	if n := atomic.LoadInt32(calls); n != 0 {
		t.Fatalf("consumer lane must not be spawned by the wake pass, got %d calls", n)
	}
	if len(rep.Unavailable) != 0 || len(rep.Armed) != 1 {
		t.Fatalf("consumer lane must be reported deliverable, got unavailable=%d armed=%d", len(rep.Unavailable), len(rep.Armed))
	}
	if got := wakeStatusOf(t, root, id).WakeStatus; got != WakeStatusArmed {
		t.Fatalf("a stale %q mark must be cleared to %q, got %q", WakeStatusUnavailable, WakeStatusArmed, got)
	}
	// Second pass: steady state, nothing to change.
	rep2, err := WakePass(root, time.Now().UTC())
	if err != nil || len(rep2.Unavailable) != 0 || len(rep2.Armed) != 1 {
		t.Fatalf("steady state: err=%v unavailable=%d armed=%d", err, len(rep2.Unavailable), len(rep2.Armed))
	}
	// Control: with no consumer path the same agent stays unavailable.
	bare := AgentConfig{ID: "muted", Type: "worker", Wake: WakeConfig{Mechanism: WakeNone}}
	if h := ProbeWakeReadiness(bare); h.ConsumerDelivered {
		t.Fatalf("a lane with no consumer path must still read as wake disabled, got %+v", h)
	}
}
