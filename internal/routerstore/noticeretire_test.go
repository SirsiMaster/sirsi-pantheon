package routerstore

import (
	"testing"
	"time"
)

func TestRetireClearedNotices(t *testing.T) {
	s := openTestStore(t)
	now := time.Date(2026, 7, 2, 15, 4, 5, 0, time.UTC)
	s.now = func() time.Time { return now }

	file := func(source, class string) string {
		t.Helper()
		tx, err := s.beginImmediate()
		if err != nil {
			t.Fatal(err)
		}
		id, err := s.escalateTx(tx, s.clock(), source, class, "notice "+source, "body")
		if err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		return id
	}
	status := func(id string) string {
		t.Helper()
		it, err := s.Get(id)
		if err != nil {
			t.Fatal(err)
		}
		return it.Status
	}
	put := func(id, from, to, st string) {
		t.Helper()
		acSeed(t, s, id, from, to, "decision", st, "")
	}
	put("was-dead", "a", "b", "open")
	put("still-dead", "a", "b", StatusDeadLetter)
	put("hand-written", "ra", "owner", "open")
	put("routerstore-unkeyed", "routerstore", "owner", "open")
	for i := 0; i < RecipientHaltAt; i++ {
		put("backlog-"+time.Duration(i).String(), "a", "full", "open")
	}
	if _, err := s.exec(`INSERT INTO breakers(domain, failures, tripped_at) VALUES ('sender:ok', 0, ''), ('sender:bad', 5, ?);`, now.Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}

	cleared := map[string]string{
		"dead letter reopened": file("was-dead", "lease_expired"),
		"recipient drained":    file("saturated:empty", "recipient_saturated"),
		"breaker reset":        file("breaker:sender:ok", "breaker_tripped"),
	}
	kept := map[string]string{
		"still dead":          file("still-dead", "lease_expired"),
		"source item pruned":  file("gone", "lease_expired"),
		"still saturated":     file("saturated:full", "recipient_saturated"),
		"breaker still open":  file("breaker:sender:bad", "breaker_tripped"),
		"breaker unknown":     file("breaker:sender:none", "breaker_tripped"),
		"window not over yet": file("throttle:busy", "over_quota"),
		"hand-written":        "hand-written",
		"no notice key":       "routerstore-unkeyed",
	}

	if _, _, err := s.SendGuarded(SendReq{From: "x", To: "y", Title: "any send", Instructions: "z"}); err != nil {
		t.Fatal(err)
	}
	for name, id := range cleared {
		if got := status(id); got != "closed" {
			t.Errorf("%s: status %q, want closed", name, got)
		}
	}
	for name, id := range kept {
		if got := status(id); got != "open" {
			t.Errorf("%s: status %q, want open", name, got)
		}
	}

	now = now.Add(SendWindow)
	s.retireClearedNotices()
	if got := status(kept["window not over yet"]); got != "closed" {
		t.Errorf("throttle after the window: status %q, want closed", got)
	}

	// A condition that comes back reopens the same notice; a hand-closed one stays closed.
	id := cleared["recipient drained"]
	if again := file("saturated:empty", "recipient_saturated"); again != id || status(id) != "open" {
		t.Errorf("recurrence: id %q status %q, want %q open", again, status(again), id)
	}
	if err := s.CloseItem(id, "dismissed by the owner"); err != nil {
		t.Fatal(err)
	}
	file("saturated:empty", "recipient_saturated")
	if got := status(id); got != "closed" {
		t.Errorf("dismissed notice: status %q, want closed", got)
	}
}
