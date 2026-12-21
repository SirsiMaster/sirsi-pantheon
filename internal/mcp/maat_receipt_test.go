package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/maat"
)

type fixtureMaatReceiptReader struct {
	read     maat.PreflightReceiptRead
	err      error
	closed   bool
	saw      context.Context
	closeErr error
}

func (r *fixtureMaatReceiptReader) TryReadPreflightReceiptContext(ctx context.Context, _ string) (maat.PreflightReceiptRead, error) {
	r.saw = ctx
	return r.read, r.err
}

func (r *fixtureMaatReceiptReader) Close() error { r.closed = true; return r.closeErr }

type cancelingMaatReceiptReader struct {
	cancel context.CancelFunc
	saw    context.Context
	closed bool
}

type deadlineMaatReceiptReader struct {
	closed bool
	expire func()
}

type deadlineOnCloseReader struct {
	read   maat.PreflightReceiptRead
	ctx    context.Context
	closes int
	expire func()
}

func (r *deadlineOnCloseReader) TryReadPreflightReceiptContext(ctx context.Context, _ string) (maat.PreflightReceiptRead, error) {
	r.ctx = ctx
	return r.read, nil
}

func (r *deadlineOnCloseReader) Close() error {
	r.closes++
	r.expire()
	select {
	case <-r.ctx.Done():
		return nil
	case <-time.After(2 * time.Second):
		return errors.New("parent deadline did not reach close")
	}
}

type controlledDeadlineContext struct {
	done chan struct{}
	once sync.Once
}

func (*controlledDeadlineContext) Deadline() (time.Time, bool) { return time.Time{}, false }
func (c *controlledDeadlineContext) Done() <-chan struct{}     { return c.done }
func (c *controlledDeadlineContext) Err() error {
	select {
	case <-c.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}
func (*controlledDeadlineContext) Value(any) any { return nil }
func (c *controlledDeadlineContext) expire()     { c.once.Do(func() { close(c.done) }) }

func (r *deadlineMaatReceiptReader) TryReadPreflightReceiptContext(ctx context.Context, _ string) (maat.PreflightReceiptRead, error) {
	r.expire()
	select {
	case <-ctx.Done():
		return maat.PreflightReceiptRead{}, ctx.Err()
	case <-time.After(2 * time.Second):
		return maat.PreflightReceiptRead{}, errors.New("parent deadline did not reach reader")
	}
}

func (r *deadlineMaatReceiptReader) Close() error { r.closed = true; return nil }

func (r *cancelingMaatReceiptReader) TryReadPreflightReceiptContext(ctx context.Context, _ string) (maat.PreflightReceiptRead, error) {
	r.saw = ctx
	r.cancel()
	return maat.PreflightReceiptRead{}, nil
}

func (r *cancelingMaatReceiptReader) Close() error { r.closed = true; return nil }

func TestMaatHistoricalReceiptUsesAndHonorsConnectionContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reader := &cancelingMaatReceiptReader{cancel: cancel}
	result, err := readMaatHistoricalReceiptContext(ctx, map[string]interface{}{"receipt_sha256": strings.Repeat("a", 64)}, func() (maatReceiptReader, error) { return reader, nil })
	if err != nil || result == nil || !result.IsError || reader.saw != ctx || !reader.closed {
		t.Fatalf("canceled receipt escaped or reader leaked: result=%+v err=%v closed=%v", result, err, reader.closed)
	}
	opened := false
	result, err = readMaatHistoricalReceiptContext(ctx, map[string]interface{}{"receipt_sha256": strings.Repeat("a", 64)}, func() (maatReceiptReader, error) { opened = true; return reader, nil })
	if err != nil || result == nil || !result.IsError || opened {
		t.Fatalf("already canceled request opened store: result=%+v err=%v opened=%v", result, err, opened)
	}
}

