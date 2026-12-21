package tui

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/maat"
)

func TestHistoricalReceiptCanonicalReaderAndIdentity(t *testing.T) {
	timepoint := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	receipt := maat.PreflightReceipt{Schema: maat.MemorySchema, Action: maat.Scope{Component: "pantheon", Profile: "local-macos", Operation: "fixture"}, ActionManifestSHA256: strings.Repeat("a", 64), RegistrySnapshotSHA256: strings.Repeat("b", 64), Decision: maat.PreflightPass, EvaluatedAtUTC: timepoint, RegistrySnapshotVersion: 2}
	digest, err := receipt.Digest()
	if err != nil {
		t.Fatal(err)
	}
	binding := maat.ReceiptStoreBinding{State: "initialized", StoreUUID: "b3c515a2-4773-4653-86d1-8a5734c2ee45"}
	read := maat.PreflightReceiptRead{Schema: maat.PreflightReceiptReadSchema, ReceiptSHA256: digest, Receipt: receipt, StoreBinding: binding, ReadAtUTC: timepoint, Freshness: "historical", RegistryRelation: "same"}
	evidence, err := receipt.EvidenceReference()
	if err != nil {
		t.Fatal(err)
	}
	c := maatCase{Evidence: evidence, Determination: "pass", Resource: "pantheon", Affected: "local-macos", Assessed: "fixture", FailureMemoryReceipt: &maat.PreflightReceiptReference{ReceiptSHA256: digest, ActionSHA256: receipt.ActionManifestSHA256, RegistrySHA256: receipt.RegistrySnapshotSHA256, Action: receipt.Action, RegistrySnapshotVersion: 2, StoreBinding: binding}}
	raw, err := json.Marshal(read)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	runner := RunnerFunc(func(_ context.Context, verb string, args ...string) ([]byte, error) {
		calls++
		if verb != "maat" || strings.Join(args, "|") != "failure-memory|receipt|--sha256|"+digest+"|--no-wait" {
			t.Fatalf("unexpected arguments: %s %v", verb, args)
		}
		return raw, nil
	})
	if _, err = readHistoricalReceipt(context.Background(), runner, c); err != nil {
		t.Fatal(err)
	}
	c.FailureMemoryReceipt.StoreBinding.StoreUUID = "c3c515a2-4773-4653-86d1-8a5734c2ee45"
	if _, err = readHistoricalReceipt(context.Background(), runner, c); err == nil {
		t.Fatal("wrong case store accepted")
	}
	c.FailureMemoryReceipt.StoreBinding = binding
	c.Evidence += ";extra=x"
	if _, err = readHistoricalReceipt(context.Background(), runner, c); err == nil || calls != 2 {
		t.Fatal("invalid reference called reader or was accepted")
	}
	c.Evidence = evidence
	var data map[string]json.RawMessage
	if err = json.Unmarshal(raw, &data); err != nil {
		t.Fatal(err)
	}
	delete(data, "action_authorized")
	raw, err = json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = readHistoricalReceipt(context.Background(), runner, c); err == nil {
		t.Fatal("missing authorization flag accepted")
	}
	data["action_authorized"] = json.RawMessage(`true`)
	raw, err = json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = readHistoricalReceipt(context.Background(), runner, c); err == nil {
		t.Fatal("authorized historical response accepted")
	}
	data["action_authorized"] = json.RawMessage(`false`)
	data["store_binding"] = json.RawMessage(`{"state":"initialized","store_uuid":"invalid"}`)
	raw, err = json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = readHistoricalReceipt(context.Background(), runner, c); err == nil {
		t.Fatal("invalid store binding accepted")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	before := calls
	if _, err = readHistoricalReceipt(ctx, runner, c); err == nil || calls != before {
		t.Fatal("canceled read reached runner")
	}
}

func TestHistoricalReceiptScreenLookupAndStaleResult(t *testing.T) {
	timepoint := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	r := maat.PreflightReceipt{Schema: maat.MemorySchema, Action: maat.Scope{Component: "pantheon", Profile: "local-macos", Operation: "fixture"}, ActionManifestSHA256: strings.Repeat("a", 64), RegistrySnapshotSHA256: strings.Repeat("b", 64), Decision: maat.PreflightPass, EvaluatedAtUTC: timepoint}
	digest, err := r.Digest()
	if err != nil {
		t.Fatal(err)
	}
	evidence, err := r.EvidenceReference()
	if err != nil {
		t.Fatal(err)
	}
	wire, err := json.Marshal(maat.PreflightReceiptRead{Schema: maat.PreflightReceiptReadSchema, ReceiptSHA256: digest, Receipt: r, StoreBinding: maat.ReceiptStoreBinding{State: "legacy-explicit"}, ReadAtUTC: timepoint, Freshness: "historical", RegistryRelation: "same"})
	if err != nil {
		t.Fatal(err)
	}
	old := getRunner()
	t.Cleanup(func() { setRunner(old) })
	setRunner(RunnerFunc(func(context.Context, string, ...string) ([]byte, error) { return wire, nil }))
	s := newActivityScreen()
	t.Cleanup(s.CancelRead)
	s.showMaat, s.maatState, s.maatDetail = true, stateReady, 0
	s.maatReport = maatCasebookReport{Cases: []maatCase{{ID: "one", Evidence: evidence, Determination: "pass", Resource: "pantheon", Affected: "local-macos", Assessed: "fixture"}}}
	s.maatReport.History.Coverage = "complete"
	s.maatState = stateLoading
	if _, pending := s.handleMaatCmd(Command{ID: CmdMaatReceipt}); pending != nil {
		t.Fatal("lookup started during page load")
	}
	s.maatState = stateReady
	_, cmd := s.handleMaatCmd(Command{ID: CmdMaatReceipt})
	if cmd == nil {
		t.Fatal("receipt action not wired")
	}
	late := cmd()
	s.CancelRead()
	s.Update(late, Capabilities{})
	if s.receiptResult != nil || s.receiptError != "" {
		t.Fatal("canceled result replaced current view")
	}
	_, cmd = s.handleMaatCmd(Command{ID: CmdMaatReceipt})
	if cmd == nil {
		t.Fatal("receipt retry not wired")
	}
	s.Update(cmd(), Capabilities{})
	if s.receiptResult == nil || s.receiptResult.ReceiptSHA256 != digest {
		t.Fatal("exact receipt missing")
	}
	view := strings.Join(s.maatView(40, Capabilities{}), "\n")
	if !strings.Contains(view, "historical only · no action authorized") || !strings.Contains(view, digest) {
		t.Fatalf("receipt not rendered truthfully: %s", view)
	}
}

func TestHistoricalReceiptRealKeyAtMinimumSize(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	r := maat.PreflightReceipt{Schema: maat.MemorySchema, Action: maat.Scope{Component: "pantheon", Profile: "local-macos", Operation: "fixture\x1b[31m"}, ActionManifestSHA256: strings.Repeat("a", 64), RegistrySnapshotSHA256: strings.Repeat("b", 64), Decision: maat.PreflightPass, EvaluatedAtUTC: now}
	digest, err := r.Digest()
	if err != nil {
		t.Fatal(err)
	}
	evidence, err := r.EvidenceReference()
	if err != nil {
		t.Fatal(err)
	}
	wire, err := json.Marshal(maat.PreflightReceiptRead{Schema: maat.PreflightReceiptReadSchema, ReceiptSHA256: digest, Receipt: r, StoreBinding: maat.ReceiptStoreBinding{State: "legacy-explicit"}, ReadAtUTC: now, Freshness: "historical", RegistryRelation: "same"})
	if err != nil {
		t.Fatal(err)
	}
	old := getRunner()
	t.Cleanup(func() { setRunner(old) })
	setRunner(RunnerFunc(func(context.Context, string, ...string) ([]byte, error) { return wire, nil }))
	app := newTestApp(t)
	app.active = 4
	app.width, app.height = MinWidth, MinHeight
	s := app.activeScreen().(*activityScreen)
	t.Cleanup(s.CancelRead)
	s.showMaat, s.maatState, s.maatSelected, s.maatDetail = true, stateReady, 0, 0
	c := maatCase{ID: "fixture", Evidence: evidence, Determination: "pass", Resource: "pantheon", Affected: "local-macos", Assessed: "fixture\x1b[31m", Why: strings.Repeat("long ", 80)}
	for i := 0; i < 40; i++ {
		s.maatReport.Cases = append(s.maatReport.Cases, c)
	}
	s.maatReport.History.Coverage = "complete"
	frame := strings.Join(app.render(), "\n")
	if strings.Contains(frame, "\x1b[31m") {
		t.Fatal("raw case control reached terminal frame")
	}
	if !strings.Contains(frame, "h read historical receipt") {
		t.Fatalf("receipt prompt hidden: %s", frame)
	}
	_, cmd := app.handleKey("h")
	if cmd == nil {
		t.Fatal("real key did not start read")
	}
	app.Update(cmd())
	frame = strings.Join(app.render(), "\n")
	if !strings.Contains(frame, digest) || !strings.Contains(frame, "custody unverified") || !strings.Contains(frame, "no action authorized") {
		t.Fatalf("receipt clipped or overstated: %s", frame)
	}
	oldGeneration := s.receiptGeneration
	s.CancelRead()
	s.Update(maatReceiptLoaded{generation: oldGeneration, index: 0, evidence: evidence, err: errors.New("late failure")}, Capabilities{})
	if s.receiptError != "" || s.receiptResult != nil {
		t.Fatal("late failure committed after cancellation")
	}
}

func TestHistoricalReceiptDetailsPreserveEvidenceSafely(t *testing.T) {
	digest := strings.Repeat("a", 64)
	r := &maat.PreflightReceiptRead{ReceiptSHA256: digest, RegistryRelation: "same", Receipt: maat.PreflightReceipt{ActionManifestSHA256: digest, RegistrySnapshotSHA256: digest, Action: maat.Scope{Component: "pantheon", Profile: "local", Operation: "fixture"}, Decision: maat.PreflightReject, MeasuredChecks: []maat.CheckOutcome{{IncidentKey: digest, EvidenceSHA256: digest, Status: "failed", Outcome: "finding\x1b[31m"}}, RecoveryActions: []maat.RecoveryAction{{ID: "repair", Label: "review", Instruction: "inspect before retry"}}}}
	lines := historicalReceiptLines(r, maatCase{})
	joined := strings.Join(lines, "\n")
	for _, want := range []string{"case-to-store custody unverified", "historical only · no action authorized", "incident key", "check outcome", "finding\\x1b[31m", "recovery instruction", "inspect before retry", digest} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing %q: %s", want, joined)
		}
	}
	for _, line := range lines {
		if strings.ContainsRune(line, '\x1b') || len([]rune(line)) > MinWidth {
			t.Fatalf("unsafe or clipped line: %q", line)
		}
	}
}

