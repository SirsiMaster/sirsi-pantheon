package routerstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

func TestGenericStateCannotForgeImportReceipt(t *testing.T) {
	s := newTestStore(t)
	key := importReceiptPrefix + "synthetic-batch"
	if err := s.SetState(key, `{"state":"complete"}`); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("generic create = %v", err)
	}
	if _, ok, err := s.GetState(key); err != nil || ok {
		t.Fatalf("generic create wrote receipt: present=%v err=%v", ok, err)
	}
	if _, err := s.exec(`INSERT INTO state(key,value) VALUES(?,?)`, key, `{"state":"incomplete"}`); err != nil {
		t.Fatal(err)
	}
	if err := s.SetState(key, `{"state":"complete"}`); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("generic replace = %v", err)
	}
	swapped, err := s.CompareAndSwapState(key, `{"state":"incomplete"}`, true, `{"state":"complete"}`)
	if !errors.Is(err, ErrInvalidInput) || swapped {
		t.Fatalf("generic CAS swapped=%v err=%v", swapped, err)
	}
	raw, ok, err := s.GetState(key)
	if err != nil || !ok || raw != `{"state":"incomplete"}` {
		t.Fatalf("receipt changed: raw=%q present=%v err=%v", raw, ok, err)
	}
	if err := s.SetState("ordinary-key", "value"); err != nil {
		t.Fatalf("unrelated state write: %v", err)
	}
}

func TestReserveImportReceiptBindsIdentity(t *testing.T) {
	s := newTestStore(t)
	id := "0123456789abcdef0123456789abcdef"
	items := []Item{{ID: "one", From: "a", To: "b", Status: "open"}}
	actor := AudienceEntry{Agent: "operator", Host: "host", SessionID: "session", ThreadID: "thread"}
	first, created, err := s.reserveImportReceipt(id, items, actor)
	if err != nil || !created || first.BatchID != id || first.Total != 1 || first.Next != 0 || first.State != "incomplete" {
		t.Fatalf("first=%+v created=%v err=%v", first, created, err)
	}
	again, created, err := s.reserveImportReceipt(id, items, actor)
	if err != nil || created || again != first {
		t.Fatalf("repeat=%+v created=%v err=%v", again, created, err)
	}
	changed := []Item{{ID: "one", From: "a", To: "b", Status: "closed"}}
	if _, _, err := s.reserveImportReceipt(id, changed, actor); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("different payload reused ID: %v", err)
	}
	after, created, err := s.reserveImportReceipt(id, items, actor)
	if err != nil || created || after != first {
		t.Fatalf("mismatch altered receipt: %+v created=%v err=%v", after, created, err)
	}
	for _, bad := range []string{"", "../../other", "0123456789ABCDEF0123456789ABCDEF"} {
		if _, _, err := s.reserveImportReceipt(bad, items, actor); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("bad ID %q accepted: %v", bad, err)
		}
	}
}

func TestReserveImportReceiptConcurrentSameIdentity(t *testing.T) {
	s := newTestStore(t)
	id := "abcdef0123456789abcdef0123456789"
	items := []Item{{ID: "one", From: "a", To: "b", Status: "open"}}
	type outcome struct {
		receipt ImportReceipt
		created bool
		err     error
	}
	results := make(chan outcome, 8)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, c, e := s.reserveImportReceipt(id, items, AudienceEntry{Agent: "operator"})
			results <- outcome{r, c, e}
		}()
	}
	wg.Wait()
	close(results)
	count := 0
	for x := range results {
		if x.err != nil || x.receipt.BatchID != id {
			t.Fatalf("reservation=%+v", x)
		}
		if x.created {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("created count=%d, want exactly one", count)
	}
}

