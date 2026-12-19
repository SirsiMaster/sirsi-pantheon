package router

import (
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/routercfg"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
)

// One resident tick reads the live thread registry twice (before and after the duties; the board reuses
// the second read) and the item table once, and after the first tick that item read returns the open
// items plus the recent closes, not the whole 8-day window.
func TestSuperviseTickReadsAreNarrow(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv(routercfg.StoreWakeEnv, "1")
	t.Setenv("SIRSI_ROUTER_DB", "")
	t.Setenv("SIRSI_ROUTER_TOKEN", "fixture-admin")
	t.Setenv("SIRSI_AGENT_ID", "")
	t.Setenv("SIRSI_THREAD_ID", "")
	t.Setenv(routerstore.EnvUseMachineIDHost, "")
	t.Setenv(routerstore.EnvCloudHost, "")
	t.Setenv("SIRSI_THREAD_QUARANTINE_DUTY", "0")
	inner, err := routerstore.OpenPath(filepath.Join(t.TempDir(), "router.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer inner.Close()
	// 40 items closed a moment ago (inside the 8-day window, and inside the overlap), 2 open.
	for i := 0; i < 40; i++ {
		id, err := inner.Send("a", "lane-a", fmt.Sprintf("closed %d", i), "proposal", "x")
		if err != nil {
			t.Fatal(err)
		}
		if err := inner.CloseItem(id, "done"); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 2; i++ {
		if _, err := inner.Send("a", "lane-a", fmt.Sprintf("open %d", i), "proposal", "x"); err != nil {
			t.Fatal(err)
		}
	}
	counter := &threadListCounter{Store: inner}
	h, err := routerstore.Handler(counter, routerstore.ServerOptions{Token: "fixture-admin", RuleOfRa: "off", MaxWait: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	defer srv.Close()
	t.Setenv("SIRSI_ROUTER_URL", srv.URL)
	root := t.TempDir()
	routerRoot := filepath.Join(root, ".agents", "idea-router")
	if err := os.MkdirAll(routerRoot, 0755); err != nil {
		t.Fatal(err)
	}
	writeSupervisorRegistry(t, routerRoot, root)
	oldEnumerate := enumerateProcsFn
	enumerateProcsFn = func() ([]CensusProc, error) { return nil, nil }
	t.Cleanup(func() { enumerateProcsFn = oldEnumerate })
	recentCachesMu.Lock()
	delete(recentCaches, routerRoot)
	recentCachesMu.Unlock()

	opts := SuperviseOptions{RepoRoot: root, AgentID: "horus-supervisor-test", PID: os.Getpid()}
	first, err := SuperviseOnce(opts)
	if err != nil {
		t.Fatalf("first tick: %v", err)
	}
	firstRows := counter.hdrRows.Load()
	if counter.headers.Load() != 1 || firstRows < 42 {
		t.Fatalf("first tick: %d header reads, %d rows; want 1 full read of >=42 rows", counter.headers.Load(), firstRows)
	}
	counter.live.Store(0)
	opts.ThreadID = first.ThreadID
	second, err := SuperviseOnce(opts)
	if err != nil {
		t.Fatalf("second tick: %v", err)
	}
	if n := counter.headers.Load(); n != 2 {
		t.Fatalf("header reads after two ticks = %d, want 2", n)
	}
	// The 40 closes are inside the overlap here (they were closed seconds ago), so the tick returns them
	// again; what matters is that a later tick, with the cursor behind them, does not. See recentcache_test.go.
	if second.WorkBoard == nil || second.WorkBoard.TotalOpen != 2 || second.WorkBoard.Closed7d != 40 {
		t.Fatalf("board = %+v, want 2 open and 40 closed in 7 days (same as a full read)", second.WorkBoard)
	}
	if n := counter.live.Load(); n > 2 {
		t.Fatalf("second tick read the live thread registry %d times, want at most 2", n)
	}
	t.Logf("second tick: %d live-thread reads, %d header rows", counter.live.Load(), counter.hdrRows.Load()-firstRows)
}
