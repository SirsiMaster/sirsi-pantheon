package routerstore

import "testing"

// Two same-second sends with the same ID must not erase the first result.
// The clock and database are synthetic and isolated from the real router.
func TestLegacySendCollisionPreservesClosedItem(t *testing.T) {
	s := newTestStore(t)
	id, err := s.Send("sender", "recipient", "same title", "review", "first")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AckItem(id); err != nil {
		t.Fatal(err)
	}
	if err := s.CloseItem(id, "retained result"); err != nil {
		t.Fatal(err)
	}
	before, err := s.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	secondID, sendErr := s.Send("sender", "recipient", "same title", "review", "second")
	after, err := s.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	if after.Status != before.Status || after.Result != before.Result || after.AckedAt != before.AckedAt || after.Instructions != before.Instructions {
		t.Fatalf("same-ID send erased existing recipient state: before=(%q,%q,%q,%q), after=(%q,%q,%q,%q)", before.Status, before.Result, before.AckedAt, before.Instructions, after.Status, after.Result, after.AckedAt, after.Instructions)
	}
	if sendErr != nil || secondID == id {
		t.Fatalf("second send did not get its own id: id=%q err=%v", secondID, sendErr)
	}
	second, err := s.Get(secondID)
	if err != nil || second.Instructions != "second" {
		t.Fatalf("second send was not preserved: %+v err=%v", second, err)
	}
}
