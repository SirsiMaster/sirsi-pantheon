package router

import (
	"fmt"
	"strings"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/dispatch"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routercfg"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
)

// laneLedgerWindow is how far back the yield count looks. Both samples of one run
// use the SAME floor, so only the difference matters and clock skew is immaterial.
const laneLedgerWindow = 24 * time.Hour

// laneLedger is one sample of the lane's OWN ledger, taken from the same store the
// wake loop already reads: each task's status and result ref, and how many
// refunded yields (with evidence) the task-lease audit log holds for the lane.
type laneLedger struct {
	since  time.Time
	tasks  map[string]routerstore.Task
	yields int
}

// readLaneLedger samples the lane's ledger. Legacy (non-store) mode has no durable
// ledger and yields an empty sample, so such a lane credits nothing here.
// A non-nil error means the sample is UNKNOWN: it is neither progress nor no-progress.
func readLaneLedger(routerRoot, agent string, since time.Time) (*laneLedger, error) {
	l := &laneLedger{since: since, tasks: map[string]routerstore.Task{}}
	if !routercfg.StoreWake() {
		return l, nil
	}
	f, err := dispatch.OpenRoot(routerRoot)
	if err != nil {
		return nil, fmt.Errorf("router: lane ledger: %w", err)
	}
	defer func() { _ = f.Close() }()
	return readLaneLedgerFromStore(f.Store(), agent, since)
}

func readLaneLedgerFromStore(store routerstore.Store, agent string, since time.Time) (*laneLedger, error) {
	l := &laneLedger{since: since, tasks: map[string]routerstore.Task{}}
	tasks, err := store.ListTasks(agent)
	if err != nil {
		return nil, fmt.Errorf("router: lane ledger tasks for %s: %w", agent, err)
	}
	events, err := store.TaskLeaseEventsSince(agent, "", since.UTC().Format(time.RFC3339))
	if err != nil {
		return nil, fmt.Errorf("router: lane ledger yields for %s: %w", agent, err)
	}
	for _, t := range tasks {
		l.tasks[t.TaskID] = t
	}
	for _, e := range events {
		if e.Agent == agent && e.Verdict == "yielded" && strings.HasPrefix(e.Op, "yield:") {
			l.yields++
		}
	}
	return l, nil
}

// ledgerWorkDone reports whether the lane's own worker durably finished work between
// two samples that the lease count alone cannot show (claim then complete leaves it
// back at the baseline):
//   - a task open at the baseline is now done under a receipt the worker supplied
//     (an "owner:" receipt is the owner's sign-off, not this run's work); or
//   - a refunded yield with evidence was logged. Only the lease holder can yield.
//
// It deliberately ignores everything a useless worker can produce: a claim whose
// lease expired or was released, an attempt-counter change, renewals, and a
// canceled or withdrawn task. A nil sample is unknown and never credits.
func ledgerWorkDone(base, cur *laneLedger) bool {
	if base == nil || cur == nil {
		return false
	}
	if cur.yields > base.yields {
		return true
	}
	for id, was := range base.tasks {
		if routerstore.IsTerminalTaskStatus(was.Status) {
			continue
		}
		now, ok := cur.tasks[id]
		if ok && now.Status == "done" && now.ResultRef != "" && !strings.HasPrefix(now.ResultRef, "owner:") {
			return true
		}
	}
	return false
}