func TestImportReceiptItemResumeAndConflict(t *testing.T) {
	s := newTestStore(t)
	id := "aabbccddeeff0011aabbccddeeff0011"
	items := []Item{{ID: "receipt-first", From: "a", To: "b", Status: "open"}, {ID: "receipt-second", From: "a", To: "b", Status: "open"}}
	meta, _, err := s.reserveImportReceipt(id, items, AudienceEntry{Agent: "operator"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.applyImportReceiptItem(id, meta.InputSHA256, 1, items[1]); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("out-of-order item accepted: %v", err)
	}
	first, err := s.applyImportReceiptItem(id, meta.InputSHA256, 0, items[0])
	if err != nil || first.Outcome != "inserted" {
		t.Fatalf("first=%+v err=%v", first, err)
	}
	raw, ok, err := s.GetState(importReceiptPrefix + id)
	if err != nil || !ok {
		t.Fatalf("read receipt=%v %v", ok, err)
	}
	var after ImportReceipt
	if err := json.Unmarshal([]byte(raw), &after); err != nil || after.Next != 1 || after.State != "incomplete" {
		t.Fatalf("prefix=%+v err=%v", after, err)
	}
	if err := s.CloseItem(items[0].ID, "retained"); err != nil {
		t.Fatal(err)
	}
	replay, err := s.applyImportReceiptItem(id, meta.InputSHA256, 0, items[0])
	if err != nil || replay != first {
		t.Fatalf("replay=%+v err=%v", replay, err)
	}
	changed := items[0]
	changed.Instructions = "changed"
	if _, err := s.applyImportReceiptItem(id, meta.InputSHA256, 0, changed); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("changed replay accepted: %v", err)
	}
	second, err := s.applyImportReceiptItem(id, meta.InputSHA256, 1, items[1])
	if err != nil || second.Outcome != "inserted" {
		t.Fatalf("second=%+v err=%v", second, err)
	}
	raw, _, err = s.GetState(importReceiptPrefix + id)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(raw), &after); err != nil || after.Next != 2 || after.State != "complete" {
		t.Fatalf("terminal=%+v err=%v", after, err)
	}
	got, err := s.Get(items[0].ID)
	if err != nil || got.Result != "retained" || got.Status != "closed" {
		t.Fatalf("state overwritten=%+v err=%v", got, err)
	}
}

func TestImportReceiptConcurrentSameItem(t *testing.T) {
	s := newTestStore(t)
	id := "11223344556677881122334455667788"
	items := []Item{{ID: "concurrent-receipt-item", From: "a", To: "b", Status: "open"}}
	meta, _, err := s.reserveImportReceipt(id, items, AudienceEntry{Agent: "operator"})
	if err != nil {
		t.Fatal(err)
	}
	type result struct {
		item ImportReceiptItem
		err  error
	}
	results := make(chan result, 8)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			v, e := s.applyImportReceiptItem(id, meta.InputSHA256, 0, items[0])
			results <- result{v, e}
		}()
	}
	wg.Wait()
	close(results)
	for r := range results {
		if r.err != nil || r.item.Outcome != "inserted" {
			t.Fatalf("duplicate decision=%+v", r)
		}
	}
	raw, _, err := s.GetState(importReceiptPrefix + id)
	if err != nil {
		t.Fatal(err)
	}
	var after ImportReceipt
	if err := json.Unmarshal([]byte(raw), &after); err != nil || after.Next != 1 || after.State != "complete" {
		t.Fatalf("receipt=%+v err=%v", after, err)
	}
}

