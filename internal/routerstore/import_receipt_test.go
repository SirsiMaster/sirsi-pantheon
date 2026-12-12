package routerstore

import (
	"errors"
	"sync"
	"testing"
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
		receipt importReceipt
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
