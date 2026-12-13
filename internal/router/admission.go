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
//     critical section under a per-agent flock, so two dispatchers racing on the
//     same agent produce exactly one consumer.
package router

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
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
	QuotaBlocked                  bool
	Consumer                      *ResolvedConsumer
	Run                           *consumerRun // in-flight/last consumer, or nil
	Scored                        bool         // Run's exit has been scored (#636 C1)
	Fruitless                     int
	NextDispatchAllowed           time.Time
}

// dispatchGateLatch holds the once-per-episode log latches that used to be
// locals of RunWakeLoop; the caller owns one per lane.
type dispatchGateLatch struct {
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

	// A lane that cannot make progress is a bug to REPORT, not a spawn to retry.
	eval(gateFruitlessQuarantine)
	if in.Fruitless >= wakeLoopFruitlessQuarantine {
		if !latch.quarantineLogged {
			latch.quarantineLogged = true
			log.Printf("wake-loop %s: QUARANTINED after %d consecutive no-progress dispatches "+
				"(depth %d) — dispatching stopped; this lane needs a human, not another spawn",
				agentID, in.Fruitless, depth)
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
	if fabricDispatchQuarantined(agentID, depth) {
		return closed(gateFabricQuarantine, "fabric quarantined")
	}
	eval(gateOverload)
	if fabricDispatchOverloaded(agentID, depth) {
		return closed(gateOverload, "CPU overloaded")
	}
	eval(gateMeasurementWindow)
	if measurementWindowOpen(agentID, depth) {
		return closed(gateMeasurementWindow, "measurement window open")
	}
	eval(gateAttended)
	if attendedSessionOwnsInbox(in.RouterRoot, agentID, depth) {
		return closed(gateAttended, "attended session owns the inbox")
	}
	eval(gateAnswerGrant)
	if workerLacksAnswerGrant(in.RouterRoot, agentID, depth) {
		return closed(gateAnswerGrant, "worker lacks answering role")
	}
	eval(gateHostSlots)
	if hostConsumerSlotsFull(in.RouterRoot, agentID, depth) {
		return closed(gateHostSlots, "host consumer slots full")
	}

	// #636 C3 — hard hourly ceiling, enforced independently of everything above.
	// This is what bounds a future variant whose gate logic is wrong.
	eval(gateSpawnCeiling)
	over, n := spawnCeilingReached(agentID, time.Now())
	if over {
		if !latch.ceilingLogged {
			latch.ceilingLogged = true
			log.Printf("wake-loop %s: SPAWN CEILING reached (%d dispatches in the last hour, max %d) "+
				"— refusing to dispatch", agentID, n, wakeLoopMaxSpawnsPerHour)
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
func noteConsumerDispatched(agentID string, now time.Time) {
	if err := recordDispatch(agentID, now); err != nil {
		// Forfeiting rate protection silently is how a ceiling becomes
		// decorative — say so.
		log.Printf("wake-loop %s: WARNING could not record dispatch in the rate ledger: %v",
			agentID, err)
	}
}

// ── consumer admission ──────────────────────────────────────────────────────

// consumerAdmissionLock is the flock primitive; a var only so a test can
// disable it (negative control for the exactly-one-spawn test).
var consumerAdmissionLock = lockConsumerAdmission

// wakeConsumerAdmit is the wake loop's common admission entry. Test seams allow
// reproducing the former direct-spawn race using real processes.
var wakeConsumerAdmit = admitConsumer
var wakeBeforeAdmit func()

// The owner retains the open file it published with a same-directory atomic
// rename. Under the lane lock, cleanup requires both the exact file identity
// and contents, as well as the owner's observed Wait. Old in-place writers do
// not obey this protocol and require a coordinated cutover.
func clearOwnedConsumerMarker(root, agent string, run *consumerRun) error {
	if run == nil || run.pid <= 0 || run.markerFile == nil || run.done == nil {
		return nil
	}
	select {
	case <-run.done:
	default:
		return fmt.Errorf("owned consumer exit not observed")
	}
	path := consumerPIDFilePath(root, agent)
	unlock, err := lockExistingConsumerAdmission(consumerAdmissionLockPath(root, agent))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			if _, e := os.Lstat(path); os.IsNotExist(e) {
				return nil
			}
		}
		return err
	}
	defer unlock()
	owned, err := run.markerFile.Stat()
	if err != nil {
		return fmt.Errorf("inspect owned marker: %w", err)
	}
	current, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !current.Mode().IsRegular() {
		return fmt.Errorf("consumer marker has unsafe type")
	}
	if !os.SameFile(owned, current) {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	expected := strconv.Itoa(run.pid) + "\n" + run.startedAt + "\n"
	if string(data) != expected {
		return nil
	}
	if err = os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func retryOwnedConsumerCleanup(ctx context.Context, interval time.Duration, attempt func() error) error {
	if interval <= 0 {
		interval = consumerAdoptionRetryInterval
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := attempt(); err == nil {
			return nil
		} else {
			log.Printf("consumer marker cleanup held: %v", err)
		}
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}
func scheduleOwnedConsumerCleanup(root, agent string, run *consumerRun) {
	go func() {
		<-run.done
		if run.markerFile != nil {
			defer run.markerFile.Close()
		}
		_ = retryOwnedConsumerCleanup(context.Background(), consumerAdoptionRetryInterval, func() error { return clearOwnedConsumerMarker(root, agent, run) })
	}()
}

// Retry does not reinterpret an unknown marker as absence. It only rechecks on
// a bounded cadence and exits promptly on context cancellation. The flock itself
// is blocking and remains a separate cancellation limitation.
const consumerAdoptionRetryInterval = 5 * time.Second

func waitConsumerAdoption(ctx context.Context, root, agent string, interval time.Duration, onHold func(error)) (*consumerRun, error) {
	if interval <= 0 {
		interval = consumerAdoptionRetryInterval
	}
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		run, err := adoptRunningConsumer(root, agent)
		if err == nil {
			return run, nil
		}
		if onHold != nil {
			onHold(err)
		}
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}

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

// ErrConsumerSpawnUncertain identifies an interrupted spawn whose outcome
// cannot be reconstructed from the existing PID marker alone.
var ErrConsumerSpawnUncertain = errors.New("consumer spawn outcome uncertain")

func consumerSpawnIntentPath(root, agent string) string {
	return consumerPIDFilePath(root, agent) + ".spawn-intent"
}

func syncConsumerIntentDirectory(path string) error {
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

// Caller holds the lane lock. The intent is synced before launching a child;
// a surviving intent is ambiguity, never evidence that spawning did not occur.
func createConsumerSpawnIntent(root, agent string) error {
	path := consumerSpawnIntentPath(root, agent)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if errors.Is(err, os.ErrExist) {
		return ErrConsumerSpawnUncertain
	}
	if err != nil {
		return fmt.Errorf("create consumer spawn intent: %w", err)
	}
	if _, err = f.WriteString("spawn outcome pending\n"); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = syncConsumerIntentDirectory(path)
	}
	if err != nil {
		return fmt.Errorf("persist consumer spawn intent: %w", err)
	}
	return nil
}

func clearConsumerSpawnIntent(root, agent string) error {
	path := consumerSpawnIntentPath(root, agent)
	if err := os.Remove(path); err != nil {
		return err
	}
	return syncConsumerIntentDirectory(path)
}

// adoptRunningConsumer reads under the lane lock. A failure to lock or to
// establish marker identity is not evidence that a consumer is absent.
func adoptRunningConsumer(routerRoot, agentID string) (*consumerRun, error) {
	unlock, err := consumerAdmissionLock(consumerAdmissionLockPath(routerRoot, agentID))
	if err != nil {
		return nil, fmt.Errorf("admission lock: %w", err)
	}
	defer unlock()
	return adoptRunningConsumerLocked(routerRoot, agentID)
}

// Caller holds the lane lock. Only ENOENT means no marker. Malformed records,
// missing identity, inaccessible state and ambiguous process inspection hold
// the lane. Removal of a confirmed dead generation must itself succeed.
func adoptRunningConsumerLocked(routerRoot, agentID string) (*consumerRun, error) {
	if _, err := os.Lstat(consumerSpawnIntentPath(routerRoot, agentID)); err == nil {
		return nil, ErrConsumerSpawnUncertain
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("inspect consumer spawn intent: %w", err)
	}
	path := consumerPIDFilePath(routerRoot, agentID)
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("inspect consumer marker: %w", err)
	}
	if !info.Mode().IsRegular() || info.Size() > 4096 {
		return nil, fmt.Errorf("consumer marker has unsafe type or size")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read consumer marker: %w", err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 2 {
		return nil, fmt.Errorf("consumer marker has incomplete identity")
	}
	pid, err := strconv.Atoi(strings.TrimSpace(lines[0]))
	startedAt := strings.TrimSpace(lines[1])
	if err != nil || pid < minAgentPID || startedAt == "" {
		return nil, fmt.Errorf("consumer marker has invalid identity")
	}
	state := getPIDStateFn()(pid)
	switch state {
	case PIDAlive:
		live := getPIDStartFn()(pid)
		if live == "" {
			return nil, fmt.Errorf("consumer start identity unavailable")
		}
		if live == startedAt {
			return &consumerRun{pid: pid, startedAt: startedAt}, nil
		}
		// A mismatch may reflect PID reuse, legacy time zones, a malformed
		// signature or a transient probe discrepancy. None proves exit here.
		return nil, fmt.Errorf("consumer start identity mismatch or ambiguous")
	case PIDGone, PIDDefunct:
		// Confirmed absent or defunct. Exit scoring/custody remains separate.
	default:
		return nil, fmt.Errorf("consumer process state uncertain: %s", state)
	}
	if err = os.Remove(path); err != nil {
		return nil, fmt.Errorf("remove stale consumer marker: %w", err)
	}
	return nil, nil
}

// admitConsumer is the coexistence boundary for dispatchers other than
// RunWakeLoop's own loop: it holds a blocking per-agent flock across
// adopt-or-spawn and the marker publish, so a second caller always blocks until
// the first has either adopted or spawned-and-recorded, then re-checks under
// the same lock. adopted=true means a live consumer was found rather than
// spawned; callers treat its depthAtDispatch as unknown (-1).
//
// Publishing the marker is fail-closed: a live, unrecorded consumer is
// indistinguishable from "nothing running" to the next admission. If the write
// fails the fresh spawn is rolled back (SIGTERM, SIGKILL after the grace) and
// admitConsumer waits for the child to be reaped BEFORE releasing the lock, so
// no other caller can admit a second unrecorded consumer in the meantime.
//
// admitConsumer does not evaluate dispatch gates; call dispatchGatesOpen first.
func admitConsumer(routerRoot, agentID string, rc *ResolvedConsumer) (run *consumerRun, adopted bool, err error) {
	unlock, lerr := consumerAdmissionLock(consumerAdmissionLockPath(routerRoot, agentID))
	if lerr != nil {
		return nil, false, fmt.Errorf("admission lock: %w", lerr)
	}
	defer unlock()

	existing, aerr := adoptRunningConsumerLocked(routerRoot, agentID)
	if aerr != nil {
		return nil, false, aerr
	}
	if existing != nil {
		return existing, true, nil
	}
	if admitAfterAdoptMiss != nil {
		admitAfterAdoptMiss()
	}
	if err = createConsumerSpawnIntent(routerRoot, agentID); err != nil {
		return nil, false, err
	}
	run, err = dispatchConsumer(rc)
	if err != nil {
		return nil, false, errors.Join(err, clearConsumerSpawnIntent(routerRoot, agentID))
	}
	startedAt := getPIDStartFn()(run.pid)
	markerFile, werr := writeOwnedConsumerPIDFile(routerRoot, agentID, run.pid, startedAt)
	if werr != nil {
		if terr := terminateConsumer(run.pid); terr != nil {
			log.Printf("router: rollback SIGTERM for %s pid %d failed: %v", agentID, run.pid, terr)
		}
		<-run.done
		return nil, false, errors.Join(fmt.Errorf("publish consumer marker for %s (pid %d): %w", agentID, run.pid, werr), clearConsumerSpawnIntent(routerRoot, agentID))
	}
	run.startedAt = startedAt
	run.markerFile = markerFile
	if err = syncConsumerIntentDirectory(consumerPIDFilePath(routerRoot, agentID)); err != nil {
		_ = markerFile.Close()
		return nil, false, fmt.Errorf("persist consumer marker directory: %w", err)
	}
	if err = clearConsumerSpawnIntent(routerRoot, agentID); err != nil {
		_ = markerFile.Close()
		return nil, false, fmt.Errorf("clear consumer spawn intent: %w", err)
	}
	return run, false, nil
}