func TestHistoricalReceiptLegacyTypedBindingIsUnverified(t *testing.T) {
	read := &maat.PreflightReceiptRead{StoreBinding: maat.ReceiptStoreBinding{State: "legacy-explicit"}}
	c := maatCase{FailureMemoryReceipt: &maat.PreflightReceiptReference{StoreBinding: read.StoreBinding}}
	text := strings.Join(historicalReceiptLines(read, c), "\n")
	if !strings.Contains(text, "case-to-store custody unverified") || strings.Contains(text, "case-to-store custody verified") {
		t.Fatalf("legacy custody overstated: %s", text)
	}
}

func TestMaatFullFrameEscapesCaseAndReaderErrors(t *testing.T) {
	app := newTestApp(t)
	app.active = 4
	app.width, app.height = MinWidth, 80
	s := app.activeScreen().(*activityScreen)
	s.showMaat, s.maatState, s.maatDetail = true, stateReady, 0
	s.maatReport.History.Coverage = "complete"
	s.maatReport.Cases = []maatCase{{Category: "case\x1b[31m", Assessed: "operation\x1b[31m", Determination: "pass", NextAction: &maatResolutionPath{Title: "next\x1b[31m", Detail: "detail\x1b[31m", Steps: []maatResolutionStep{{Title: "step\x1b[31m", Detail: "body\x1b[31m"}}}}}
	frame := strings.Join(app.render(), "\n")
	if strings.Contains(frame, "\x1b[31m") || !strings.Contains(frame, "operation�[31m") || !strings.Contains(frame, "next�[31m") {
		t.Fatalf("unsafe or missing case frame: %q", frame)
	}
	s.receiptError = "receipt failure\x1b[31m"
	frame = strings.Join(app.render(), "\n")
	if strings.Contains(frame, "\x1b[31m") || !strings.Contains(frame, "receipt failure�[31m") {
		t.Fatalf("unsafe or missing receipt error frame: %q", frame)
	}
	s.maatState, s.maatErr = stateError, errors.New("child stderr\x1b[31m")
	frame = strings.Join(app.render(), "\n")
	if strings.Contains(frame, "\x1b[31m") || !strings.Contains(frame, "child stderr�[31m") {
		t.Fatalf("unsafe or missing error frame: %q", frame)
	}
}
