package maat

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// cancelAfterChecks simulates cancellation between directory batches without
// relying on filesystem speed or scheduler timing.
type cancelAfterChecks struct{ remaining int }

func (*cancelAfterChecks) Deadline() (time.Time, bool) { return time.Time{}, false }
func (*cancelAfterChecks) Done() <-chan struct{}       { return nil }
func (c *cancelAfterChecks) Err() error {
	c.remaining--
	if c.remaining <= 0 {
		return context.Canceled
	}
	return nil
}

func TestVerifyWriteJournalContext(t *testing.T) {
	store, err := OpenStore(privateMemoryStoreRoot(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	for i := 0; i < 3; i++ {
		if _, err := store.PutEvidence([]byte(fmt.Sprintf("evidence-%d", i))); err != nil {
			t.Fatal(err)
		}
	}
	want, err := store.verifyWriteJournal()
	if err != nil {
		t.Fatal(err)
	}
	got, err := store.verifyWriteJournalAllowContext(context.Background(), "")
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("journal changed under context path: got=%v want=%v err=%v", got, want, err)
	}
	got, err = store.verifyWriteJournalAllowContext(&cancelAfterChecks{remaining: 6}, "")
	if !errors.Is(err, context.Canceled) || got != nil {
		t.Fatalf("canceled verification must not return partial journal: got=%v err=%v", got, err)
	}
	if _, err := store.PutEvidence([]byte("writer-after-cancel")); err != nil {
		t.Fatalf("writer after canceled verification: %v", err)
	}
}

func TestReadHistoricalReceiptContextPreservesCustodyAndReleasesLock(t *testing.T) {
	root := privateMemoryStoreRoot(t)
	reader, err := OpenStore(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reader.Close() })
	writer, err := OpenStore(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = writer.Close() })
	receipt, err := reader.Preflight(testScope())
	if err != nil {
		t.Fatal(err)
	}
	retained, err := reader.RetainPreflightReceipt(receipt)
	if err != nil {
		t.Fatal(err)
	}
	digest := retained.Reference().ReceiptSHA256
	if err := reader.lock(unix.LOCK_SH); err != nil {
		t.Fatal(err)
	}
	got, err := reader.readPreflightReceiptLockedContext(context.Background(), digest)
	reader.unlock()
	gotDigest, digestErr := got.Digest()
	if err != nil || digestErr != nil || gotDigest != digest {
		t.Fatalf("verified receipt differs: got=%+v err=%v", got, err)
	}
	if err := reader.lock(unix.LOCK_SH); err != nil {
		t.Fatal(err)
	}
	_, err = reader.readPreflightReceiptLockedContext(&cancelAfterChecks{remaining: 6}, digest)
	reader.unlock()
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation while verifying journal, got %v", err)
	}
	// Count the checks before registry traversal, then cancel inside that
	// traversal. The public-shaped read must not return a partial receipt.
	probe := &cancelAfterChecks{remaining: 100000}
	if err := reader.lock(unix.LOCK_SH); err != nil {
		t.Fatal(err)
	}
	_, receiptErr := reader.readPreflightReceiptLockedContext(probe, digest)
	_, journalErr := reader.verifyWriteJournalAllowContext(probe, "")
	reader.unlock()
	if receiptErr != nil || journalErr != nil {
		t.Fatalf("counting preflight checks: receipt=%v journal=%v", receiptErr, journalErr)
	}
	checksBeforeRegistry := 100000 - probe.remaining
	partial, err := reader.TryReadPreflightReceiptContext(&cancelAfterChecks{remaining: checksBeforeRegistry + 7}, digest)
	if !errors.Is(err, context.Canceled) || partial.Schema != "" {
		t.Fatalf("canceled receipt must not escape: got=%+v err=%v", partial, err)
	}
	if _, err := writer.PutEvidence([]byte("independent-writer-after-cancellation")); err != nil {
		t.Fatalf("independent writer after lock release: %v", err)
	}
}

