package routerstore

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type orphanAdoptionInterposer struct {
	*SQLiteStore
	target   string
	machine  string
	armed    atomic.Bool
	once     sync.Once
	adoptErr error
}

func (i *orphanAdoptionInterposer) HostIdentity(id string) (string, error) {
	identity, err := i.SQLiteStore.HostIdentity(id)
	if err == nil && id == i.target && identity == id {
		i.armed.Store(true)
	}
	return identity, err
}

func (i *orphanAdoptionInterposer) GetThreadRecord(id string) (ThreadRecord, error) {
	record, err := i.SQLiteStore.GetThreadRecord(id)
	if err == nil && record.Host == i.target && i.armed.Load() {
		i.once.Do(func() { i.adoptErr = i.SQLiteStore.AdoptTokenMachineID(i.target, i.machine) })
	}
	return record, err
}

func TestObservedOrphanReleaseRejectsAdoptionAfterAuthorityCheck(t *testing.T) {
	for _, machine := range []string{"fixture-adopted-machine", "cloud-orphan-race"} {
		t.Run(machine, func(t *testing.T) {
			backend := newDst(t)
			if _, _, err := backend.MintHostToken("cloud-orphan-race", "synthetic"); err != nil {
				t.Fatal(err)
			}
			ip := &orphanAdoptionInterposer{SQLiteStore: backend, target: "cloud-orphan-race", machine: machine}
			var logs strings.Builder
			_, client := ruleHarnessOn(t, "enforce", &logs, ip)
			seen := time.Date(2026, 9, 8, 15, 0, 0, 0, time.UTC)
			prior := quarantineRecord(t, "orphan-race", "router-board", ip.target, "active", seen, nil)
			if ok, err := backend.UpsertThreadCAS(prior); err != nil || !ok {
				t.Fatal(ok, err)
			}
			actual, err := backend.GetThreadRecord(prior.ThreadID)
			if err != nil {
				t.Fatal(err)
			}
			candidate := ThreadRecord{ThreadID: prior.ThreadID, Agent: prior.Agent, Host: prior.Host, Status: "active", LastSeenAt: prior.LastSeenAt,
				Payload: orphanPayload(t, prior.ThreadID, prior.Agent, prior.Host, "active", seen, nil, nil), ReleaseExpected: threadReleaseExpected(actual)}
			ok, releaseErr := client("ra", "").UpsertThreadCAS(candidate)
			if ip.adoptErr != nil {
				t.Fatal(ip.adoptErr)
			}
			if !ip.armed.Load() {
				t.Fatal("orphan authority check was not reached")
			}
			identity, err := backend.HostIdentity(ip.target)
			if err != nil || identity != machine {
				t.Fatalf("fixture did not commit adoption: %q %v", identity, err)
			}
			if releaseErr == nil && ok {
				t.Fatal("release succeeded after host adoption")
			}
			got, err := backend.GetThreadRecord(prior.ThreadID)
			if err != nil || got.Status != "quarantined" {
				t.Fatalf("stored row: %+v %v", got, err)
			}
		})
	}
}

func TestObservedOrphanReleaseSucceedsWithoutAdoption(t *testing.T) {
	var logs strings.Builder
	backend, client := ruleHarness(t, "enforce", &logs)
	seen := time.Date(2026, 9, 8, 15, 0, 0, 0, time.UTC)
	prior := quarantineRecord(t, "orphan-valid", "router-board", "cloud-orphan-valid", "active", seen, nil)
	if ok, err := backend.UpsertThreadCAS(prior); err != nil || !ok {
		t.Fatal(ok, err)
	}
	actual, err := backend.GetThreadRecord(prior.ThreadID)
	if err != nil {
		t.Fatal(err)
	}
	candidate := ThreadRecord{ThreadID: prior.ThreadID, Agent: prior.Agent, Host: prior.Host, Status: "active", LastSeenAt: prior.LastSeenAt,
		Payload: orphanPayload(t, prior.ThreadID, prior.Agent, prior.Host, "active", seen, nil, nil), ReleaseExpected: threadReleaseExpected(actual)}
	if ok, err := client("ra", "").UpsertThreadCAS(candidate); err != nil || !ok {
		t.Fatalf("valid orphan release: %v %v", ok, err)
	}
	got, err := backend.GetThreadRecord(prior.ThreadID)
	if err != nil || got.Status != "active" || got.LastSeenAt != prior.LastSeenAt {
		t.Fatalf("stored row: %+v %v", got, err)
	}
}

func TestObservedOrphanReleaseScopedRespectsAdoptedIdentity(t *testing.T) {
	for _, adopted := range []bool{false, true} {
		t.Run(map[bool]string{false: "unadopted", true: "adopted"}[adopted], func(t *testing.T) {
			backend := newDst(t)
			host := "cloud-scoped-orphan"
			if _, _, err := backend.MintHostToken(host, "synthetic"); err != nil {
				t.Fatal(err)
			}
			if adopted {
				if err := backend.AdoptTokenMachineID(host, host); err != nil {
					t.Fatal(err)
				}
			}
			seen := time.Date(2026, 9, 8, 15, 0, 0, 0, time.UTC)
			prior := quarantineRecord(t, "scoped-orphan", "router-board", host, "active", seen, nil)
			if ok, err := backend.UpsertThreadCAS(prior); err != nil || !ok {
				t.Fatal(ok, err)
			}
			candidate := ThreadRecord{ThreadID: prior.ThreadID, Agent: prior.Agent, Host: host, Status: "active", LastSeenAt: prior.LastSeenAt,
				Payload: orphanPayload(t, prior.ThreadID, prior.Agent, host, "active", seen, nil, nil), ReleaseExpected: threadReleaseExpected(prior), requireOrphanHost: true}
			ok, err := backend.UpsertThreadCASScoped(candidate, []string{"router-board"})
			if err != nil || ok == adopted {
				t.Fatalf("adopted=%v: ok=%v err=%v", adopted, ok, err)
			}
			got, err := backend.GetThreadRecord(prior.ThreadID)
			want := "active"
			if adopted {
				want = "quarantined"
			}
			if err != nil || got.Status != want {
				t.Fatalf("stored row: %+v %v; want %s", got, err, want)
			}
		})
	}
}

