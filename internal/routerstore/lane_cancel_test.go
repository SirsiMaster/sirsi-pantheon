package routerstore

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestLaneCancelTask(t *testing.T) {
	s := openTestStore(t)
	for _, id := range []string{"plain", "noreason", "ws", "done", "withdrawn", "other", "keep"} {
		if err := s.AddTask(Task{Agent: "lane", TaskID: id, Subject: id}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.WithdrawTask("lane", "withdrawn", "lane/keep", "lane@m1", "dup"); err != nil {
		t.Fatal(err)
	}
	if err := s.CancelTask("lane", "other", "board:owner@sirsi.ai", "already canceled"); err != nil {
		t.Fatal(err)
	}
	if err := s.AddTask(Task{Agent: "peer", TaskID: "theirs", Subject: "theirs"}); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name, agent, id, reason string
		want                    error // nil = must succeed
	}{
		{"succeeds with reason", "lane", "plain", "not needed", nil},
		{"empty reason", "lane", "noreason", "", ErrReasonRequired},
		{"whitespace reason", "lane", "noreason", "  \t ", ErrReasonRequired},
		{"already canceled", "lane", "other", "again", ErrNotFound},
		{"already withdrawn", "lane", "withdrawn", "again", ErrNotFound},
		{"missing task", "lane", "nope", "x", ErrNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := s.LaneCancelTask(tc.agent, tc.id, tc.agent+"@m1", tc.reason)
			if tc.want == nil && err != nil || tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("got %v want %v", err, tc.want)
			}
		})
	}
	if got, _ := s.GetTask("lane", "noreason"); got.Status != "pending" {
		t.Fatalf("refused cancel changed status to %s", got.Status)
	}

	got, _ := s.GetTask("lane", "plain")
	var reason string
	if err := s.db.QueryRow(`SELECT failure_reason FROM tasks WHERE agent='lane' AND task_id='plain'`).Scan(&reason); err != nil {
		t.Fatal(err)
	}
	if got.Status != "canceled" || reason != "not needed" || got.ResultRef != "canceled:lane@m1" {
		t.Fatalf("canceled task = %s %q %q", got.Status, reason, got.ResultRef)
	}
	if n := len(got.Timeline); n == 0 || !strings.Contains(got.Timeline[n-1].Label, "not needed") || got.Timeline[n-1].Owner != "lane@m1" {
		t.Fatalf("no audit entry: %+v", got.Timeline)
	}
	if _, ok, _ := s.GetState(receiptKey("lane", "plain")); ok {
		t.Fatal("cancel recorded a completion receipt")
	}
	// Terminal: never claimable, never open, cannot be canceled or withdrawn again.
	if _, err := s.ClaimTask("lane", "plain", "worker", "thr", time.Minute); err == nil {
		t.Fatal("claimed a canceled task")
	}
	if err := s.WithdrawTask("lane", "plain", "lane/keep", "lane@m1", "x"); err == nil {
		t.Fatal("withdrew a canceled task")
	}
	var open int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM tasks WHERE agent='lane' AND task_id='plain' AND status NOT IN ('done','canceled','withdrawn')`).Scan(&open); err != nil || open != 0 {
		t.Fatalf("canceled task counted open: %d %v", open, err)
	}
}

func TestLaneCancelTaskLease(t *testing.T) {
	s := openTestStore(t)
	for _, id := range []string{"busy", "fenced"} {
		if err := s.AddTask(Task{Agent: "lane", TaskID: id, Subject: id}); err != nil {
			t.Fatal(err)
		}
	}
	lease, err := s.ClaimTask("lane", "busy", "worker-1", "thr-1", 20*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.LaneCancelTask("lane", "busy", "lane@m1", "x"); !errors.Is(err, ErrLeaseHeld) {
		t.Fatalf("unfenced cancel under live lease: %v", err)
	}
	if err := s.LaneCancelTaskLease("lane", "busy", "", "lane@m1", "x"); !errors.Is(err, ErrLeaseInvalid) {
		t.Fatalf("missing fence: %v", err)
	}
	if err := s.LaneCancelTaskLease("lane", "busy", "wrong", "lane@m1", "x"); !errors.Is(err, ErrLeaseInvalid) {
		t.Fatalf("wrong fence: %v", err)
	}
	if err := s.LaneCancelTaskLease("lane", "busy", lease.Token, "lane@m1", " "); !errors.Is(err, ErrReasonRequired) {
		t.Fatalf("empty reason: %v", err)
	}
	if err := s.LaneCancelTaskLease("lane", "busy", lease.Token, "lane@m1", "abandoned"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetTask("lane", "busy"); got.Status != "canceled" {
		t.Fatalf("status = %s", got.Status)
	}
}

// Over the wire a lane cancels only its own task, and the audit names its session.
func TestLaneCancelTaskOverTheWireIsOwnLaneOnly(t *testing.T) {
	f := newScopedFixture(t, []string{"cloud-a", "cloud-b"})
	for _, tk := range []Task{{Agent: "cloud-a", TaskID: "mine", Subject: "mine"}, {Agent: "cloud-a", TaskID: "leased", Subject: "leased"}, {Agent: "cloud-b", TaskID: "theirs", Subject: "theirs"}} {
		if err := f.backend.AddTask(tk); err != nil {
			t.Fatal(err)
		}
	}
	a := f.client("cloud-a")
	wantLaneScope(t, "another lane's task", a.LaneCancelTask("cloud-b", "theirs", "cloud-a", "mine now"))
	if err := a.LaneCancelTask("cloud-a", "mine", "board:forged@sirsi.ai", "not needed"); err != nil {
		t.Fatalf("own cancel refused: %v", err)
	}
	got, _ := f.backend.GetTask("cloud-a", "mine")
	if got.Status != "canceled" {
		t.Fatalf("mine = %s", got.Status)
	}
	if owner := got.Timeline[len(got.Timeline)-1].Owner; !strings.HasPrefix(owner, "cloud-a@") {
		t.Fatalf("audit actor %q is not the authenticated session", owner)
	}
	if theirs, _ := f.backend.GetTask("cloud-b", "theirs"); theirs.Status != "pending" {
		t.Fatalf("theirs = %s", theirs.Status)
	}
	if err := a.LaneCancelTask("cloud-a", "leased", "cloud-a", ""); err == nil {
		t.Fatal("empty reason accepted over the wire")
	}
}