func TestImportReceiptFailureRollsBackItemAndCursor(t *testing.T) {
	s := newTestStore(t)
	id := "99887766554433229988776655443322"
	items := []Item{{ID: "receipt-rollback", From: "a", To: "b", Status: "open"}}
	meta, _, err := s.reserveImportReceipt(id, items, AudienceEntry{Agent: "operator"})
	if err != nil {
		t.Fatal(err)
	}
	// Occupy the internal item slot to force its receipt insertion to fail after
	// the item insert. This simulates a storage inconsistency inside one batch.
	slot := fmt.Sprintf("%s%s:item:%012d", importReceiptPrefix, id, 0)
	if _, err := s.exec(`INSERT INTO state(key,value) VALUES(?,?)`, slot, "occupied"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.applyImportReceiptItem(id, meta.InputSHA256, 0, items[0]); err == nil {
		t.Fatal("expected receipt insertion failure")
	}
	if _, err := s.Get(items[0].ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("item survived rollback: %v", err)
	}
	raw, ok, err := s.GetState(importReceiptPrefix + id)
	if err != nil || !ok {
		t.Fatalf("read meta present=%v err=%v", ok, err)
	}
	var got ImportReceipt
	if err := json.Unmarshal([]byte(raw), &got); err != nil || got.Next != 0 || got.State != "incomplete" {
		t.Fatalf("cursor advanced on failure: %+v err=%v", got, err)
	}
}

func TestImportReceiptPageBoundedAndReadOnly(t *testing.T) {
	s := newTestStore(t)
	id := "10101010101010101010101010101010"
	items := []Item{{ID: "one", Status: "open"}, {ID: "two", Status: "open"}, {ID: "three", Status: "open"}}
	meta, _, err := s.reserveImportReceipt(id, items, AudienceEntry{Agent: "operator"})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if _, err := s.applyImportReceiptItem(id, meta.InputSHA256, i, items[i]); err != nil {
			t.Fatal(err)
		}
	}
	before, _, err := s.GetState(importReceiptPrefix + id)
	if err != nil {
		t.Fatal(err)
	}
	page, err := s.ImportReceiptPage(id, 0, 1)
	if err != nil || page.Receipt.Next != 2 || page.Receipt.State != "incomplete" || len(page.Items) != 1 || page.Items[0].ItemID != "one" || !page.HasMore {
		t.Fatalf("first page=%+v err=%v", page, err)
	}
	page, err = s.ImportReceiptPage(id, 1, 100)
	if err != nil || len(page.Items) != 1 || page.Items[0].ItemID != "two" || page.HasMore {
		t.Fatalf("second page=%+v err=%v", page, err)
	}
	after, _, err := s.GetState(importReceiptPrefix + id)
	if err != nil || after != before {
		t.Fatalf("read modified metadata: err=%v", err)
	}
	if _, err := s.ImportReceiptPage(id, 3, 1); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("future cursor accepted: %v", err)
	}
	for _, limit := range []int{0, 101} {
		if _, err := s.ImportReceiptPage(id, 0, limit); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("limit %d accepted: %v", limit, err)
		}
	}
	if _, err := s.ImportReceiptPage("bad", 0, 1); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("bad ID accepted: %v", err)
	}
	if _, err := s.ImportReceiptPage("ffffffffffffffffffffffffffffffff", 0, 1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing receipt=%v", err)
	}
}

