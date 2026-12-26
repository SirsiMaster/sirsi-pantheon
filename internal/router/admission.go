// Package router — admission.go
//
// Shared consumer admission (rs-37 part B, ADR-065). Two things live here so a
// second dispatcher (the informer) can reuse them instead of copying them out
// of RunWakeLoop:
//
//  1. dispatchGatesOpen — the ONE ordered sequence of gates that decides whether
//     a consumer may be dispatched this pass. The first informer cut checked only
//     some of these gates; that gap is why they are a single function.
//  2. admitConsumer — adopt-or-spawn plus the pidfile marker write as one
//     critical section under a per-agent and host locks, so two dispatchers racing on the
//     same agent produce exactly one consumer.
package router

import (
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/work"
)

// ── dispatch gates ──────────────────────────────────────────────────────────

// Gate names, in evaluation order. dispatchGatesOpen reports the gate that
// closed (or, when open, every gate it evaluated) by these names.
//
// ADDING A GATE: add it in dispatchGatesOpen AND to dispatchGateOrder here, in
// the position it is evaluated. Never add a gate inline in RunWakeLoop — the
// gate-coverage test (admission_test.go) fails if the two drift.
const (
	gateFruitlessQuarantine = "fruitless-quarantine"
	gateQuota               = "provider-quota"
	gateNoConsumer          = "no-dispatchable-consumer"
	gateInboxUnreadable     = "inbox-unreadable"
	gateInboxEmpty          = "inbox-empty"
	gateConsumerRunning     = "consumer-running"
	gateExitUnscored        = "exit-unscored"
	gateBackoff             = "backoff"
	gateFabricQuarantine    = "fabric-quarantine"
	gateOverload            = "cpu-overload"
	gateMeasurementWindow   = "measurement-window"
	gateAttended            = "attended-session"
	gateAnswerGrant         = "answer-grant"
	gateHostSlots           = "host-consumer-slots"
	gateSpawnCeiling        = "spawn-ceiling"
)

// dispatchGateOrder is the evaluation order of every gate.
var dispatchGateOrder = []string{
	gateFruitlessQuarantine, gateQuota, gateNoConsumer, gateInboxUnreadable,
	gateInboxEmpty, gateConsumerRunning, gateExitUnscored, gateBackoff,
	gateFabricQuarantine, gateOverload, gateMeasurementWindow, gateAttended,
	gateAnswerGrant, gateHostSlots, gateSpawnCeiling,
}

// dispatchGateInput is the per-pass state the gates read.
type dispatchGateInput struct {
	RouterRoot, AgentID, ThreadID string
	Depth                         int
	InboxErr                      error // OpenItems error; depth is meaningless when set
	AttendedLive                  func() bool
	QuotaBlocked                  bool
	Consumer                      *ResolvedConsumer
	Run                           *consumerRun // in-flight/last consumer, or nil
	Scored                        bool         // Run's exit has been scored (#636 C1)
	Fruitless                     int
	NextDispatchAllowed           time.Time
	LogPrefix                     string // caller's log prefix ("informer <agent>"); empty = "wake-loop <agent>"
}

// dispatchGateLatch holds the once-per-episode log latches that used to be
// locals of RunWakeLoop; the caller owns one per lane.
type dispatchGateLatch struct {
	laneHeld         bool
	quarantineLogged bool
	ceilingLogged    bool
}

// dispatchDecision is dispatchGatesOpen's verdict. Gate/Reason name the closing
// gate when !Open. Evaluated lists the gates reached, in order (all of them when
// Open) — the evidence the coverage test and a future informer log read.
type dispatchDecision struct {
	Open      bool
	Gate      string
	Reason    string
	Evaluated []string
}

