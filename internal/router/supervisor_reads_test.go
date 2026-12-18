package router

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/routercfg"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
)

// A resident supervisor tick must never list the whole thread history (~7 MB, ~10 MB on the spool
// per call). The first tick registers once (full read, compaction); every later tick carries the
// thread id and reads only its own row plus the live registry.
func TestSuperviseTickDoesNotListWholeThreadHistory(t *testing.T) {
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

	opts := SuperviseOptions{RepoRoot: root, AgentID: "horus-supervisor-test", PID: os.Getpid()}
	first, err := SuperviseOnce(opts)
	if err != nil {
		t.Fatalf("first tick: %v", err)
	}
	// Seed terminal history so a whole-registry read would be observable and non-empty.
	now := time.Now().UTC()
	for _, th := range []*Thread{
		{ThreadID: "thr-old-closed", AgentID: "lane-a", Surface: "claude", Status: ThreadStatusClosed, SessionID: "s2", StartedAt: now, LastSeenAt: now},
		{ThreadID: "thr-old-reaped", AgentID: "lane-b", Surface: "claude", Status: ThreadStatusReaped, SessionID: "s3", StartedAt: now, LastSeenAt: now},
	} {
		if _, err := RegisterThread(routerRoot, th); err != nil {
			t.Fatalf("seed %s: %v", th.ThreadID, err)
		}
	}
	counter.full.Store(0)
	counter.live.Store(0)

	opts.ThreadID = first.ThreadID
	second, err := SuperviseOnce(opts)
	if err != nil {
		t.Fatalf("second tick: %v", err)
	}
	if second.ThreadID != first.ThreadID {
		t.Fatalf("supervisor thread changed across ticks: %s -> %s", first.ThreadID, second.ThreadID)
	}
	if n := counter.full.Load(); n != 0 {
		t.Fatalf("supervise tick listed the whole thread history %d times, want 0", n)
	}
	if counter.live.Load() == 0 {
		t.Fatal("supervise tick never used the live-thread read")
	}
	// Reading less must not delete or hide history: the terminal rows are still in the store.
	all, err := inner.ListThreads()
	if err != nil {
		t.Fatal(err)
	}
	have := map[string]bool{}
	for _, r := range all {
		have[r.ThreadID] = true
	}
	for _, id := range []string{"thr-old-closed", "thr-old-reaped", first.ThreadID} {
		if !have[id] {
			t.Fatalf("thread %s missing after a bounded supervise tick", id)
		}
	}
}

// RegisterOwnThread renews the caller's own pinned row without reading, or pruning, anyone else's.
func TestRegisterOwnThreadReadsOnlyItsOwnRow(t *testing.T) {
	counter, root := liveThreadFixture(t)
	got, err := RegisterOwnThread(root, &Thread{ThreadID: "thr-live", AgentID: "lane-a", Surface: "claude", SessionID: "s1", Status: ThreadStatusActive})
	if err != nil {
		t.Fatal(err)
	}
	if got.ThreadID != "thr-live" {
		t.Fatalf("registered %s, want thr-live", got.ThreadID)
	}
	if n := counter.full.Load(); n != 0 {
		t.Fatalf("RegisterOwnThread listed the whole history %d times, want 0", n)
	}
	full, err := LoadThreadRegistry(root)
	if err != nil {
		t.Fatal(err)
	}
	if full.Threads["thr-closed"] == nil || full.Threads["thr-reaped"] == nil {
		t.Fatalf("terminal history was dropped: %v", full.Threads)
	}
	// The cross-lane identity guard still holds on the one-row path.
	if _, err := RegisterOwnThread(root, &Thread{ThreadID: "thr-live", AgentID: "lane-b", Surface: "claude", SessionID: "s1"}); err == nil {
		t.Fatal("pinning another lane's thread must be refused")
	}
}
