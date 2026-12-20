//go:build unix

package router

import (
	"fmt"
	"log"
	"sync"
	"syscall"
	"time"
)

// consumerKillGrace is how long a SIGTERMed consumer group gets before SIGKILL.
var consumerKillGrace = 20 * time.Second

// consumerKillPollMax bounds how often the grace period re-checks the group.
const consumerKillPollMax = 250 * time.Millisecond

// killFn is the injectable signal sender (Rule A16), RWMutex-guarded (Rule A21)
// so tests can observe or fake signals without ever touching a real process.
var (
	killMu sync.RWMutex
	killFn = syscall.Kill
)

func getKillFn() func(int, syscall.Signal) error {
	killMu.RLock()
	defer killMu.RUnlock()
	return killFn
}

func setKillFn(fn func(int, syscall.Signal) error) {
	killMu.Lock()
	defer killMu.Unlock()
	if fn == nil {
		fn = syscall.Kill
	}
	killFn = fn
}

// detachedSysProcAttr detaches a fire-and-forget wake spawn from this process's
// controlling terminal/session (Setsid) so the worker survives the short-lived
// `router doctor` tick that nudged it — and, combined with os.Process.Release(),
// leaves no zombie (it reparents to init, which reaps it). Mirrors the
// established cmd/sirsi router-event spawn pattern (codex SME #89, finding 2).
func detachedSysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setsid: true}
}

// terminateConsumer ends a stalled consumer and everything it spawned: the
// child is Setsid-detached, so its pid is its process-group id and a negative
// pid addresses the whole group.
//
// owned is true for a child THIS process spawned and has not reaped
// (consumerRun.done != nil): its pid cannot have been reused, so nothing is
// checked and a missing start time never stops the kill (admitConsumer's
// rollback waits on run.done and would hang if the kill were refused).
//
// For an ADOPTED consumer (owned=false) only the recorded start signature
// identifies it, and a pid number is not an identity. Nothing is sent unless
// startedAt is non-empty, pid is alive, and its start time is readable and
// equal to startedAt. That recorded value is the baseline for the whole
// operation; it is never replaced by a re-read, so a reuse between the check
// and the grace expiry cannot become the new baseline.
//
// Then: SIGTERM to the group, and a poll of the group with signal 0 for the
// grace period. The first ESRCH means the group is empty and the work is
// finished for good (a pgid cannot be reused while any member lives) — SIGKILL
// is never sent. At expiry see killGroupAfterGrace.
//
// Zombies: the leader of a run forked here is reaped by dispatchConsumer's Wait
// goroutine; an adopted leader is reaped by init. An unreaped zombie leader only
// keeps its own pid unreusable, so a SIGKILL that reaches it is harmless.
//
// Residual gap: kill(2) takes a number, not a handle (macOS has no pidfd), so
// between the last identity check and the signal the number can still be
// reused. That window is microseconds, not the grace period.
func terminateConsumer(pid int, startedAt string, owned bool) error {
	if pid <= 0 {
		return nil
	}
	if !owned {
		if startedAt == "" {
			return fmt.Errorf("consumer pid %d has no recorded start time; identity unprovable, nothing signaled", pid)
		}
		if st := getPIDStateFn()(pid); st != PIDAlive {
			return fmt.Errorf("consumer pid %d is %s, not provably the recorded process; nothing signaled", pid, st)
		}
		if live := getPIDStartFn()(pid); live != startedAt {
			return fmt.Errorf("consumer pid %d start time %q does not match recorded %q (unreadable or reused); nothing signaled", pid, live, startedAt)
		}
	}
	if err := getKillFn()(-pid, syscall.SIGTERM); err != nil {
		return err
	}
	// Capture the grace period here, in the caller's goroutine, instead of
	// reading the package var from inside the spawned goroutine below — a
	// test that mutates consumerKillGrace and restores it via defer races
	// with that later read otherwise (found by -race in CI, 2026-09-16).
	go killGroupAfterGrace(pid, startedAt, owned, consumerKillGrace)
	return nil
}

// killGroupAfterGrace waits out the grace period, then SIGKILLs the group
// unless it has emptied. baseline is the recorded start (see terminateConsumer).
// A final probe at expiry narrows the empty-then-reused window. For an adopted
// consumer SIGKILL is sent only if the leader is alive with a readable start
// equal to baseline, or the leader is gone/defunct while the group was still
// non-empty at that probe (a pgid is not reusable while a member lives).
// Anything else (including PIDUnknown) withholds and logs: a skipped kill is
// recoverable, a kill of a stranger is not.
func killGroupAfterGrace(pid int, baseline string, owned bool, grace time.Duration) {
	poll := min(grace/10, consumerKillPollMax)
	poll = max(poll, time.Millisecond)
	for deadline := time.Now().Add(grace); time.Now().Before(deadline); {
		time.Sleep(poll)
		if getKillFn()(-pid, 0) == syscall.ESRCH {
			return
		}
	}
	if getKillFn()(-pid, 0) == syscall.ESRCH {
		return
	}
	if !owned {
		switch st := getPIDStateFn()(pid); st {
		case PIDAlive:
			if cur := getPIDStartFn()(pid); baseline == "" || cur == "" || cur != baseline {
				log.Printf("router: consumer pid %d: SIGKILL withheld, start time %q unverifiable against recorded %q", pid, cur, baseline)
				return
			}
		case PIDGone, PIDDefunct: // leader gone, group still non-empty: members keep the pgid ours
		default:
			log.Printf("router: consumer pid %d: SIGKILL withheld, leader state %q unverifiable", pid, st)
			return
		}
	}
	_ = getKillFn()(-pid, syscall.SIGKILL)
}
