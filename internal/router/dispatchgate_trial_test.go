package router

import (
	"errors"
	"testing"
)

func trialConsumer(prompt, thread string) *ResolvedConsumer {
	return &ResolvedConsumer{Argv: []string{"claude", "--print", prompt + " thread=" + thread}, Cwd: "/work"}
}

func TestQuarantineTrialAllowed(t *testing.T) {
	const th = "thr-aaaa"
	// quarantined under a different thread id than the reload uses
	oldFP := consumerFingerprint(trialConsumer("old prompt", "thr-old"), "thr-old")
	n := wakeLoopFruitlessQuarantine

	tests := []struct {
		name      string
		fruitless int
		reloaded  *ResolvedConsumer
		loadErr   error
		want      bool
	}{
		{"changed config at threshold", n, trialConsumer("new prompt", th), nil, true},
		{"changed config over threshold", n + 3, trialConsumer("new prompt", th), nil, true},
		{"unchanged config at threshold", n, trialConsumer("old prompt", th), nil, false},
		{"only thread id differs", n, trialConsumer("old prompt", th), nil, false},
		{"changed config below threshold", n - 1, trialConsumer("new prompt", th), nil, false},
		{"load error", n, trialConsumer("new prompt", th), errors.New("bad json"), false},
		{"nil consumer", n, nil, nil, false},
		{"resident consumer", n, &ResolvedConsumer{Resident: true, Argv: []string{"x"}}, nil, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := quarantineTrialAllowed(tc.fruitless, oldFP, tc.reloaded, tc.loadErr, th); got != tc.want {
				t.Fatalf("got %v want %v", got, tc.want)
			}
		})
	}
}

// A failed trial re-quarantines (the loop re-records the fingerprint of the
// consumer it dispatched), so reloading the same config never earns a second trial.
func TestQuarantineTrialOnlyOncePerConfig(t *testing.T) {
	const th = "thr-aaaa"
	fruitless := wakeLoopFruitlessQuarantine
	quarantinedFP := consumerFingerprint(trialConsumer("old", th), th)

	fixed := trialConsumer("fixed", th)
	if !quarantineTrialAllowed(fruitless, quarantinedFP, fixed, nil, th) {
		t.Fatal("changed config should earn a trial")
	}
	fruitless = wakeLoopFruitlessQuarantine - 1 // trial granted
	// trial dispatches the fixed consumer and makes no progress
	fruitless++
	if fruitless >= wakeLoopFruitlessQuarantine {
		quarantinedFP = consumerFingerprint(fixed, th)
	}
	if fruitless != wakeLoopFruitlessQuarantine {
		t.Fatalf("failed trial should re-quarantine, fruitless=%d", fruitless)
	}
	for i := 0; i < 3; i++ { // idle reloads of the same config
		if quarantineTrialAllowed(fruitless, quarantinedFP, trialConsumer("fixed", th), nil, th) {
			t.Fatal("same config earned a second trial")
		}
	}
	if !quarantineTrialAllowed(fruitless, quarantinedFP, trialConsumer("fixed again", th), nil, th) {
		t.Fatal("a further config change should earn a new trial")
	}
}