func TestPreflightRegistryContextPreservesDecisionAndCancels(t *testing.T) {
	store, err := OpenStore(privateMemoryStoreRoot(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	digest, err := store.PutEvidence([]byte("synthetic incident"))
	if err != nil {
		t.Fatal(err)
	}
	incident, err := NewIncident(testSignature(), digest, testScope(), ActiveIncidentGuardID, ActiveIncidentGuardVersion, testActions())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Append(incident); err != nil {
		t.Fatal(err)
	}
	if err := store.lock(unix.LOCK_SH); err != nil {
		t.Fatal(err)
	}
	defer store.unlock()
	want, err := store.preflightBoundLocked(testScope(), "", resolveMemoryGuard)
	if err != nil {
		t.Fatal(err)
	}
	got, err := store.preflightBoundLockedContext(context.Background(), testScope(), "", resolveMemoryGuard)
	if err != nil || got.Decision != want.Decision || got.RegistrySnapshotSHA256 != want.RegistrySnapshotSHA256 || !reflect.DeepEqual(got.IncidentKeys, want.IncidentKeys) {
		t.Fatalf("registry parity: got=%+v want=%+v err=%v", got, want, err)
	}
	probe := &cancelAfterChecks{remaining: 100000}
	if _, err := store.verifyWriteJournalAllowContext(probe, ""); err != nil {
		t.Fatal(err)
	}
	checksInJournal := 100000 - probe.remaining
	got, err = store.preflightBoundLockedContext(&cancelAfterChecks{remaining: checksInJournal + 5}, testScope(), "", resolveMemoryGuard)
	if !errors.Is(err, context.Canceled) || got.Decision == PreflightPass {
		t.Fatalf("canceled registry must not pass: decision=%q err=%v", got.Decision, err)
	}
}

func TestLocalFamilyContextPreservesProofAndCancels(t *testing.T) {
	f := failedLocalLifecycleFixture(t)
	view, err := f.store.ReadLivenessFailure(f.intake.IncidentKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.lock(unix.LOCK_SH); err != nil {
		t.Fatal(err)
	}
	defer f.store.unlock()
	want, wantChain, err := f.store.localFamilyLocked(view.Incident, view.Events)
	if err != nil {
		t.Fatal(err)
	}
	probe := &cancelAfterChecks{remaining: 100000}
	got, gotChain, err := f.store.localFamilyLockedContext(probe, view.Incident, view.Events)
	if err != nil || !reflect.DeepEqual(got, want) || !reflect.DeepEqual(gotChain, wantChain) {
		t.Fatalf("local family parity: got=%+v want=%+v err=%v", got, want, err)
	}
	checks := 100000 - probe.remaining
	if checks < 4 {
		t.Fatalf("expected cooperative checks through the read, got %d", checks)
	}
	got, gotChain, err = f.store.localFamilyLockedContext(&cancelAfterChecks{remaining: checks / 2}, view.Incident, view.Events)
	if !errors.Is(err, context.Canceled) || got != (LocalPreventionHead{}) || gotChain != nil {
		t.Fatalf("canceled family must not return partial state: got=%+v chain=%+v err=%v", got, gotChain, err)
	}
}

func TestLocalProofReadViewPropagatesCancellation(t *testing.T) {
	f := failedLocalLifecycleFixture(t)
	view, err := f.store.ReadLivenessFailure(f.intake.IncidentKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.lock(unix.LOCK_SH); err != nil {
		t.Fatal(err)
	}
	defer f.store.unlock()
	probe := &cancelAfterChecks{remaining: 100000}
	if err := f.store.readView(probe).verifyEligibleLocalProofLocked(view.Incident.EvidenceSHA256, view.Incident.Key); err != nil {
		t.Fatal(err)
	}
	checks := 100000 - probe.remaining
	if checks < 10 {
		t.Fatalf("expected nested proof reads to check context, got %d", checks)
	}
	canceled := &cancelAfterChecks{remaining: checks / 2}
	if err := f.store.readView(canceled).verifyEligibleLocalProofLocked(view.Incident.EvidenceSHA256, view.Incident.Key); err == nil || !errors.Is(canceled.Err(), context.Canceled) {
		t.Fatalf("canceled nested proof must be refused: err=%v", err)
	}
}

func TestDispositionReadsPreserveCancellation(t *testing.T) {
	f := failedLocalLifecycleFixture(t)
	plan := f.preview(t, "accept-only")
	if _, err := f.store.CommitLocalPreventionDisposition(plan.PlanSHA256, plan.PlanSHA256); err != nil {
		t.Fatal(err)
	}
	if err := f.store.lock(unix.LOCK_SH); err != nil {
		t.Fatal(err)
	}
	defer f.store.unlock()
	leaf := plan.PlanSHA256 + ".disposition-v1.json"
	probe := &cancelAfterChecks{remaining: 100000}
	var intent localDispositionIntent
	if err := f.store.readView(probe).readLocalAttemptLocked(leaf, &intent); err != nil {
		t.Fatal(err)
	}
	checksBeforePlan := 100000 - probe.remaining
	_, err := f.store.readView(&cancelAfterChecks{remaining: checksBeforePlan + 2}).readDispositionIntentLocked(plan.PlanSHA256)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation in retained plan read was masked: %v", err)
	}

	probe = &cancelAfterChecks{remaining: 100000}
	view := f.store.readView(probe)
	intent, err = view.readDispositionIntentLocked(plan.PlanSHA256)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, _, err := view.localDispositionRecords(intent); err != nil {
		t.Fatal(err)
	}
	checksBeforeCompletion := 100000 - probe.remaining
	completion := plan.PlanSHA256 + ".disposition-complete-v1.json"
	err = f.store.readView(&cancelAfterChecks{remaining: checksBeforeCompletion + 1}).validateLocalAttemptNamespaceLocked([]string{completion}, nil, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation in completion read was masked: %v", err)
	}
}

func TestDecisionJournalContextPreservesReadbackAndCancels(t *testing.T) {
	f := failedLocalLifecycleFixture(t)
	plan := f.preview(t, "accept-only")
	if _, err := f.store.CommitLocalPreventionDisposition(plan.PlanSHA256, plan.PlanSHA256); err != nil {
		t.Fatal(err)
	}
	if err := f.store.lock(unix.LOCK_SH); err != nil {
		t.Fatal(err)
	}
	defer f.store.unlock()
	intent, err := f.store.readDispositionIntentLocked(plan.PlanSHA256)
	if err != nil {
		t.Fatal(err)
	}
	proof, _, _, _, err := f.store.localDispositionRecords(intent)
	if err != nil {
		t.Fatal(err)
	}
	if err := strictLocalOwnerConclusionReadbackContext(context.Background(), f.journal, proof.OwnerReview, proof.OwnerAcceptance); err != nil {
		t.Fatalf("normal journal readback: %v", err)
	}
	if err := strictLocalOwnerConclusionReadbackContext(&cancelAfterChecks{remaining: 3}, f.journal, proof.OwnerReview, proof.OwnerAcceptance); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled journal readback was masked: %v", err)
	}
	if _, err := f.journal.scanStrictContext(&cancelAfterChecks{remaining: 3}, func(Decision) bool { return false }); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled strict scan was masked: %v", err)
	}
	file, err := os.Open(f.journal.Path)
	if err != nil {
		t.Fatal(err)
	}
	scanner := bufio.NewScanner(file)
	var first Decision
	if !scanner.Scan() || json.Unmarshal(scanner.Bytes(), &first) != nil {
		_ = file.Close()
		t.Fatal("fixture did not contain a valid first journal row")
	}
	_ = file.Close()
	got, found, err := f.journal.findByEvidenceContext(&cancelAfterChecks{remaining: 3}, first.Kind, first.Evidence)
	if !errors.Is(err, context.Canceled) || found || !reflect.DeepEqual(got, Decision{}) {
		t.Fatalf("canceled strict lookup returned partial decision: found=%v decision=%+v err=%v", found, got, err)
	}
	data, err := os.ReadFile(f.journal.Path)
	if err != nil {
		t.Fatal(err)
	}
	badPath := filepath.Join(t.TempDir(), "journal.jsonl")
	if err := os.WriteFile(badPath, append(data, []byte("{malformed\n")...), 0o600); err != nil {
		t.Fatal(err)
	}
	badJournal := &FileDecisionJournal{Path: badPath}
	if got, found, err := badJournal.findByEvidenceContext(context.Background(), first.Kind, first.Evidence); err == nil || found || !reflect.DeepEqual(got, Decision{}) {
		t.Fatalf("lookup accepted malformed tail after match: found=%v decision=%+v err=%v", found, got, err)
	}
	if ok, err := decisionEvidenceReadbackContext(context.Background(), badPath, proof.OwnerReview); err == nil || ok {
		t.Fatalf("readback accepted malformed tail after match: ok=%v err=%v", ok, err)
	}
}

func TestLocalOwnerProofPreservesNestedCancellation(t *testing.T) {
	f := failedLocalLifecycleFixture(t)
	plan := f.preview(t, "retire-local-prevention")
	if _, err := f.store.CommitLocalPreventionDisposition(plan.PlanSHA256, plan.PlanSHA256); err != nil {
		t.Fatal(err)
	}
	view, err := f.store.ReadLivenessFailure(f.intake.IncidentKey)
	if err != nil || len(view.Events) != 1 {
		t.Fatalf("retired fixture: events=%d err=%v", len(view.Events), err)
	}
	if err := f.store.lock(unix.LOCK_SH); err != nil {
		t.Fatal(err)
	}
	defer f.store.unlock()
	event := view.Events[0]
	probe := &cancelAfterChecks{remaining: 100000}
	storeView := f.store.readView(probe)
	if err := storeView.verifyEvidence(event.EvidenceSHA256); err != nil {
		t.Fatal(err)
	}
	data, err := storeView.readExact(storeView.evidenceFD, event.EvidenceSHA256)
	if err != nil {
		t.Fatal(err)
	}
	var proof localDispositionProof
	if err := decodeLocalRecord(data, &proof); err != nil {
		t.Fatal(err)
	}
	if _, err := storeView.readDispositionIntentLocked(proof.PlanSHA256); err != nil {
		t.Fatal(err)
	}
	checksBeforeNestedReceipt := 100000 - probe.remaining
	if err := f.store.verifyLocalOwnerDispositionProofLocked(event); err != nil {
		t.Fatalf("normal owner proof: %v", err)
	}
	err = f.store.readView(&cancelAfterChecks{remaining: checksBeforeNestedReceipt + 2}).verifyLocalOwnerDispositionProofLocked(event)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation in nested originating receipt was masked: %v", err)
	}
}