func TestMaatHistoricalReceiptUsesCooperativeBudget(t *testing.T) {
	reader := &fixtureMaatReceiptReader{err: errors.New("synthetic read error")}
	start := time.Now()
	result, err := handleMaatHistoricalReceiptWithOpen(context.Background(), map[string]interface{}{"receipt_sha256": strings.Repeat("a", 64)}, func() (maatReceiptReader, error) { return reader, nil })
	if err != nil || result == nil || !result.IsError || reader.saw == nil || !reader.closed {
		t.Fatalf("budgeted read: result=%+v err=%v", result, err)
	}
	deadline, ok := reader.saw.Deadline()
	if !ok || deadline.Before(start) || deadline.After(start.Add(maatReceiptReadBudget+time.Second)) {
		t.Fatalf("read has unexpected deadline: %v, present=%v", deadline, ok)
	}
	expired, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	opened := false
	result, err = handleMaatHistoricalReceiptWithOpen(expired, map[string]interface{}{"receipt_sha256": strings.Repeat("a", 64)}, func() (maatReceiptReader, error) { opened = true; return reader, nil })
	if err != nil || result == nil || !result.IsError || opened || !strings.Contains(result.Content[0].Text, "timed out") {
		t.Fatalf("expired read should refuse before opening: result=%+v err=%v opened=%v", result, err, opened)
	}
	short := &controlledDeadlineContext{done: make(chan struct{})}
	waiting := &deadlineMaatReceiptReader{expire: short.expire}
	result, err = handleMaatHistoricalReceiptWithOpen(short, map[string]interface{}{"receipt_sha256": strings.Repeat("a", 64)}, func() (maatReceiptReader, error) { return waiting, nil })
	if err != nil || result == nil || !result.IsError || !waiting.closed || !strings.Contains(result.Content[0].Text, "timed out") {
		t.Fatalf("timed-out read did not close custody: result=%+v err=%v closed=%v", result, err, waiting.closed)
	}
}

func TestMaatHistoricalReceiptRejectsDeadlineDuringClose(t *testing.T) {
	receipt := maat.PreflightReceipt{
		Schema: maat.MemorySchema, Action: maat.Scope{Component: "fixture", Profile: "local", Operation: "inspect"},
		ActionManifestSHA256: strings.Repeat("a", 64), RegistrySnapshotSHA256: strings.Repeat("b", 64),
		Decision: maat.PreflightPass, EvaluatedAtUTC: time.Now().UTC(),
	}
	digest, err := receipt.Digest()
	if err != nil {
		t.Fatal(err)
	}
	read := maat.PreflightReceiptRead{Schema: maat.PreflightReceiptReadSchema, ReceiptSHA256: digest, Receipt: receipt, Freshness: "historical", RegistryRelation: "same", ReadAtUTC: time.Now().UTC()}
	ctx := &controlledDeadlineContext{done: make(chan struct{})}
	reader := &deadlineOnCloseReader{read: read, expire: ctx.expire}
	result, err := handleMaatHistoricalReceiptWithOpen(ctx, map[string]interface{}{"receipt_sha256": digest}, func() (maatReceiptReader, error) { return reader, nil })
	if err != nil || result == nil || !result.IsError || reader.closes != 1 || !strings.Contains(result.Content[0].Text, "timed out") {
		t.Fatalf("deadline during close returned a receipt or failed cleanup: result=%+v err=%v closes=%d", result, err, reader.closes)
	}
	closeFailure := &fixtureMaatReceiptReader{read: read, closeErr: errors.New("private close failure")}
	result, err = handleMaatHistoricalReceiptWithOpen(context.Background(), map[string]interface{}{"receipt_sha256": digest}, func() (maatReceiptReader, error) { return closeFailure, nil })
	if err != nil || result == nil || !result.IsError || !closeFailure.closed || strings.Contains(result.Content[0].Text, "private") {
		t.Fatalf("close failure returned a receipt or exposed details: result=%+v err=%v", result, err)
	}
}

