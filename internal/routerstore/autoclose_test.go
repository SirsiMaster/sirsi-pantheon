package routerstore

import (
	"fmt"
	"sort"
	"strings"
	"testing"
)

const acOpened = "2026-07-02T10:00:00Z" // before the fixed test clock (15:04:05Z)

func acSeed(t *testing.T, s *SQLiteStore, id, from, to, typ, status, opened string) {
	t.Helper()
	if opened == "" {
		opened = acOpened
	}
	if err := s.Put(Item{ID: id, From: from, To: to, Title: "t " + id, Type: typ, Status: status, Opened: opened, Instructions: "x"}); err != nil {
		t.Fatal(err)
	}
}

func acStatuses(t *testing.T, s *SQLiteStore, ids ...string) []string {
	t.Helper()
	var closed []string
	for _, id := range ids {
		it, err := s.Get(id)
		if err != nil {
			t.Fatal(err)
		}
		if it.Status == "closed" {
			closed = append(closed, id)
		}
	}
	sort.Strings(closed)
	return closed
}

const (
	acA = "20260701-195505-peer-x-topic"   // decision from peer to x
	acB = "20260630-195505-peer-x-older"   // same HHMMSS, other day
	acU = "20260701-120000-peer-x-plain"   // untyped work request
	acY = "20260701-130000-peer-y-other"   // addressed to someone else
	acO = "20260701-140000-peer-owner-ask" // addressed to the owner
)

func TestAutoCloseCitedItems(t *testing.T) {
	for _, tc := range []struct {
		name      string
		from, to  string
		title     string
		body      string
		idA       string // overrides the id of item A (its stamp drives weak citation)
		want      []string
		sender    string // overrides from for owner case
		extraSeed func(*testing.T, *SQLiteStore)
	}{
		{name: "strong full id closes regardless of recipient", to: "elsewhere", body: "see " + acA + " done", want: []string{acA}},
		{name: "strong full id in title closes", to: "elsewhere", title: "re " + acA, want: []string{acA}},
		{name: "YYYYMMDD-HHMMSS prefix closes regardless of recipient", to: "elsewhere", body: "Answering 20260701-195505.", want: []string{acA}},
		{name: "prefix does not drag in same HHMMSS on another day", to: "peer", body: "20260701-195505 handled", want: []string{acA}},
		{name: "weak stamp closes when replying to the item's sender", to: "peer", body: "Read 195505, 202808: ok", want: []string{acB, acA}},
		{name: "weak stamp to a different recipient does NOT close", to: "elsewhere", body: "Read 195505, 202808: ok", want: nil},
		{name: "stamp inside a longer digit run does not match", to: "peer", body: "ids 1955051 and 2195505 and 12345678", want: nil},
		{name: "weak stamp does not close an item stamped later than the message", to: "peer", body: "Read 195505", idA: "20260702-195505-peer-x-topic", want: []string{acB}},
		{name: "untyped work request is not closed", to: "peer", body: "done 20260701-120000 and 120000", want: nil},
		{name: "item addressed to someone else is not closed", to: "peer", body: "done " + acY + " 130000", want: nil},
		{name: "owner-addressed item is not closed even when sender is owner", sender: "owner", to: "peer", body: "re " + acO + " 140000", want: nil},
		{name: "no citation closes nothing", to: "peer", body: "hello", want: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestStore(t)
			ida := acA
			if tc.idA != "" {
				ida = tc.idA
			}
			acSeed(t, s, ida, "peer", "x", "decision", "open", "")
			acSeed(t, s, acB, "peer", "x", "review", "open", "")
			acSeed(t, s, acU, "peer", "x", "", "open", "")
			acSeed(t, s, acY, "peer", "y", "decision", "open", "")
			acSeed(t, s, acO, "peer", "owner", "decision", "open", "")
			from := "x"
			if tc.sender != "" {
				from = tc.sender
			}
			title := tc.title
			if title == "" {
				title = "reply"
			}
			id, deduped, err := s.SendGuarded(SendReq{From: from, To: tc.to, Title: title, Instructions: tc.body})
			if err != nil || deduped || id == "" {
				t.Fatalf("send = %q %v %v", id, deduped, err)
			}
			got := acStatuses(t, s, ida, acB, acU, acY, acO)
			if fmt.Sprint(got) != fmt.Sprint(tc.want) {
				t.Fatalf("closed = %v, want %v", got, tc.want)
			}
			for _, c := range got {
				it, _ := s.Get(c)
				if want := "auto-closed: answered by " + id; it.Result != want {
					t.Fatalf("result = %q, want %q", it.Result, want)
				}
			}
		})
	}
}

// The reply's own id stamp is 20260702-150405 (fixed clock); an item stamped in
// the same second must not be weak-closed (not strictly earlier).
func TestAutoCloseWeakSameSecondDoesNotClose(t *testing.T) {
	const same = "20260702-150405-peer-x-samesecond"
	s := newTestStore(t)
	acSeed(t, s, same, "peer", "x", "decision", "open", "")
	if _, _, err := s.SendGuarded(SendReq{From: "x", To: "peer", Title: "reply", Instructions: "Read 150405"}); err != nil {
		t.Fatal(err)
	}
	if got := acStatuses(t, s, same); len(got) != 0 {
		t.Fatalf("same-second item closed: %v", got)
	}
}

