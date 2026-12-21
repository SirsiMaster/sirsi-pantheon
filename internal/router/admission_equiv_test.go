package router

import (
	"bytes"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// legacyGateChain is a frozen copy of the inline gate sequence RunWakeLoop used
// before dispatchGatesOpen existed (wake.go, rs-37 part B PR 1). It is the
// reference oracle for TestDispatchGatesOpen_MatchesLegacyInlineChain: the new
// function must reach the same decision, with byte-identical logs and the same
// latch state, for every combination of gate states. Do not "improve" it.
func legacyGateChain(in dispatchGateInput, l *dispatchGateLatch) bool {
	agentID, depth, consumer, run := in.AgentID, in.Depth, in.Consumer, in.Run
	wl := "wake-loop " + agentID
	if in.Fruitless >= wakeLoopFruitlessQuarantine {
		if !l.quarantineLogged {
			l.quarantineLogged = true
			log.Printf("wake-loop %s: QUARANTINED after %d consecutive no-progress dispatches "+
				"(depth %d) — dispatching stopped; this lane needs a human, not another spawn",
				agentID, in.Fruitless, depth)
			msg := fmt.Sprintf("dispatch quarantined: %d consecutive consumers made no progress at depth %d",
				in.Fruitless, depth)
			_, _ = Heartbeat(in.RouterRoot, in.ThreadID, HeartbeatUpdate{
				Status: ThreadStatusBlocked, LastError: &msg,
			})
		}
		return false
	} else if !in.QuotaBlocked && consumer != nil && !consumer.Resident && in.InboxErr == nil && depth > 0 && !run.running() &&
		(run == nil || in.Scored) &&
		time.Now().After(in.NextDispatchAllowed) &&
		!fabricDispatchQuarantined(wl, depth) && !fabricDispatchOverloaded(wl, depth) &&
		!measurementWindowOpen(wl, depth) && !attendedSessionOwnsInbox(in.RouterRoot, agentID, wl, depth) &&
		!workerLacksAnswerGrant(in.RouterRoot, agentID, wl, depth) &&
		!hostConsumerSlotsFull(in.RouterRoot, agentID, wl, depth) {

		over, n := spawnCeilingReached(agentID, wl, time.Now())
		if over && !l.ceilingLogged {
			l.ceilingLogged = true
			log.Printf("wake-loop %s: SPAWN CEILING reached (%d dispatches in the last hour, max %d) "+
				"— refusing to dispatch", agentID, n, wakeLoopMaxSpawnsPerHour)
		}
		if !over {
			l.ceilingLogged = false
			return true
		}
	}
	return false
}

// TestDispatchGatesOpen_MatchesLegacyInlineChain proves the extraction is
// behavior-neutral: exhaustive over 12 gate-state bits (4096 states,
// each run from both a fresh and a pre-latched state), decision, log bytes and
// latch state are identical to the frozen legacy chain.
func TestDispatchGatesOpen_MatchesLegacyInlineChain(t *testing.T) {
	root := openGateEnv(t)
	t.Setenv("SIRSI_MAX_CONSUMERS", "1")
	closedRun := &consumerRun{done: closedChan()}
	runningRun := &consumerRun{done: make(chan struct{})}
	railsOn := filepath.Join(t.TempDir(), "rails.lock")
	if err := os.WriteFile(railsOn, []byte("bench"), 0o644); err != nil {
		t.Fatal(err)
	}
	railsOff := filepath.Join(t.TempDir(), "absent.lock")
	const agent = "gate-agent"
	otherMarker := consumerPIDFilePath(root, "other-lane")

	oldOut, oldFlags := log.Writer(), log.Flags()
	defer func() { log.SetOutput(oldOut); log.SetFlags(oldFlags) }()
	log.SetFlags(0)
	var buf bytes.Buffer
	log.SetOutput(&buf)

	const toggles = 12
	cases := 0
	for mask := 0; mask < 1<<toggles; mask++ {
		b := func(i int) bool { return mask&(1<<i) != 0 }
		in := baseGateInput(root)
		in.AgentID = agent
		in.NextDispatchAllowed = time.Now().Add(-time.Hour)
		if b(0) {
			in.Fruitless = wakeLoopFruitlessQuarantine
		}
		in.QuotaBlocked = b(1)
		if b(2) {
			in.InboxErr = errors.New("boom")
		}
		if b(3) {
			in.Depth = 0
		}
		switch {
		case b(4) && b(5):
			in.Consumer = nil
		case b(4):
			in.Consumer = &ResolvedConsumer{Resident: true}
		case b(5):
			in.Run, in.Scored = closedRun, false
		}
		if b(6) {
			in.Run = runningRun
		}
		if b(7) {
			in.NextDispatchAllowed = time.Now().Add(time.Hour)
		}
		setAttendedLiveFn(func(string, string) bool { return b(8) })
		setLaneGrantFn(func(string, string) bool { return !b(9) })
		SetLoadAvgFn(func() (float64, bool) {
			if b(10) {
				return 1e6, true
			}
			return 0, true
		})
		if b(11) {
			t.Setenv("MAAT_RAILS_LOCK", railsOn)
			_ = writeConsumerPIDFile(root, "other-lane", os.Getpid(), "")
		} else {
			t.Setenv("MAAT_RAILS_LOCK", railsOff)
			_ = os.Remove(otherMarker)
		}
		// Ceiling and fabric-quarantine ride on the remaining state: ceiling
		// is toggled by the mask parity of two bits so both sides are covered.
		if b(0) != b(7) && b(3) == b(4) {
			for i := 0; i < wakeLoopMaxSpawnsPerHour; i++ {
				_ = recordDispatch(agent, time.Now())
			}
		} else {
			_ = os.Remove(dispatchLedgerPath(agent))
		}

		for _, prelatched := range []bool{false, true} {
			start := dispatchGateLatch{quarantineLogged: prelatched, ceilingLogged: prelatched}
			legacyLatch, newLatch := start, start

			buf.Reset()
			wantOpen := legacyGateChain(in, &legacyLatch)
			wantLog := buf.String()

			buf.Reset()
			d := dispatchGatesOpen(in, &newLatch)
			gotLog := buf.String()

			if d.Open != wantOpen || gotLog != wantLog || newLatch != legacyLatch {
				t.Fatalf("mask %#x prelatched=%v diverged:\n legacy open=%v latch=%+v log=%q\n new    open=%v latch=%+v log=%q (gate %q)",
					mask, prelatched, wantOpen, legacyLatch, wantLog, d.Open, newLatch, gotLog, d.Gate)
			}
			if !d.Open && (d.Gate == "" || d.Reason == "") {
				t.Fatalf("mask %#x: closed decision without gate/reason: %+v", mask, d)
			}
			cases++
		}
	}
	t.Logf("%d states compared (decision, log bytes, latch)", cases)
}
