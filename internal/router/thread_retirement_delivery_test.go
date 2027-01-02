package router

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
)

func retirementDeliveryFixture(t *testing.T, drop *atomic.Bool) (*routerstore.SQLiteStore, string) {
	t.Helper()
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
	if err := routerstore.PrepareRetirementDiscoveryIndex(backend); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = backend.Close() })
	handler, err := routerstore.Handler(backend, routerstore.ServerOptions{Token: "fixture-token", RuleOfRa: "enforce"})
	if err != nil {
		t.Fatal(err)
	}
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if drop != nil && r.URL.Path == "/v1/call/UpsertThreadCAS" && drop.CompareAndSwap(true, false) {
			recorded := httptest.NewRecorder()
			handler.ServeHTTP(recorded, r)
			if recorded.Code != http.StatusOK {
				w.WriteHeader(recorded.Code)
				_, _ = w.Write(recorded.Body.Bytes())
				return
			}
			w.Header().Set("Location", "/unknown")
			w.WriteHeader(http.StatusTemporaryRedirect)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(service.Close)
	t.Setenv("SIRSI_ROUTER_URL", service.URL)
	t.Setenv("SIRSI_ROUTER_TOKEN", "fixture-token")
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	original := &Thread{ThreadID: "delivery-thread", AgentID: "fixture-lane", Host: host, Status: ThreadStatusActive, LastSeenAt: time.Now().UTC().Add(-time.Hour), CurrentItem: "owned-work"}
	rows, err := threadRecords(&ThreadRegistry{Threads: map[string]*Thread{original.ThreadID: original}})
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := backend.UpsertThreadCAS(rows[0]); err != nil || !ok {
		t.Fatal(ok, err)
	}
	baseline, err := backend.GetThreadRecord(original.ThreadID)
	if err != nil {
		t.Fatal(err)
	}
	next := *original
	next.Status = ThreadStatusClosed
	next.LastSeenAt = time.Now().UTC()
	next.RetirementReceipt = &routerstore.ThreadRetirementReceipt{ID: "delivery-operation", Before: baseline.Payload, Observed: routerstore.SnapshotThread(baseline), Data: map[string]string{"thread_id": original.ThreadID, "current_item": "owned-work"}}
	rows, err = threadRecords(&ThreadRegistry{Threads: map[string]*Thread{next.ThreadID: &next}})
	if err != nil {
		t.Fatal(err)
	}
	rows[0].UpdateOnlyAgent = baseline.Agent
	rows[0].Expected = routerstore.SnapshotThread(baseline)
	rows[0].RetireWithReceipt = true
	if ok, err := backend.UpsertThreadCAS(rows[0]); err != nil || !ok {
		t.Fatalf("fixture retire: %v %v", ok, err)
	}
	dir := t.TempDir()
	// testing.T.TempDir's numbered child is created with 0777 before umask;
	// the publication API intentionally requires an explicitly private sink.
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	return backend, dir
}

func TestRetirementPublicationCrashHelper(t *testing.T) {
	mode := os.Getenv("FENCE_PUBLICATION_CRASH_MODE")
	if mode == "" {
		t.Skip("subprocess helper")
	}
	if mode == "after" {
		if err := publishReceiptFile(os.Getenv("FENCE_PUBLICATION_DIR"), "delivery-thread", "delivery-operation", []byte(os.Getenv("FENCE_PUBLICATION_CONTENT"))); err != nil {
			t.Fatal(err)
		}
	}
	os.Exit(42)
}

