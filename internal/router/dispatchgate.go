package router

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"
)

// Progress-gated dispatch (#636 C1) + hard spawn-rate ceiling (#636 C3).
//
// THE BUG THIS CLOSES. RunWakeLoop's gate was `depth > 0 && !run.running()`. Its
// comment anticipated fork-storms and deliberately gated on consumer liveness
// rather than a timer — correct for two consumer outcomes: works-long-and-drains,
// or dies-visibly. It does not cover the third: EXITS QUICKLY HAVING MADE NO
// PROGRESS. Then `depth > 0` stays true forever (nothing drained) and
// `!run.running()` becomes true every tick (the consumer exited), so the
// edge-trigger degenerates into a level-trigger — precisely what the comment set
// out to prevent.
//
// Measured 2026-08-07 on claude-finalwishes: 1,221 dispatches in a day, 1,197
// sessions, 99% of them achieving nothing (median 17 transcript lines), ~59.2M
// tokens against a metered account. There was no progress requirement anywhere:
// a consumer that drained five items and one that drained zero were
// indistinguishable to the gate.

const (
	// wakeLoopFruitlessQuarantine is how many consecutive no-progress dispatches a
	// lane gets before the loop stops dispatching entirely. A lane that cannot make
	// progress is a bug to REPORT, not a spawn to retry.
	wakeLoopFruitlessQuarantine = 10

	// wakeLoopMaxSpawnsPerHour is a hard ceiling enforced independently of the
	// progress gate. It is the backstop that would have capped the 2026-08-07
	// incident at ~288 sessions/day instead of 1,197 EVEN IF the progress gate were
	// broken. A ceiling that depends on other logic being correct is not a ceiling.
	wakeLoopMaxSpawnsPerHour = 12

	// wakeLoopBackoffCap bounds the backoff so a stuck lane costs O(log n) spawns
	// per day rather than O(ticks), without ever going fully silent before the
	// quarantine threshold decides.
	wakeLoopBackoffCap = time.Hour
)

// wakeLoopBackoff returns the delay before a lane may dispatch again after
// `fruitless` consecutive no-progress exits: 1x, 2x, 4x, 8x… interval, capped.
//
// Backoff rather than immediate block is deliberate. Inbox depth is the cheapest
// progress proxy and it is already read every tick, but it is not perfect — an
// agent may legitimately work an item without closing it inside one dispatch. So
// a slow-but-real lane pays one doubled interval, while a no-op lane decays to
// one spawn/hour and is then quarantined.
func wakeLoopBackoff(fruitless int, interval time.Duration) time.Duration {
	if fruitless <= 0 {
		return 0
	}
	d := interval
	for i := 1; i < fruitless; i++ {
		d *= 2
		if d >= wakeLoopBackoffCap {
			return wakeLoopBackoffCap
		}
	}
	if d > wakeLoopBackoffCap {
		return wakeLoopBackoffCap
	}
	return d
}

// dispatchLedgerPath is the per-agent spawn ledger. A plain append-only file of
// unix timestamps, deliberately NOT the router store: the ceiling must hold
// across a wake-loop restart (the LaunchAgents are KeepAlive=true and 151
// restarts were logged during the incident), and it must not require a schema
// migration to land. In-process counters reset on restart — that is the hole
// this closes.
// The base directory is an injected seam (Rule A16/A21, mirroring
// backpressure.go's SetLoadAvgFn). It is NOT a convenience: without it the
// ledger resolves to the operator's real ~/.sirsi/dispatch on every run,
// including under `go test`. That had two consequences, both observed on
// 2026-08-07 within an hour of #639 merging:
//
//  1. The dispatch tests wrote real entries for their fake agents, so after 12
//     runs in an hour they tripped the very ceiling they exist to test and
//     failed permanently — reddening `main` for everyone whose change touches
//     internal/router, since the Ma'at pre-push gate tests changed packages.
//     A fresh clone does not escape it: the ledger is in $HOME, not the tree.
//  2. Worse, and the reason this is a seam rather than a t.Cleanup: a test that
//     used a REAL agent id would inject fake dispatches into the live ceiling
//     and silently rate-limit a production lane. Test code must not hold a
//     write handle to production rate-limit state.
var (
	dispatchDirMu sync.RWMutex
	dispatchDir   string // empty = derive from the user's home dir
)

