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
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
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
	n, ledgerErr := recentDispatchCountChecked(agentID, time.Now(), time.Hour)
	if ledgerErr != nil {
		return closed(gateSpawnCeiling, fmt.Sprintf("dispatch ledger unavailable: %v", ledgerErr))
	}
	over := n >= wakeLoopMaxSpawnsPerHour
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

// ── consumer stall policy ───────────────────────────────────────────────────

// stallTerminateFn is the kill the stall policy uses; a var ONLY as a test seam
// so the equivalence test can observe the call without signaling a process.
var stallTerminateFn = terminateConsumer

// applyConsumerStall is the ONE stall policy for a RUNNING consumer (SHA
// 2026-09-14), shared by RunWakeLoop and the informer: a live process that
// produces no durable router action within threshold is terminated ONCE (its
// whole Setsid group) and the exact reason is returned for the thread record;
// the caller's normal exit path then scores it as no-progress. prefix is the
// log prefix ("wake-loop <agent>" / "informer <agent>"). threshold is passed in
// (callers pass wakeLoopConsumerStall) so it stays the single tunable.
//
// It observes the run, so callers must not observe it again on the same pass.
// Returns "" unless THIS call stalled the consumer. Never add a copy of this
// logic to a caller — TestStallPolicyIsShared fails if one appears.
func applyConsumerStall(prefix string, run *consumerRun, items []work.Item, tload TaskLoad,
	lerr error, depth int, now time.Time, threshold time.Duration) string {
	if run == nil || lerr != nil || !run.running() {
		return ""
	}
	run.observe(items, tload)
	mark := inboxMark(items) + taskMark(tload)
	switch {
	case run.progressAt.IsZero() || mark != run.progressMark:
		run.progressMark, run.progressAt = mark, now
	case !run.stalled && now.Sub(run.progressAt) >= threshold:
		// A durable marker does not give us a kernel-owned process handle. A
		// PID may be recycled after any identity check and before group signal.
		if run.done == nil || run.terminationUnsafe {
			run.stalled = true
			msg := fmt.Sprintf("stalled consumer pid %d not terminated: process ownership cannot be fenced; reconciliation required", run.pid)
			log.Printf("%s: %s", prefix, msg)
			return msg
		}
		run.stalled = true
		lastError := fmt.Sprintf("stale consumer pid %d: no durable router action "+
			"(claim/acknowledge/close) in %s at inbox depth %d", run.pid, now.Sub(run.progressAt).Round(time.Second), depth)
		if err := stallTerminateFn(run.pid); err != nil {
			lastError += fmt.Sprintf("; termination request failed: %v", err)
		} else {
			lastError += "; termination requested, exit unverified"
		}
		log.Printf("%s: %s — last output: %s", prefix, lastError, run.tail)
		return lastError
	}
	return ""
}

// ── consumer admission ──────────────────────────────────────────────────────

// consumerAdmissionLock is the flock primitive; a var only so a test can
// disable it (negative control for the exactly-one-spawn test).
var consumerAdmissionLock = lockConsumerAdmission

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

func consumerIntentPath(routerRoot, agentID string) string {
	return consumerPIDFilePath(routerRoot, agentID) + ".intent"
}

// Test-only negative control for the combined lock + intent protocol.
var consumerIntentTestBypass atomic.Bool
var consumerIntentSyncMu sync.RWMutex
var consumerIntentSyncFn = syncInformerDirectory

func getConsumerIntentSyncFn() func(string) error {
	consumerIntentSyncMu.RLock()
	defer consumerIntentSyncMu.RUnlock()
	return consumerIntentSyncFn
}

func setConsumerIntentSyncFn(fn func(string) error) {
	consumerIntentSyncMu.Lock()
	defer consumerIntentSyncMu.Unlock()
	if fn == nil {
		fn = syncInformerDirectory
	}
	consumerIntentSyncFn = fn
}

func ensureNoConsumerIntent(routerRoot, agentID string) error {
	if consumerIntentTestBypass.Load() {
		return nil
	}
	_, err := os.Lstat(consumerIntentPath(routerRoot, agentID))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect consumer admission intent: %w", err)
	}
	return fmt.Errorf("consumer admission intent remains unresolved; reconciliation required")
}