func TestRetirementPublicationCrashAndRestart(t *testing.T) {
	for _, mode := range []string{"before", "after"} {
		t.Run(mode, func(t *testing.T) {
			backend, dir := retirementDeliveryFixture(t, nil)
			row, err := backend.GetThreadRecord("delivery-thread")
			if err != nil {
				t.Fatal(err)
			}
			var thread Thread
			if err = json.Unmarshal(row.Payload, &thread); err != nil {
				t.Fatal(err)
			}
			content, err := json.Marshal(RetiredThreadReceipt{ThreadID: thread.ThreadID, AgentID: row.Agent, Host: row.Host, Receipt: *thread.RetirementReceipt})
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(os.Args[0], "-test.run=^TestRetirementPublicationCrashHelper$", "-test.count=1")
			cmd.Env = append(os.Environ(), "FENCE_PUBLICATION_CRASH_MODE="+mode, "FENCE_PUBLICATION_DIR="+dir, "FENCE_PUBLICATION_CONTENT="+string(content))
			out, err := cmd.CombinedOutput()
			exit, ok := err.(*exec.ExitError)
			if !ok || exit.ExitCode() != 42 {
				t.Fatalf("helper did not exit at boundary: %v %s", err, out)
			}
			if err = PublishRetiredThreadReceipt(t.TempDir(), "delivery-thread", dir); err != nil {
				t.Fatalf("restart: %v", err)
			}
			entries, err := os.ReadDir(dir)
			if err != nil || len(entries) != 1 {
				t.Fatalf("duplicate publication after crash: %v %v", entries, err)
			}
			row, err = backend.GetThreadRecord("delivery-thread")
			if err != nil {
				t.Fatal(err)
			}
			if err = json.Unmarshal(row.Payload, &thread); err != nil || thread.RetirementReceipt.Acknowledged == nil {
				t.Fatalf("ack after restart: %+v %v", thread, err)
			}
		})
	}
}

func TestRetirementPublicationIdempotentAndAcknowledged(t *testing.T) {
	backend, dir := retirementDeliveryFixture(t, nil)
	if err := PublishRetiredThreadReceipt(t.TempDir(), "delivery-thread", dir); err != nil {
		t.Fatal(err)
	}
	if err := PublishRetiredThreadReceipt(t.TempDir(), "delivery-thread", dir); err != nil {
		t.Fatal(err)
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 1 {
		t.Fatalf("want exactly one publication: %v %v", files, err)
	}
	row, err := backend.GetThreadRecord("delivery-thread")
	if err != nil {
		t.Fatal(err)
	}
	var thread Thread
	if err = json.Unmarshal(row.Payload, &thread); err != nil || thread.RetirementReceipt == nil || thread.RetirementReceipt.Acknowledged == nil || thread.RetirementReceipt.Acknowledged.ReceiptID != "delivery-operation" {
		t.Fatalf("ack missing: %+v %v", thread.RetirementReceipt, err)
	}
}

func TestRetirementPublicationConcurrentDuplicate(t *testing.T) {
	backend, dir := retirementDeliveryFixture(t, nil)
	root := t.TempDir()
	errs := make(chan error, 2)
	start := make(chan struct{})
	for range 2 {
		go func() { <-start; errs <- PublishRetiredThreadReceipt(root, "delivery-thread", dir) }()
	}
	close(start)
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatalf("concurrent replay: %v", err)
		}
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 1 {
		t.Fatalf("duplicate publication: %v %v", files, err)
	}
	row, err := backend.GetThreadRecord("delivery-thread")
	if err != nil {
		t.Fatal(err)
	}
	var thread Thread
	if err = json.Unmarshal(row.Payload, &thread); err != nil || thread.RetirementReceipt.Acknowledged == nil {
		t.Fatalf("ack missing: %+v %v", thread, err)
	}
}

