package router

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
)

// A renewed task lease holds off the stall kill, for a bounded time only.
func TestStallLeaseRenewal(t *testing.T) {
	stallTerminateFn = func(int, string, bool) error { return nil }
	defer func() { stallTerminateFn = terminateConsumer }()

	const stall = 30 * time.Minute
	t0 := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name       string
		renewUntil time.Duration // renews every 20m up to here; 0 = never
		readErr    error
		killedAt   time.Duration
	}{
		{"no renewal", 0, nil, 30 * time.Minute},
		{"renewing ends at the cap", 5 * time.Hour, nil, 2 * time.Hour},
		{"renewal stops", 40 * time.Minute, nil, 71 * time.Minute}, // 30m after the last renewal, plus a tick
		{"unreadable renewals", 5 * time.Hour, errors.New("down"), 30 * time.Minute},
	} {
		now := t0
		renewed := func(since time.Time) (time.Time, error) {
			age := min(now.Sub(t0), c.renewUntil).Truncate(20 * time.Minute)
			if at := t0.Add(age); age > 0 && !at.Before(since) {
				return at, c.readErr
			}
			return time.Time{}, c.readErr
		}
		run := &consumerRun{pid: 4242, done: make(chan struct{})}
		var killed time.Duration
		for ; killed == 0 && now.Sub(t0) <= 6*time.Hour; now = now.Add(time.Minute) {
			if applyConsumerStall("t", run, nil, TaskLoad{Leased: 1, Actionable: 1}, nil, 1, now, stall, renewed) != "" {
				killed = now.Sub(t0)
			}
		}
		if killed != c.killedAt {
			t.Errorf("%s: killed at %s, want %s", c.name, killed, c.killedAt)
		}
		if run.acted { // exit scoring must not see a renewal
			t.Errorf("%s: renewal counted as progress for exit scoring", c.name)
		}
	}
}

// Only a live lease of the lane's own, written inside the window, is a renewal.
func TestLeaseRenewalFromStore(t *testing.T) {
	s, err := routerstore.OpenPath(filepath.Join(t.TempDir(), "router.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	for _, agent := range []string{"mine", "other"} {
		if err := s.AddTask(routerstore.Task{Agent: agent, TaskID: "k-" + agent, Subject: "s", Status: "pending"}); err != nil {
			t.Fatal(err)
		}
	}
	got := func(since time.Time) time.Time {
		t.Helper()
		at, err := leaseRenewalFromStore(s, "mine", since)
		if err != nil {
			t.Fatal(err)
		}
		return at
	}
	start := time.Now().Add(-time.Minute)
	if _, err := s.ClaimTask("other", "k-other", "w", "thr", 30*time.Minute); err != nil {
		t.Fatal(err)
	}
	if at := got(start); !at.IsZero() {
		t.Fatalf("another lane's lease counted: %s", at)
	}
	lease, err := s.ClaimTask("mine", "k-mine", "w", "thr", 30*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RenewTaskLease("mine", lease.TaskID, lease.Token, 30*time.Minute); err != nil {
		t.Fatal(err)
	}
	if got(start).IsZero() {
		t.Fatal("own renewal not seen")
	}
	if at := got(time.Now().Add(time.Minute)); !at.IsZero() {
		t.Fatalf("renewal older than the window counted: %s", at)
	}
	if err := s.ReleaseTaskLease("mine", lease.TaskID, lease.Token, "done"); err != nil {
		t.Fatal(err)
	}
	if at := got(start); !at.IsZero() {
		t.Fatalf("released task counted: %s", at)
	}
}
