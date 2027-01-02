package router

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
)

func TestReviewUnknownReceiptFieldSurvivesPublication(t *testing.T) {
	_, _ = retirementDeliveryFixture(t, nil) // Existing fixture isolates the process home and env.
	backend, err := routerstore.OpenPath(filepath.Join(t.TempDir(), "fixture.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer backend.Close()
	handler, err := routerstore.Handler(backend, routerstore.ServerOptions{Token: "fixture-token", RuleOfRa: "enforce"})
	if err != nil {
		t.Fatal(err)
	}
	service := httptest.NewServer(handler)
	defer service.Close()
	t.Setenv("SIRSI_ROUTER_URL", service.URL)
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	prior := routerstore.ThreadRecord{ThreadID: "synthetic-thread", Agent: "fixture-lane", Host: host, Status: "active", LastSeenAt: "2026-01-01T00:00:00Z", Payload: []byte(`{"thread_id":"synthetic-thread","agent_id":"fixture-lane"}`)}
	if ok, err := backend.UpsertThreadCAS(prior); err != nil || !ok {
		t.Fatalf("seed: %v %v", ok, err)
	}
	observedBytes, _ := json.Marshal(routerstore.SnapshotThread(prior))
	var observed map[string]any
	if err := json.Unmarshal(observedBytes, &observed); err != nil {
		t.Fatal(err)
	}
	observed["future_nested"] = map[string]any{"keep": true}
	rec := map[string]any{"id": "synthetic-receipt", "before": prior.Payload, "observed": observed, "data": map[string]string{"thread_id": prior.ThreadID}, "future_extension": map[string]any{"retain": true}}
	closed := prior
	closed.Status = "closed"
	closed.LastSeenAt = "2026-01-02T00:00:00Z"
	closed.Payload, err = json.Marshal(map[string]any{"thread_id": prior.ThreadID, "agent_id": prior.Agent, "status": "closed", "retirement_receipt": rec})
	if err != nil {
		t.Fatal(err)
	}
	closed.UpdateOnlyAgent = prior.Agent
	closed.Expected = routerstore.SnapshotThread(prior)
	closed.RetireWithReceipt = true
	if ok, err := backend.UpsertThreadCAS(closed); err != nil || !ok {
		t.Fatalf("retire: %v %v", ok, err)
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	// Simulate an earlier binary's typed publication that dropped extensions.
	// The successor must refuse that deterministic-name conflict without ack.
	var oldThread Thread
	if err := json.Unmarshal(closed.Payload, &oldThread); err != nil {
		t.Fatal(err)
	}
	oldContent, err := json.Marshal(RetiredThreadReceipt{ThreadID: prior.ThreadID, AgentID: prior.Agent, Host: prior.Host, Receipt: *oldThread.RetirementReceipt})
	if err != nil {
		t.Fatal(err)
	}
	key := sha256.Sum256([]byte(prior.ThreadID + "\x00" + "synthetic-receipt"))
	oldPath := filepath.Join(dir, hex.EncodeToString(key[:])+".json")
	if err := os.WriteFile(oldPath, oldContent, 0600); err != nil {
		t.Fatal(err)
	}
	if err := PublishRetiredThreadReceipt(t.TempDir(), prior.ThreadID, dir); err == nil {
		t.Fatal("incomplete old publication accepted")
	}
	before, err := backend.GetThreadRecord(prior.ThreadID)
	if err != nil {
		t.Fatal(err)
	}
	var beforeThread Thread
	if err = json.Unmarshal(before.Payload, &beforeThread); err != nil || beforeThread.RetirementReceipt.Acknowledged != nil {
		t.Fatalf("conflict acknowledged: %v", err)
	}
	if err := os.Remove(oldPath); err != nil {
		t.Fatal(err)
	}
	if err := PublishRetiredThreadReceipt(t.TempDir(), prior.ThreadID, dir); err != nil {
		t.Fatalf("publish: %v", err)
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 1 {
		t.Fatalf("files: %v %v", files, err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, files[0].Name()))
	if err != nil {
		t.Fatal(err)
	}
	var published struct {
		Receipt map[string]json.RawMessage `json:"receipt"`
	}
	if err := json.Unmarshal(raw, &published); err != nil {
		t.Fatal(err)
	}
	stored, err := backend.GetThreadRecord(prior.ThreadID)
	if err != nil {
		t.Fatal(err)
	}
	var decoded Thread
	if err := json.Unmarshal(stored.Payload, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.RetirementReceipt == nil || decoded.RetirementReceipt.Acknowledged == nil {
		t.Fatal("fixture acknowledgment missing")
	}
	if _, ok := published.Receipt["future_extension"]; !ok {
		t.Errorf("publication omitted future receipt field but authoritative receipt was acknowledged")
	}
	var nested map[string]json.RawMessage
	if err := json.Unmarshal(published.Receipt["observed"], &nested); err != nil || nested["future_nested"] == nil {
		t.Fatalf("nested extension lost: %s %v", raw, err)
	}
	if _, ok := published.Receipt["acknowledged"]; ok {
		t.Fatal("publication included acknowledgment")
	}
	if err := PublishRetiredThreadReceipt(t.TempDir(), prior.ThreadID, dir); err != nil {
		t.Fatalf("acknowledged replay: %v", err)
	}
	replayed, err := os.ReadFile(filepath.Join(dir, files[0].Name()))
	if err != nil || !bytes.Equal(raw, replayed) {
		t.Fatalf("replay changed publication: %v", err)
	}
}
