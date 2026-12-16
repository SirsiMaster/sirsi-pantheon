package router

import (
	"errors"
	"testing"
)

// quarantineSim mirrors how RunWakeLoop uses drainTrial: observe each tick, a
// trial resets fruitless to threshold-1, and a no-progress exit increments it.
type quarantineSim struct {
	fruitless int
	drain     drainTrial
	trials    int
}

// tick returns whether the dispatch gate would be open (quarantine + work only).
func (s *quarantineSim) tick(depth int, readErr error) bool {
	if readErr == nil && s.drain.observe(s.fruitless, depth, readErr) {
		s.fruitless = wakeLoopFruitlessQuarantine - 1
		s.trials++
	}
	return s.fruitless < wakeLoopFruitlessQuarantine && depth > 0 && readErr == nil
}

func quarantined() *quarantineSim { return &quarantineSim{fruitless: wakeLoopFruitlessQuarantine} }

// The reported defect: quarantined on a stuck item, the item goes away, new work
// arrives, and nothing dispatches because only a config change lifted it.
func TestDrainThenNewWorkGivesExactlyOneTrial(t *testing.T) {
	s := quarantined()
	if s.tick(1, nil) {
		t.Fatal("stuck item must stay quarantined")
	}
	if s.tick(0, nil) {
		t.Fatal("drained queue has nothing to dispatch")
	}
	if !s.tick(2, nil) || s.trials != 1 {
		t.Fatalf("new work after a drain must earn one trial, trials=%d", s.trials)
	}
	// no-progress trial: re-quarantined at once, same new work stays latched
	s.fruitless++
	for i := 0; i < 3; i++ {
		if s.tick(2, nil) {
			t.Fatal("re-quarantined lane dispatched without another drain")
		}
	}
	if s.trials != 1 {
		t.Fatalf("trials=%d, want 1", s.trials)
	}
	// another full drain then new work earns the next one
	s.tick(0, nil)
	if !s.tick(1, nil) || s.trials != 2 {
		t.Fatalf("second drain+work must earn a second trial, trials=%d", s.trials)
	}
}

func TestFailedReadShowingZeroIsNotADrain(t *testing.T) {
	s := quarantined()
	// the task-read failure path reports depth 0 (inbox only) with an error
	if s.tick(0, errors.New("ledger task read failed")) || s.drain.drained {
		t.Fatal("failed read counted as a drain")
	}
	if s.drain.observe(s.fruitless, -1, nil) || s.drain.drained {
		t.Fatal("unknown depth counted as a drain")
	}
	if s.tick(3, nil) || s.trials != 0 {
		t.Fatalf("work after an unproven drain got a trial, trials=%d", s.trials)
	}
	// a failed read between a real drain and new work neither fires nor disarms
	s.tick(0, nil)
	s.tick(0, errors.New("boom"))
	if !s.tick(1, nil) {
		t.Fatal("a failed read must not erase an observed drain")
	}
}

func TestDepthChangingWithoutZeroGivesNoTrial(t *testing.T) {
	s := quarantined()
	for _, d := range []int{1, 3, 2, 5, 1, 4} {
		if s.tick(d, nil) {
			t.Fatalf("depth %d without ever reaching 0 lifted quarantine", d)
		}
	}
	if s.trials != 0 {
		t.Fatalf("trials=%d", s.trials)
	}
}

// A zero seen BEFORE quarantine does not count, and a healthy lane never banks one.
func TestDrainBeforeQuarantineDoesNotCount(t *testing.T) {
	s := &quarantineSim{}
	s.tick(0, nil)
	s.fruitless = wakeLoopFruitlessQuarantine // quarantines afterwards
	if s.tick(1, nil) || s.trials != 0 {
		t.Fatal("a drain observed before quarantine earned a trial")
	}
}

func TestTrialWithProgressClearsQuarantine(t *testing.T) {
	s := quarantined()
	s.tick(0, nil)
	if !s.tick(1, nil) {
		t.Fatal("expected a trial")
	}
	s.fruitless = 0 // consumer made progress, as the loop scores it
	for i := 0; i < 3; i++ {
		if !s.tick(2, nil) {
			t.Fatal("lane stayed latched after a trial with progress")
		}
	}
	if s.trials != 1 {
		t.Fatalf("trials=%d", s.trials)
	}
}

// The #1606 config-change trial is independent and still fires while the drain
// rule is unarmed, in the loop's own order (drain observed first, then OR).
func TestConfigChangeTrialStillWorksAlongsideDrain(t *testing.T) {
	const th = "thr-aaaa"
	oldFP := consumerFingerprint(trialConsumer("old", th), th)
	var d drainTrial
	fruitless := wakeLoopFruitlessQuarantine
	drained := d.observe(fruitless, 4, nil)
	if drained {
		t.Fatal("no drain was observed")
	}
	if !(drained || quarantineTrialAllowed(fruitless, oldFP, trialConsumer("new", th), nil, th)) {
		t.Fatal("config change must still earn a trial")
	}
	if quarantineTrialAllowed(fruitless, oldFP, trialConsumer("old", th), nil, th) {
		t.Fatal("unchanged config must not")
	}
}

// Quarantine itself is untouched: at the threshold the gate is closed even with
// work present, so the trial is the only way out.
func TestQuarantineGateStillClosedAtThreshold(t *testing.T) {
	d := dispatchGatesOpen(dispatchGateInput{AgentID: "x", Depth: 3, Fruitless: wakeLoopFruitlessQuarantine}, &dispatchGateLatch{})
	if d.Open || d.Gate != gateFruitlessQuarantine {
		t.Fatalf("gate=%q open=%v", d.Gate, d.Open)
	}
}