func TestObservedOrphanReleaseRejectsUnqualifiedBackend(t *testing.T) {
	store := &SQLiteStore{d: &dialect{hasPragmas: false}}
	record := ThreadRecord{ThreadID: "orphan", Agent: "ra", Status: "active", ReleaseExpected: &ThreadReleaseExpected{Status: "quarantined"}, requireOrphanHost: true}
	if ok, err := store.UpsertThreadCAS(record); err == nil || ok {
		t.Fatalf("unqualified backend accepted orphan release: %v %v", ok, err)
	}
	if ok, err := store.UpsertThreadCASScoped(record, []string{"ra"}); err == nil || ok {
		t.Fatalf("unqualified scoped backend accepted orphan release: %v %v", ok, err)
	}
}

func threadReleaseExpected(r ThreadRecord) *ThreadReleaseExpected {
	return &ThreadReleaseExpected{Agent: r.Agent, Status: r.Status, LastSeenAt: r.LastSeenAt, Host: r.Host, Payload: append([]byte(nil), r.Payload...)}
}

func TestThreadReleaseCASDoesNotUseAttendedReapShortcut(t *testing.T) {
	var logs strings.Builder
	backend, client := ruleHarness(t, "enforce", &logs)
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 9, 10, 15, 0, 0, 0, time.UTC)
	register(t, backend, "actor", "ra", host, "active", now)
	prior := ThreadRecord{ThreadID: "target", Agent: "ra", Host: host, Status: "quarantined", LastSeenAt: now.Format(time.RFC3339Nano), Payload: []byte(`{"status":"quarantined"}`)}
	if ok, err := backend.UpsertThreadCAS(prior); err != nil || !ok {
		t.Fatal(ok, err)
	}
	candidate := prior
	candidate.Status = "reaped"
	candidate.Payload = []byte(`{"surface":"codex","session_id":"fixture","last_error":"reaped: session fixture lease expired"}`)
	candidate.ReleaseExpected = threadReleaseExpected(prior)
	if ok, err := client("ra", "actor").UpsertThreadCAS(candidate); err == nil || ok {
		t.Fatalf("attended shortcut falsely reported applied: %v %v", ok, err)
	}
	got, err := backend.GetThreadRecord(prior.ThreadID)
	if err != nil || got.Status != "quarantined" {
		t.Fatalf("target changed: %+v %v", got, err)
	}
}

func TestThreadReleaseCASCannotUseEmptyStoreImport(t *testing.T) {
	store := newDst(t)
	r := ThreadRecord{ThreadID: "target", Agent: "ra", Status: "active", Payload: []byte(`{}`), ReleaseExpected: &ThreadReleaseExpected{Status: "quarantined"}}
	if err := store.ImportThreadsIfEmpty([]ThreadRecord{r}); err == nil {
		t.Fatal("import ignored observed-release restriction")
	}
	if _, err := store.GetThreadRecord(r.ThreadID); err == nil {
		t.Fatal("restricted row inserted")
	}
}

func TestThreadReleaseCASAllowsAuthorizedLegacyBlankHost(t *testing.T) {
	f := newScopedFixture(t, []string{"cloud-a"})
	prior := ThreadRecord{ThreadID: "blank-host", Agent: "cloud-a", Status: "quarantined", LastSeenAt: "2026-12-21T10:00:00Z", Payload: []byte(`{"status":"quarantined"}`)}
	if ok, err := f.backend.UpsertThreadCAS(prior); err != nil || !ok {
		t.Fatal(ok, err)
	}
	candidate := prior
	candidate.Status = "active"
	candidate.Payload = []byte(`{"status":"active"}`)
	candidate.ReleaseExpected = threadReleaseExpected(prior)
	if ok, err := f.client("cloud-a").UpsertThreadCAS(candidate); err != nil || !ok {
		t.Fatalf("authorized blank-host release: %v %v", ok, err)
	}
	got, err := f.backend.GetThreadRecord(prior.ThreadID)
	if err != nil || got.Status != "active" || got.Host != f.host {
		t.Fatalf("stored row: %+v %v", got, err)
	}
}

