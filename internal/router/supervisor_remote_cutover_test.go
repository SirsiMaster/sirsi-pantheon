package router

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/routercfg"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
)

// The remote store is authoritative after cutover. A supervisor tick must
// neither import frozen legacy files nor fail by issuing the old raw Backfill.
func TestSuperviseOnceRemoteCutoverDoesNotImportFrozenFiles(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv(routercfg.StoreWakeEnv, "1")
	t.Setenv("SIRSI_ROUTER_DB", "")
	t.Setenv("SIRSI_ROUTER_TOKEN", "fixture-admin")
	t.Setenv("SIRSI_AGENT_ID", "")
	t.Setenv("SIRSI_THREAD_ID", "")
	t.Setenv(routerstore.EnvUseMachineIDHost, "")
	t.Setenv(routerstore.EnvCloudHost, "")
	t.Setenv("SIRSI_THREAD_QUARANTINE_DUTY", "0")
	backend, err := routerstore.OpenPath(filepath.Join(t.TempDir(), "router.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer backend.Close()
	id := "20261201-000001-fixture-sender-claude-pantheon"
	if err := backend.Put(routerstore.Item{ID: id, From: "fixture-sender", To: "claude-pantheon", Title: "fixture", Status: "closed", Opened: "2026-12-01T00:00:01Z", Closed: "2026-12-01T00:01:00Z", AckedAt: "2026-12-01T00:00:30Z", Result: "retained"}); err != nil {
		t.Fatal(err)
	}
	h, err := routerstore.Handler(backend, routerstore.ServerOptions{Token: "fixture-admin", RuleOfRa: "off", MaxWait: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	var imports atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/call/Backfill" {
			imports.Add(1)
		}
		h.ServeHTTP(w, r)
	}))
	defer srv.Close()
	t.Setenv("SIRSI_ROUTER_URL", srv.URL)
	root := t.TempDir()
	routerRoot := filepath.Join(root, ".agents", "idea-router")
	if err := os.MkdirAll(routerRoot, 0755); err != nil {
		t.Fatal(err)
	}
	writeSupervisorRegistry(t, routerRoot, root)
	writeItem(t, routerRoot, id, "fixture-sender", "claude-pantheon", "fixture", "open", time.Now().UTC(), time.Time{})
	oldEnumerate := enumerateProcsFn
	enumerateProcsFn = func() ([]CensusProc, error) { return nil, nil }
	t.Cleanup(func() { enumerateProcsFn = oldEnumerate })
	report, err := SuperviseOnce(SuperviseOptions{RepoRoot: root, AgentID: "horus-supervisor-test", PID: os.Getpid()})
	if err != nil {
		t.Fatalf("remote cutover supervisor failed: %v", err)
	}
	if report.LegacyImport != nil {
		t.Fatalf("post-cutover import falsely reported: %+v", report.LegacyImport)
	}
	if n := imports.Load(); n != 0 {
		t.Fatalf("supervisor made %d remote legacy import calls", n)
	}
	got, err := backend.Get(id)
	if err != nil || got.Status != "closed" || got.Result != "retained" || got.AckedAt == "" {
		t.Fatalf("authoritative closed item changed: %+v err=%v", got, err)
	}
}

