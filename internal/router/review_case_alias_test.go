package router

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
)

func TestReviewStoreCaseAliasMutationDoesNotReportFalseSuccess(t *testing.T) {
	original := []byte(`{"thread_id":"synthetic","agent_id":"fixture-lane","CURRENT_ITEM":"old-item"}`)
	var thread Thread
	if err := json.Unmarshal(original, &thread); err != nil {
		t.Fatal(err)
	}
	if thread.CurrentItem != "old-item" {
		t.Fatalf("fixture did not decode alias: %q", thread.CurrentItem)
	}
	thread.CurrentItem = ""
	desired, err := json.Marshal(&thread)
	if err != nil {
		t.Fatal(err)
	}
	merged, err := mergeThreadPayload(routerstore.ThreadRecord{Payload: original}, desired)
	if err != nil {
		return
	} // Refusal would also prevent false success.
	var stored Thread
	if err := json.Unmarshal(merged, &stored); err != nil {
		t.Fatal(err)
	}
	if stored.CurrentItem != "" {
		t.Errorf("successful merge kept old case-aliased value: %q", stored.CurrentItem)
	}
}

func TestInjectedWakeClearsCaseAliasedCurrentItem(t *testing.T) {
	t.Setenv(routerstore.EnvCloudHost, "")
	t.Setenv(routerstore.EnvUseMachineIDHost, "")
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	s, err := routerstore.OpenPath(filepath.Join(t.TempDir(), "fixture.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	row := routerstore.ThreadRecord{ThreadID: "wake-alias", Agent: "fixture-lane", Host: host, Status: "active", LastSeenAt: "2026-01-01T00:00:00Z", Payload: []byte(`{"thread_id":"wake-alias","agent_id":"fixture-lane","status":"active","pid":12345,"start_time":"fixture-generation","CURRENT_ITEM":"old","future":{"keep":1}}`)}
	if ok, err := s.UpsertThreadCAS(row); err != nil || !ok {
		t.Fatalf("seed: %v %v", ok, err)
	}
	b := wakeLaneBinding{store: s, thread: Thread{ThreadID: row.ThreadID, AgentID: row.Agent, PID: 12345, StartTime: "fixture-generation"}}
	if err := b.setThreadFields(func(th *Thread) { th.CurrentItem = "" }); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetThreadRecord(row.ThreadID)
	if err != nil {
		t.Fatal(err)
	}
	var th Thread
	if err = json.Unmarshal(got.Payload, &th); err != nil {
		t.Fatal(err)
	}
	var raw map[string]json.RawMessage
	if err = json.Unmarshal(got.Payload, &raw); err != nil {
		t.Fatal(err)
	}
	if th.CurrentItem != "" || string(raw["future"]) != `{"keep":1}` {
		t.Fatalf("wake mutation retained stale state or lost extension: %s", got.Payload)
	}
}

func TestReviewStoreCaseAliasLifecycleSave(t *testing.T) {
	backend, _ := retirementDeliveryFixture(t, nil)
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	old := routerstore.ThreadRecord{ThreadID: "synthetic-alias", Agent: "fixture-lane", Status: "active", LastSeenAt: "2026-01-01T00:00:00.000000000Z", Host: host, Payload: []byte(`{"thread_id":"synthetic-alias","agent_id":"fixture-lane","status":"active","CURRENT_ITEM":"old-item"}`)}
	if ok, err := backend.UpsertThreadCAS(old); err != nil || !ok {
		t.Fatalf("seed: %v %v", ok, err)
	}
	reg, err := loadThreadRegistryOne(t.TempDir(), old.ThreadID)
	if err != nil {
		t.Fatal(err)
	}
	reg.Threads[old.ThreadID].CurrentItem = ""
	reg.Threads[old.ThreadID].LastSeenAt = time.Now().UTC()
	if err := SaveThreadRegistry(t.TempDir(), reg); err != nil {
		t.Fatalf("save refused safely: %v", err)
	}
	stored, err := backend.GetThreadRecord(old.ThreadID)
	if err != nil {
		t.Fatal(err)
	}
	var observed Thread
	if err := json.Unmarshal(stored.Payload, &observed); err != nil {
		t.Fatal(err)
	}
	if observed.CurrentItem != "" {
		t.Errorf("lifecycle save returned success but retained old value %q", observed.CurrentItem)
	}
}

func TestStoreMergeKnownAliasesAndAmbiguity(t *testing.T) {
	for _, tc := range []struct {
		name, source string
		refuse       bool
	}{
		{"current", `{"CURRENT_ITEM":"old","future":{"keep":1}}`, false},
		{"error", `{"LAST_ERROR":"old","future":{"keep":1}}`, false},
		{"ambiguous", `{"CURRENT_ITEM":"old","current_item":"new"}`, true},
		{"duplicate", `{"current_item":"old","current_item":"new"}`, true},
		{"nested-duplicate", `{"CURRENT_ITEM":"old","future":{"x":1,"x":2}}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var th Thread
			if err := json.Unmarshal([]byte(tc.source), &th); err != nil {
				t.Fatal(err)
			}
			th.CurrentItem = ""
			th.LastError = ""
			desired, err := json.Marshal(th)
			if err != nil {
				t.Fatal(err)
			}
			got, err := mergeThreadPayload(routerstore.ThreadRecord{Payload: []byte(tc.source)}, desired)
			if tc.refuse {
				if err == nil {
					t.Fatal("ambiguous source accepted")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var decoded Thread
			if err = json.Unmarshal(got, &decoded); err != nil {
				t.Fatal(err)
			}
			var raw map[string]json.RawMessage
			if err = json.Unmarshal(got, &raw); err != nil {
				t.Fatal(err)
			}
			if decoded.CurrentItem != "" || decoded.LastError != "" || string(raw["future"]) != `{"keep":1}` {
				t.Fatalf("unexpected merged payload %s", got)
			}
		})
	}
}
