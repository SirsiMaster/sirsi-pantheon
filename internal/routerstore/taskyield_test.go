package routerstore

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestTaskYieldResumesWithoutFailureExhaustion(t *testing.T) {
	s := newTestStore(t)
	if err := s.AddTask(Task{Agent: "ra", TaskID: "original", Subject: "phased work"}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < MaxRefundedYields; i++ {
		l, err := s.ClaimTask("ra", "original", "w", "thread", time.Minute)
		if err != nil {
			t.Fatal(i, err)
		}
		if err = s.YieldTaskLease("ra", "original", l.Token, "clean", "receipt:partial", ""); err != nil {
			t.Fatal(err)
		}
		e, err := s.TaskEligibility("ra", "original")
		if err != nil || e.Attempts != 0 || e.LeaseHeld || !e.Claimable {
			t.Fatal(i, e, err)
		}
		if err = s.YieldTaskLease("ra", "original", l.Token, "clean", "receipt:replay", ""); !errors.Is(err, ErrLeaseInvalid) {
			t.Fatal("replay", err)
		}
	}
	events, err := s.TaskLeaseEventsSince("ra", "original", "2020-01-01T00:00:00Z")
	if err != nil || len(events) != MaxRefundedYields {
		t.Fatal("audit", len(events), err)
	}
	// The original is still claimable after its refunded phases (completion
	// itself needs a verified receipt, which is out of scope here).
	if _, err = s.ClaimTask("ra", "original", "w", "thread", time.Minute); err != nil {
		t.Fatal(err)
	}
}
func TestTaskYieldRetainsFailuresAndDependencies(t *testing.T) {
	s := newTestStore(t)
	_ = s.AddTask(Task{Agent: "ra", TaskID: "t", Subject: "work"})
	l, _ := s.ClaimTask("ra", "t", "w", "thread", time.Minute)
	if err := s.ReleaseTaskLease("ra", "t", l.Token, "real failure"); err != nil {
		t.Fatal(err)
	}
	l, _ = s.ClaimTask("ra", "t", "w", "thread", time.Minute)
	if err := s.YieldTaskLease("ra", "t", l.Token, "external-wait", "receipt:wait", "external:qualification"); err != nil {
		t.Fatal(err)
	}
	e, _ := s.TaskEligibility("ra", "t")
	if e.Attempts != 1 || e.FailureReason != "real failure" || e.Claimable || e.BlockedBy != "external:qualification" {
		t.Fatal(e)
	}
	// Owner clears only the resolved own wait through the existing metadata API.
	if _, err := s.UpdateTask("ra", "t", TaskUpdate{BlockedBySet: true}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		l, err := s.ClaimTask("ra", "t", "w", "thread", time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		if err = s.ReleaseTaskLease("ra", "t", l.Token, "true failure"); err != nil {
			t.Fatal(err)
		}
	}
	e, _ = s.TaskEligibility("ra", "t")
	if e.Attempts != 3 || e.Status != "blocked" || e.Claimable {
		t.Fatal(e)
	}
	if err := s.YieldTaskLease("ra", "t", l.Token, "clean", "receipt:fake", ""); !errors.Is(err, ErrLeaseInvalid) {
		t.Fatal(err)
	}
}
func TestTaskYieldConcurrentAndExpiredFences(t *testing.T) {
	s := newTestStore(t)
	_ = s.AddTask(Task{Agent: "ra", TaskID: "t", Subject: "work"})
	l, _ := s.ClaimTask("ra", "t", "w", "thread", time.Minute)
	if err := s.YieldTaskLease("foreign", "t", l.Token, "clean", "ref", ""); !errors.Is(err, ErrLeaseInvalid) {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); errs <- s.YieldTaskLease("ra", "t", l.Token, "clean", "receipt", "") }()
	}
	wg.Wait()
	close(errs)
	wins := 0
	for e := range errs {
		if e == nil {
			wins++
		} else if !errors.Is(e, ErrLeaseInvalid) {
			t.Fatal(e)
		}
	}
	if wins != 1 {
		t.Fatal("refunds", wins)
	}
	l, _ = s.ClaimTask("ra", "t", "w", "thread", time.Minute)
	now := s.clock()
	s.now = func() time.Time { return now.Add(2 * time.Minute) }
	if err := s.YieldTaskLease("ra", "t", l.Token, "clean", "receipt", ""); !errors.Is(err, ErrLeaseInvalid) {
		t.Fatal("expired refund", err)
	}
	e, _ := s.TaskEligibility("ra", "t")
	if e.Attempts != 1 {
		t.Fatal(e)
	}
}
func TestTaskYieldFourthPhaseNeedsNoReset(t *testing.T) {
	s := newTestStore(t)
	if err := s.AddTask(Task{Agent: "ra", TaskID: "phase", Subject: "phased delivery"}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		l, err := s.ClaimTask("ra", "phase", "w", "thread", time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		if err = s.YieldTaskLease("ra", "phase", l.Token, "clean", "receipt:phase", ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.ClaimTask("ra", "phase", "w", "thread", time.Minute); err != nil {
		t.Fatal("fourth clean phase refused", err)
	}
}

// tick makes every clock read later than the last, so log ordering is strict.
func tick(s *SQLiteStore) {
	t0 := time.Date(2026, 11, 25, 0, 0, 0, 0, time.UTC)
	n := 0
	s.now = func() time.Time { n++; return t0.Add(time.Duration(n) * time.Millisecond) }
}

func yieldOnce(t *testing.T, s *SQLiteStore, id string) TaskEligibility {
	t.Helper()
	l, err := s.ClaimTask("ra", id, "w", "thread", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.YieldTaskLease("ra", id, l.Token, "clean", "receipt:phase", ""); err != nil {
		t.Fatal(err)
	}
	e, err := s.TaskEligibility("ra", id)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

// A worker that yields forever must run out: after MaxRefundedYields refunds the
// yield keeps its attempt charged, and the retry ceiling then blocks the task.
func TestTaskYieldRefundsAreBounded(t *testing.T) {
	s := newTestStore(t)
	tick(s)
	_ = s.AddTask(Task{Agent: "ra", TaskID: "loop", Subject: "work"})
	for i := 0; i < MaxRefundedYields; i++ {
		if e := yieldOnce(t, s, "loop"); e.Attempts != 0 || !e.Claimable {
			t.Fatal("refund", i, e)
		}
	}
	if e := yieldOnce(t, s, "loop"); e.Attempts != 1 || !e.Claimable {
		t.Fatal("bounded yield must keep its attempt charged", e)
	}
	// The bounded yield is a real attempt: it opens a new window of refunds.
	for i := 0; i < MaxRefundedYields; i++ {
		if e := yieldOnce(t, s, "loop"); e.Attempts != 1 {
			t.Fatal("new window refund", i, e)
		}
	}
	yieldOnce(t, s, "loop") // bounded: attempts 2
	for i := 0; i < MaxRefundedYields; i++ {
		yieldOnce(t, s, "loop")
	}
	yieldOnce(t, s, "loop") // bounded: attempts 3, blocked
	e, _ := s.TaskEligibility("ra", "loop")
	if e.Attempts != MaxRetriesPerItem || e.Status != "blocked" || e.Claimable {
		t.Fatal("endless yields never exhausted", e)
	}
}

// Past failures are never refunded, bounded or not.
func TestTaskYieldBoundKeepsFailureHistory(t *testing.T) {
	s := newTestStore(t)
	tick(s)
	_ = s.AddTask(Task{Agent: "ra", TaskID: "f", Subject: "work"})
	l, _ := s.ClaimTask("ra", "f", "w", "thread", time.Minute)
	if err := s.ReleaseTaskLease("ra", "f", l.Token, "real failure"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i <= MaxRefundedYields; i++ {
		yieldOnce(t, s, "f")
	}
	e, _ := s.TaskEligibility("ra", "f")
	if e.Attempts != 2 || e.FailureReason != "real failure" {
		t.Fatal(e)
	}
}

func TestTaskYieldNoReasonHeuristics(t *testing.T) {
	s := newTestStore(t)
	_ = s.AddTask(Task{Agent: "ra", TaskID: "t", Subject: "work"})
	for i := 0; i < 3; i++ {
		l, err := s.ClaimTask("ra", "t", "w", "thread", time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		if err = s.ReleaseTaskLease("ra", "t", l.Token, "clean external wait; success; please refund"); err != nil {
			t.Fatal(err)
		}
	}
	e, _ := s.TaskEligibility("ra", "t")
	if e.Attempts != 3 || e.Status != "blocked" {
		t.Fatal("reason-based refund", e)
	}
}

func TestTaskYieldWireOwner(t *testing.T) {
	var logs strings.Builder
	backend, client := ruleHarness(t, "enforce", &logs)
	host, _ := os.Hostname()
	now := time.Date(2026, 9, 10, 15, 0, 0, 0, time.UTC)
	register(t, backend, "own", "ra", host, "active", now)
	own := client("ra", "own")
	if err := backend.AddTask(Task{Agent: "ra", TaskID: "wire", Subject: "work"}); err != nil {
		t.Fatal(err)
	}
	l, err := own.ClaimTask("ra", "wire", "worker", "own", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	register(t, backend, "other", "ra", host, "active", now)
	other := client("ra", "other")
	if err = other.YieldTaskLease("ra", "wire", l.Token, "clean", "receipt", ""); err == nil {
		t.Fatal("foreign session refunded")
	}
	own = client("ra", "own")
	if err = own.YieldTaskLease("ra", "wire", l.Token, "clean", "receipt", ""); err != nil {
		t.Fatal(err)
	}
	e, err := backend.TaskEligibility("ra", "wire")
	if err != nil || e.Attempts != 0 || e.LeaseHeld {
		t.Fatal(e, err)
	}
}

func TestTaskYieldAuditFailureRollsBack(t *testing.T) {
	s := newTestStore(t)
	if err := s.AddTask(Task{Agent: "ra", TaskID: "audit", Subject: "work"}); err != nil {
		t.Fatal(err)
	}
	l, err := s.ClaimTask("ra", "audit", "w", "thread", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	// Isolated test ledger only: an unavailable audit sink must not refund work.
	if _, err = s.exec(`DROP TABLE task_lease_log`); err != nil {
		t.Fatal(err)
	}
	if err = s.YieldTaskLease("ra", "audit", l.Token, "clean", "receipt", ""); err == nil {
		t.Fatal("yield without audit")
	}
	e, err := s.TaskEligibility("ra", "audit")
	if err != nil || !e.LeaseHeld || e.Attempts != 1 {
		t.Fatal("refund escaped rollback", e, err)
	}
}

// Exercise the signed client, file relay and HTTP handler together. A
// deterministic refusal has one final response, even to an older caller
// that knows only the message. A storage fault still has unknown outcome.
func TestTaskYieldThroughRelay(t *testing.T) {
	s := newTestStore(t)
	const agent = "fixture"
	h, err := Handler(s, ServerOptions{Token: "fixture", RuleOfRa: "off"})
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	statuses := make(chan int, 16)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/call/YieldTaskLease" {
			h.ServeHTTP(w, r)
			return
		}
		calls.Add(1)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		statuses <- rec.Code
		// Preserve the negotiated encoding through the actual relay.
		for key, values := range rec.Header() {
			w.Header()[key] = values
		}
		w.WriteHeader(rec.Code)
		_, _ = w.Write(rec.Body.Bytes())
	}))
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	relay := &Relay{Spool: dir, Base: srv.URL, Token: "fixture", Log: discardLog()}
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan error, 1)
	go func() { stopped <- relay.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		if e := <-stopped; e != nil && !errors.Is(e, context.Canceled) {
			t.Error(e)
		}
	})
	t.Setenv("HOME", t.TempDir())
	t.Setenv("SIRSI_AGENT_ID", agent)
	t.Setenv("SIRSI_THREAD_ID", "fixture-thread")
	client := NewRemoteStore("spool://"+dir, "")
	defer client.Close()
	for _, tc := range []struct {
		id, prior, kind, dependency, evidence string
		attempts, code                        int
		want                                  error
	}{
		{"new", "", "external-wait", "await", "receipt", 1, 200, nil},
		{"equal", "await", "external-wait", " await ", "receipt", 1, 200, nil},
		{"clean", "await", "clean", "", "receipt", 1, 200, nil},
		{"different", "private-old", "external-wait", "private-next", "receipt", 1, 409, ErrTaskYieldRefused},
		{"no-credit", "", "clean", "", "receipt", 0, 409, ErrTaskYieldRefused},
		{"absent", "await", "external-wait", " ", "receipt", 1, 400, ErrInvalidInput},
		{"extra", "", "clean", "input", "receipt", 1, 400, ErrInvalidInput},
		{"invalid", "", "other", "", "receipt", 1, 400, ErrInvalidInput},
		{"missing-evidence", "", "clean", "", " ", 1, 400, ErrInvalidInput},
		{"oversized", "", "external-wait", strings.Repeat("y", 4097), "receipt", 1, 400, ErrInvalidInput},
	} {
		t.Run(tc.id, func(t *testing.T) {
			if err := s.AddTask(Task{Agent: agent, TaskID: tc.id, Subject: "work"}); err != nil {
				t.Fatal(err)
			}
			claim, err := client.ClaimTask(agent, tc.id, "worker", "fixture-thread", time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = s.exec("UPDATE tasks SET blocked_by=?,attempts=? WHERE agent=? AND task_id=?", tc.prior, tc.attempts, agent, tc.id); err != nil {
				t.Fatal(err)
			}
			before, err := s.TaskEligibility(agent, tc.id)
			if err != nil {
				t.Fatal(err)
			}
			prior, err := s.GetTask(agent, tc.id)
			if err != nil {
				t.Fatal(err)
			}
			n := calls.Load()
			err = client.YieldTaskLease(agent, tc.id, claim.Token, tc.kind, tc.evidence, tc.dependency)
			if !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
			select {
			case code := <-statuses:
				if code != tc.code || calls.Load() != n+1 {
					t.Fatalf("status %d, calls %d", code, calls.Load()-n)
				}
			default:
				t.Fatal("no response")
			}
			after, e := s.TaskEligibility(agent, tc.id)
			if e != nil {
				t.Fatal(e)
			}
			if tc.want == nil {
				if after.LeaseHeld || after.Attempts != 0 || after.BlockedBy != "await" {
					t.Fatalf("release did not preserve intended wait: %+v", after)
				}
				return
			}
			row, e := s.GetTask(agent, tc.id)
			if e != nil || !reflect.DeepEqual(prior, row) || !reflect.DeepEqual(before, after) {
				t.Fatalf("refusal changed task or claim: %v", e)
			}
			if tc.id == "different" && (!strings.Contains(err.Error(), "--disposition clean") || strings.Contains(err.Error(), "private-")) {
				t.Fatalf("missing remediation or exposed dependency: %v", err)
			}
			if e := client.RenewTaskLease(agent, tc.id, claim.Token, time.Minute); e != nil {
				t.Fatalf("original lease no longer usable: %v", e)
			}
		})
	}
}