func TestResumeRejectsObservedReleaseRestriction(t *testing.T) {
	f := newScopedFixture(t, []string{"cloud-a"})
	for _, mode := range []string{"local", "scoped", "remote"} {
		t.Run(mode, func(t *testing.T) {
			prior := ThreadRecord{ThreadID: "suspended-" + mode, Agent: "cloud-a", Host: f.host, Status: "suspended", LastSeenAt: "2026-12-21T10:00:00Z", Payload: []byte(`{"status":"suspended"}`)}
			if err := f.backend.UpsertThreads([]ThreadRecord{prior}); err != nil {
				t.Fatal(err)
			}
			candidate := prior
			candidate.Status = "active"
			candidate.Payload = []byte(`{"status":"active"}`)
			candidate.ReleaseExpected = &ThreadReleaseExpected{Status: "quarantined"}
			var err error
			switch mode {
			case "local":
				err = f.backend.ResumeThreadCAS(candidate, prior.LastSeenAt)
			case "scoped":
				err = f.backend.ResumeThreadCASScoped(candidate, prior.LastSeenAt, []string{"cloud-a"})
			case "remote":
				err = f.client("cloud-a").ResumeThreadCAS(candidate, prior.LastSeenAt)
			}
			if err == nil {
				t.Fatal("resume ignored observed-release restriction")
			}
			got, err := f.backend.GetThreadRecord(prior.ThreadID)
			if err != nil || got.Status != "suspended" {
				t.Fatalf("stored row: %+v %v", got, err)
			}
		})
	}
}

func TestRawHTTPResumeRejectsObservedReleaseRestriction(t *testing.T) {
	h := newIdentityHarness(t)
	client := h.client("claude-a")
	if _, err := client.Inbox("claude-a"); err != nil {
		t.Fatal(err)
	}
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	prior := ThreadRecord{ThreadID: "raw-suspended", Agent: "claude-a", Host: host, Status: "suspended", LastSeenAt: h.now.Format(time.RFC3339Nano), Payload: []byte(`{"status":"suspended"}`)}
	if err := h.backend.UpsertThreads([]ThreadRecord{prior}); err != nil {
		t.Fatal(err)
	}
	positive := prior
	positive.ThreadID = "raw-positive"
	if err := h.backend.UpsertThreads([]ThreadRecord{positive}); err != nil {
		t.Fatal(err)
	}
	positive.Status = "active"
	positive.Payload = []byte(`{"status":"active"}`)
	positiveBody, err := json.Marshal(map[string]any{"args": []any{positive, prior.LastSeenAt}})
	if err != nil {
		t.Fatal(err)
	}
	if code := signedPost(t, h.srv.URL, "host-token", client.session, client.runtime, "ResumeThreadCAS", "1788386400000.release-positive", positiveBody); code != 200 {
		t.Fatalf("authorized ordinary resume failed: %d", code)
	}
	candidate := prior
	candidate.Status = "active"
	candidate.Payload = []byte(`{"status":"active"}`)
	candidate.ReleaseExpected = &ThreadReleaseExpected{Status: "quarantined"}
	body, err := json.Marshal(map[string]any{"args": []any{candidate, prior.LastSeenAt}})
	if err != nil {
		t.Fatal(err)
	}
	code := signedPost(t, h.srv.URL, "host-token", client.session, client.runtime, "ResumeThreadCAS", "1788386400000.release-restriction", body)
	if code < 400 {
		t.Fatalf("raw HTTP accepted restricted resume: %d", code)
	}
	got, err := h.backend.GetThreadRecord(prior.ThreadID)
	if err != nil || got.Status != "suspended" {
		t.Fatalf("stored row: %+v %v", got, err)
	}
}

func TestRawHTTPImportRejectsObservedReleaseRestriction(t *testing.T) {
	h := newIdentityHarness(t)
	client := h.client("claude-a")
	if _, err := client.Inbox("claude-a"); err != nil {
		t.Fatal(err)
	}
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	positive := ThreadRecord{ThreadID: "raw-import-positive", Agent: "claude-a", Host: host, Status: "active", LastSeenAt: h.now.Format(time.RFC3339Nano), Payload: []byte(`{"status":"active"}`)}
	body, err := json.Marshal(map[string]any{"args": []any{[]ThreadRecord{positive}}})
	if err != nil {
		t.Fatal(err)
	}
	if code := signedPost(t, h.srv.URL, "host-token", client.session, client.runtime, "ImportThreadsIfEmpty", "1788386400000.import-positive", body); code != 200 {
		t.Fatalf("authorized ordinary import failed: %d", code)
	}
	restricted := positive
	restricted.ThreadID = "raw-import-restricted"
	restricted.ReleaseExpected = &ThreadReleaseExpected{Status: "quarantined"}
	body, err = json.Marshal(map[string]any{"args": []any{[]ThreadRecord{restricted}}})
	if err != nil {
		t.Fatal(err)
	}
	if code := signedPost(t, h.srv.URL, "host-token", client.session, client.runtime, "ImportThreadsIfEmpty", "1788386400000.import-restricted", body); code < 400 {
		t.Fatalf("raw HTTP accepted restricted import: %d", code)
	}
	if _, err := h.backend.GetThreadRecord(restricted.ThreadID); err == nil {
		t.Fatal("restricted row was inserted")
	}
}