// dispatchGatesOpen is the single, ordered gate sequence for dispatching a
// consumer. It evaluates the gates in dispatchGateOrder and short-circuits at
// the first closed one, with the same logs and side effects the inline chain in
// RunWakeLoop had: the gate helpers log and record exactly as before, and the
// quarantine / spawn-ceiling latches fire once per episode.
func dispatchGatesOpen(in dispatchGateInput, latch *dispatchGateLatch) dispatchDecision {
	d := dispatchDecision{}
	closed := func(gate, reason string) dispatchDecision {
		d.Gate, d.Reason = gate, reason
		return d
	}
	eval := func(gate string) { d.Evaluated = append(d.Evaluated, gate) }
	agentID, depth := in.AgentID, in.Depth
	prefix := in.LogPrefix
	if prefix == "" {
		prefix = "wake-loop " + agentID
	}

	// Read ahead of every gate so hold and release are each logged once, even
	// while an earlier gate (an empty inbox) is the one closing.
	if held := IsLaneQuarantined(agentID); held != latch.laneHeld {
		latch.laneHeld = held
		if held {
			log.Printf("%s: lane HELD by operator quarantine; starting nothing", prefix)
		} else {
			log.Printf("%s: lane quarantine RELEASED", prefix)
		}
	}

	// A lane that cannot make progress is a bug to REPORT, not a spawn to retry.
	eval(gateFruitlessQuarantine)
	if in.Fruitless >= wakeLoopFruitlessQuarantine {
		if !latch.quarantineLogged {
			latch.quarantineLogged = true
			log.Printf("%s: QUARANTINED after %d consecutive no-progress dispatches "+
				"(depth %d) — dispatching stopped; this lane needs a human, not another spawn",
				prefix, in.Fruitless, depth)
			msg := fmt.Sprintf("dispatch quarantined: %d consecutive consumers made no progress at depth %d",
				in.Fruitless, depth)
			_, _ = Heartbeat(in.RouterRoot, in.ThreadID, HeartbeatUpdate{
				Status: ThreadStatusBlocked, LastError: &msg,
			})
		}
		return closed(gateFruitlessQuarantine, fmt.Sprintf("%d consecutive no-progress dispatches", in.Fruitless))
	}

	eval(gateQuota)
	if in.QuotaBlocked {
		return closed(gateQuota, "provider quota hold")
	}
	eval(gateNoConsumer)
	if in.Consumer == nil || in.Consumer.Resident {
		return closed(gateNoConsumer, "no dispatchable consumer")
	}
	eval(gateInboxUnreadable)
	if in.InboxErr != nil {
		return closed(gateInboxUnreadable, "inbox read failed: "+in.InboxErr.Error())
	}
	eval(gateInboxEmpty)
	if depth <= 0 {
		return closed(gateInboxEmpty, "inbox empty")
	}
	eval(gateConsumerRunning)
	if in.Run.running() {
		return closed(gateConsumerRunning, "consumer still running")
	}
	// An exit seen only here (after the scoring check) is next tick's to score
	// and refresh; replacing it now would skip the #636 progress backoff and
	// dispatch under a stale configuration.
	eval(gateExitUnscored)
	if in.Run != nil && !in.Scored {
		return closed(gateExitUnscored, "previous exit not yet scored")
	}
	eval(gateBackoff)
	if !time.Now().After(in.NextDispatchAllowed) {
		return closed(gateBackoff, "within no-progress backoff")
	}
	eval(gateFabricQuarantine)
	if fabricDispatchQuarantined(prefix, depth) {
		return closed(gateFabricQuarantine, "fabric quarantined")
	}
	if latch.laneHeld {
		return closed(gateFabricQuarantine, "lane quarantined")
	}
	eval(gateOverload)
	if fabricDispatchOverloaded(prefix, depth) {
		return closed(gateOverload, "CPU overloaded")
	}
	eval(gateMeasurementWindow)
	if measurementWindowOpen(prefix, depth) {
		return closed(gateMeasurementWindow, "measurement window open")
	}
	eval(gateAttended)
	attendedLive := in.AttendedLive
	if attendedLive == nil {
		attendedLive = func() bool { return getAttendedLiveFn()(in.RouterRoot, agentID) }
	}
	if attendedSessionOwnsInboxWith(in.RouterRoot, agentID, prefix, depth, attendedLive) {
		return closed(gateAttended, "attended session owns the inbox")
	}
	eval(gateAnswerGrant)
	if workerLacksAnswerGrant(in.RouterRoot, agentID, prefix, depth) {
		return closed(gateAnswerGrant, "worker lacks answering role")
	}
	eval(gateHostSlots)
	if hostConsumerSlotsFull(in.RouterRoot, agentID, prefix, depth) {
		return closed(gateHostSlots, "host consumer slots full")
	}

	// #636 C3 — hard hourly ceiling, enforced independently of everything above.
	// This is what bounds a future variant whose gate logic is wrong.
	eval(gateSpawnCeiling)
	over, n := spawnCeilingReached(agentID, prefix, time.Now())
	if over && n < 0 { // unreadable/malformed ledger: held closed (reason already logged)
		return closed(gateSpawnCeiling, "dispatch ledger unusable; ceiling held closed")
	}
	if over {
		if !latch.ceilingLogged {
			latch.ceilingLogged = true
			log.Printf("%s: SPAWN CEILING reached (%d dispatches in the last hour, max %d) "+
				"— refusing to dispatch", prefix, n, wakeLoopMaxSpawnsPerHour)
		}
		return closed(gateSpawnCeiling, fmt.Sprintf("%d dispatches in the last hour (max %d)", n, wakeLoopMaxSpawnsPerHour))
	}
	latch.ceilingLogged = false
	d.Open = true
	return d
}

