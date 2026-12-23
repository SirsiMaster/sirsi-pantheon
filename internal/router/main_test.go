package router

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/SirsiMaster/sirsi-pantheon/internal/routercfg"
)

// TestMain makes the session-reaper duty inert for EVERY test in this package
// by default. The duty's real body shells `ps` and SIGTERMs processes it
// judges superseded — any test that executes the duty table (SuperviseOnce,
// runSupervisorDuties) without a stub would fire that on the developer's
// machine and could reap a REAL session, silently, while the test still
// passes (the #151 test-side-effects class; the first run of the reaper's
// own suite did exactly this before the stub existed). A test that needs the
// real body must opt in explicitly via setSessionReaperImpl.
func TestMain(m *testing.M) {
	os.Exit(runRouterTests(m.Run))
}

func runRouterTests(run func() int) int {
	return runRouterTestsWith(run, os.MkdirTemp, os.RemoveAll)
}

// Test-only seams exercise setup and cleanup failures without host permissions
// or a second router runtime. The callback is m.Run in the actual test binary.
func runRouterTestsWith(run func() int, mkdirTemp func(string, string) (string, error), removeAll func(string) error) (code int) {
	setSessionReaperImpl(func(routerRoot, repoRoot string) error { return nil })
	// Dispatch-mechanics tests run every lane as granted; TestWorkerWithoutAnswerGrantHoldsDispatch
	// installs the real registry probe.
	setLaneGrantFn(func(string, string) bool { return true })
	// LoadMachines must not read this Mac's private addresses into fixtures (the opt-in live ssh test may).
	if os.Getenv("SIRSI_PEER_SSH_LIVE") == "" {
		peerFleetPathFn = func() (string, error) { return filepath.Join(os.DevNull, peerFleetFileName), nil }
	}

	// Hermetic-store law (the #99/#151 host-state class, store-cutover edition):
	// the host cutover marker ~/.sirsi/store-wake makes StoreWake() true for
	// EVERY process on a cut-over machine — including this test binary — so
	// fixture-rooted tests silently read the LIVE ~/.sirsi/router.db (observed:
	// TotalPending tracking the machine's real queue, WakePass seeing the
	// host's 25+ armed agents). Pin both knobs so local == CI regardless of
	// host state: store-wake off (CI's marker-less default), and the db seam
	// pointed at a scratch path in case any test flips wake on without setting
	// its own db. Tests that exercise the store path opt in via t.Setenv.
	os.Setenv(routercfg.StoreWakeEnv, "0")
	dbDir, err := mkdirTemp("", "sirsi-router-tests-*")
	if err != nil {
		fmt.Fprintf(os.Stderr, "router TestMain setup: %v\n", err)
		return 1
	}
	dbOwned := routerTestOwnedDir{path: dbDir}
	defer dbOwned.finish(&code, removeAll) // Registered before any further fallible setup.
	dbOwned.identity, err = os.Lstat(dbDir)
	if err != nil || !dbOwned.identity.IsDir() {
		fmt.Fprintf(os.Stderr, "router TestMain setup: cannot retain DB directory identity: %v\n", err)
		return 1
	}
	// rs-23a: Resolve() checks SIRSI_ROUTER_URL BEFORE the SIRSI_ROUTER_DB seam
	// below, so on any host (or CI runner) that carries the router service env,
	// setting the db alone does NOT isolate — the test binary routes to the LIVE
	// service via the relay and its threadAuthority refuses on host drift
	// (TestReapDeadThreads_DefunctAndGone reddened main this way). Clear the
	// service env so the db seam actually takes; the SIRSI_ROUTER_DB set marks
	// this a sandbox process, so the cut-over refusal in Resolve is a no-op.
	os.Unsetenv("SIRSI_ROUTER_URL")
	os.Unsetenv("SIRSI_ROUTER_TOKEN")
	os.Setenv("SIRSI_ROUTER_DB", filepath.Join(dbDir, "router.db"))

	// Same class, third instance — the spawn-ceiling ledger (#639 C3). It
	// resolves to ~/.sirsi/dispatch/<agent>.log, so every dispatch test was
	// appending REAL entries under its fake agent ids. Two consequences, both
	// measured 2026-08-07 within an hour of #639 merging:
	//
	//   1. After 12 runs in an hour the tests tripped the very ceiling they
	//      exist to test. TestConsumerExitFreesTheDispatchSlot failed on
	//      pristine main in a clean clone at load 7.62 — the ledger lives in
	//      $HOME, so a fresh checkout does not escape a poisoned counter. That
	//      reddens main for anyone whose change touches internal/router,
	//      because the Ma'at pre-push gate tests changed packages.
	//   2. `ls ~/.sirsi/dispatch/` on this host showed flaky-agent.log,
	//      worker-agent.log, slow-agent.log and restart-agent.log sitting
	//      beside the real codex-home.log, each at exactly 12 entries. A test
	//      that used a REAL agent id would have injected fake dispatches into
	//      the live ceiling and silently rate-limited a production lane.
	//
	// Package-wide rather than per-test on purpose: the invariant is "no test
	// in this package writes production rate-limit state", which a future test
	// must inherit by construction rather than remember to opt into.
	dispatchDirTmp, err := mkdirTemp("", "sirsi-router-dispatch-*")
	if err != nil {
		fmt.Fprintf(os.Stderr, "router TestMain setup: %v\n", err)
		return 1
	}
	dispatchOwned := routerTestOwnedDir{path: dispatchDirTmp}
	defer dispatchOwned.finish(&code, removeAll)
	dispatchOwned.identity, err = os.Lstat(dispatchDirTmp)
	if err != nil || !dispatchOwned.identity.IsDir() {
		fmt.Fprintf(os.Stderr, "router TestMain setup: cannot retain dispatch directory identity: %v\n", err)
		return 1
	}
	SetDispatchDir(dispatchDirTmp)

	return run()
}

type routerTestOwnedDir struct {
	path     string
	identity os.FileInfo
}

func (d *routerTestOwnedDir) finish(code *int, removeAll func(string) error) {
	current, err := os.Lstat(d.path)
	if err == nil && (d.identity == nil || !current.IsDir() || !os.SameFile(d.identity, current)) {
		err = fmt.Errorf("directory identity changed; refusing removal")
	}
	if err == nil {
		// Private test-fixture ownership, not atomic unlink authorization against
		// a concurrent same-UID adversary. Never follow a substituted leaf.
		err = removeAll(d.path)
		if err == nil {
			if _, checkErr := os.Lstat(d.path); !os.IsNotExist(checkErr) {
				err = fmt.Errorf("removal did not confirm absent path: %v", checkErr)
			}
		}
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "router TestMain cleanup debt for %s: %v\n", d.path, err)
		if *code == 0 {
			*code = 1
		}
	}
}