func TestSuperviseOnceReportsPartialLegacyImportOnBoard(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv(routercfg.StoreWakeEnv, "0")
	t.Setenv("SIRSI_ROUTER_URL", "")
	t.Setenv("SIRSI_ROUTER_TOKEN", "")
	t.Setenv("SIRSI_AGENT_ID", "")
	t.Setenv("SIRSI_THREAD_ID", "")
	t.Setenv("SIRSI_THREAD_QUARANTINE_DUTY", "0")
	db := filepath.Join(t.TempDir(), "router.db")
	t.Setenv("SIRSI_ROUTER_DB", db)
	root := t.TempDir()
	routerRoot := filepath.Join(root, ".agents", "idea-router")
	if err := os.MkdirAll(routerRoot, 0755); err != nil {
		t.Fatal(err)
	}
	writeSupervisorRegistry(t, routerRoot, root)
	good := "20261201-000002-fixture-sender-claude-pantheon"
	bad := "20261201-000003-fixture-sender-claude-pantheon"
	writeItem(t, routerRoot, good, "fixture-sender", "claude-pantheon", "valid", "open", time.Now().UTC(), time.Time{})
	writeItem(t, routerRoot, bad, "fixture-sender", "claude-pantheon", "invalid", "invalid-private-sentinel", time.Now().UTC(), time.Time{})
	oldEnumerate := enumerateProcsFn
	enumerateProcsFn = func() ([]CensusProc, error) { return nil, nil }
	t.Cleanup(func() { enumerateProcsFn = oldEnumerate })
	report, err := SuperviseOnce(SuperviseOptions{RepoRoot: root, AgentID: "horus-supervisor-test", PID: os.Getpid()})
	if err != nil {
		t.Fatal(err)
	}
	if report.LegacyImport == nil || report.LegacyImport.FilesSeen != 2 || report.LegacyImport.ErrorCount != 2 {
		t.Fatalf("partial import omitted: %+v", report.LegacyImport)
	}
	data, err := os.ReadFile(filepath.Join(routerRoot, BoardFileName))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte("invalid-private-sentinel")) {
		t.Fatal("raw import diagnostic leaked to board")
	}
	var board SuperviseReport
	if err := json.Unmarshal(data, &board); err != nil {
		t.Fatal(err)
	}
	if board.LegacyImport == nil || *board.LegacyImport != *report.LegacyImport {
		t.Fatalf("board missing import: %+v", board.LegacyImport)
	}
	store, err := routerstore.OpenPath(db)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if _, err := store.Get(good); err != nil {
		t.Fatalf("valid item omitted: %v", err)
	}
	if _, err := store.Get(bad); !errors.Is(err, routerstore.ErrNotFound) {
		t.Fatalf("invalid item lookup: %v", err)
	}
}

func TestSuperviseOnceBeforeCutoverImportsLegacyFiles(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv(routercfg.StoreWakeEnv, "0")
	t.Setenv("SIRSI_ROUTER_URL", "")
	t.Setenv("SIRSI_ROUTER_TOKEN", "")
	t.Setenv("SIRSI_AGENT_ID", "")
	t.Setenv("SIRSI_THREAD_ID", "")
	t.Setenv("SIRSI_THREAD_QUARANTINE_DUTY", "0")
	db := filepath.Join(t.TempDir(), "router.db")
	t.Setenv("SIRSI_ROUTER_DB", db)
	root := t.TempDir()
	routerRoot := filepath.Join(root, ".agents", "idea-router")
	if err := os.MkdirAll(routerRoot, 0755); err != nil {
		t.Fatal(err)
	}
	writeSupervisorRegistry(t, routerRoot, root)
	id := "20261201-000002-fixture-sender-claude-pantheon"
	writeItem(t, routerRoot, id, "fixture-sender", "claude-pantheon", "pre-cutover", "open", time.Now().UTC(), time.Time{})
	oldEnumerate := enumerateProcsFn
	enumerateProcsFn = func() ([]CensusProc, error) { return nil, nil }
	t.Cleanup(func() { enumerateProcsFn = oldEnumerate })
	if _, err := SuperviseOnce(SuperviseOptions{RepoRoot: root, AgentID: "horus-supervisor-test", PID: os.Getpid()}); err != nil {
		t.Fatal(err)
	}
	store, err := routerstore.OpenPath(db)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	item, err := store.Get(id)
	if err != nil || item.Status != "open" || item.Title != "pre-cutover" {
		t.Fatalf("legacy item was not imported: %+v err=%v", item, err)
	}
}