func TestReceiptBackedImportResumesCommittedPrefix(t *testing.T) {
	s := newTestStore(t)
	id := "30303030303030303030303030303030"
	items := []Item{{ID: "prefix", From: "a", To: "b", Status: "open"}, {ID: "conflict", From: "a", To: "b", Status: "open"}, {ID: "fresh", From: "a", To: "b", Status: "open"}}
	if err := s.Put(items[1]); err != nil {
		t.Fatal(err)
	}
	if err := s.CloseItem(items[1].ID, "existing result"); err != nil {
		t.Fatal(err)
	}
	meta, _, err := s.reserveImportReceipt(id, items, AudienceEntry{Agent: "operator"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.applyImportReceiptItemAs(id, meta.InputSHA256, 0, items[0], AudienceEntry{Agent: "origin", SessionID: "session-one"}); err != nil {
		t.Fatal(err)
	}
	if err := s.CloseItem(items[0].ID, "later result"); err != nil {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.serviceImportWithReceipt(canceled, id, meta.AuthorityID, items, AudienceEntry{Agent: "operator"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel=%v", err)
	}
	partial, err := s.ImportReceiptPage(id, 0, 10)
	if err != nil || partial.Receipt.Next != 1 || partial.Receipt.State != "incomplete" {
		t.Fatalf("partial=%+v err=%v", partial, err)
	}
	rep, err := s.serviceImportWithReceipt(context.Background(), id, meta.AuthorityID, items, AudienceEntry{Agent: "resumer", SessionID: "session-two"})
	if err != nil || rep.BatchID != id || rep.Inserted != 2 || len(rep.Errors) != 1 {
		t.Fatalf("report=%+v err=%v", rep, err)
	}
	page, err := s.ImportReceiptPage(id, 0, 10)
	if err != nil || page.Receipt.State != "complete" || page.Receipt.Next != 3 || len(page.Items) != 3 || page.Items[0].Outcome != "inserted" || page.Items[1].Outcome != "conflict" || page.Items[2].Outcome != "inserted" {
		t.Fatalf("receipt=%+v err=%v", page, err)
	}
	if page.Items[0].Agent != "origin" || page.Items[0].SessionID != "session-one" || page.Items[2].Agent != "resumer" || page.Items[2].SessionID != "session-two" {
		t.Fatalf("receipt lost per-item executor attribution: %+v", page.Items)
	}
	got, err := s.Get(items[0].ID)
	if err != nil || got.Result != "later result" {
		t.Fatalf("prefix overwritten: %+v err=%v", got, err)
	}
	got, err = s.Get(items[1].ID)
	if err != nil || got.Result != "existing result" {
		t.Fatalf("conflict overwritten: %+v err=%v", got, err)
	}
	rep2, err := s.serviceImportWithReceipt(context.Background(), id, meta.AuthorityID, items, AudienceEntry{Agent: "operator"})
	if err != nil || rep2.Inserted != rep.Inserted || len(rep2.Errors) != len(rep.Errors) {
		t.Fatalf("replay=%+v err=%v", rep2, err)
	}
	changed := append([]Item(nil), items...)
	changed[2].Instructions = "different"
	if _, err := s.serviceImportWithReceipt(context.Background(), id, meta.AuthorityID, changed, AudienceEntry{Agent: "operator"}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("batch identity reused for changed data: %v", err)
	}
}

func TestReceiptBackedImportResumesLongPrefix(t *testing.T) {
	s := newTestStore(t)
	id := "90909090909090909090909090909090"
	items := make([]Item, 301)
	for i := range items {
		items[i] = Item{ID: fmt.Sprintf("long-prefix-%04d", i), Status: "open"}
	}
	meta, _, err := s.reserveImportReceipt(id, items, AudienceEntry{Agent: "first"})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 300; i++ {
		if _, err := s.applyImportReceiptItemAs(id, meta.InputSHA256, i, items[i], AudienceEntry{Agent: "first"}); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	started := time.Now()
	rep, err := s.serviceImportWithReceipt(ctx, id, meta.AuthorityID, items, AudienceEntry{Agent: "second"})
	elapsed := time.Since(started)
	if err != nil || rep.Inserted != len(items) {
		t.Fatalf("resume=%+v err=%v elapsed=%s", rep, err, elapsed)
	}
	page, err := s.ImportReceiptPage(id, 300, 1)
	if err != nil || page.Receipt.State != "complete" || len(page.Items) != 1 || page.Items[0].Agent != "second" {
		t.Fatalf("final page=%+v err=%v", page, err)
	}
	t.Logf("resumed one item after 300 committed items in %s", elapsed)
}

func TestImportAuthorityIdentityStableAndProtected(t *testing.T) {
	s := newTestStore(t)
	first, err := s.ImportAuthorityID()
	if err != nil {
		t.Fatal(err)
	}
	again, err := s.ImportAuthorityID()
	if err != nil || again != first {
		t.Fatalf("identity changed: %q %q err=%v", first, again, err)
	}
	if err := s.SetState(importAuthorityKey, "00000000000000000000000000000000"); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("authority overwrite=%v", err)
	}
}
