package routerstore

import "testing"

func TestWithoutLedgerWork(t *testing.T) {
	cases := []struct {
		name                 string
		r                    RunnableState
		onePass              bool
		wantClass            string
		wantRunnable         bool
		wantActionableLedger int
	}{
		{"ledger only, normal lane", RunnableState{ActionableLedgerTasks: 3, Runnable: true}, false, LaneIdleWithWork, true, 3},
		{"ledger only, one-pass lane", RunnableState{ActionableLedgerTasks: 3, Runnable: true}, true, LaneComplete, false, 0},
		{"inbox item, one-pass lane", RunnableState{OpenRouterItems: 1, ActionableLedgerTasks: 3, Runnable: true}, true, LaneIdleWithWork, true, 0},
		{"unmet requirement, one-pass lane", RunnableState{UnmetRequirements: 1, ActionableLedgerTasks: 3, Runnable: true}, true, LaneIdleWithWork, true, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			l := LaneOperationalState{Agent: "a", Runnable: tc.r, WakeRoutable: true}
			l.Classification = l.classify()
			if tc.onePass {
				l = l.WithoutLedgerWork()
			}
			if l.Classification != tc.wantClass || l.Runnable.Runnable != tc.wantRunnable || l.Runnable.ActionableLedgerTasks != tc.wantActionableLedger {
				t.Fatalf("got class=%s runnable=%v ledger=%d; want %s %v %d",
					l.Classification, l.Runnable.Runnable, l.Runnable.ActionableLedgerTasks, tc.wantClass, tc.wantRunnable, tc.wantActionableLedger)
			}
		})
	}
}