func TestRetirementPublicationRecoversLostAckResponse(t *testing.T) {
	var drop atomic.Bool
	drop.Store(true)
	backend, dir := retirementDeliveryFixture(t, &drop)
	err := PublishRetiredThreadReceipt(t.TempDir(), "delivery-thread", dir)
	if !errors.Is(err, routerstore.ErrRemoteOutcomeUnknown) {
		t.Fatalf("want unknown acknowledgment: %v", err)
	}
	row, err := backend.GetThreadRecord("delivery-thread")
	if err != nil {
		t.Fatal(err)
	}
	var thread Thread
	if err = json.Unmarshal(row.Payload, &thread); err != nil || thread.RetirementReceipt.Acknowledged == nil {
		t.Fatalf("fixture ack did not commit: %+v %v", thread, err)
	}
	if err = PublishRetiredThreadReceipt(t.TempDir(), "delivery-thread", dir); err != nil {
		t.Fatalf("recovery: %v", err)
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 1 {
		t.Fatalf("duplicate publication: %v %v", files, err)
	}
}

func TestRetirementPublicationRejectsConflictingExistingFile(t *testing.T) {
	backend, dir := retirementDeliveryFixture(t, nil)
	if err := publishReceiptFile(dir, "delivery-thread", "delivery-operation", []byte("different")); err != nil {
		t.Fatal(err)
	}
	if err := PublishRetiredThreadReceipt(t.TempDir(), "delivery-thread", dir); err == nil {
		t.Fatal("conflicting publication accepted")
	}
	row, err := backend.GetThreadRecord("delivery-thread")
	if err != nil {
		t.Fatal(err)
	}
	var thread Thread
	if err = json.Unmarshal(row.Payload, &thread); err != nil || thread.RetirementReceipt.Acknowledged != nil {
		t.Fatalf("conflict was acknowledged: %+v %v", thread, err)
	}
}

func TestRetirementPublicationRejectsUnprivateDirectoryBeforeAck(t *testing.T) {
	backend, dir := retirementDeliveryFixture(t, nil)
	if err := os.Chmod(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := PublishRetiredThreadReceipt(t.TempDir(), "delivery-thread", dir); err == nil {
		t.Fatal("unprivate sink accepted")
	}
	row, err := backend.GetThreadRecord("delivery-thread")
	if err != nil {
		t.Fatal(err)
	}
	var thread Thread
	if err = json.Unmarshal(row.Payload, &thread); err != nil || thread.RetirementReceipt.Acknowledged != nil {
		t.Fatalf("unprivate sink acknowledged: %+v %v", thread, err)
	}
}

func TestSupersededSuspendedThreadRetainsReceipt(t *testing.T) {
	store, host := partialFenceHarness(t, "")
	oldMachine := getMachineIDFn()
	setMachineIDFn(func() string { return "fixture-machine" })
	t.Cleanup(func() { setMachineIDFn(oldMachine) })
	defer perPIDProbe(t, 60000)()
	inscriptions := captureSalvageInscriptions(t)
	now := time.Now().UTC()
	old := now.Add(-time.Hour)
	seedPartialFence(t, store.Store,
		&Thread{ThreadID: "anchor", AgentID: "fixture-lane", Host: host, Surface: "test", MachineID: "fixture-machine", PID: 60000, StartTime: "sig", Status: ThreadStatusActive, LastSeenAt: now},
		&Thread{ThreadID: "suspended", AgentID: "fixture-lane", Host: host, Surface: "test", MachineID: "fixture-machine", Status: ThreadStatusSuspended, LastSeenAt: old, SuspendPayload: &SuspendPayload{ResumePrompt: "restore fixture work"}})
	rows, err := ReapStrayThreads(t.TempDir())
	if err != nil || len(rows) != 1 {
		t.Fatalf("retire suspended: %+v %v", rows, err)
	}
	got, err := store.Store.GetThreadRecord("suspended")
	if err != nil {
		t.Fatal(err)
	}
	var thread Thread
	if err = json.Unmarshal(got.Payload, &thread); err != nil || thread.Status != ThreadStatusClosed || thread.RetirementReceipt == nil || len(*inscriptions) != 1 {
		t.Fatalf("lost suspended salvage: %+v %v", thread, err)
	}
}

func TestRetirementRecoveryPageRetriesUnknownAfterRestart(t *testing.T) {
	var drop atomic.Bool
	drop.Store(true)
	backend, dir := retirementDeliveryFixture(t, &drop)
	page, err := RecoverRetirementReceiptPage(t.TempDir(), "fixture-lane", "", dir, 1)
	if !errors.Is(err, routerstore.ErrRemoteOutcomeUnknown) || page.Next != "" {
		t.Fatalf("want unknown and same retry cursor: %+v %v", page, err)
	}
	row, err := backend.GetThreadRecord("delivery-thread")
	if err != nil {
		t.Fatal(err)
	}
	var thread Thread
	if err = json.Unmarshal(row.Payload, &thread); err != nil || thread.RetirementReceipt.Acknowledged == nil {
		t.Fatalf("fixture ack did not commit: %+v %v", thread, err)
	}
	// A fresh call represents the restarted recovery process. It must not append
	// or acknowledge again after the prior response was lost.
	page, err = RecoverRetirementReceiptPage(t.TempDir(), "fixture-lane", "", dir, 1)
	if err != nil || len(page.Checked) != 0 {
		t.Fatalf("restart replay: %+v %v", page, err)
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 1 {
		t.Fatalf("duplicate publication: %v %v", files, err)
	}
}

func TestRetirementRecoveryRejectsInvalidAcknowledgment(t *testing.T) {
	backend, _ := retirementDeliveryFixture(t, nil)
	row, err := backend.GetThreadRecord("delivery-thread")
	if err != nil {
		t.Fatal(err)
	}
	var thread Thread
	if err := json.Unmarshal(row.Payload, &thread); err != nil {
		t.Fatal(err)
	}
	thread.RetirementReceipt.Acknowledged = &routerstore.ThreadReceiptAcknowledgment{ReceiptID: "wrong-operation", PriorPayloadSHA256: make([]byte, 32)}
	if err := validateRetainedRetirementReceipt(row, thread.RetirementReceipt); err == nil {
		t.Fatal("mismatched acknowledgment was accepted")
	}
}

func TestRetirementRecoveryDiscoversAfterPublicationCrash(t *testing.T) {
	for _, mode := range []string{"before", "after"} {
		t.Run(mode, func(t *testing.T) {
			backend, dir := retirementDeliveryFixture(t, nil)
			row, err := backend.GetThreadRecord("delivery-thread")
			if err != nil {
				t.Fatal(err)
			}
			var thread Thread
			if err := json.Unmarshal(row.Payload, &thread); err != nil {
				t.Fatal(err)
			}
			content, err := json.Marshal(RetiredThreadReceipt{ThreadID: thread.ThreadID, AgentID: row.Agent, Host: row.Host, Receipt: *thread.RetirementReceipt})
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(os.Args[0], "-test.run=^TestRetirementPublicationCrashHelper$", "-test.count=1")
			cmd.Env = append(os.Environ(), "FENCE_PUBLICATION_CRASH_MODE="+mode, "FENCE_PUBLICATION_DIR="+dir, "FENCE_PUBLICATION_CONTENT="+string(content))
			output, err := cmd.CombinedOutput()
			exit, ok := err.(*exec.ExitError)
			if !ok || exit.ExitCode() != 42 {
				t.Fatalf("helper exit: %v %s", err, output)
			}
			page, err := RecoverRetirementReceiptPage(t.TempDir(), "fixture-lane", "", dir, 4)
			if err != nil || len(page.Checked) != 1 || page.Checked[0] != "delivery-thread" {
				t.Fatalf("recovery: %+v %v", page, err)
			}
			page, err = RecoverRetirementReceiptPage(t.TempDir(), "fixture-lane", "", dir, 4)
			if err != nil || len(page.Checked) != 0 {
				t.Fatalf("replay: %+v %v", page, err)
			}
			files, err := os.ReadDir(dir)
			if err != nil || len(files) != 1 {
				t.Fatalf("duplicate publication: %v %v", files, err)
			}
		})
	}
}

func TestRetirementPublicationRestoresMissingAcknowledgedCopy(t *testing.T) {
	backend, dir := retirementDeliveryFixture(t, nil)
	root := t.TempDir()
	if err := PublishRetiredThreadReceipt(root, "delivery-thread", dir); err != nil {
		t.Fatal(err)
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 1 {
		t.Fatalf("publication: %v %v", files, err)
	}
	if err := os.Remove(filepath.Join(dir, files[0].Name())); err != nil {
		t.Fatal(err)
	}
	row, err := backend.GetThreadRecord("delivery-thread")
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := backend.DeleteThreadCAS(row.ThreadID, row.Status, row.LastSeenAt, row.Host); err != nil || ok {
		t.Fatalf("original pruned: %v %v", ok, err)
	}
	if err := PublishRetiredThreadReceipt(root, "delivery-thread", dir); err != nil {
		t.Fatalf("republish: %v", err)
	}
	files, err = os.ReadDir(dir)
	if err != nil || len(files) != 1 {
		t.Fatalf("recovery: %v %v", files, err)
	}
}
