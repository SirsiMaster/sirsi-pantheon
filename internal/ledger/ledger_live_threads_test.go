package ledger

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/routercfg"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
)

type threadReadCounter struct {
	routerstore.Store
	full, live atomic.Int32
}

func (c *threadReadCounter) ListThreads() ([]routerstore.ThreadRecord, error) {
	c.full.Add(1)
	return c.Store.ListThreads()
}

func (c *threadReadCounter) ListNonTerminalThreads() ([]routerstore.ThreadRecord, error) {
	c.live.Add(1)
	return c.Store.ListNonTerminalThreads()
}

func counterFixture(t *testing.T) (*threadReadCounter, string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv(routercfg.StoreWakeEnv, "1")
	t.Setenv("SIRSI_ROUTER_DB", "")
	t.Setenv("SIRSI_ROUTER_TOKEN", "fixture-admin")
	t.Setenv("SIRSI_AGENT_ID", "")
	t.Setenv("SIRSI_THREAD_ID", "")
	t.Setenv(routerstore.EnvUseMachineIDHost, "")
	t.Setenv(routerstore.EnvCloudHost, "")
	inner, err := routerstore.OpenPath(filepath.Join(t.TempDir(), "router.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { inner.Close() })
	counter := &threadReadCounter{Store: inner}
	h, err := routerstore.Handler(counter, routerstore.ServerOptions{Token: "fixture-admin", RuleOfRa: "off", MaxWait: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	t.Setenv("SIRSI_ROUTER_URL", srv.URL)
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".agents", "idea-router"), 0o755); err != nil {
		t.Fatal(err)
	}
	return counter, root
}

// Build's snapshot ignores terminal threads, so it must not pay for the closed/reaped history.
func TestBuildReadsLiveThreadsOnly(t *testing.T) {
	counter, root := counterFixture(t)
	if _, err := Build(root, "", time.Now().UTC(), DefaultStaleAfter); err != nil {
		t.Fatal(err)
	}
	if n := counter.full.Load(); n != 0 {
		t.Fatalf("ledger.Build listed the whole thread history %d times, want 0", n)
	}
	if counter.live.Load() == 0 {
		t.Fatal("ledger.Build never used the live-thread read")
	}
}