func TestThreadReleaseCASComparesTimestampsChronologically(t *testing.T) {
	f := newScopedFixture(t, []string{"cloud-a"})
	prior := ThreadRecord{ThreadID: "fractional", Agent: "cloud-a", Host: f.host, Status: "quarantined", LastSeenAt: "2026-12-21T10:00:00Z", Payload: []byte(`{"status":"quarantined"}`)}
	if ok, err := f.backend.UpsertThreadCAS(prior); err != nil || !ok {
		t.Fatal(ok, err)
	}
	candidate := prior
	candidate.Status, candidate.LastSeenAt = "active", "2026-12-21T10:00:00.1Z"
	candidate.Payload = []byte(`{"status":"active"}`)
	candidate.ReleaseExpected = threadReleaseExpected(prior)
	if ok, err := f.client("cloud-a").UpsertThreadCAS(candidate); err != nil || !ok {
		t.Fatalf("later fractional timestamp rejected: %v %v", ok, err)
	}
	later := candidate
	later.ReleaseExpected = nil
	later.LastSeenAt = "2026-12-21T10:00:00.100000001Z"
	if ok, err := f.backend.UpsertThreadCAS(later); err != nil || !ok {
		t.Fatalf("subsequent newer lifecycle write rejected: %v %v", ok, err)
	}
}

func TestThreadReleaseCASRequiresExactObservedRow(t *testing.T) {
	f := newScopedFixture(t, []string{"cloud-a"})
	for _, tc := range []struct {
		name   string
		remote bool
	}{{"local", false}, {"scoped-remote", true}} {
		t.Run(tc.name, func(t *testing.T) {
			original := ThreadRecord{ThreadID: "release-" + tc.name, Agent: "cloud-a", Host: f.host, Status: "quarantined", LastSeenAt: "2026-12-21T10:00:00Z", Payload: []byte(`{"status":"quarantined","note":"observed"}`)}
			if ok, err := f.backend.UpsertThreadCAS(original); err != nil || !ok {
				t.Fatal(ok, err)
			}
			call := f.backend.UpsertThreadCAS
			if tc.remote {
				call = f.client("cloud-a").UpsertThreadCAS
			}
			candidate := original
			candidate.Status = "active"
			candidate.Payload = []byte(`{"status":"active"}`)
			candidate.ReleaseExpected = threadReleaseExpected(original)
			if err := f.backend.UpsertThreads([]ThreadRecord{candidate}); err == nil {
				t.Fatal("bulk write ignored observed-release restriction")
			}
			if err := f.client("cloud-a").UpsertThreads([]ThreadRecord{candidate}); err == nil {
				t.Fatal("remote bulk write ignored observed-release restriction")
			}
			if err := f.client("cloud-a").ImportThreadsIfEmpty([]ThreadRecord{candidate}); err == nil {
				t.Fatal("remote import ignored observed-release restriction")
			}
			malformed := candidate
			malformed.Payload = []byte(`{"status":"blocked"}`)
			if ok, err := call(malformed); err == nil || ok {
				t.Fatalf("mismatched payload status accepted: %v %v", ok, err)
			}
			malformed = candidate
			malformed.Status = "invented"
			malformed.Payload = []byte(`{"status":"invented"}`)
			if ok, err := call(malformed); err == nil || ok {
				t.Fatalf("invalid target status accepted: %v %v", ok, err)
			}
			if tc.remote {
				foreign := candidate
				foreign.Agent = "other"
				if ok, err := call(foreign); err == nil || ok {
					t.Fatalf("scope accepted foreign agent: %v %v", ok, err)
				}
			}
			stale := candidate
			bad := *candidate.ReleaseExpected
			bad.Payload = []byte(`{"status":"quarantined","note":"different"}`)
			stale.ReleaseExpected = &bad
			if ok, err := call(stale); err != nil || ok {
				t.Fatalf("changed observed payload accepted: %v %v", ok, err)
			}
			missing := candidate
			missing.ThreadID = "missing-" + tc.name
			if ok, err := call(missing); err != nil || ok {
				t.Fatalf("missing observed row inserted: %v %v", ok, err)
			}
			if ok, err := call(candidate); err != nil || !ok {
				t.Fatalf("matching release rejected: %v %v", ok, err)
			}
			got, err := f.backend.GetThreadRecord(original.ThreadID)
			if err != nil || got.Status != "active" || !bytes.Equal(got.Payload, candidate.Payload) {
				t.Fatalf("stored release = %+v, %v", got, err)
			}
		})
	}
}

func TestThreadReleaseCASVersionFailsClosedForLegacyDecoder(t *testing.T) {
	r := ThreadRecord{ThreadID: "own", ReleaseExpected: &ThreadReleaseExpected{Status: "quarantined"}}
	wire, err := json.Marshal([]any{"thread-release-observed.v1", r})
	if err != nil {
		t.Fatal(err)
	}
	var legacy ThreadRecord
	if err := json.Unmarshal(wire, &legacy); err == nil {
		t.Fatal("legacy decoder ignored release restriction")
	}
	var current ThreadRecord
	if err := decodeThreadCASArgument(wire, &current); err != nil || current.ReleaseExpected == nil {
		t.Fatal("versioned release restriction rejected", err)
	}
	plain, _ := json.Marshal(r)
	if err := decodeThreadCASArgument(plain, &current); err == nil {
		t.Fatal("unversioned release restriction accepted")
	}
}

