package router

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
)

type partialFenceStore struct {
	routerstore.Store
	writes int
	mode   string
}

func (s *partialFenceStore) UpsertThreadCAS(r routerstore.ThreadRecord) (bool, error) {
	s.writes++
	if s.writes == 2 {
		if s.mode == "error" {
			return false, fmt.Errorf("fixture second-row failure")
		}
		current, err := s.Store.GetThreadRecord(r.ThreadID)
		if err != nil {
			return false, err
		}
		var payload map[string]any
		if err = json.Unmarshal(current.Payload, &payload); err != nil {
			return false, err
		}
		var seen time.Time
		seen, err = time.Parse(time.RFC3339Nano, current.LastSeenAt)
		if err != nil {
			return false, err
		}
		seen = seen.Add(time.Second)
		payload["last_seen_at"] = seen.Format(time.RFC3339Nano)
		payload["current_item"] = "concurrent-owner"
		next := current
		next.LastSeenAt = seen.Format("2006-01-02T15:04:05.000000000Z07:00")
		next.Payload, err = json.Marshal(payload)
		if err != nil {
			return false, err
		}
		next.UpdateOnlyAgent = current.Agent
		next.Expected = routerstore.SnapshotThread(current)
		ok, err := s.Store.UpsertThreadCAS(next)
		if err != nil {
			return false, err
		}
		if !ok {
			return false, fmt.Errorf("fixture competing write failed")
		}
	}
	return s.Store.UpsertThreadCAS(r)
}

