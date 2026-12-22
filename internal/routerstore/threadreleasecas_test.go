package routerstore

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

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