// noteConsumerDispatched records a successful dispatch in the hourly rate
// ledger. It is the post-spawn half of the gate sequence: it must run only
// after a consumer actually started (recording on a failed start would burn
// the ceiling), so it cannot live inside dispatchGatesOpen.
func noteConsumerDispatched(agentID, prefix string, now time.Time) {
	if err := recordDispatch(agentID, now); err != nil {
		// Forfeiting rate protection silently is how a ceiling becomes
		// decorative — say so.
		log.Printf("%s: WARNING could not record dispatch in the rate ledger: %v",
			prefix, err)
	}
}

// ── consumer stall policy ───────────────────────────────────────────────────

// stallTerminateFn is the kill the stall policy uses; a var ONLY as a test seam
// so the equivalence test can observe the call without signaling a process.
var stallTerminateFn = terminateConsumer

// noteIncompleteQueueRead forgets the stall clock of a running consumer when this
// pass could not read the whole queue: time without a complete observation
// cannot count toward a stall. Shared by RunWakeLoop and the informer.
func noteIncompleteQueueRead(run *consumerRun, queueErr error) {
	if run != nil && run.running() && queueErr != nil {
		run.progressAt = time.Time{}
	}
}

// applyConsumerStall is the ONE stall policy for a RUNNING consumer (SHA
// 2026-09-14), shared by RunWakeLoop and the informer: a live process that
// produces no durable router action within threshold is terminated ONCE (its
// whole Setsid group) and the exact reason is returned for the thread record;
// the caller's normal exit path then scores it as no-progress. prefix is the
// log prefix ("wake-loop <agent>" / "informer <agent>"). threshold is passed in
// (callers pass wakeLoopConsumerStall) so it stays the single tunable.
//
// queueErr is the combined inbox AND ledger read error: an incomplete read does
// nothing here (callers first call noteIncompleteQueueRead). shown is the inbox
// depth the logs and boards report (parked items included), not the dispatch
// depth. The kill carries the run's recorded start identity (run.startedAt), so
// terminateConsumer refuses a pid that has since been reused.
//
// Task-lease renewals (renewed: the newest one at or after since, zero if none;
// nil = none) show life, not work (ADR-057): one inside the threshold holds off
// the kill, but only until wakeLoopRenewalCap after the run's last durable
// action. New items and newly added tasks do not restart that clock (observe).
// They never touch progressMark or acted, so exit scoring does not see them. A
// failed renewal read counts as none.
//
// It observes the run, so callers must not observe it again on the same pass.
// Returns "" unless THIS call stalled the consumer. Never add a copy of this
// logic to a caller — TestStallPolicyIsShared fails if one appears.
func applyConsumerStall(prefix string, run *consumerRun, items []work.Item, tload TaskLoad,
	queueErr error, shown int, now time.Time, threshold time.Duration,
	renewed func(since time.Time) (time.Time, error)) string {
	if run == nil || queueErr != nil || !run.running() {
		return ""
	}
	moved := run.observe(items, tload)
	run.progressMark = inboxMark(items) + taskMark(tload)
	switch {
	case run.progressAt.IsZero() || moved:
		run.progressAt = now
	case !run.stalled && now.Sub(run.progressAt) >= threshold &&
		(now.Sub(run.renewedAt) >= threshold || now.Sub(run.progressAt) >= wakeLoopRenewalCap):
		// Read only here, so a healthy consumer costs no extra store call.
		if renewed != nil && now.Sub(run.progressAt) < wakeLoopRenewalCap {
			at, err := renewed(now.Add(-threshold))
			if err != nil {
				log.Printf("%s: lease renewal read failed; stall rule applies: %v", prefix, err)
			} else if !at.IsZero() {
				run.renewedAt = at
				log.Printf("%s: consumer pid %d kept: task lease renewed at %s, no other durable change since %s (limit %s)",
					prefix, run.pid, at.Format(time.RFC3339), run.progressAt.UTC().Format(time.RFC3339), wakeLoopRenewalCap)
				return ""
			}
		}
		run.stalled = true
		lastError := fmt.Sprintf("stale consumer pid %d terminated: no durable router action "+
			"(claim/acknowledge/close) in %s at inbox depth %d", run.pid, now.Sub(run.progressAt).Round(time.Second), shown)
		// done != nil: this process forked the child and has not reaped it.
		err := stallTerminateFn(run.pid, run.startedAt, run.done != nil)
		if err != nil {
			lastError = fmt.Sprintf("stale consumer pid %d NOT terminated (%v): no durable router action "+
				"(claim/acknowledge/close) in %s at inbox depth %d", run.pid, err, now.Sub(run.progressAt).Round(time.Second), shown)
		}
		log.Printf("%s: %s — last output: %s", prefix, lastError, run.tail)
		if err != nil {
			log.Printf("%s: terminate stale consumer pid %d: %v", prefix, run.pid, err)
		}
		return lastError
	}
	return ""
}

