package router

import (
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/work"
)

// Only the run's own action restarts the stall clock: arriving items and tasks
// somebody else adds do not, so they cannot keep a stuck worker alive.
func TestStallClockIgnoresArrivals(t *testing.T) {
	const stall = 30 * time.Minute
	kills := 0
	stallTerminateFn = func(int, string, bool) error { kills++; return nil }
	defer func() { stallTerminateFn = terminateConsumer }()
	t0 := time.Unix(1_800_000_000, 0)

	// An item "n<k>" arrives every 10 minutes, on top of "a".
	arriving := func(at time.Duration) []work.Item {
		items := []work.Item{{ID: "a"}}
		for k := 1; k <= int(at/(10*time.Minute)); k++ {
			items = append(items, work.Item{ID: "n" + strconv.Itoa(k)})
		}
		return items
	}
	acked := func(at time.Duration) []work.Item {
		items := arriving(at)
		if at >= 25*time.Minute {
			items[0].AckedAt = "x"
		}
		return items
	}
	closed := func(at time.Duration) []work.Item {
		if at >= 25*time.Minute {
			return arriving(at)[1:]
		}
		return arriving(at)
	}
	quiet := func(time.Duration) []work.Item { return []work.Item{{ID: "a"}} }
	leased := func(time.Duration) TaskLoad { return TaskLoad{Leased: 1, Actionable: 1} }
	added := func(at time.Duration) TaskLoad {
		n := int(at / (10 * time.Minute))
		return TaskLoad{Dispatchable: n, Leased: 1, Actionable: 1 + n}
	}
	claimed := func(at time.Duration) TaskLoad {
		if at >= 25*time.Minute {
			return TaskLoad{Leased: 1, Actionable: 1}
		}
		return TaskLoad{Dispatchable: 1, Actionable: 1}
	}
	finished := func(at time.Duration) TaskLoad {
		if at >= 25*time.Minute {
			return TaskLoad{Leased: 1, Actionable: 1}
		}
		return TaskLoad{Leased: 1, Actionable: 2}
	}

	for _, c := range []struct {
		name     string
		items    func(time.Duration) []work.Item
		tl       func(time.Duration) TaskLoad
		renewing bool
		killedAt time.Duration
	}{
		{"arrivals, live renewals", arriving, leased, true, 2 * time.Hour},
		{"arrivals, no renewals", arriving, leased, false, 30 * time.Minute},
		{"tasks added, live renewals", quiet, added, true, 2 * time.Hour},
		{"tasks added, no renewals", quiet, added, false, 30 * time.Minute},
		{"arrivals plus acknowledge", acked, leased, false, 55 * time.Minute},
		{"arrivals plus close", closed, leased, false, 55 * time.Minute},
		{"task claimed", quiet, claimed, false, 55 * time.Minute},
		{"task finished", quiet, finished, false, 55 * time.Minute},
	} {
		now := t0
		renewed := func(time.Time) (time.Time, error) {
			if c.renewing {
				return now, nil
			}
			return time.Time{}, nil
		}
		kills = 0
		run := &consumerRun{pid: 4242, done: make(chan struct{})}
		var killed time.Duration
		for ; now.Sub(t0) <= 4*time.Hour; now = now.Add(time.Minute) {
			at := now.Sub(t0)
			if applyConsumerStall("t", run, c.items(at), c.tl(at), nil, 1, now, stall, renewed) != "" {
				killed = at
			}
		}
		if killed != c.killedAt || kills != 1 {
			t.Errorf("%s: killed at %s (%d kills), want once at %s", c.name, killed, kills, c.killedAt)
		}
	}

	// A first look never kills, and an unreadable queue is neither progress nor a kill.
	kills = 0
	run := &consumerRun{pid: 4242, done: make(chan struct{})}
	if applyConsumerStall("t", run, quiet(0), TaskLoad{}, nil, 1, t0.Add(10*time.Hour), stall, nil) != "" || kills != 0 {
		t.Fatal("first look at a fresh worker killed it")
	}
	since := run.progressAt
	if applyConsumerStall("t", run, nil, TaskLoad{}, errors.New("down"), 1, t0.Add(20*time.Hour), stall, nil) != "" ||
		kills != 0 || run.acted || !run.progressAt.Equal(since) {
		t.Fatal("an unreadable queue must change nothing here")
	}
}
