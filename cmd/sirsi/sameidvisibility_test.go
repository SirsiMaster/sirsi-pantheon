package main

import (
	"bytes"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/maat"
	"github.com/SirsiMaster/sirsi-pantheon/internal/maat/schedule"
	"github.com/SirsiMaster/sirsi-pantheon/internal/router"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
	"github.com/SirsiMaster/sirsi-pantheon/internal/work"
)

func fakeSameID(t *testing.T, ts []*router.Thread, self string, err error) {
	t.Helper()
	old := sameIDThreads
	t.Cleanup(func() { sameIDThreads = old })
	sameIDThreads = func(string) ([]*router.Thread, string, error) { return ts, self, err }
}

func pullOut(t *testing.T) string {
	t.Helper()
	var out, warn bytes.Buffer
	cmd := routerPullFixtureCommand(t, func(string) ([]work.Item, error) { return nil, nil }, &out, &warn)
	cmd.SetArgs([]string{"pull", "lane"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("pull exit changed: %v", err)
	}
	return out.String()
}

func TestRouterPullShowsOtherLiveThreadsOfSameAgent(t *testing.T) {
	fakeSameID(t, []*router.Thread{
		{ThreadID: "thr-aaaaaaaaaaaaaaaa", Workstream: "ws1", Host: "m1"},
		{ThreadID: "thr-bbbbbbbbbbbbbbbb", Host: "m5"},
		{ThreadID: "thr-self"},
	}, "thr-self", nil)
	got := pullOut(t)
	want := "Also live as lane: thr-aaaaaaaa (ws1, host m1), thr-bbbbbbbb (-, host m5)\n"
	if !strings.Contains(got, want) {
		t.Fatalf("missing line %q in %q", want, got)
	}
	if !strings.HasPrefix(got, "  No open items for lane.\n") {
		t.Fatalf("normal output changed: %q", got)
	}
}

func TestRouterPullSameIDLineAbsentWithoutSiblingsOrOnError(t *testing.T) {
	fakeSameID(t, []*router.Thread{{ThreadID: "thr-self"}}, "thr-self", nil)
	if got := pullOut(t); strings.Contains(got, "Also live") {
		t.Fatalf("line printed with no siblings: %q", got)
	}
	fakeSameID(t, []*router.Thread{{ThreadID: "thr-x"}}, "", errors.New("registry down"))
	if got := pullOut(t); got != "  No open items for lane.\n" {
		t.Fatalf("lookup error changed output: %q", got)
	}
}

func TestSameIDLineCapsAtFive(t *testing.T) {
	var ts []*router.Thread
	for _, id := range []string{"thr-1", "thr-2", "thr-3", "thr-4", "thr-5", "thr-6", "thr-7"} {
		ts = append(ts, &router.Thread{ThreadID: id})
	}
	got := sameIDLine("lane", ts, "")
	if !strings.HasSuffix(got, "thr-5 (-, host -), +2 more\n") || strings.Contains(got, "thr-6") {
		t.Fatalf("cap wrong: %q", got)
	}
}

func reserveOut(t *testing.T, ledger *schedule.Ledger, resource string) (string, error) {
	t.Helper()
	oldLedger, oldJournal := maatLedger, newMaatDecisionJournal
	oldHolder, oldWork, oldStart, oldJSON := resHolder, resWork, resStart, maatJSON
	t.Cleanup(func() {
		maatLedger, newMaatDecisionJournal = oldLedger, oldJournal
		resHolder, resWork, resStart, maatJSON = oldHolder, oldWork, oldStart, oldJSON
		maatReserveCmd.SetOut(nil)
	})
	maatLedger = func() (*schedule.Ledger, error) { return ledger, nil }
	newMaatDecisionJournal = func() (maat.DecisionJournal, error) { return &capturedDecisionJournal{}, nil }
	resHolder, resWork, maatJSON = "sid-holder", "work-"+resource, false
	resStart = time.Now().UTC().Format(time.RFC3339)
	var buf bytes.Buffer
	maatReserveCmd.SetOut(&buf)
	err := maatReserveCmd.RunE(maatReserveCmd, []string{resource})
	return buf.String(), err
}

func TestReservePrintsOtherActiveReservationsOfSameHolder(t *testing.T) {
	store, err := routerstore.OpenPath(filepath.Join(t.TempDir(), "fixture.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ledger := schedule.NewLedger(store)

	first, err := reserveOut(t, ledger, "rail-x")
	if err != nil || strings.Contains(first, "Also holding") {
		t.Fatalf("first reserve: err=%v out=%q", err, first)
	}
	got, err := reserveOut(t, ledger, "rail-y")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "Also holding as sid-holder: ") || !strings.Contains(got, "(rail-x, work-rail-x)") || strings.Contains(got, "(rail-y,") {
		t.Fatalf("line wrong: %q", got)
	}

	// A failing lookup prints nothing and leaves the exit code alone.
	old := maatHolderReservations
	t.Cleanup(func() { maatHolderReservations = old })
	maatHolderReservations = func(*schedule.Ledger, string) ([]schedule.Reservation, error) {
		return nil, errors.New("ledger down")
	}
	got, err = reserveOut(t, ledger, "rail-z")
	if err != nil || strings.Contains(got, "Also holding") {
		t.Fatalf("lookup error leaked: err=%v out=%q", err, got)
	}
}
