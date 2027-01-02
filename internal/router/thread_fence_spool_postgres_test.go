package router

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
)

// Every DDL operation is confined to a newly-created, explicitly designated,
// Unix-socket-only fixture cluster, verified using PostgreSQL's own identity.
func fenceSpoolBackend(t *testing.T, kind string) routerstore.Store {
	t.Helper()
	if kind == "sqlite" {
		s, err := routerstore.OpenPath(filepath.Join(t.TempDir(), "router.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	}
	root := os.Getenv("FENCE_TEST_PG_ROOT")
	dsn := os.Getenv("FENCE_TEST_PG_DSN")
	if root == "" || dsn == "" {
		t.Skip("requires explicitly admitted disposable PostgreSQL fixture")
	}
	if !strings.HasPrefix(root, "/private/tmp/ptfpg-") || filepath.Clean(root) != root {
		t.Fatal("unsafe fixture root")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Scheme != "postgres" || u.Query().Get("host") != filepath.Join(root, "sock") || u.Path != "/postgres" {
		t.Fatal("unsafe fixture DSN")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var data string
	var unix bool
	if err := db.QueryRow("SELECT current_setting('data_directory'), inet_server_addr() IS NULL").Scan(&data, &unix); err != nil {
		t.Fatal(err)
	}
	if data != filepath.Join(root, "data") || !unix {
		t.Fatalf("server is not designated Unix fixture: dir=%q unix=%v", data, unix)
	}
	for _, q := range []string{routerstore.PostgresRolesSQL, `DROP SCHEMA IF EXISTS router CASCADE`, routerstore.PostgresSchemaSQL} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	s, err := routerstore.OpenPostgres(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// Simulates the pre-versioned server's ordinary JSON struct decoder. This is
// a wire incompatibility fixture, not execution of a historical server build.
func TestFenceLegacyServiceDecoderRefusesCurrentWrites(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv(routerstore.EnvCloudHost, "")
	t.Setenv(routerstore.EnvUseMachineIDHost, "")
	backend := fenceSpoolBackend(t, "sqlite")
	handler, err := routerstore.Handler(backend, routerstore.ServerOptions{Token: "fixture-token", RuleOfRa: "enforce"})
	if err != nil {
		t.Fatal(err)
	}
	legacy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/call/UpsertThreadCAS" {
			var request struct {
				Args []json.RawMessage `json:"args"`
			}
			var old routerstore.ThreadRecord
			if json.NewDecoder(r.Body).Decode(&request) != nil || len(request.Args) != 1 || json.Unmarshal(request.Args[0], &old) != nil {
				http.Error(w, "legacy decoder refuses versioned argument", http.StatusBadRequest)
				return
			}
			http.Error(w, "unexpected unversioned write", http.StatusInternalServerError)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(legacy.Close)
	client, err := routerstore.NewMemoryOnlyRemoteStoreForCaller(legacy.URL, "fixture-token", "fixture-lane", "legacy-thread", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().UTC().Add(-time.Hour)
	seed := &Thread{ThreadID: "legacy-thread", AgentID: "fixture-lane", Host: host, Status: ThreadStatusActive, LastSeenAt: old, CurrentItem: "original"}
	seedPartialFence(t, backend, seed)
	reg, err := loadThreadRegistryOneStore(client, seed.ThreadID)
	if err != nil {
		t.Fatal(err)
	}
	reg.Threads[seed.ThreadID].LastSeenAt = time.Now().UTC()
	reg.Threads[seed.ThreadID].CurrentItem = "changed"
	if err := saveThreadRegistryStore(reg, client); err == nil {
		t.Fatal("legacy service accepted current update")
	}
	got, err := backend.GetThreadRecord(seed.ThreadID)
	if err != nil {
		t.Fatal(err)
	}
	var actual Thread
	if err := json.Unmarshal(got.Payload, &actual); err != nil {
		t.Fatal(err)
	}
	if actual.CurrentItem != "original" {
		t.Fatal("legacy service changed existing row")
	}
	insert := &Thread{ThreadID: "new-thread", AgentID: "fixture-lane", Host: host, Status: ThreadStatusActive, LastSeenAt: time.Now().UTC()}
	if err := saveThreadRegistryStore(&ThreadRegistry{Threads: map[string]*Thread{insert.ThreadID: insert}}, client); err == nil {
		t.Fatal("legacy service accepted insert-only request")
	}
	if _, err := backend.GetThreadRecord(insert.ThreadID); !errors.Is(err, routerstore.ErrThreadUnknown) {
		t.Fatalf("unexpected inserted row: %v", err)
	}
}

func fenceSpoolService(t *testing.T, backend routerstore.Store) string {
	t.Helper()
	handler, err := routerstore.Handler(backend, routerstore.ServerOptions{Token: "fixture-token", RuleOfRa: "enforce"})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	root := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	relay := &routerstore.Relay{Spool: root, Base: server.URL, Token: "fixture-token", Client: server.Client(), Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	go func() { done <- relay.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil && !errors.Is(err, context.Canceled) {
				t.Errorf("relay: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("fixture relay did not stop")
		}
	})
	return "spool://" + root
}

func TestFenceActualSpoolCurrentWriter(t *testing.T) {
	for _, kind := range []string{"sqlite", "postgres"} {
		t.Run(kind, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("SIRSI_AGENT_ID", "fixture-lane")
			t.Setenv("SIRSI_THREAD_ID", "fixture-thread")
			t.Setenv(routerstore.EnvCloudHost, "")
			t.Setenv(routerstore.EnvUseMachineIDHost, "")
			backend := fenceSpoolBackend(t, kind)
			spool := fenceSpoolService(t, backend)
			client := routerstore.NewMemoryOnlyRemoteStore(spool, "")
			t.Cleanup(func() { _ = client.Close() })
			host, err := os.Hostname()
			if err != nil {
				t.Fatal(err)
			}
			old := time.Now().UTC().Add(-time.Hour)
			seed := &Thread{ThreadID: "fixture-thread", AgentID: "fixture-lane", Host: host, Status: ThreadStatusActive, LastSeenAt: old, CurrentItem: "initial"}
			rows, err := threadRecords(&ThreadRegistry{Threads: map[string]*Thread{seed.ThreadID: seed}})
			if err != nil {
				t.Fatal(err)
			}
			if ok, err := backend.UpsertThreadCAS(rows[0]); err != nil || !ok {
				t.Fatalf("seed: %v %v", ok, err)
			}
			stale, err := loadThreadRegistryOneStore(client, seed.ThreadID)
			if err != nil {
				t.Fatal(err)
			}
			winner := *seed
			winner.LastSeenAt = old.Add(time.Second)
			winner.CurrentItem = "winner"
			rows, err = threadRecords(&ThreadRegistry{Threads: map[string]*Thread{winner.ThreadID: &winner}})
			if err != nil {
				t.Fatal(err)
			}
			rows[0].UpdateOnlyAgent = seed.AgentID
			rows[0].Expected = routerstore.SnapshotThread(stale.baseline[seed.ThreadID])
			if ok, err := client.UpsertThreadCAS(rows[0]); err != nil || !ok {
				t.Fatalf("winner: %v %v", ok, err)
			}
			stale.Threads[seed.ThreadID].LastSeenAt = old.Add(2 * time.Second)
			stale.Threads[seed.ThreadID].Workstream = "stale"
			if err := saveThreadRegistryStore(stale, client); !errors.Is(err, ErrLostLifecycleFence) {
				t.Fatalf("want lost fence: %v", err)
			}
			got, err := backend.GetThreadRecord(seed.ThreadID)
			if err != nil {
				t.Fatal(err)
			}
			var thread Thread
			if err := json.Unmarshal(got.Payload, &thread); err != nil {
				t.Fatal(err)
			}
			if thread.CurrentItem != "winner" || thread.Workstream == "stale" {
				t.Fatalf("winner lost: %+v", thread)
			}
			fresh, err := loadThreadRegistryOneStore(client, seed.ThreadID)
			if err != nil {
				t.Fatal(err)
			}
			fresh.Threads[seed.ThreadID].LastSeenAt = old.Add(3 * time.Second)
			fresh.Threads[seed.ThreadID].Workstream = "fresh"
			if err := saveThreadRegistryStore(fresh, client); err != nil {
				t.Fatalf("fresh update: %v", err)
			}
			got, err = backend.GetThreadRecord(seed.ThreadID)
			if err != nil {
				t.Fatal(err)
			}
			if err = json.Unmarshal(got.Payload, &thread); err != nil {
				t.Fatal(err)
			}
			if thread.CurrentItem != "winner" || thread.Workstream != "fresh" {
				t.Fatalf("fresh result: %+v", thread)
			}
			fresh, err = loadThreadRegistryOneStore(client, seed.ThreadID)
			if err != nil {
				t.Fatal(err)
			}
			before := fresh.baseline[seed.ThreadID]
			fresh.Threads[seed.ThreadID].Status = ThreadStatusClosed
			fresh.Threads[seed.ThreadID].LastSeenAt = old.Add(4 * time.Second)
			fresh.Threads[seed.ThreadID].RetirementReceipt = &routerstore.ThreadRetirementReceipt{ID: "spool-receipt", Before: append([]byte(nil), before.Payload...), Observed: routerstore.SnapshotThread(before), Data: map[string]string{"thread_id": seed.ThreadID}}
			if err := saveThreadRegistryStore(fresh, client); err != nil {
				t.Fatalf("receipt retirement over spool: %v", err)
			}
			retired, err := client.GetThreadRecord(seed.ThreadID)
			if err != nil {
				t.Fatal(err)
			}
			var recovered Thread
			if err := json.Unmarshal(retired.Payload, &recovered); err != nil || recovered.RetirementReceipt == nil || recovered.RetirementReceipt.ID != "spool-receipt" || string(recovered.RetirementReceipt.Before) != string(before.Payload) {
				t.Fatalf("spool receipt lost: %+v %v", recovered.RetirementReceipt, err)
			}
			t.Setenv("SIRSI_ROUTER_STORE_WAKE", "1")
			t.Setenv("SIRSI_ROUTER_URL", spool)
			t.Setenv("SIRSI_ROUTER_TOKEN", "")
			dir := t.TempDir()
			if err := os.Chmod(dir, 0700); err != nil {
				t.Fatal(err)
			}
			if err := PublishRetiredThreadReceipt(t.TempDir(), seed.ThreadID, dir); err != nil {
				t.Fatalf("spool publication: %v", err)
			}
			if err := PublishRetiredThreadReceipt(t.TempDir(), seed.ThreadID, dir); err != nil {
				t.Fatalf("spool replay: %v", err)
			}
			retired, err = client.GetThreadRecord(seed.ThreadID)
			if err != nil {
				t.Fatal(err)
			}
			if err = json.Unmarshal(retired.Payload, &recovered); err != nil || recovered.RetirementReceipt.Acknowledged == nil {
				t.Fatalf("spool ack missing: %+v %v", recovered, err)
			}
			if ok, err := client.DeleteThreadCAS(retired.ThreadID, retired.Status, retired.LastSeenAt, retired.Host); err != nil || ok {
				t.Fatalf("spool prune cleared receipt: %v %v", ok, err)
			}
		})
	}
}

func TestFenceActualSpoolOrphanQuarantine(t *testing.T) {
	for _, kind := range []string{"sqlite", "postgres"} {
		t.Run(kind, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("SIRSI_ROUTER_STORE_WAKE", "1")
			t.Setenv("SIRSI_AGENT_ID", "ra")
			t.Setenv("SIRSI_THREAD_ID", "")
			t.Setenv(routerstore.EnvCloudHost, "")
			t.Setenv(routerstore.EnvUseMachineIDHost, "")
			backend := fenceSpoolBackend(t, kind)
			wrapped := &orphanInterleavingStore{Store: backend}
			spool := fenceSpoolService(t, wrapped)
			t.Setenv("SIRSI_ROUTER_URL", spool)
			t.Setenv("SIRSI_ROUTER_TOKEN", "")
			old := time.Now().UTC().Add(-2 * time.Hour)
			seed := &Thread{ThreadID: "orphan-spool", AgentID: "fixture-lane", Host: "cloud-fixture", Status: ThreadStatusActive, LastSeenAt: old, CurrentItem: "initial"}
			rows, err := threadRecords(&ThreadRegistry{Threads: map[string]*Thread{seed.ThreadID: seed}})
			if err != nil {
				t.Fatal(err)
			}
			if ok, err := backend.UpsertThreadCAS(rows[0]); err != nil || !ok {
				t.Fatalf("seed: %v %v", ok, err)
			}
			baseline, err := backend.GetThreadRecord(seed.ThreadID)
			if err != nil {
				t.Fatal(err)
			}
			proposed := *seed
			proposed.Status = ThreadStatusQuarantined
			proposed.Quarantine = &ThreadQuarantine{At: time.Now().UTC(), By: "ra", Reason: "stale", PriorStatus: ThreadStatusActive}
			wrapped.before = func() error {
				winner := *seed
				winner.LastSeenAt = old.Add(time.Second)
				winner.CurrentItem = "heartbeat"
				rr, err := threadRecords(&ThreadRegistry{Threads: map[string]*Thread{winner.ThreadID: &winner}})
				if err != nil {
					return err
				}
				rr[0].UpdateOnlyAgent = baseline.Agent
				rr[0].Expected = routerstore.SnapshotThread(baseline)
				ok, err := backend.UpsertThreadCAS(rr[0])
				if err != nil {
					return err
				}
				if !ok {
					return fmt.Errorf("fixture heartbeat not applied")
				}
				return nil
			}
			if err := saveOrphanThread(&proposed, baseline); !errors.Is(err, ErrLostLifecycleFence) {
				t.Fatalf("want lost fence: %v", err)
			}
			got, err := backend.GetThreadRecord(seed.ThreadID)
			if err != nil {
				t.Fatal(err)
			}
			var actual Thread
			if err := json.Unmarshal(got.Payload, &actual); err != nil {
				t.Fatal(err)
			}
			if actual.Status != ThreadStatusActive || actual.CurrentItem != "heartbeat" {
				t.Fatalf("heartbeat lost: %+v", actual)
			}
			actual.Status = ThreadStatusQuarantined
			actual.Quarantine = &ThreadQuarantine{At: time.Now().UTC(), By: "ra", Reason: "stale", PriorStatus: ThreadStatusActive}
			if err := saveOrphanThread(&actual, got); err != nil {
				t.Fatalf("fresh quarantine: %v", err)
			}
			got, err = backend.GetThreadRecord(seed.ThreadID)
			if err != nil || got.Status != string(ThreadStatusQuarantined) {
				t.Fatalf("quarantine: %+v %v", got, err)
			}
			actual.Status = ThreadStatusActive
			actual.Quarantine = nil
			if err := saveOrphanThread(&actual, got); err != nil {
				t.Fatalf("release: %v", err)
			}
			got, err = backend.GetThreadRecord(seed.ThreadID)
			if err != nil || got.Status != string(ThreadStatusActive) {
				t.Fatalf("release: %+v %v", got, err)
			}
		})
	}
}

func TestFenceActualSpoolSuspendedRetirement(t *testing.T) {
	for _, kind := range []string{"sqlite", "postgres"} {
		t.Run(kind, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("SIRSI_ROUTER_STORE_WAKE", "1")
			t.Setenv("SIRSI_AGENT_ID", "fixture-lane")
			t.Setenv("SIRSI_THREAD_ID", "")
			t.Setenv(routerstore.EnvCloudHost, "")
			t.Setenv(routerstore.EnvUseMachineIDHost, "")
			oldMachine := getMachineIDFn()
			setMachineIDFn(func() string { return "fixture-machine" })
			t.Cleanup(func() { setMachineIDFn(oldMachine) })
			defer perPIDProbe(t, 60000)()
			inscriptions := captureSalvageInscriptions(t)
			backend := fenceSpoolBackend(t, kind)
			spool := fenceSpoolService(t, backend)
			t.Setenv("SIRSI_ROUTER_URL", spool)
			t.Setenv("SIRSI_ROUTER_TOKEN", "")
			host, err := os.Hostname()
			if err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC()
			seedPartialFence(t, backend,
				&Thread{ThreadID: "anchor", AgentID: "fixture-lane", Host: host, Surface: "test", MachineID: "fixture-machine", PID: 60000, StartTime: "sig", Status: ThreadStatusActive, LastSeenAt: now},
				&Thread{ThreadID: "suspended", AgentID: "fixture-lane", Host: host, Surface: "test", MachineID: "fixture-machine", Status: ThreadStatusSuspended, LastSeenAt: now.Add(-time.Hour), SuspendPayload: &SuspendPayload{ResumePrompt: "resume fixture work"}})
			retired, err := ReapStrayThreads(t.TempDir())
			if err != nil || len(retired) != 1 {
				t.Fatalf("suspended retirement: %+v %v", retired, err)
			}
			row, err := backend.GetThreadRecord("suspended")
			if err != nil {
				t.Fatal(err)
			}
			var thread Thread
			if err = json.Unmarshal(row.Payload, &thread); err != nil || thread.Status != ThreadStatusClosed || thread.RetirementReceipt == nil || len(*inscriptions) != 1 {
				t.Fatalf("receipt lost: %+v %v", thread, err)
			}
			dir := t.TempDir()
			if err = os.Chmod(dir, 0700); err != nil {
				t.Fatal(err)
			}
			if err = PublishRetiredThreadReceipt(t.TempDir(), "suspended", dir); err != nil {
				t.Fatalf("publication: %v", err)
			}
			row, err = backend.GetThreadRecord("suspended")
			if err != nil {
				t.Fatal(err)
			}
			if err = json.Unmarshal(row.Payload, &thread); err != nil || thread.RetirementReceipt.Acknowledged == nil {
				t.Fatalf("missing ack: %+v %v", thread, err)
			}
		})
	}
}