func TestPendingLivenessContextPreservesAttemptAndCancels(t *testing.T) {
	f := beginLocalLifecycleFixture(t)
	if err := f.store.lock(unix.LOCK_SH); err != nil {
		t.Fatal(err)
	}
	defer f.store.unlock()
	want, err := f.store.pendingLivenessWatchAttemptLocked()
	if err != nil {
		t.Fatal(err)
	}
	got, err := f.store.pendingLivenessWatchAttemptLockedContext(context.Background())
	if err != nil || !reflect.DeepEqual(got, want) || got.ID != f.attempt.ID {
		t.Fatalf("pending attempt parity: got=%+v want=%+v err=%v", got, want, err)
	}
	probe := &cancelAfterChecks{remaining: 100000}
	if _, err := f.store.verifyWriteJournalAllowContext(probe, ""); err != nil {
		t.Fatal(err)
	}
	checksInJournal := 100000 - probe.remaining
	got, err = f.store.pendingLivenessWatchAttemptLockedContext(&cancelAfterChecks{remaining: checksInJournal + 5})
	if !errors.Is(err, context.Canceled) || got.ID != "" {
		t.Fatalf("canceled attempt read must not return partial state: got=%+v err=%v", got, err)
	}
}

func TestPendingDispositionsContextPreservesResultAndCancels(t *testing.T) {
	f := failedLocalLifecycleFixture(t)
	if err := f.store.lock(unix.LOCK_SH); err != nil {
		t.Fatal(err)
	}
	defer f.store.unlock()
	want, err := f.store.pendingLocalDispositionsLocked("")
	if err != nil {
		t.Fatal(err)
	}
	got, err := f.store.pendingLocalDispositionsLockedContext(context.Background(), "")
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("pending disposition parity: got=%v want=%v err=%v", got, want, err)
	}
	got, err = f.store.pendingLocalDispositionsLockedContext(&cancelAfterChecks{remaining: 5}, "")
	if !errors.Is(err, context.Canceled) || got != nil {
		t.Fatalf("canceled disposition scan must not return partial state: got=%v err=%v", got, err)
	}
}
func (*cancelAfterChecks) Value(any) any { return nil }