// beginConsumerIntent must complete before a child is started. An intent left
// after a crash or uncertain publication fences later admissions.
func beginConsumerIntent(routerRoot, agentID string) (string, error) {
	if consumerIntentTestBypass.Load() {
		return "", nil
	}
	token, err := newRouterOperationID()
	if err != nil {
		return "", err
	}
	path := consumerIntentPath(routerRoot, agentID)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", fmt.Errorf("create consumer admission intent: %w", err)
	}
	contents := token + "\n"
	n, writeErr := f.WriteString(contents)
	if writeErr == nil && n != len(contents) {
		writeErr = io.ErrShortWrite
	}
	if writeErr == nil {
		writeErr = f.Sync()
	}
	if writeErr == nil {
		writeErr = getConsumerIntentSyncFn()(routerRoot)
	}
	if writeErr != nil {
		owned, statErr := f.Stat()
		current, pathErr := os.Lstat(path)
		if statErr == nil && pathErr == nil && os.SameFile(owned, current) {
			removeErr := os.Remove(path)
			if removeErr == nil {
				removeErr = getConsumerIntentSyncFn()(routerRoot)
			}
			writeErr = errors.Join(writeErr, removeErr)
		}
		_ = f.Close()
		return "", fmt.Errorf("persist consumer admission intent: %w", writeErr)
	}
	if err := f.Close(); err != nil {
		clearErr := clearConsumerIntent(routerRoot, agentID, token)
		return "", fmt.Errorf("close consumer admission intent: %w", errors.Join(err, clearErr))
	}
	return token, nil
}

func clearConsumerIntent(routerRoot, agentID, token string) error {
	if token == "" && consumerIntentTestBypass.Load() {
		return nil
	}
	if token == "" {
		return fmt.Errorf("empty consumer admission intent identity")
	}
	path := consumerIntentPath(routerRoot, agentID)
	data, err := readInformerStatusFile(path)
	if err != nil {
		return fmt.Errorf("read consumer admission intent: %w", err)
	}
	if string(data) != token+"\n" {
		return fmt.Errorf("consumer admission intent identity changed")
	}
	if err := os.Remove(path); err != nil {
		return fmt.Errorf("remove consumer admission intent: %w", err)
	}
	if err := getConsumerIntentSyncFn()(routerRoot); err != nil {
		return fmt.Errorf("sync consumer admission intent removal: %w", err)
	}
	return nil
}

// adoptRunningConsumer resolves the durable marker under the per-agent
// admission flock, so a startup adoption cannot race a concurrent admitConsumer
// publishing a successor. A lock error leaves the marker untouched. Callers
// already holding the lock MUST call
// adoptRunningConsumerLocked (flock is not reentrant across fds).
func adoptRunningConsumer(routerRoot, agentID string) (*consumerRun, error) {
	unlock, err := consumerAdmissionLock(consumerAdmissionLockPath(routerRoot, agentID))
	if err != nil {
		return nil, fmt.Errorf("adoption lock: %w", err)
	}
	defer unlock()
	return adoptRunningConsumerLocked(routerRoot, agentID)
}

// adoptRunningConsumerLocked reads the durable marker and, if the recorded PID
// is still OS-truth alive (recycle-guarded by its start signature), returns a
// consumerRun to poll instead of blind-dispatching a duplicate. A stale marker
// (process gone) is cleaned up so it never misreports again. The caller MUST
// hold the admission flock; this performs no locking.
func adoptRunningConsumerLocked(routerRoot, agentID string) (*consumerRun, error) {
	if err := ensureNoConsumerIntent(routerRoot, agentID); err != nil {
		return nil, err
	}
	path := consumerPIDFilePath(routerRoot, agentID)
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("inspect consumer marker: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("consumer marker is not a regular file; reconciliation required")
	}
	data, err := readInformerStatusFile(path)
	if err != nil {
		return nil, fmt.Errorf("read consumer marker: %w", err)
	}
	pid, startedAt, err := parseConsumerMarker(data)
	if err != nil {
		return nil, fmt.Errorf("consumer marker invalid; reconciliation required: %w", err)
	}
	if DeadByOSTruth(PIDStateOf(pid, startedAt)) {
		if err := os.Remove(consumerPIDFilePath(routerRoot, agentID)); err != nil && !os.IsNotExist(err) {
			return nil, fmt.Errorf("remove exited consumer marker: %w", err)
		}
		return nil, nil
	}
	return &consumerRun{pid: pid, startedAt: startedAt}, nil
}