func partialFenceHarness(t *testing.T, mode string) (*partialFenceStore, string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("SIRSI_ROUTER_STORE_WAKE", "1")
	t.Setenv("SIRSI_AGENT_ID", "fixture-lane")
	t.Setenv("SIRSI_THREAD_ID", "")
	t.Setenv(routerstore.EnvCloudHost, "")
	t.Setenv(routerstore.EnvUseMachineIDHost, "")
	store, err := routerstore.OpenPath(filepath.Join(t.TempDir(), "fixture.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	wrapped := &partialFenceStore{Store: store, mode: mode}
	handler, err := routerstore.Handler(wrapped, routerstore.ServerOptions{Token: "fixture-token", RuleOfRa: "enforce"})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	t.Setenv("SIRSI_ROUTER_URL", server.URL)
	t.Setenv("SIRSI_ROUTER_TOKEN", "fixture-token")
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	return wrapped, host
}
func seedPartialFence(t *testing.T, store routerstore.Store, rows ...*Thread) {
	t.Helper()
	for _, row := range rows {
		recs, err := threadRecords(&ThreadRegistry{Threads: map[string]*Thread{row.ThreadID: row}})
		if err != nil {
			t.Fatal(err)
		}
		if ok, err := store.UpsertThreadCAS(recs[0]); err != nil || !ok {
			t.Fatalf("seed: %v %v", ok, err)
		}
	}
}

// The second write conflicts after the first truly commits. A successful retry
// must report both committed changes, not only the last re-derived pass.
func TestPartialFenceQuarantineReportsEveryCommittedRow(t *testing.T) {
	stubWatcher(t, false)
	store, host := partialFenceHarness(t, "conflict")
	old := time.Now().UTC().Add(-3 * time.Hour)
	seedPartialFence(t, store.Store,
		&Thread{ThreadID: "a", AgentID: "fixture-lane", Host: host, Status: ThreadStatusActive, LastSeenAt: old},
		&Thread{ThreadID: "b", AgentID: "fixture-lane", Host: host, Status: ThreadStatusActive, LastSeenAt: old})
	rows, err := QuarantineThreads(t.TempDir(), "", time.Hour, "fixture", "test", false)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, r := range rows {
		if r.Action == QuarantineActionQuarantined {
			seen[r.ThreadID] = true
		}
	}
	if !seen["a"] || !seen["b"] {
		t.Fatalf("committed quarantine missing from report: %+v", rows)
	}
}

// A committed stray's salvage must be inscribed even if a later row conflicts;
// retry must neither lose nor duplicate it.
func TestPartialFenceStraySalvageSurvivesRetry(t *testing.T) {
	store, host := partialFenceHarness(t, "conflict")
	oldMachine := getMachineIDFn()
	setMachineIDFn(func() string { return "fixture-machine" })
	t.Cleanup(func() { setMachineIDFn(oldMachine) })
	defer perPIDProbe(t, 60000)()
	inscriptions := captureSalvageInscriptions(t)
	now := time.Now().UTC()
	old := now.Add(-3 * time.Hour)
	seedPartialFence(t, store.Store,
		&Thread{ThreadID: "anchor", AgentID: "fixture-lane", Host: host, Surface: "test", MachineID: "fixture-machine", PID: 60000, StartTime: "sig", Status: ThreadStatusActive, LastSeenAt: now},
		&Thread{ThreadID: "a", AgentID: "fixture-lane", Host: host, Surface: "test", MachineID: "fixture-machine", PID: 60001, StartTime: "sig", Status: ThreadStatusActive, LastSeenAt: old, CurrentItem: "item-a"},
		&Thread{ThreadID: "b", AgentID: "fixture-lane", Host: host, Surface: "test", MachineID: "fixture-machine", PID: 60002, StartTime: "sig", Status: ThreadStatusActive, LastSeenAt: old, CurrentItem: "item-b"})
	rows, err := ReapStrayThreads(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]int{}
	for _, r := range rows {
		seen[r.ThreadID]++
	}
	salvaged := map[string]int{}
	for _, r := range *inscriptions {
		salvaged[r["thread_id"]]++
	}
	if seen["a"] != 1 || seen["b"] != 1 || salvaged["a"] != 1 || salvaged["b"] != 1 {
		t.Fatalf("partial result=%v inscriptions=%v", seen, salvaged)
	}
}

// A later real failure must return the earlier confirmed outcome alongside the
// error, and inscribe salvage for that committed row exactly once.
func TestPartialFenceStrayReportsCommittedRowOnLaterError(t *testing.T) {
	store, host := partialFenceHarness(t, "error")
	oldMachine := getMachineIDFn()
	setMachineIDFn(func() string { return "fixture-machine" })
	t.Cleanup(func() { setMachineIDFn(oldMachine) })
	defer perPIDProbe(t, 60000)()
	inscriptions := captureSalvageInscriptions(t)
	now := time.Now().UTC()
	old := now.Add(-3 * time.Hour)
	seedPartialFence(t, store.Store,
		&Thread{ThreadID: "anchor", AgentID: "fixture-lane", Host: host, Surface: "test", MachineID: "fixture-machine", PID: 60000, StartTime: "sig", Status: ThreadStatusActive, LastSeenAt: now},
		&Thread{ThreadID: "a", AgentID: "fixture-lane", Host: host, Surface: "test", MachineID: "fixture-machine", PID: 60001, StartTime: "sig", Status: ThreadStatusActive, LastSeenAt: old, CurrentItem: "item-a"},
		&Thread{ThreadID: "b", AgentID: "fixture-lane", Host: host, Surface: "test", MachineID: "fixture-machine", PID: 60002, StartTime: "sig", Status: ThreadStatusActive, LastSeenAt: old, CurrentItem: "item-b"})
	rows, err := ReapStrayThreads(t.TempDir())
	if err == nil || len(rows) != 1 || len(*inscriptions) != 1 || (*inscriptions)[0]["thread_id"] != rows[0].ThreadID {
		t.Fatalf("want one confirmed row and its inscription plus error: rows=%+v inscriptions=%+v err=%v", rows, *inscriptions, err)
	}
}

func TestPartialFenceQuarantineReportsCommittedRowOnLaterError(t *testing.T) {
	stubWatcher(t, false)
	store, host := partialFenceHarness(t, "error")
	old := time.Now().UTC().Add(-3 * time.Hour)
	seedPartialFence(t, store.Store,
		&Thread{ThreadID: "a", AgentID: "fixture-lane", Host: host, Status: ThreadStatusActive, LastSeenAt: old},
		&Thread{ThreadID: "b", AgentID: "fixture-lane", Host: host, Status: ThreadStatusActive, LastSeenAt: old})
	rows, err := QuarantineThreads(t.TempDir(), "", time.Hour, "fixture", "test", false)
	if err == nil || len(rows) != 1 || rows[0].Action != QuarantineActionQuarantined {
		t.Fatalf("want one confirmed quarantine plus error: rows=%+v err=%v", rows, err)
	}
}

func TestCurrentFenceEmptyOwnerFailsClosed(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv(routerstore.EnvCloudHost, "")
	t.Setenv(routerstore.EnvUseMachineIDHost, "")
	s, err := routerstore.OpenPath(filepath.Join(t.TempDir(), "fixture.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	host, err := routerstore.ThreadOwnerHost()
	if err != nil {
		t.Fatal(err)
	}
	seed := &Thread{ThreadID: "empty-owner", Host: host, Status: ThreadStatusActive, LastSeenAt: time.Now().UTC().Add(-time.Hour), CurrentItem: "original"}
	seedPartialFence(t, s, seed)
	reg, err := loadThreadRegistryOneStore(s, seed.ThreadID)
	if err != nil {
		t.Fatal(err)
	}
	reg.Threads[seed.ThreadID].CurrentItem = "changed"
	reg.Threads[seed.ThreadID].LastSeenAt = time.Now().UTC()
	if err := saveThreadRegistryStore(reg, s); err == nil {
		t.Fatal("empty owner update must fail closed")
	}
	got, err := s.GetThreadRecord(seed.ThreadID)
	if err != nil {
		t.Fatal(err)
	}
	var row Thread
	if err := json.Unmarshal(got.Payload, &row); err != nil {
		t.Fatal(err)
	}
	if row.CurrentItem != "original" {
		t.Fatalf("empty-owner row changed: %+v", row)
	}
}

// The first stale suspension commits, then a concurrent owner update invalidates
// the second snapshot. Healing must reload and derive the remaining suspension.
func TestStaleHealPartialFenceRetriesFreshRows(t *testing.T) {
	store, host := partialFenceHarness(t, "conflict")
	oldMachine := getMachineIDFn()
	setMachineIDFn(func() string { return "fixture-machine" })
	t.Cleanup(func() { setMachineIDFn(oldMachine) })
	oldState, oldStart, oldCmd := getPIDStateFn(), getPIDStartFn(), getPIDCommandFn()
	setPIDStateFn(func(int) PIDState { return PIDUnknown })
	setPIDStartFn(func(int) string { return "sig" })
	setPIDCommandFn(func(int) string { return "" })
	t.Cleanup(func() { setPIDStateFn(oldState); setPIDStartFn(oldStart); setPIDCommandFn(oldCmd) })
	old := time.Now().UTC().Add(-3 * time.Hour)
	seedPartialFence(t, store.Store,
		&Thread{ThreadID: "a", AgentID: "fixture-lane", Host: host, MachineID: "fixture-machine", Surface: "test", PID: 60001, StartTime: "sig", Status: ThreadStatusActive, LastSeenAt: old},
		&Thread{ThreadID: "b", AgentID: "fixture-lane", Host: host, MachineID: "fixture-machine", Surface: "test", PID: 60002, StartTime: "sig", Status: ThreadStatusActive, LastSeenAt: old})
	if err := RunStaleThreadReconcileDuty(t.TempDir(), t.TempDir()); err != nil {
		t.Fatalf("heal: %v", err)
	}
	foundOwner := false
	for _, id := range []string{"a", "b"} {
		got, err := store.Store.GetThreadRecord(id)
		if err != nil {
			t.Fatal(err)
		}
		var thread Thread
		if err = json.Unmarshal(got.Payload, &thread); err != nil {
			t.Fatal(err)
		}
		if thread.Status != ThreadStatusSuspended {
			t.Fatalf("%s not suspended: %+v", id, thread)
		}
		foundOwner = foundOwner || thread.CurrentItem == "concurrent-owner"
	}
	if !foundOwner {
		t.Fatal("concurrent owner update lost")
	}
}

func TestStaleHealReturnsConfirmedRowsOnLaterError(t *testing.T) {
	store, host := partialFenceHarness(t, "error")
	oldMachine := getMachineIDFn()
	setMachineIDFn(func() string { return "fixture-machine" })
	t.Cleanup(func() { setMachineIDFn(oldMachine) })
	oldState, oldStart, oldCmd := getPIDStateFn(), getPIDStartFn(), getPIDCommandFn()
	setPIDStateFn(func(int) PIDState { return PIDUnknown })
	setPIDStartFn(func(int) string { return "sig" })
	setPIDCommandFn(func(int) string { return "" })
	t.Cleanup(func() { setPIDStateFn(oldState); setPIDStartFn(oldStart); setPIDCommandFn(oldCmd) })
	old := time.Now().UTC().Add(-3 * time.Hour)
	seedPartialFence(t, store.Store,
		&Thread{ThreadID: "fixture-heal-a", AgentID: "fixture-lane", Host: host, MachineID: "fixture-machine", Surface: "test", PID: 60001, StartTime: "sig", Status: ThreadStatusActive, LastSeenAt: old},
		&Thread{ThreadID: "fixture-heal-b", AgentID: "fixture-lane", Host: host, MachineID: "fixture-machine", Surface: "test", PID: 60002, StartTime: "sig", Status: ThreadStatusActive, LastSeenAt: old})
	err := RunStaleThreadReconcileDuty(t.TempDir(), t.TempDir())
	if err == nil {
		t.Fatal("expected later write failure")
	}
	confirmed := ""
	for _, id := range []string{"fixture-heal-a", "fixture-heal-b"} {
		row, readErr := store.Store.GetThreadRecord(id)
		if readErr != nil {
			t.Fatal(readErr)
		}
		if row.Status == string(ThreadStatusSuspended) {
			if confirmed != "" {
				t.Fatal("both rows committed despite injected second error")
			}
			confirmed = id
		}
	}
	if confirmed == "" || !strings.Contains(err.Error(), confirmed) {
		t.Fatalf("committed row omitted from error: row=%s err=%v", confirmed, err)
	}
}

// The service commits, but its response is lost. Recovery must find the same
// durable receipt repeatedly, without declaring that Stele delivery succeeded.
func TestStrayCommittedUnknownOutcomeRetainsReceipt(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("SIRSI_ROUTER_STORE_WAKE", "1")
	t.Setenv("SIRSI_AGENT_ID", "fixture-lane")
	t.Setenv("SIRSI_THREAD_ID", "")
	t.Setenv(routerstore.EnvCloudHost, "")
	t.Setenv(routerstore.EnvUseMachineIDHost, "")
	backend, err := routerstore.OpenPath(filepath.Join(t.TempDir(), "fixture.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = backend.Close() })
	handler, err := routerstore.Handler(backend, routerstore.ServerOptions{Token: "fixture-token", RuleOfRa: "enforce"})
	if err != nil {
		t.Fatal(err)
	}
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/call/UpsertThreadCAS" {
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, r)
			if recorder.Code != http.StatusOK {
				for k, v := range recorder.Header() {
					w.Header()[k] = v
				}
				w.WriteHeader(recorder.Code)
				_, _ = w.Write(recorder.Body.Bytes())
				return
			}
			w.Header().Set("Location", "/ambiguous")
			w.WriteHeader(http.StatusTemporaryRedirect)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(service.Close)
	t.Setenv("SIRSI_ROUTER_URL", service.URL)
	t.Setenv("SIRSI_ROUTER_TOKEN", "fixture-token")
	oldMachine := getMachineIDFn()
	setMachineIDFn(func() string { return "fixture-machine" })
	t.Cleanup(func() { setMachineIDFn(oldMachine) })
	defer perPIDProbe(t, 60000)()
	inscriptions := captureSalvageInscriptions(t)
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	seedPartialFence(t, backend,
		&Thread{ThreadID: "anchor", AgentID: "fixture-lane", Host: host, Surface: "test", MachineID: "fixture-machine", PID: 60000, StartTime: "sig", Status: ThreadStatusActive, LastSeenAt: now},
		&Thread{ThreadID: "stray", AgentID: "fixture-lane", Host: host, Surface: "test", MachineID: "fixture-machine", PID: 60001, StartTime: "sig", Status: ThreadStatusActive, LastSeenAt: now.Add(-time.Hour), CurrentItem: "salvage-me"})
	rows, err := ReapStrayThreads(t.TempDir())
	if !errors.Is(err, routerstore.ErrRemoteOutcomeUnknown) || len(rows) != 0 {
		t.Fatalf("must report unknown, no confirmed row: %+v %v", rows, err)
	}
	got, err := backend.GetThreadRecord("stray")
	if err != nil || got.Status != string(ThreadStatusClosed) {
		t.Fatalf("fixture did not actually commit: %+v %v", got, err)
	}
	if len(*inscriptions) != 0 {
		t.Fatalf("unknown response must not claim Stele delivery: %+v", *inscriptions)
	}
	first, err := ListRetiredThreadReceipts(t.TempDir())
	if err != nil || len(first) != 1 || first[0].ThreadID != "stray" || first[0].Receipt.ID == "" {
		t.Fatalf("missing recoverable receipt: %+v %v", first, err)
	}
	var before Thread
	if err := json.Unmarshal(first[0].Receipt.Before, &before); err != nil || before.CurrentItem != "salvage-me" || before.Status != ThreadStatusActive {
		t.Fatalf("prior payload not retained: %+v %v", before, err)
	}
	second, err := ListRetiredThreadReceipts(t.TempDir())
	if err != nil || len(second) != 1 || second[0].Receipt.ID != first[0].Receipt.ID || string(second[0].Receipt.Before) != string(first[0].Receipt.Before) {
		t.Fatalf("repeated recovery changed receipt: %+v %v", second, err)
	}
	bounded, err := GetRetiredThreadReceipt(t.TempDir(), "stray")
	if err != nil || bounded.Receipt.ID != first[0].Receipt.ID {
		t.Fatalf("bounded recovery: %+v %v", bounded, err)
	}
}

func TestRetirementReceiptPreventsLegacyFilePruning(t *testing.T) {
	reg := &ThreadRegistry{Threads: map[string]*Thread{
		"retained": {ThreadID: "retained", Status: ThreadStatusClosed, LastSeenAt: time.Now().Add(-10 * 24 * time.Hour), RetirementReceipt: &routerstore.ThreadRetirementReceipt{ID: "fixture"}},
		"ordinary": {ThreadID: "ordinary", Status: ThreadStatusClosed, LastSeenAt: time.Now().Add(-10 * 24 * time.Hour)},
	}}
	if n := reg.PruneClosed(time.Now(), 24*time.Hour); n != 1 || reg.Threads["retained"] == nil || reg.Threads["ordinary"] != nil {
		t.Fatalf("prune custody: removed=%d rows=%+v", n, reg.Threads)
	}
}