// SetDispatchDir overrides the spawn-ledger directory. Tests pass t.TempDir();
// passing "" restores the default. Guarded because the wake loop reads the
// ledger from its own goroutines (A21).
func SetDispatchDir(dir string) {
	dispatchDirMu.Lock()
	defer dispatchDirMu.Unlock()
	dispatchDir = dir
}

func getDispatchDir() string {
	dispatchDirMu.RLock()
	defer dispatchDirMu.RUnlock()
	return dispatchDir
}

func dispatchLedgerPath(agentID string) string {
	if d := getDispatchDir(); d != "" {
		return filepath.Join(d, agentID+".log")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".sirsi", "dispatch", agentID+".log")
}

// recordDispatch appends one dispatch timestamp. Best-effort: a ledger write
// failure must never block the loop, but it does forfeit rate protection, so it
// is the caller's job to log it.
func recordDispatch(agentID string, now time.Time) error {
	p := dispatchLedgerPath(agentID)
	if p == "" {
		return fmt.Errorf("no home dir")
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = fmt.Fprintf(f, "%d\n", now.Unix())
	return err
}

// recentDispatchCountChecked distinguishes an empty ledger from one that could
// not be read. An incomplete scan must never be compacted or removed.
func recentDispatchCountChecked(agentID string, now time.Time, window time.Duration) (int, error) {
	p := dispatchLedgerPath(agentID)
	if p == "" {
		return 0, fmt.Errorf("dispatch ledger: no home dir")
	}
	info, err := os.Lstat(p)
	if os.IsNotExist(err) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("inspect dispatch ledger: %w", err)
	}
	if !info.Mode().IsRegular() {
		return 0, fmt.Errorf("dispatch ledger is not a regular file")
	}
	f, err := openDispatchLedger(p)
	if err != nil {
		return 0, fmt.Errorf("open dispatch ledger: %w", err)
	}
	opened, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return 0, fmt.Errorf("stat opened dispatch ledger: %w", err)
	}
	if !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		_ = f.Close()
		return 0, fmt.Errorf("dispatch ledger changed during open")
	}
	cutoff := now.Add(-window).Unix()
	var kept []string
	var parseErr error
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		ts, err := strconv.ParseInt(sc.Text(), 10, 64)
		if err != nil {
			parseErr = fmt.Errorf("invalid dispatch ledger entry: %w", err)
			break
		}
		if ts >= cutoff {
			kept = append(kept, sc.Text())
		}
	}
	scanErr := sc.Err()
	closeErr := f.Close()
	if scanErr != nil {
		return 0, fmt.Errorf("read dispatch ledger: %w", scanErr)
	}
	if parseErr != nil {
		return 0, parseErr
	}
	if closeErr != nil {
		return 0, fmt.Errorf("close dispatch ledger: %w", closeErr)
	}

	// Compact only when it would actually shrink the file — avoids rewriting on
	// every tick of a quiet lane.
	if len(kept) > 0 {
		if fi, err := os.Stat(p); err == nil && fi.Size() > int64(len(kept)*12) {
			var buf []byte
			for _, k := range kept {
				buf = append(buf, k...)
				buf = append(buf, '\n')
			}
			_ = os.WriteFile(p, buf, 0o644)
		}
	} else {
		_ = os.Remove(p)
	}
	return len(kept), nil
}

// madeProgress reports whether a completed consumer reduced the inbox.
//
// depthAtDispatch < 0 means "unknown" (the consumer predates this accounting or
// the inbox read failed) and is treated as progress: an unreadable inbox must
// never be scored as a fruitless run, or a transient store error would quarantine
// a healthy lane.
func madeProgress(depthAtDispatch, depthNow int) bool {
	if depthAtDispatch < 0 || depthNow < 0 {
		return true
	}
	return depthNow < depthAtDispatch
}