// Accept PID-only legacy markers and the established two-line ps-style start
// signature. Unknown signatures cannot prove that a live PID was recycled.
func parseConsumerMarker(data []byte) (int, string, error) {
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) < 1 || len(lines) > 2 {
		return 0, "", fmt.Errorf("unexpected marker lines")
	}
	pid, err := strconv.Atoi(strings.TrimSpace(lines[0]))
	if err != nil || pid < minAgentPID {
		return 0, "", fmt.Errorf("invalid PID")
	}
	startedAt := ""
	if len(lines) == 2 {
		startedAt = strings.TrimSpace(lines[1])
		if startedAt != "" {
			if _, err := time.Parse(time.ANSIC, startedAt); err != nil {
				return 0, "", fmt.Errorf("unrecognized start signature")
			}
		}
	}
	return pid, startedAt, nil
}

// admitConsumer is the coexistence boundary for dispatchers other than
// RunWakeLoop's own loop: it holds a blocking per-agent flock across
// adopt-or-spawn and the marker publish, so a second caller always blocks until
// the first has either adopted or spawned-and-recorded, then re-checks under
// the same lock. adopted=true means a live consumer was found rather than
// spawned; callers treat its depthAtDispatch as unknown (-1).
//
// Publication errors return the owned run for observation and retain its
// admission intent when possible. Intent-removal sync failure, PID reuse,
// surviving descendants and mixed-version writers remain unqualified.
//
// admitConsumer does not evaluate dispatch gates; call dispatchGatesOpen first.
type consumerStartedAdmissionError struct{ err error }

func (e *consumerStartedAdmissionError) Error() string { return e.err.Error() }
func (e *consumerStartedAdmissionError) Unwrap() error { return e.err }

type consumerSpawnError struct{ err error }

func (e *consumerSpawnError) Error() string { return e.err.Error() }
func (e *consumerSpawnError) Unwrap() error { return e.err }

func admitConsumer(routerRoot, agentID string, rc *ResolvedConsumer) (run *consumerRun, adopted bool, err error) {
	unlock, lerr := consumerAdmissionLock(consumerAdmissionLockPath(routerRoot, agentID))
	if lerr != nil {
		return nil, false, fmt.Errorf("admission lock: %w", lerr)
	}
	defer unlock()

	existing, err := adoptRunningConsumerLocked(routerRoot, agentID)
	if err != nil {
		return nil, false, err
	}
	if existing != nil {
		return existing, true, nil
	}
	if admitAfterAdoptMiss != nil {
		admitAfterAdoptMiss()
	}
	intent, err := beginConsumerIntent(routerRoot, agentID)
	if err != nil {
		return nil, false, err
	}
	run, err = dispatchConsumer(rc)
	if err != nil {
		clearErr := clearConsumerIntent(routerRoot, agentID, intent)
		return nil, false, &consumerSpawnError{err: errors.Join(err, clearErr)}
	}
	startedAt := getPIDStartFn()(run.pid)
	marker, contents, werr := publishConsumerPIDFile(routerRoot, agentID, run.pid, startedAt)
	if werr != nil {
		run.terminationUnsafe = true
		if marker != nil {
			run.startedAt, run.markerFile, run.markerBytes = startedAt, marker, contents
			return run, false, fmt.Errorf("consumer started; marker published but durability is uncertain: %w", werr)
		}
		run.startedAt = startedAt
		return run, false, &consumerStartedAdmissionError{err: fmt.Errorf("consumer started; marker publication failed for %s (pid %d), admission intent retained: %w", agentID, run.pid, werr)}
	}
	run.startedAt = startedAt
	run.markerFile, run.markerBytes = marker, contents
	if err := clearConsumerIntent(routerRoot, agentID, intent); err != nil {
		run.terminationUnsafe = true
		return run, false, fmt.Errorf("consumer started; admission intent cleanup uncertain: %w", err)
	}
	return run, false, nil
}