func TestMaatHistoricalReceiptProjectsVerifiedReceiptWithoutPrivateText(t *testing.T) {
	root := filepath.Join(t.TempDir(), "store")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	store, err := maat.OpenStore(root)
	if err != nil {
		t.Fatal(err)
	}
	scope := maat.Scope{Component: "private-component", Profile: "/private/profile", Operation: "private-operation"}
	evidence, err := store.PutEvidence([]byte("private evidence text"))
	if err != nil {
		t.Fatal(err)
	}
	incident, err := maat.NewIncident(maat.FailureSignature{
		Namespace: "pantheon", Version: "v1", FailureClass: "fixture", Operation: scope.Operation,
		Component: scope.Component, Invariant: "fixture-invariant", ErrorCode: "fixture-code",
	}, evidence, scope, maat.ActiveIncidentGuardID, maat.ActiveIncidentGuardVersion,
		[]maat.RecoveryAction{{ID: "fixture", Label: "private-label", Instruction: "private-recovery-instruction"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Append(incident); err != nil {
		t.Fatal(err)
	}
	receipt, err := store.Preflight(scope)
	if err != nil {
		t.Fatal(err)
	}
	if receipt.Decision != maat.PreflightReject || len(receipt.RecoveryActions) == 0 {
		t.Fatalf("fixture did not retain a recovery-bearing rejection: %+v", receipt)
	}
	retained, err := store.RetainPreflightReceipt(receipt)
	if err != nil {
		t.Fatal(err)
	}
	digest := retained.Reference().ReceiptSHA256
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	open := func() (maatReceiptReader, error) { return maat.OpenExistingStore(root) }
	result, err := readMaatHistoricalReceipt(map[string]interface{}{"receipt_sha256": digest}, open)
	if err != nil || result == nil || result.IsError || len(result.Content) != 1 {
		t.Fatalf("result = %+v, error = %v", result, err)
	}
	raw := result.Content[0].Text
	if result.Content[0].MimeType != "application/json" || strings.Contains(raw, "private-") || strings.Contains(raw, "/private/profile") {
		t.Fatalf("projection disclosed scope or has wrong content type: %q", raw)
	}
	var got maatHistoricalReceiptProjection
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatal(err)
	}
	if got.Schema != maatReceiptProjectionSchema || got.ReceiptSHA256 != digest || got.ActionManifestSHA256 != receipt.ActionManifestSHA256 || got.RegistrySnapshotSHA256 != receipt.RegistrySnapshotSHA256 || got.HistoricalDecision != receipt.Decision || got.Freshness != "historical" || got.RegistryRelation != "same" || got.ActionAuthorized || !got.DetailsWithheld {
		t.Fatalf("projection lost receipt identity or claimed authority: %+v", got)
	}
}

func TestMaatHistoricalReceiptRejectsInvalidInputBeforeOpen(t *testing.T) {
	opened := 0
	open := func() (maatReceiptReader, error) { opened++; return nil, errors.New("private /path") }
	good := strings.Repeat("a", 64)
	for _, args := range []map[string]interface{}{
		nil, {"receipt_sha256": 7}, {"receipt_sha256": "A" + good[1:]},
		{"receipt_sha256": good[:63]}, {"receipt_sha256": good + " "}, {"receipt_sha256": strings.Repeat("a", 2<<20)},
		{"receipt_sha256": good, "store": "/private"},
	} {
		result, err := readMaatHistoricalReceipt(args, open)
		if err != nil || result == nil || !result.IsError || opened != 0 {
			t.Fatalf("args = %v, result = %+v, err = %v, opens = %d", args, result, err, opened)
		}
	}
	result, err := readMaatHistoricalReceipt(map[string]interface{}{"receipt_sha256": good}, open)
	if err != nil || result == nil || !result.IsError || opened != 1 || strings.Contains(result.Content[0].Text, "/path") {
		t.Fatalf("open failure was not sanitized: %+v %v", result, err)
	}
}

func TestMaatHistoricalReceiptRejectsFalseAuthorityAndMismatchedReads(t *testing.T) {
	receipt := maat.PreflightReceipt{
		Schema: maat.MemorySchema, Action: maat.Scope{Component: "fixture", Profile: "local", Operation: "inspect"},
		ActionManifestSHA256: strings.Repeat("a", 64), RegistrySnapshotSHA256: strings.Repeat("b", 64),
		Decision: maat.PreflightPass, EvaluatedAtUTC: time.Now().UTC(),
	}
	digest, err := receipt.Digest()
	if err != nil {
		t.Fatal(err)
	}
	base := maat.PreflightReceiptRead{Schema: maat.PreflightReceiptReadSchema, ReceiptSHA256: digest, Receipt: receipt, Freshness: "historical", RegistryRelation: "same", ReadAtUTC: time.Now().UTC()}
	for name, change := range map[string]func(*maat.PreflightReceiptRead){
		"authority": func(r *maat.PreflightReceiptRead) { r.ActionAuthorized = true },
		"freshness": func(r *maat.PreflightReceiptRead) { r.Freshness = "current" },
		"relation":  func(r *maat.PreflightReceiptRead) { r.RegistryRelation = "unknown" },
		"identity":  func(r *maat.PreflightReceiptRead) { r.ReceiptSHA256 = strings.Repeat("c", 64) },
		"contents":  func(r *maat.PreflightReceiptRead) { r.Receipt.Action.Operation = "changed" },
	} {
		t.Run(name, func(t *testing.T) {
			read := base
			change(&read)
			reader := &fixtureMaatReceiptReader{read: read}
			result, err := readMaatHistoricalReceipt(map[string]interface{}{"receipt_sha256": digest}, func() (maatReceiptReader, error) { return reader, nil })
			if err != nil || result == nil || !result.IsError || !reader.closed {
				t.Fatalf("read = %+v, result = %+v, err = %v", read, result, err)
			}
		})
	}
	reader := &fixtureMaatReceiptReader{err: errors.New("private /path")}
	result, err := readMaatHistoricalReceipt(map[string]interface{}{"receipt_sha256": digest}, func() (maatReceiptReader, error) { return reader, nil })
	if err != nil || result == nil || !result.IsError || !reader.closed || strings.Contains(result.Content[0].Text, "/path") {
		t.Fatalf("read error was not sanitized: %+v %v", result, err)
	}
}

func TestMaatHistoricalReceiptDoesNotCreateOrRecoverCustody(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	result, err := handleMaatHistoricalReceipt(context.Background(), map[string]interface{}{"receipt_sha256": strings.Repeat("a", 64)})
	if err != nil || result == nil || !result.IsError {
		t.Fatalf("uninitialized store: %+v %v", result, err)
	}
	if _, err := os.Stat(filepath.Join(home, ".sirsi")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("lookup created or accessed unexpected custody: %v", err)
	}

	root := filepath.Join(t.TempDir(), "store")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	store, err := maat.OpenStore(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	data := []byte("uncommitted private receipt")
	sum := sha256.Sum256(data)
	digest := hex.EncodeToString(sum[:])
	leaf := filepath.Join(root, "evidence", digest)
	if err := os.WriteFile(leaf, data, 0600); err != nil {
		t.Fatal(err)
	}
	result, err = readMaatHistoricalReceipt(map[string]interface{}{"receipt_sha256": digest}, func() (maatReceiptReader, error) { return maat.OpenExistingStore(root) })
	if err != nil || result == nil || !result.IsError {
		t.Fatalf("uncommitted receipt was accepted: %+v %v", result, err)
	}
	after, err := os.ReadFile(leaf)
	if err != nil || string(after) != string(data) {
		t.Fatalf("uncommitted leaf changed: %q %v", after, err)
	}
	entries, err := os.ReadDir(filepath.Join(root, "writes"))
	if err != nil || len(entries) != 0 {
		t.Fatalf("lookup created a recovery record: %v %v", entries, err)
	}
}

func TestMaatHistoricalReceiptIsRegisteredAndReadsDefaultStore(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	if _, err := maat.InitializeDefaultStore(); err != nil {
		t.Fatal(err)
	}
	store, err := maat.OpenDefaultStore()
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := store.Preflight(maat.Scope{Component: "fixture", Profile: "local", Operation: "inspect"})
	if err != nil {
		t.Fatal(err)
	}
	retained, err := store.RetainPreflightReceipt(receipt)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	server := NewServer()
	count := 0
	for _, tool := range server.tools {
		if tool.Name == "maat_historical_receipt" {
			count++
			if len(tool.InputSchema.Required) != 1 || tool.InputSchema.Required[0] != "receipt_sha256" || tool.InputSchema.AdditionalProperties == nil || *tool.InputSchema.AdditionalProperties {
				t.Fatalf("unsafe receipt tool schema: %+v", tool.InputSchema)
			}
		}
	}
	if count != 1 || server.toolHandlers["maat_historical_receipt"] == nil {
		t.Fatalf("receipt registrations = %d", count)
	}
	params, err := json.Marshal(ToolCallParams{Name: "maat_historical_receipt", Arguments: map[string]interface{}{"receipt_sha256": retained.Reference().ReceiptSHA256}})
	if err != nil {
		t.Fatal(err)
	}
	response := server.handleToolsCall(&Request{JSONRPC: "2.0", ID: json.RawMessage("1"), Params: params})
	if response == nil || response.Error != nil {
		t.Fatalf("MCP response: %+v", response)
	}
	result, ok := response.Result.(*ToolResult)
	if !ok || result.IsError || len(result.Content) != 1 {
		t.Fatalf("MCP receipt result: %+v", response.Result)
	}
	var got maatHistoricalReceiptProjection
	if err := json.Unmarshal([]byte(result.Content[0].Text), &got); err != nil || got.ReceiptSHA256 != retained.Reference().ReceiptSHA256 || got.ActionAuthorized || !got.DetailsWithheld {
		t.Fatalf("MCP receipt = %+v, error = %v", got, err)
	}
}

func TestMaatHistoricalReceiptWithholdsMeasuredFindingText(t *testing.T) {
	canary := "fixture-private-finding-not-for-mcp"
	r := maat.PreflightReceipt{
		Schema:               maat.MemorySchema,
		Action:               maat.Scope{Component: "private-component", Profile: "private-profile", Operation: "private-operation"},
		ActionManifestSHA256: strings.Repeat("a", 64), RegistrySnapshotSHA256: strings.Repeat("b", 64),
		Decision: maat.PreflightReject, EvaluatedAtUTC: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
		MeasuredChecks: []maat.CheckOutcome{{IncidentKey: strings.Repeat("c", 64), EvidenceSHA256: strings.Repeat("d", 64), Status: "failed", Outcome: canary}},
	}
	digest, err := r.Digest()
	if err != nil {
		t.Fatal(err)
	}
	reader := &fixtureMaatReceiptReader{read: maat.PreflightReceiptRead{Schema: maat.PreflightReceiptReadSchema, ReceiptSHA256: digest, Receipt: r, ReadAtUTC: r.EvaluatedAtUTC, Freshness: "historical", RegistryRelation: "same"}}
	result, err := readMaatHistoricalReceipt(map[string]interface{}{"receipt_sha256": digest}, func() (maatReceiptReader, error) { return reader, nil })
	if err != nil || result == nil || result.IsError || len(result.Content) != 1 {
		t.Fatalf("projection unavailable: %+v %v", result, err)
	}
	for _, private := range []string{canary, "private-component", "private-profile", "private-operation"} {
		if strings.Contains(result.Content[0].Text, private) {
			t.Fatalf("private receipt text exposed: %q", private)
		}
	}
}
