package maat

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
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
	partial, err := reader.tryReadPreflightReceiptContext(&cancelAfterChecks{remaining: checksBeforeRegistry + 7}, digest)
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