type gatedCancelContext struct {
	context.Context
	checks  int
	trigger int
	reached chan struct{}
	resume  chan struct{}
	once    sync.Once
}

func (c *gatedCancelContext) Err() error {
	c.checks++
	if c.checks == c.trigger {
		close(c.reached)
		<-c.resume
	}
	return c.Context.Err()
}

func (c *gatedCancelContext) release() { c.once.Do(func() { close(c.resume) }) }

func TestReceiptLockChildRejectsNonemptyRoot(t *testing.T) {
	root := privateMemoryStoreRoot(t)
	sentinel := filepath.Join(root, "preserve")
	if err := os.WriteFile(sentinel, []byte("unchanged"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	dir, err := os.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestCanceledReceiptReadReleasesContendedLockForWriter$", "-test.count=1")
	cmd.Env = append(os.Environ(), "SIRSI_MAAT_RECEIPT_LOCK_FIXTURE_CHILD=1", "SIRSI_MAAT_RECEIPT_LOCK_FIXTURE_ROOT="+root)
	cmd.ExtraFiles = []*os.File{dir}
	output, err := cmd.CombinedOutput()
	if ctx.Err() != nil || err == nil || !strings.Contains(string(output), "isolated fixture root must be empty") {
		t.Fatalf("nonempty root was not refused: err=%v output=%s", err, output)
	}
	data, err := os.ReadFile(sentinel)
	if err != nil || string(data) != "unchanged" {
		t.Fatalf("nonempty fixture contents changed: %q %v", data, err)
	}
}

func TestReceiptLockChildRejectsAmbientChildMode(t *testing.T) {
	root := privateMemoryStoreRoot(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestCanceledReceiptReadReleasesContendedLockForWriter$", "-test.count=1")
	cmd.Env = append(os.Environ(), "SIRSI_MAAT_RECEIPT_LOCK_FIXTURE_CHILD=1", "SIRSI_MAAT_RECEIPT_LOCK_FIXTURE_ROOT="+root)
	output, err := cmd.CombinedOutput()
	if ctx.Err() != nil || err == nil || (!strings.Contains(string(output), "missing inherited fixture directory") && !strings.Contains(string(output), "fixture path does not match the inherited directory")) {
		t.Fatalf("ambient child mode was not refused: err=%v output=%s", err, output)
	}
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 0 {
		t.Fatalf("ambient child mode changed fixture root: entries=%v err=%v", entries, err)
	}
}

func TestCanceledReceiptReadReleasesContendedLockForWriter(t *testing.T) {
	const childEnv = "SIRSI_MAAT_RECEIPT_LOCK_FIXTURE_CHILD"
	const rootEnv = "SIRSI_MAAT_RECEIPT_LOCK_FIXTURE_ROOT"
	if os.Getenv(childEnv) != "1" {
		root := privateMemoryStoreRoot(t)
		dir, err := os.Open(root)
		if err != nil {
			t.Fatal(err)
		}
		defer dir.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestCanceledReceiptReadReleasesContendedLockForWriter$", "-test.count=1")
		cmd.Env = append(os.Environ(), childEnv+"=1", rootEnv+"="+root)
		cmd.ExtraFiles = []*os.File{dir}
		output, err := cmd.CombinedOutput()
		if ctx.Err() != nil {
			t.Fatalf("isolated lock fixture timed out: %v", ctx.Err())
		}
		if err != nil {
			t.Fatalf("isolated lock fixture failed: %v\n%s", err, output)
		}
		return
	}
	root := os.Getenv(rootEnv)
	if !filepath.IsAbs(root) {
		t.Fatal("isolated fixture root must be an absolute parent-owned directory")
	}
	canonical, err := filepath.EvalSymlinks(root)
	if err != nil || canonical != root {
		t.Fatal("isolated fixture root must be canonical and exist")
	}
	tempRoot, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(tempRoot, root)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		t.Fatal("isolated fixture root must be inside the temporary directory")
	}
	info, err := os.Stat(root)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		t.Fatal("isolated fixture root must be a private directory")
	}
	inherited := os.NewFile(3, "parent-owned-fixture-directory")
	if inherited == nil {
		t.Fatal("missing inherited fixture directory")
	}
	defer inherited.Close()
	inheritedInfo, err := inherited.Stat()
	if err != nil || !os.SameFile(info, inheritedInfo) {
		t.Fatal("fixture path does not match the inherited directory")
	}
	if err := requireOwnedDirectory(int(inherited.Fd()), true); err != nil {
		t.Fatalf("inherited fixture directory refused: %v", err)
	}
	entries, err := readDirectoryNames(int(inherited.Fd()))
	if err != nil || len(entries) != 0 {
		t.Fatal("isolated fixture root must be empty")
	}
	readerFD, err := unix.Openat(int(inherited.Fd()), ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	reader, err := openStoreFD(readerFD)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reader.Close() })
	writerFD, err := unix.Openat(int(inherited.Fd()), ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	writer, err := openStoreFD(writerFD)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = writer.Close() })
	receipt, err := reader.Preflight(testScope())
	if err != nil {
		t.Fatal(err)
	}
	retained, err := reader.RetainPreflightReceipt(receipt)
	if err != nil {
		t.Fatal(err)
	}
	base, cancel := context.WithCancel(context.Background())
	ctx := &gatedCancelContext{Context: base, trigger: 5, reached: make(chan struct{}), resume: make(chan struct{})}
	var workers sync.WaitGroup
	t.Cleanup(func() { cancel(); ctx.release(); workers.Wait() })
	readDone := make(chan error, 1)
	workers.Add(1)
	go func() {
		defer workers.Done()
		_, err := reader.TryReadPreflightReceiptContext(ctx, retained.Reference().ReceiptSHA256)
		readDone <- err
	}()
	select {
	case <-ctx.reached:
	case <-time.After(3 * time.Second):
		t.Fatal("reader did not reach its gated in-lock check")
	}
	// Verify contention independently; the scheduling of the writer goroutine
	// below does not by itself prove that it has entered the blocking flock.
	if err := writer.lock(unix.LOCK_EX | unix.LOCK_NB); err == nil {
		writer.unlock()
		t.Fatal("writer unexpectedly acquired the reader's shared lock")
	} else if !errors.Is(err, unix.EWOULDBLOCK) {
		t.Fatalf("unexpected nonblocking lock error: %v", err)
	}
	writeStarted := make(chan struct{})
	writeDone := make(chan error, 1)
	workers.Add(1)
	go func() {
		defer workers.Done()
		close(writeStarted)
		_, err := writer.PutEvidence([]byte("waiting writer after cancellation"))
		writeDone <- err
	}()
	<-writeStarted
	select {
	case err := <-writeDone:
		t.Fatalf("writer did not wait for shared lock: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	cancel()
	ctx.release()
	select {
	case err := <-readDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("reader did not return cancellation: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("canceled reader did not return")
	}
	select {
	case err := <-writeDone:
		if err != nil {
			t.Fatalf("waiting writer failed after lock release: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("writer did not progress after canceled reader returned")
	}
}

func TestReadDirectoryNamesContext(t *testing.T) {
	dir := t.TempDir()
	for i := 0; i < 260; i++ {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("item-%03d", 259-i)), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Close(fd) })

	names, err := readDirectoryNamesContext(context.Background(), fd)
	if err != nil || len(names) != 260 || !sort.StringsAreSorted(names) {
		t.Fatalf("complete listing: count=%d sorted=%v err=%v", len(names), sort.StringsAreSorted(names), err)
	}
	if got, err := readDirectoryNamesContext(&cancelAfterChecks{remaining: 3}, fd); !errors.Is(err, context.Canceled) || got != nil {
		t.Fatalf("canceled listing must not return partial names: got=%v err=%v", got, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got, err := readDirectoryNamesContext(ctx, fd); !errors.Is(err, context.Canceled) || got != nil {
		t.Fatalf("already-canceled listing: got=%v err=%v", got, err)
	}
}

func TestReadExactContextCancelsBetweenChunks(t *testing.T) {
	dir := t.TempDir()
	want := bytes.Repeat([]byte("synthetic"), 40000)
	if err := os.WriteFile(filepath.Join(dir, "object"), want, 0o600); err != nil {
		t.Fatal(err)
	}
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Close(fd) })
	got, err := readExactContext(context.Background(), fd, "object")
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("complete object differs: size=%d err=%v", len(got), err)
	}
	got, err = readExactContext(&cancelAfterChecks{remaining: 4}, fd, "object")
	if !errors.Is(err, context.Canceled) || got != nil {
		t.Fatalf("canceled object must not return partial bytes: size=%d err=%v", len(got), err)
	}
}