func TestObservedOrphanReleasePostgresRefusesConcurrentAdoption(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL test database")
	}
	backend := newDst(t)
	host := "cloud-pg-orphan-race"
	if _, _, err := backend.MintHostToken(host, "synthetic"); err != nil {
		t.Fatal(err)
	}
	seen := time.Date(2026, 9, 8, 15, 0, 0, 0, time.UTC)
	prior := quarantineRecord(t, "pg-orphan", "router-board", host, "active", seen, nil)
	if ok, err := backend.UpsertThreadCAS(prior); err != nil || !ok {
		t.Fatal(ok, err)
	}
	candidate := ThreadRecord{ThreadID: prior.ThreadID, Agent: prior.Agent, Host: host, Status: "active", LastSeenAt: prior.LastSeenAt,
		Payload: orphanPayload(t, prior.ThreadID, prior.Agent, host, "active", seen, nil, nil), ReleaseExpected: threadReleaseExpected(prior), requireOrphanHost: true}
	tx, err := backend.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`UPDATE host_tokens SET machine_id=? WHERE host=?`, host, host); err != nil {
		t.Fatal(err)
	}
	type outcome struct {
		ok  bool
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		ok, err := backend.UpsertThreadCAS(candidate)
		done <- outcome{ok, err}
	}()
	select {
	case result := <-done:
		if result.ok || result.err == nil || !strings.Contains(result.err.Error(), "could not obtain lock") {
			t.Fatalf("concurrent adoption must refuse release: %+v", result)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("NOWAIT release did not finish")
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if ok, err := backend.UpsertThreadCAS(candidate); err != nil || ok {
		t.Fatalf("committed adoption must lose fence: %v %v", ok, err)
	}
	got, err := backend.GetThreadRecord(prior.ThreadID)
	if err != nil || got.Status != "quarantined" {
		t.Fatalf("stored row: %+v %v", got, err)
	}
}

func TestObservedOrphanReleasePostgresNowaitPreservesRow(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL test database")
	}
	backend := newDst(t)
	host := "cloud-pg-orphan-timeout"
	if _, _, err := backend.MintHostToken(host, "synthetic"); err != nil {
		t.Fatal(err)
	}
	seen := time.Date(2026, 9, 8, 15, 0, 0, 0, time.UTC)
	prior := quarantineRecord(t, "pg-orphan-timeout", "router-board", host, "active", seen, nil)
	if ok, err := backend.UpsertThreadCAS(prior); err != nil || !ok {
		t.Fatal(ok, err)
	}
	candidate := ThreadRecord{ThreadID: prior.ThreadID, Agent: prior.Agent, Host: host, Status: "active", LastSeenAt: prior.LastSeenAt,
		Payload: orphanPayload(t, prior.ThreadID, prior.Agent, host, "active", seen, nil, nil), ReleaseExpected: threadReleaseExpected(prior), requireOrphanHost: true}
	tx, err := backend.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`UPDATE host_tokens SET machine_id=? WHERE host=?`, host, host); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	ok, err := backend.UpsertThreadCAS(candidate)
	elapsed := time.Since(started)
	if err == nil || !strings.Contains(err.Error(), "could not obtain lock") || ok || elapsed > 2*time.Second {
		t.Fatalf("contended release: ok=%v err=%v elapsed=%s", ok, err, elapsed)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	got, err := backend.GetThreadRecord(prior.ThreadID)
	if err != nil || got.Status != "quarantined" {
		t.Fatalf("stored row after NOWAIT refusal: %+v %v", got, err)
	}
}

func TestObservedOrphanReleasePostgresCancellationReleasesTokenLock(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL test database")
	}
	backend := newDst(t)
	host := "cloud-pg-cancel"
	if _, _, err := backend.MintHostToken(host, "synthetic"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tx, err := backend.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := backend.lockOrphanIdentity(ctx, tx); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := backend.db.Exec(`UPDATE host_tokens SET machine_id=? WHERE host=?`, host, host)
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("token writer finished while release held lock: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("token writer after cancellation: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("token writer remained blocked after release cancellation")
	}
}