func TestAutoCloseWeakWindow72h(t *testing.T) {
	const (
		d1 = "20260701-195505-peer-x-oneday"
		d4 = "20260628-195505-peer-x-fourdays"
		d5 = "20260627-195505-peer-x-fivedays"
	)
	send := func(t *testing.T, s *SQLiteStore, body string) {
		t.Helper()
		if _, _, err := s.SendGuarded(SendReq{From: "x", To: "peer", Title: "reply", Instructions: body}); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("4-day-old item is NOT closed by a weak stamp", func(t *testing.T) {
		s := newTestStore(t)
		acSeed(t, s, d4, "peer", "x", "decision", "open", "2026-06-28T15:00:00Z")
		send(t, s, "Read 195505")
		if got := acStatuses(t, s, d4); len(got) != 0 {
			t.Fatalf("closed %v", got)
		}
	})
	t.Run("only the 1-day item closes when a 5-day item shares the stamp", func(t *testing.T) {
		s := newTestStore(t)
		acSeed(t, s, d1, "peer", "x", "decision", "open", "2026-07-01T15:00:00Z")
		acSeed(t, s, d5, "peer", "x", "decision", "open", "2026-06-27T15:00:00Z")
		send(t, s, "Read 195505")
		if got := acStatuses(t, s, d1, d5); len(got) != 1 || got[0] != d1 {
			t.Fatalf("closed %v, want only %s", got, d1)
		}
	})
	t.Run("strong citation of a 5-day item stays unbounded", func(t *testing.T) {
		s := newTestStore(t)
		acSeed(t, s, d5, "peer", "x", "decision", "open", "2026-06-27T15:00:00Z")
		send(t, s, "re "+d5)
		if got := acStatuses(t, s, d5); len(got) != 1 {
			t.Fatalf("strong citation did not close: %v", got)
		}
	})
}

func TestAutoCloseDedupedSendClosesNothing(t *testing.T) {
	s := newTestStore(t)
	acSeed(t, s, acA, "peer", "x", "decision", "open", "")
	req := SendReq{From: "x", To: "elsewhere", Title: "same title", Instructions: "first"}
	if _, d, err := s.SendGuarded(req); err != nil || d {
		t.Fatalf("first send: deduped=%v err=%v", d, err)
	}
	req.Instructions = "now citing " + acA
	if _, d, err := s.SendGuarded(req); err != nil || !d {
		t.Fatalf("second send want deduped, got deduped=%v err=%v", d, err)
	}
	if got := acStatuses(t, s, acA); len(got) != 0 {
		t.Fatalf("deduped send closed %v", got)
	}
}

func TestAutoCloseRefusedSendClosesNothing(t *testing.T) {
	tightenAdmission(t)
	s := newTestStore(t)
	seedOpen(t, s, "lane", 5)
	acSeed(t, s, acA, "peer", "x", "decision", "open", "")
	_, _, err := s.SendGuarded(SendReq{From: "x", To: "lane", Title: "reply", Instructions: "re " + acA})
	if err == nil || !strings.Contains(err.Error(), "saturated") {
		t.Fatalf("want saturated refusal, got %v", err)
	}
	if got := acStatuses(t, s, acA); len(got) != 0 {
		t.Fatalf("refused send closed %v", got)
	}
}

func TestAutoCloseCap(t *testing.T) {
	s := newTestStore(t)
	var ids []string
	var cites []string
	for i := 0; i < MaxAutoClosesPerSend+10; i++ {
		id := fmt.Sprintf("20260701-10%02d%02d-peer-x-n%d", i/60, i%60, i)
		acSeed(t, s, id, "peer", "x", "decision", "open", "")
		ids = append(ids, id)
		cites = append(cites, id[:15])
	}
	if _, _, err := s.SendGuarded(SendReq{From: "x", To: "peer", Title: "batch", Instructions: strings.Join(cites, " ")}); err != nil {
		t.Fatal(err)
	}
	if got := acStatuses(t, s, ids...); len(got) != MaxAutoClosesPerSend {
		t.Fatalf("closed %d, want cap %d", len(got), MaxAutoClosesPerSend)
	}
}

func TestAutoCloseFailureNeverFailsSend(t *testing.T) {
	s := newTestStore(t)
	acSeed(t, s, acA, "peer", "x", "decision", "open", "")
	if _, err := s.exec(`CREATE TRIGGER ac_boom BEFORE UPDATE ON items WHEN NEW.status = 'closed'
		BEGIN SELECT RAISE(ABORT, 'boom'); END;`); err != nil {
		t.Skipf("backend cannot install a SQLite trigger: %v", err)
	}
	var logged []string
	old := autoCloseLog
	autoCloseLog = func(f string, a ...any) { logged = append(logged, fmt.Sprintf(f, a...)) }
	t.Cleanup(func() { autoCloseLog = old })

	id, deduped, err := s.SendGuarded(SendReq{From: "x", To: "peer", Title: "reply", Instructions: "re " + acA})
	if err != nil || deduped || id == "" {
		t.Fatalf("send failed because auto-close failed: %q %v %v", id, deduped, err)
	}
	if _, gerr := s.Get(id); gerr != nil {
		t.Fatalf("sent item missing: %v", gerr)
	}
	if got := acStatuses(t, s, acA); len(got) != 0 {
		t.Fatalf("close should have failed, closed %v", got)
	}
	if len(logged) != 1 || !strings.Contains(logged[0], "boom") {
		t.Fatalf("failure not logged: %v", logged)
	}
}
