package routerstore

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

func orphanPayload(t *testing.T, id, agent, host, status string, seen time.Time, quarantine map[string]any, extra map[string]any) []byte {
	t.Helper()
	m := map[string]any{"thread_id": id, "agent_id": agent, "host": host, "status": status,
		"last_seen_at": seen.UTC().Format(time.RFC3339Nano), "surface": "service"}
	if quarantine != nil {
		m["quarantine"] = quarantine
	}
	for k, v := range extra {
		m[k] = v
	}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func seedOrphan(t *testing.T, backend Store, id, agent, host, status string, seen time.Time) {
	t.Helper()
	ts := seen.UTC().Format(time.RFC3339Nano)
	if err := backend.UpsertThreads([]ThreadRecord{{ThreadID: id, Agent: agent, Status: status, LastSeenAt: ts, Host: host,
		Payload: orphanPayload(t, id, agent, host, status, seen, nil, nil)}}); err != nil {
		t.Fatal(err)
	}
}

func quarantineRecord(t *testing.T, id, agent, host, from string, seen time.Time, extra map[string]any) ThreadRecord {
	t.Helper()
	q := map[string]any{"at": "2026-09-10T15:00:00Z", "by": "ra", "reason": "stale heartbeat", "prior_status": from}
	return ThreadRecord{ThreadID: id, Agent: agent, Status: "quarantined", LastSeenAt: seen.UTC().Format(time.RFC3339Nano), Host: host,
		Payload: orphanPayload(t, id, agent, host, "quarantined", seen, q, extra)}
}

func TestOrphanHostQuarantineRule(t *testing.T) {
	var logs strings.Builder
	backend, client := ruleHarness(t, "enforce", &logs)
	now := time.Date(2026, 9, 10, 15, 0, 0, 0, time.UTC)
	old := now.Add(-48 * time.Hour)

	seedOrphan(t, backend, "o-stale", "router-board", "cloud-board", "active", old)
	seedOrphan(t, backend, "o-fresh", "router-board", "cloud-board", "active", now.Add(-10*time.Minute))
	seedOrphan(t, backend, "o-mac", "ra", "m5-host", "active", old)                 // not a cloud executor host
	seedOrphan(t, backend, "o-adopted", "ra", "cloud-adopted", "active", old)       // cloud-shaped but an admitted machine
	seedOrphan(t, backend, "o-other", "router-board", "cloud-board", "active", old) // for the field-change case
	if _, _, err := backend.MintHostToken("cloud-adopted", "adopted"); err != nil {
		t.Fatal(err)
	}
	if err := backend.AdoptTokenMachineID("cloud-adopted", "M9"); err != nil {
		t.Fatal(err)
	}

	raC := client("ra", "")
	other := client("router-board", "")

	// ra + orphan host + stale: allowed, then released back to the prior status.
	rec := quarantineRecord(t, "o-stale", "router-board", "cloud-board", "active", old, nil)
	if ok, err := raC.UpsertThreadCAS(rec); err != nil || !ok {
		t.Fatalf("ra orphan stale quarantine must be allowed: ok=%v err=%v", ok, err)
	}
	if b, _ := backend.ThreadBinding("o-stale"); b.Status != "quarantined" || b.Host != "cloud-board" {
		t.Fatalf("not quarantined: %+v", b)
	}
	rel := ThreadRecord{ThreadID: "o-stale", Agent: "router-board", Status: "active", LastSeenAt: rec.LastSeenAt, Host: "cloud-board",
		Payload: orphanPayload(t, "o-stale", "router-board", "cloud-board", "active", old, nil, nil)}
	before, err := backend.GetThreadRecord("o-stale")
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := raC.UpsertThreadCAS(rel); ok || !errors.Is(err, ErrThreadAuthority) {
		t.Fatalf("legacy unversioned orphan release must be refused: ok=%v err=%v", ok, err)
	}
	prior, err := backend.GetThreadRecord("o-stale")
	if err != nil || !reflect.DeepEqual(prior, before) {
		t.Fatalf("refused legacy release changed the row: %+v err=%v", prior, err)
	}
	rel.ReleaseExpected = &ThreadReleaseExpected{Agent: prior.Agent, Status: prior.Status, LastSeenAt: prior.LastSeenAt, Host: prior.Host, Payload: prior.Payload}
	if ok, err := raC.UpsertThreadCAS(rel); err != nil || !ok {
		t.Fatalf("ra unquarantine must be allowed: ok=%v err=%v", ok, err)
	}
	if b, _ := backend.ThreadBinding("o-stale"); b.Status != "active" {
		t.Fatalf("not released: %+v", b)
	}

	refused := []struct {
		name string
		c    *RemoteStore
		rec  ThreadRecord
	}{
		{"non-ra agent on orphan host", other, quarantineRecord(t, "o-other", "router-board", "cloud-board", "active", old, nil)},
		{"ra on a fresh orphan row", raC, quarantineRecord(t, "o-fresh", "router-board", "cloud-board", "active", now.Add(-10*time.Minute), nil)},
		{"ra on an admitted foreign Mac host", raC, quarantineRecord(t, "o-mac", "ra", "m5-host", "active", old, nil)},
		{"ra on a cloud-shaped host adopted as a machine", raC, quarantineRecord(t, "o-adopted", "ra", "cloud-adopted", "active", old, nil)},
		{"ra quarantine that also edits another payload field", raC, quarantineRecord(t, "o-other", "router-board", "cloud-board", "active", old, map[string]any{"pid": 1})},
		{"ra quarantine that bumps last_seen_at", raC, quarantineRecord(t, "o-other", "router-board", "cloud-board", "active", now, nil)},
		{"ra plain active rewrite on orphan host", raC, ThreadRecord{ThreadID: "o-other", Agent: "router-board", Status: "active", LastSeenAt: old.UTC().Format(time.RFC3339Nano), Host: "cloud-board",
			Payload: orphanPayload(t, "o-other", "router-board", "cloud-board", "active", old, nil, map[string]any{"surface": "x"})}},
		{"ra closing an orphan thread", raC, ThreadRecord{ThreadID: "o-other", Agent: "router-board", Status: "closed", LastSeenAt: old.UTC().Format(time.RFC3339Nano), Host: "cloud-board",
			Payload: orphanPayload(t, "o-other", "router-board", "cloud-board", "closed", old, nil, nil)}},
	}
	for _, tc := range refused {
		if _, err := tc.c.UpsertThreadCAS(tc.rec); !errors.Is(err, ErrThreadAuthority) {
			t.Errorf("%s: want ErrThreadAuthority, got %v", tc.name, err)
		}
	}
	for _, id := range []string{"o-fresh", "o-mac", "o-adopted", "o-other"} {
		if b, _ := backend.ThreadBinding(id); b.Status != "active" {
			t.Errorf("%s was changed despite refusal: %+v", id, b)
		}
	}
	// ra still cannot DELETE or bulk-rewrite an orphan row.
	if _, err := raC.DeleteThreadCAS("o-other", "active", old.UTC().Format(time.RFC3339Nano), ""); !errors.Is(err, ErrThreadAuthority) {
		t.Errorf("ra delete of orphan row must stay refused, got %v", err)
	}
}
