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
// startedAt is the consumer's recorded start signature ("" when the caller has
// none). If the process now holding pid has a different one, the number was
// reused and nothing is sent. Otherwise: SIGTERM to the group, then a poll of
// the group with signal 0 for the grace period. The first ESRCH means the group
// is empty and the work is finished for good (a pgid cannot be reused while any
// member lives, so an empty group is final) — SIGKILL is never sent. At expiry
// SIGKILL goes to the group unless the start signature of pid's holder differs
// from the one seen at SIGTERM, or cannot be read while the leader exists (fail
// closed: a skipped kill is logged, a kill of a stranger is unrecoverable). A
// leader that has exited while its children remain still gets the SIGKILL.
//
// Zombies: the leader of a run forked here is reaped by dispatchConsumer's Wait
// goroutine; an adopted leader is reaped by init. An unreaped zombie leader only
// keeps its own pid unreusable, so a SIGKILL that reaches it is harmless.
//
// Residual gap: kill(2) takes a number, not a handle (macOS has no pidfd), so
// the group can still empty and the number be reused between the last check and
// the signal. That window is microseconds, not the grace period.
func terminateConsumer(pid int, startedAt string) error {
	if pid <= 0 {
		return nil
	}
	if PIDStateOf(pid, startedAt) == PIDRecycled {
		return fmt.Errorf("consumer pid %d is now a different process (recorded start %q); nothing signaled", pid, startedAt)
	}
	base := getPIDStartFn()(pid)
	if err := getKillFn()(-pid, syscall.SIGTERM); err != nil {
		return err
	}
	// Capture the grace period here, in the caller's goroutine, instead of
	// reading the package var from inside the spawned goroutine below — a
	// test that mutates consumerKillGrace and restores it via defer races
	// with that later read otherwise (found by -race in CI, 2026-09-16).
	go killGroupAfterGrace(pid, base, consumerKillGrace)
	return nil
}

// killGroupAfterGrace waits out the grace period, then SIGKILLs the group
// unless it has emptied or pid has been taken over (see terminateConsumer).
func killGroupAfterGrace(pid int, base string, grace time.Duration) {
	poll := min(grace/10, consumerKillPollMax)
	poll = max(poll, time.Millisecond)
	for deadline := time.Now().Add(grace); time.Now().Before(deadline); {
		time.Sleep(poll)
		if getKillFn()(-pid, 0) == syscall.ESRCH {
			return
		}
	}
	if getPIDStateFn()(pid) == PIDAlive {
		if cur := getPIDStartFn()(pid); base == "" || cur == "" || cur != base {
			log.Printf("router: consumer pid %d: SIGKILL withheld, start time %q unverifiable against %q at SIGTERM", pid, cur, base)
			return
		}
	}
	_ = getKillFn()(-pid, syscall.SIGKILL)
}
