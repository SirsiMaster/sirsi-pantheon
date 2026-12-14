package router

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestQuarantineScopeIsReportedWithoutChangingHold(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	defer SetFabricQuarantinedFn(nil)
	for _, tc := range []struct {
		name      string
		fabric    bool
		fruitless int
		scope     string
		detail    string
	}{
		{"lane", false, wakeLoopFruitlessQuarantine, "lane", "background loop"},
		{"fabric", true, 0, "fabric", "fabric dispatch"},
		{"both", true, wakeLoopFruitlessQuarantine, "both", "fabric dispatch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			SetFabricQuarantinedFn(func(string) bool { return tc.fabric })
			hold, _, scope := currentHoldWithScope("", "a", tc.fruitless, time.Time{})
			if hold != HoldQuarantine || scope != tc.scope {
				t.Fatalf("hold=%q scope=%q; want quarantine and %q", hold, scope, tc.scope)
			}
			lane := &LaneState{ConsumerDeclared: true, Hold: hold, QuarantineScope: scope}
			encoded, err := json.Marshal(lane)
			if err != nil {
				t.Fatal(err)
			}
			var decoded LaneState
			if err := json.Unmarshal(encoded, &decoded); err != nil {
				t.Fatal(err)
			}
			got := PingLane(regWith(worker("a", true, &decoded, time.Minute)), AgentConfig{}, "a", pingNow)
			if got.Verdict != VerdictHeld || got.Workable || !strings.Contains(got.Detail, tc.detail) {
				t.Fatalf("unexpected ping: %+v", got)
			}
			if tc.scope == "both" && (!strings.Contains(got.Detail, "fabric") || !strings.Contains(got.Detail, "background loop")) {
				t.Fatalf("both holds not reported: %+v", got)
			}
		})
	}
	SetFabricQuarantinedFn(func(string) bool { return false })
	hold, _, scope := currentHoldWithScope("", "a", 0, time.Time{})
	if hold == HoldQuarantine || scope != "" {
		t.Fatalf("cleared quarantine retained hold=%q scope=%q", hold, scope)
	}
}

func TestLegacyQuarantineScopeIsUnknown(t *testing.T) {
	lane := &LaneState{ConsumerDeclared: true, Hold: HoldQuarantine}
	got := PingLane(regWith(worker("a", true, lane, time.Minute)), AgentConfig{}, "a", pingNow)
	if got.Verdict != VerdictHeld || got.Workable || !strings.Contains(got.Detail, "scope unknown") || strings.Contains(got.Detail, "background loop quarantined") {
		t.Fatalf("legacy quarantine must not be attributed to a specific scope: %+v", got)
	}
}

func TestAttendedSessionDoesNotHideWorkerQuarantine(t *testing.T) {
	w := worker("a", true, &LaneState{ConsumerDeclared: true, Hold: HoldQuarantine, QuarantineScope: "fabric"}, time.Minute)
	w.Host = "worker-host"
	session := &Thread{AgentID: "a", Surface: "codex", Status: ThreadStatusActive, LastSeenAt: pingNow}
	got := PingLane(regWith(w, session), AgentConfig{}, "a", pingNow)
	if got.Verdict != VerdictLive || !got.Workable || got.WorkerQuarantineScope != "fabric" || !strings.Contains(got.Detail, "worker-host reports quarantine scope: fabric") {
		t.Fatalf("attended inbox and worker quarantine must both be visible: %+v", got)
	}
}