// ── consumer admission ──────────────────────────────────────────────────────

// consumerAdmissionLock is the flock primitive; a var only so a test can
// disable it (negative control for the exactly-one-spawn test).
var consumerAdmissionLock = lockConsumerAdmission

// consumerAdmissionLockExisting is the exit cleanup's lock: same flock, never
// creates the file. A var only as a test seam.
var consumerAdmissionLockExisting = lockExistingConsumerAdmission

// admitAfterAdoptMiss, when non-nil, runs between the adopt check and the
// spawn inside admitConsumer. Test seam: widens the race window deterministically.
var admitAfterAdoptMiss func()

// consumerAdmissionLockPath is the flock file guarding one agent's
// adopt → spawn → write-marker critical section. A SEPARATE file from the pid
// marker: the marker is rewritten/removed across the consumer's lifecycle,
// while flock arbitration is only coherent while every locker holds an fd on
// the same inode. The lock file is created once and never removed. Its name
// does not match consumerslots' `wake-consumer-*.pid` glob.
func consumerAdmissionLockPath(routerRoot, agentID string) string {
	return consumerPIDFilePath(routerRoot, agentID) + ".lock"
}

// adoptRunningConsumer resolves the durable marker under the per-agent
// admission flock, so a startup adoption cannot race a concurrent admitConsumer
// publishing a successor. If the lock cannot be taken it proceeds unlocked —
// exactly the pre-lock behavior — rather than refuse to adopt and risk a
// duplicate spawn. Callers already holding the lock MUST call
// adoptRunningConsumerLocked (flock is not reentrant across fds).
func adoptRunningConsumer(routerRoot, agentID string) *consumerRun {
	if unlock, err := consumerAdmissionLock(consumerAdmissionLockPath(routerRoot, agentID)); err == nil {
		defer unlock()
		return adoptRunningConsumerLocked(routerRoot, agentID)
	} else {
		log.Printf("router: %s: inspect existing marker read-only while admission is unavailable: %v", agentID, err)
	}
	// Startup only observes. Every launch must acquire both locks and
	// repeat adoption even if a peer has not yet published its PID.
	return inspectConsumerMarker(routerRoot, agentID, false)
}

// adoptRunningConsumerLocked reads the durable marker and, if the recorded PID
// is still OS-truth alive (recycle-guarded by its start signature), returns a
// consumerRun to poll instead of blind-dispatching a duplicate. A stale marker
// (process gone) is cleaned up so it never misreports again. The caller MUST
// hold the admission flock; this performs no locking.
func adoptRunningConsumerLocked(routerRoot, agentID string) *consumerRun {
	return inspectConsumerMarker(routerRoot, agentID, true)
}

func inspectConsumerMarker(routerRoot, agentID string, cleanup bool) *consumerRun {
	data, err := os.ReadFile(consumerPIDFilePath(routerRoot, agentID))
	if err != nil {
		return nil
	}
	lines := strings.SplitN(strings.TrimSpace(string(data)), "\n", 2)
	pid, perr := strconv.Atoi(strings.TrimSpace(lines[0]))
	if perr != nil || pid < minAgentPID {
		if cleanup {
			clearConsumerPIDFile(routerRoot, agentID)
		}
		return nil
	}
	startedAt := ""
	if len(lines) > 1 {
		startedAt = strings.TrimSpace(lines[1])
	}
	if DeadByOSTruth(PIDStateOf(pid, startedAt)) {
		if cleanup {
			clearConsumerPIDFile(routerRoot, agentID)
		}
		return nil
	}
	noteOwnConsumer(pid, startedAt)
	return &consumerRun{pid: pid, startedAt: startedAt}
}

