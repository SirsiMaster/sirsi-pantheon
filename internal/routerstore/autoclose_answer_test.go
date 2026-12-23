package routerstore

import (
	"errors"
	"testing"
)

// A real result replaces an auto-close note once; nothing else reopens a close.
func TestCloseItemReplacesOnlyAnAutoClose(t *testing.T) {
	s := newTestStore(t)
	mk := func(title, firstClose string) string {
		id, _, err := s.SendGuarded(SendReq{From: "a", To: "b", Title: title, Instructions: "x"})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.CloseItem(id, firstClose); err != nil {
			t.Fatal(err)
		}
		return id
	}
	result := func(id string) string {
		it, err := s.Get(id)
		if err != nil {
			t.Fatal(err)
		}
		return it.Result
	}
	note := autoClosedPrefix + "20261223-000000-x"

	auto := mk("auto", note)
	if err := s.CloseItem(auto, autoClosedPrefix+"other"); !errors.Is(err, ErrAlreadyClosed) || result(auto) != note {
		t.Fatalf("a second auto-close must not stack: %v %q", err, result(auto))
	}
	if err := s.CloseItem(auto, "real"); err != nil {
		t.Fatal(err)
	}
	if want := "real\n\nBefore this answer: " + note; result(auto) != want {
		t.Fatalf("result = %q, want %q", result(auto), want)
	}
	person := mk("person", "done by hand")
	for _, id := range []string{auto, person} {
		was := result(id)
		if err := s.CloseItem(id, "again"); !errors.Is(err, ErrAlreadyClosed) || result(id) != was {
			t.Fatalf("%s: want ErrAlreadyClosed and no change, got %v %q", id, err, result(id))
		}
	}
}
