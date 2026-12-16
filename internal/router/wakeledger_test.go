package router

import (
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/dispatch"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routercfg"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
)

func ledgerOf(yields int, ts ...routerstore.Task) *laneLedger {
	l := &laneLedger{tasks: map[string]routerstore.Task{}, yields: yields}
	for _, t := range ts {
		l.tasks[t.TaskID] = t
	}
	return l
}

func tk(id, status, ref string) routerstore.Task {
	return routerstore.Task{TaskID: id, Status: status, ResultRef: ref}
}

// TestLedgerWorkDone pins what counts as ledger work between two samples. The lease
// count is back at its baseline in every "credit" row, which is the defect.
func TestLedgerWorkDone(t *testing.T) {
	cases := []struct {
		name      string
		base, cur *laneLedger
		want      bool
	}{
		{"claim then complete between samples", ledgerOf(0, tk("a", "pending", "")), ledgerOf(0, tk("a", "done", "pr:https://x/1")), true},
		{"claim then yield with evidence", ledgerOf(2), ledgerOf(3), true},
		{"claim then lease expired (still in-progress or pending)", ledgerOf(0, tk("a", "pending", "")), ledgerOf(0, tk("a", "pending", "")), false},
		{"claim then expired, left in-progress", ledgerOf(0, tk("a", "pending", "")), ledgerOf(0, tk("a", "in-progress", "")), false},
		{"claim then released, attempt counter only", ledgerOf(0, tk("a", "pending", "")), ledgerOf(0, tk("a", "pending", "")), false},
		{"owner sign-off is not the worker's work", ledgerOf(0, tk("a", "pending", "")), ledgerOf(0, tk("a", "done", "owner:cylton")), false},
		{"owner cancel / lane withdraw do not count", ledgerOf(0, tk("a", "pending", ""), tk("b", "pending", "")), ledgerOf(0, tk("a", "canceled", "owner:x"), tk("b", "withdrawn", "superseded:o/z")), false},
		{"already done before the run", ledgerOf(0, tk("a", "done", "pr:https://x/1")), ledgerOf(0, tk("a", "done", "pr:https://x/1")), false},
		{"done with no receipt is not credited", ledgerOf(0, tk("a", "pending", "")), ledgerOf(0, tk("a", "done", "")), false},
		{"unknown baseline is neither", nil, ledgerOf(0, tk("a", "done", "pr:https://x/1")), false},
		{"unknown exit sample is neither", ledgerOf(0, tk("a", "pending", "")), nil, false},
	}
	for _, c := range cases {
		if got := ledgerWorkDone(c.base, c.cur); got != c.want {
			t.Errorf("%s: ledgerWorkDone = %v, want %v", c.name, got, c.want)
		}
	}
}

// TestLaneLedgerFromRealStore drives the real store: a yield with evidence is credited,
// a claim that is released with nothing done is not, and another lane's yields are ignored.
func TestLaneLedgerFromRealStore(t *testing.T) {
	root := t.TempDir()
	t.Setenv(routercfg.StoreWakeEnv, "1")
	const agent = "ledger-agent"
	seedTask(t, root, agent, "t1", "self", "")
	since := time.Now().Add(-time.Hour)
	base, err := readLaneLedger(root, agent, since)
	if err != nil {
		t.Fatal(err)
	}

	f, err := dispatch.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	st := f.Store()

	lease, err := st.ClaimNextTask(agent, "w", "thr-test", time.Minute)
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	if err = st.ReleaseTaskLease(agent, "t1", lease.Token, "gave up"); err != nil {
		t.Fatal(err)
	}
	cur, err := readLaneLedger(root, agent, since)
	if err != nil {
		t.Fatal(err)
	}
	if ledgerWorkDone(base, cur) {
		t.Fatal("claim then release with nothing done must not count")
	}

	lease, err = st.ClaimNextTask(agent, "w", "thr-test", time.Minute)
	if err != nil {
		t.Fatalf("second claim: %v", err)
	}
	if err = st.YieldTaskLease(agent, "t1", lease.Token, "clean", "pr:https://example.invalid/1", ""); err != nil {
		t.Fatalf("yield: %v", err)
	}
	if cur, err = readLaneLedger(root, agent, since); err != nil {
		t.Fatal(err)
	}
	if !ledgerWorkDone(base, cur) {
		t.Fatalf("yield with evidence must count (base yields %d, now %d)", base.yields, cur.yields)
	}

	// Another lane's yield is not this lane's work.
	other, err := readLaneLedger(root, "someone-else", since)
	if err != nil || other.yields != 0 {
		t.Fatalf("other lane sample: %+v err=%v", other, err)
	}
}