// Both dispatchers enter here. Take the lane lock first, so waiting on a
// legacy dispatcher never stalls the other lanes. No store calls under flock.
// The earlier dispatch gate is advisory: only the serialized recount admits.
func admitConsumer(routerRoot, agentID string, rc *ResolvedConsumer) (run *consumerRun, adopted bool, err error) {
	limit := maxConcurrentConsumers()
	if consumerHasReservedSlot(routerRoot, agentID) {
		limit++
	}
	unlock, lerr := consumerAdmissionLock(consumerAdmissionLockPath(routerRoot, agentID))
	if lerr != nil {
		return nil, false, fmt.Errorf("admission lock: %w", lerr)
	}
	defer unlock()

	releaseHost, lockErr := consumerAdmissionLock(filepath.Join(routerRoot, "wake-host.lock"))
	if lockErr != nil {
		return nil, false, fmt.Errorf("host admission held: %w", lockErr)
	}
	defer func() {
		if releaseHost != nil {
			releaseHost()
		}
	}()
	if existing := adoptRunningConsumerLocked(routerRoot, agentID); existing != nil {
		return existing, true, nil
	}
	slot, slotErr := reserveConsumerSlot(routerRoot, agentID, limit)
	if slotErr != nil {
		return nil, false, slotErr
	}
	defer slot.close()
	run, err = startConsumer(rc, slot.file)
	if err != nil {
		return nil, false, err
	}
	startedAt := getPIDStartFn()(run.pid)
	if werr := writeConsumerPIDFile(routerRoot, agentID, run.pid, startedAt); werr != nil {
		// The reservation still counts this child during rollback. Keep
		// the lane lock for adoption, but free the other lanes immediately.
		releaseHost()
		releaseHost = nil
		if terr := terminateConsumer(run.pid, startedAt, true); terr != nil {
			log.Printf("router: rollback SIGTERM for %s pid %d failed: %v", agentID, run.pid, terr)
		}
		<-run.done
		return nil, false, fmt.Errorf("publish consumer marker for %s (pid %d): %w", agentID, run.pid, werr)
	}
	run.startedAt = startedAt
	noteOwnConsumer(run.pid, startedAt)
	return run, false, nil
}

// releaseMarkerOnExit starts the exit cleanup of a run this process spawned.
// The lock function is captured here, on the caller's goroutine, so the cleanup
// goroutine reads no package-level seam.
func releaseMarkerOnExit(routerRoot, agentID string, run *consumerRun) {
	lock := consumerAdmissionLockExisting
	go func() {
		<-run.done
		releaseConsumerMarker(lock, routerRoot, agentID, run)
	}()
}

// releaseConsumerMarker is the exit cleanup of a run this process spawned: it
// removes the agent's marker ONLY if it still names this run (pid and start
// signature). Another dispatcher may have published a successor's marker since;
// deleting that would let the next admission spawn a duplicate.
//
// It takes the same admission flock as admitConsumer, so the read-compare-remove
// cannot interleave with a publish. Deadlock-free: it runs on its own goroutine
// after run.done (never inside admitConsumer, which holds the lock while it waits
// on a rolled-back child's done, and returns no run to clean up in that case) and
// holds the lock only for one read and one unlink. If the lock cannot be taken the
// marker is left in place: a dead pid's marker is cleared by the next admission,
// whereas a wrong delete cannot be undone.
func releaseConsumerMarker(lock func(string) (func(), error), routerRoot, agentID string, run *consumerRun) {
	path := consumerPIDFilePath(routerRoot, agentID)
	// Marker already gone: nothing to release.
	if _, err := os.Stat(path); err != nil {
		return
	}
	// lock must never create: the lock file is made by the admission that published
	// the marker and never removed, so a missing one means the root is being torn
	// down and there is nothing to arbitrate (recreating it fails a concurrent RemoveAll).
	unlock, err := lock(consumerAdmissionLockPath(routerRoot, agentID))
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	if err != nil {
		log.Printf("router: %s pid %d exited but its marker was left in place (admission lock: %v)", agentID, run.pid, err)
		return
	}
	defer unlock()
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	lines := strings.SplitN(strings.TrimSpace(string(data)), "\n", 2)
	pid, perr := strconv.Atoi(strings.TrimSpace(lines[0]))
	startedAt := ""
	if len(lines) > 1 {
		startedAt = strings.TrimSpace(lines[1])
	}
	if perr == nil && pid == run.pid && startedAt == strings.TrimSpace(run.startedAt) {
		clearConsumerPIDFile(routerRoot, agentID)
	}
}