func TestObservedOrphanReleasePostgresBlockedUpdateTimesOut(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL test database")
	}
	backend := newDst(t)
	host := "cloud-pg-row-blocked"
	if _, _, err := backend.MintHostToken(host, "synthetic"); err != nil {
		t.Fatal(err)
	}
	seen := time.Date(2026, 9, 8, 15, 0, 0, 0, time.UTC)
	prior := quarantineRecord(t, "pg-row-blocked", "router-board", host, "active", seen, nil)
	if ok, err := backend.UpsertThreadCAS(prior); err != nil || !ok {
		t.Fatal(ok, err)
	}
	candidate := ThreadRecord{ThreadID: prior.ThreadID, Agent: prior.Agent, Host: host, Status: "active", LastSeenAt: prior.LastSeenAt,
		Payload: orphanPayload(t, prior.ThreadID, prior.Agent, host, "active", seen, nil, nil), ReleaseExpected: threadReleaseExpected(prior), requireOrphanHost: true}
	blocker, err := backend.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = blocker.Rollback() }()
	var id string
	if err := blocker.QueryRow(`SELECT thread_id FROM threads WHERE thread_id=? FOR UPDATE`, prior.ThreadID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	type outcome struct {
		ok  bool
		err error
	}
	done := make(chan outcome, 1)
	go func() { ok, err := backend.UpsertThreadCAS(candidate); done <- outcome{ok, err} }()
	deadline := time.Now().Add(800 * time.Millisecond)
	waiting := false
	for time.Now().Before(deadline) {
		if err := backend.db.QueryRow(`SELECT EXISTS (SELECT 1 FROM pg_stat_activity a WHERE a.datname=current_database() AND a.wait_event_type='Lock' AND a.query LIKE '%SELECT thread_id FROM threads%' AND NOT EXISTS (SELECT 1 FROM pg_locks l WHERE l.pid=a.pid AND l.relation='router.host_tokens'::regclass AND l.mode='ShareLock' AND l.granted))`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !waiting {
		t.Fatal("release update was not observed waiting for the row lock")
	}
	writer := make(chan error, 1)
	go func() {
		_, err := backend.db.Exec(`UPDATE host_tokens SET label=? WHERE host=?`, "after-release", host)
		writer <- err
	}()
	select {
	case result := <-done:
		if result.ok || result.err == nil || !strings.Contains(result.err.Error(), "lock timeout") {
			t.Fatalf("blocked update outcome: %+v", result)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("blocked update did not terminate")
	}
	select {
	case err := <-writer:
		if err != nil {
			t.Fatalf("token writer after release timeout: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("token writer remained blocked after release timeout")
	}
	if err := blocker.Rollback(); err != nil {
		t.Fatal(err)
	}
	got, err := backend.GetThreadRecord(prior.ThreadID)
	if err != nil || got.Status != "quarantined" {
		t.Fatalf("stored row: %+v %v", got, err)
	}
}

func TestObservedOrphanReleasePostgresInterruptedConnectionReleasesLock(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL test database")
	}
	backend := newDst(t)
	host := "cloud-pg-interrupted"
	if _, _, err := backend.MintHostToken(host, "synthetic"); err != nil {
		t.Fatal(err)
	}
	seen := time.Date(2026, 9, 8, 15, 0, 0, 0, time.UTC)
	prior := quarantineRecord(t, "pg-interrupted", "router-board", host, "active", seen, nil)
	if ok, err := backend.UpsertThreadCAS(prior); err != nil || !ok {
		t.Fatal(ok, err)
	}
	candidate := ThreadRecord{ThreadID: prior.ThreadID, Agent: prior.Agent, Host: host, Status: "active", LastSeenAt: prior.LastSeenAt,
		Payload: orphanPayload(t, prior.ThreadID, prior.Agent, host, "active", seen, nil, nil), ReleaseExpected: threadReleaseExpected(prior), requireOrphanHost: true}
	blocker, err := backend.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = blocker.Rollback() }()
	var id string
	if err := blocker.QueryRow(`SELECT thread_id FROM threads WHERE thread_id=? FOR UPDATE`, prior.ThreadID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	type outcome struct {
		ok  bool
		err error
	}
	done := make(chan outcome, 1)
	go func() { ok, err := backend.UpsertThreadCAS(candidate); done <- outcome{ok, err} }()
	deadline := time.Now().Add(800 * time.Millisecond)
	var pid int
	for time.Now().Before(deadline) {
		err = backend.db.QueryRow(`SELECT a.pid FROM pg_stat_activity a WHERE a.datname=current_database() AND a.wait_event_type='Lock' AND a.query LIKE '%SELECT thread_id FROM threads%' AND NOT EXISTS (SELECT 1 FROM pg_locks l WHERE l.pid=a.pid AND l.relation='router.host_tokens'::regclass AND l.mode='ShareLock' AND l.granted) LIMIT 1`).Scan(&pid)
		if err == nil {
			break
		}
		if !errors.Is(err, sql.ErrNoRows) {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if pid == 0 {
		t.Fatal("release backend was not observed waiting without the token lock")
	}
	var terminated bool
	if err := backend.db.QueryRow(`SELECT pg_terminate_backend(?)`, pid).Scan(&terminated); err != nil || !terminated {
		t.Fatalf("terminate synthetic release backend: %v %v", terminated, err)
	}
	select {
	case result := <-done:
		if result.ok || result.err == nil {
			t.Fatalf("interrupted release: %+v", result)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("interrupted release did not return")
	}
	if _, err := backend.db.Exec(`UPDATE host_tokens SET label=? WHERE host=?`, "after-interruption", host); err != nil {
		t.Fatalf("token writer after interruption: %v", err)
	}
	if err := blocker.Rollback(); err != nil {
		t.Fatal(err)
	}
	got, err := backend.GetThreadRecord(prior.ThreadID)
	if err != nil || got.Status != "quarantined" {
		t.Fatalf("stored row: %+v %v", got, err)
	}
}

func TestObservedOrphanReleasePostgresServiceRole(t *testing.T) {
	dsn := pgTestDSN()
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL test database")
	}
	admin := newDst(t)
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.User("router_service")
	service, err := OpenPostgres(u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = service.Close() }()
	for _, adopted := range []bool{false, true} {
		name := "unadopted"
		if adopted {
			name = "adopted"
		}
		t.Run(name, func(t *testing.T) {
			host := "cloud-service-" + name
			if _, _, err := admin.MintHostToken(host, "synthetic"); err != nil {
				t.Fatal(err)
			}
			if adopted {
				if err := admin.AdoptTokenMachineID(host, host); err != nil {
					t.Fatal(err)
				}
			}
			seen := time.Date(2026, 9, 8, 15, 0, 0, 0, time.UTC)
			prior := quarantineRecord(t, "service-"+name, "router-board", host, "active", seen, nil)
			if ok, err := admin.UpsertThreadCAS(prior); err != nil || !ok {
				t.Fatal(ok, err)
			}
			candidate := ThreadRecord{ThreadID: prior.ThreadID, Agent: prior.Agent, Host: host, Status: "active", LastSeenAt: prior.LastSeenAt,
				Payload: orphanPayload(t, prior.ThreadID, prior.Agent, host, "active", seen, nil, nil), ReleaseExpected: threadReleaseExpected(prior), requireOrphanHost: true}
			ok, err := service.UpsertThreadCASScoped(candidate, []string{"router-board"})
			if err != nil || ok == adopted {
				t.Fatalf("adopted=%v: ok=%v err=%v", adopted, ok, err)
			}
			got, err := admin.GetThreadRecord(prior.ThreadID)
			want := "active"
			if adopted {
				want = "quarantined"
			}
			if err != nil || got.Status != want {
				t.Fatalf("stored row: %+v %v; want %s", got, err, want)
			}
		})
	}
}

func TestObservedOrphanReleaseScopedHTTP(t *testing.T) {
	for _, tc := range []struct {
		name    string
		allowed bool
		adopt   bool
	}{
		{"allowed", true, false}, {"adopted-before-write", true, true}, {"outside-scope", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backend := newDst(t)
			host := "cloud-http-" + tc.name
			if _, _, err := backend.MintHostToken(host, "synthetic-target"); err != nil {
				t.Fatal(err)
			}
			scope := []string{"ra"}
			if tc.allowed {
				scope = append(scope, "router-board")
			}
			token, _, err := backend.MintScopedHostToken("cloud-http-client", "synthetic-client", scope)
			if err != nil {
				t.Fatal(err)
			}
			var store Store = backend
			var interposer *orphanAdoptionInterposer
			if tc.adopt {
				interposer = &orphanAdoptionInterposer{SQLiteStore: backend, target: host, machine: host}
				store = interposer
			}
			h, err := Handler(store, ServerOptions{Token: "synthetic-admin", MaxWait: time.Second, RuleOfRa: "enforce", RuleOfRaStale: 10 * time.Minute,
				now: func() time.Time { return time.Date(2026, 9, 10, 15, 0, 0, 0, time.UTC) }})
			if err != nil {
				t.Fatal(err)
			}
			srv := httptest.NewServer(h)
			defer srv.Close()
			seen := time.Date(2026, 9, 8, 15, 0, 0, 0, time.UTC)
			prior := quarantineRecord(t, "scoped-http-"+tc.name, "router-board", host, "active", seen, nil)
			if ok, err := backend.UpsertThreadCAS(prior); err != nil || !ok {
				t.Fatal(ok, err)
			}
			candidate := ThreadRecord{ThreadID: prior.ThreadID, Agent: prior.Agent, Host: host, Status: "active", LastSeenAt: prior.LastSeenAt,
				Payload: orphanPayload(t, prior.ThreadID, prior.Agent, host, "active", seen, nil, nil), ReleaseExpected: threadReleaseExpected(prior)}
			rs := NewRemoteStore(srv.URL, token)
			rs.sessionDir = ""
			rs.host = "cloud-http-client"
			rs.agent = "ra"
			rs.now = func() time.Time { return time.Date(2026, 9, 10, 15, 0, 0, 0, time.UTC) }
			ok, err := rs.UpsertThreadCAS(candidate)
			if tc.allowed && !tc.adopt {
				if err != nil || !ok {
					t.Fatalf("allowed release: %v %v", ok, err)
				}
			} else if tc.adopt {
				if err != nil || ok {
					t.Fatalf("adopted release must lose its fence: %v %v", ok, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "lane scope") || ok {
				t.Fatalf("outside-scope release must be refused: %v %v", ok, err)
			}
			if interposer != nil && (!interposer.armed.Load() || interposer.adoptErr != nil) {
				t.Fatalf("adoption interposer: armed=%v err=%v release=%v", interposer.armed.Load(), interposer.adoptErr, err)
			}
			got, err := backend.GetThreadRecord(prior.ThreadID)
			want := "quarantined"
			if tc.allowed && !tc.adopt {
				want = "active"
			}
			if err != nil || got.Status != want {
				t.Fatalf("stored row: %+v %v; want %s", got, err, want)
			}
		})
	}
}

func TestObservedOrphanReleasePostgresRevocationProceedsWhileRowBlocked(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL test database")
	}
	backend := newDst(t)
	_, token, err := backend.MintHostToken("cloud-unrelated-revoke", "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	host := "cloud-pg-revoke-control"
	seen := time.Date(2026, 9, 8, 15, 0, 0, 0, time.UTC)
	prior := quarantineRecord(t, "pg-revoke-control", "router-board", host, "active", seen, nil)
	if ok, err := backend.UpsertThreadCAS(prior); err != nil || !ok {
		t.Fatal(ok, err)
	}
	candidate := ThreadRecord{ThreadID: prior.ThreadID, Agent: prior.Agent, Host: host, Status: "active", LastSeenAt: prior.LastSeenAt,
		Payload: orphanPayload(t, prior.ThreadID, prior.Agent, host, "active", seen, nil, nil), ReleaseExpected: threadReleaseExpected(prior), requireOrphanHost: true}
	blocker, err := backend.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = blocker.Rollback() }()
	var id string
	if err := blocker.QueryRow(`SELECT thread_id FROM threads WHERE thread_id=? FOR UPDATE`, prior.ThreadID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	type outcome struct {
		ok  bool
		err error
	}
	releaseDone := make(chan outcome, 1)
	go func() { ok, err := backend.UpsertThreadCAS(candidate); releaseDone <- outcome{ok, err} }()
	deadline := time.Now().Add(800 * time.Millisecond)
	waiting := false
	for time.Now().Before(deadline) {
		if err := backend.db.QueryRow(`SELECT EXISTS (SELECT 1 FROM pg_stat_activity a WHERE a.datname=current_database() AND a.wait_event_type='Lock' AND a.query LIKE '%SELECT thread_id FROM threads%' AND NOT EXISTS (SELECT 1 FROM pg_locks l WHERE l.pid=a.pid AND l.relation='router.host_tokens'::regclass AND l.mode='ShareLock' AND l.granted))`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !waiting {
		t.Fatal("release was not observed waiting without the token lock")
	}
	revokeDone := make(chan error, 1)
	go func() { revokeDone <- backend.RevokeHostToken(token.ID) }()
	select {
	case err := <-revokeDone:
		if err != nil {
			t.Fatalf("revocation while row blocked: %v", err)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("revocation waited on a blocked release")
	}
	select {
	case got := <-releaseDone:
		if got.ok || got.err == nil || !strings.Contains(got.err.Error(), "lock timeout") {
			t.Fatalf("blocked release: %+v", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("release did not time out")
	}
	if err := blocker.Rollback(); err != nil {
		t.Fatal(err)
	}
	got, err := backend.GetThreadRecord(prior.ThreadID)
	if err != nil || got.Status != "quarantined" {
		t.Fatalf("stored row: %+v %v", got, err)
	}
}

func TestObservedOrphanReleasePostgresSnapshotIsolationControl(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL test database")
	}
	for _, tc := range []struct {
		name         string
		isolation    sql.IsolationLevel
		wantAffected int64
	}{
		{"configured-repeatable-read", sql.LevelDefault, 1}, {"explicit-read-committed", sql.LevelReadCommitted, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			admin := newDst(t)
			u, err := url.Parse(pgTestDSN())
			if err != nil {
				t.Fatal(err)
			}
			q := u.Query()
			q.Set("default_transaction_isolation", "repeatable read")
			u.RawQuery = q.Encode()
			store, err := OpenPostgres(u.String())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = store.Close() }()
			var configured string
			if err := store.db.QueryRow(`SHOW default_transaction_isolation`).Scan(&configured); err != nil || configured != "repeatable read" {
				t.Fatalf("configured isolation %q: %v", configured, err)
			}
			host := "cloud-snapshot-control"
			if _, _, err := admin.MintHostToken(host, "synthetic"); err != nil {
				t.Fatal(err)
			}
			seen := time.Date(2026, 9, 8, 15, 0, 0, 0, time.UTC)
			prior := quarantineRecord(t, "snapshot-control", "router-board", host, "active", seen, nil)
			if ok, err := admin.UpsertThreadCAS(prior); err != nil || !ok {
				t.Fatal(ok, err)
			}
			candidate := ThreadRecord{ThreadID: prior.ThreadID, Agent: prior.Agent, Host: host, Status: "active", LastSeenAt: prior.LastSeenAt,
				Payload: orphanPayload(t, prior.ThreadID, prior.Agent, host, "active", seen, nil, nil), ReleaseExpected: threadReleaseExpected(prior), requireOrphanHost: true}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			tx, err := store.db.BeginTx(ctx, &sql.TxOptions{Isolation: tc.isolation})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback() }()
			if err := configureOrphanRelease(ctx, tx); err != nil {
				t.Fatal(err)
			}
			found, err := lockObservedReleaseRow(ctx, tx, prior.ThreadID, nil)
			if err != nil || !found {
				t.Fatal(found, err)
			}
			if err := admin.AdoptTokenMachineID(host, host); err != nil {
				t.Fatal(err)
			}
			if err := store.lockOrphanIdentity(ctx, tx); err != nil {
				t.Fatal(err)
			}
			res, err := updateObservedRelease(ctx, tx, candidate, nil)
			if err != nil {
				t.Fatal(err)
			}
			n, err := res.RowsAffected()
			if err != nil || n != tc.wantAffected {
				t.Fatalf("affected=%d err=%v; want %d", n, err, tc.wantAffected)
			}
			// Always roll back the unsafe negative control and positive control.
			if err := tx.Rollback(); err != nil {
				t.Fatal(err)
			}
			got, err := admin.GetThreadRecord(prior.ThreadID)
			if err != nil || got.Status != "quarantined" {
				t.Fatalf("row: %+v %v", got, err)
			}
		})
	}
}

func TestObservedOrphanReleasePostgresScopedRowLockExcludesOtherLane(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires isolated PostgreSQL test database")
	}
	store := newDst(t)
	prior := ThreadRecord{ThreadID: "scope-other", Agent: "other", Host: "cloud-scope-other", Status: "quarantined", LastSeenAt: "2026-09-08T15:00:00Z", Payload: []byte(`{"status":"quarantined"}`)}
	if ok, err := store.UpsertThreadCAS(prior); err != nil || !ok {
		t.Fatal(ok, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	tx, err := store.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := configureOrphanRelease(ctx, tx); err != nil {
		t.Fatal(err)
	}
	found, err := lockObservedReleaseRow(ctx, tx, prior.ThreadID, []string{"router-board"})
	if err != nil || found {
		t.Fatalf("foreign row locked: %v %v", found, err)
	}
	if err := scopeViolation(ctx, tx, prior.ThreadID, map[string]bool{"router-board": true}); !errors.Is(err, ErrLaneScope) {
		t.Fatalf("scope result: %v", err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := store.db.Exec(`UPDATE threads SET status=? WHERE thread_id=?`, "blocked", prior.ThreadID)
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("foreign row was locked")
	}
}
