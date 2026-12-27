package main

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/maat/schedule"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
)

func runWhoIsOn(t *testing.T, ledger *schedule.Ledger, asJSON bool) string {
	t.Helper()
	oldLedger, oldJSON := maatLedger, maatJSON
	t.Cleanup(func() { maatLedger, maatJSON = oldLedger, oldJSON })
	maatLedger = func() (*schedule.Ledger, error) { return ledger, nil }
	maatJSON = asJSON
	var runErr error
	out := captureStdout(t, func() { runErr = maatWhoCmd.RunE(maatWhoCmd, []string{"box"}) })
	if runErr != nil {
		t.Fatal(runErr)
	}
	return out
}

// Two live shares and one expired one: both live holders are printed, the full
// one first, and --json keeps the primary holder's fields and adds the list.
func TestWhoIsOnListsEveryLiveHolder(t *testing.T) {
	store, err := routerstore.OpenPath(filepath.Join(t.TempDir(), "fixture.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	ledger := schedule.NewLedger(store)
	now := time.Now().UTC()
	for _, r := range []struct {
		holder     string
		start, end time.Duration
	}{
		{"gone", -3 * time.Hour, -2 * time.Hour},
		{"older", -2 * time.Minute, time.Hour},
		{"newer", -time.Minute, time.Hour},
	} {
		got, err := ledger.Reserve(schedule.Reservation{
			Resource: "box", Holder: r.holder, Work: "w", Regime: schedule.RegimeBuild, Cores: 1,
			Start: now.Add(r.start).Format(time.RFC3339), EstEnd: now.Add(r.end).Format(time.RFC3339),
		}, false)
		if err != nil || !got.Granted {
			t.Fatalf("reserve %s: %+v %v", r.holder, got, err)
		}
	}

	lines := strings.Split(strings.TrimSpace(runWhoIsOn(t, ledger, false)), "\n")
	// The first arrival holds the full share, the later one a floor share.
	if len(lines) != 2 || !strings.Contains(lines[0], ": older (") || !strings.Contains(lines[1], ": newer (") {
		t.Fatalf("want both live holders and not the expired one, got %q", lines)
	}
	var got struct {
		Holder  string                 `json:"holder"`
		Holders []schedule.Reservation `json:"holders"`
	}
	if err := json.Unmarshal([]byte(runWhoIsOn(t, ledger, true)), &got); err != nil {
		t.Fatal(err)
	}
	primary, err := ledger.WhoIsOn("box")
	if err != nil || got.Holder != primary.Holder || len(got.Holders) != 2 {
		t.Fatalf("json: %+v %v", got, err)
	}
}

// holderStub answers the two holder reads the way a router service does.
type holderStub struct {
	schedule.StateStore
	schedule.AtomicScheduler
	rows    []schedule.Reservation
	listErr error
}

func (s holderStub) MaatRead(kind, _ string) ([]schedule.Reservation, error) {
	if kind == "who-is-on" {
		return s.rows[:1], nil
	}
	return s.rows, s.listErr
}

func TestWhoIsOnOrderAndOlderService(t *testing.T) {
	rows := []schedule.Reservation{
		{Holder: "share", Share: schedule.ShareFloor, Start: "2026-01-01T12:00:00Z"},
		{Holder: "quiet", Regime: schedule.RegimeQuiet, Share: schedule.ShareFloor, Start: "2026-01-01T10:00:00Z"},
		{Holder: "full", Share: schedule.ShareFull, Start: "2026-01-01T11:00:00Z"},
		{Holder: "late", Share: schedule.ShareFloor, Start: "2026-01-01T09:00:00-05:00"},
	}
	out := runWhoIsOn(t, schedule.NewLedger(holderStub{rows: rows}), false)
	last := -1
	for _, holder := range []string{"full", "quiet", "late", "share"} { // late is 14:00Z
		at := strings.Index(out, ": "+holder+" (")
		if at <= last {
			t.Fatalf("want full, quiet, late, share: %q", out)
		}
		last = at
	}
	rows = []schedule.Reservation{{Holder: "only"}}
	out = runWhoIsOn(t, schedule.NewLedger(holderStub{rows: rows, listErr: errors.New("unknown read")}), false)
	if !strings.Contains(out, ": only (") || !strings.Contains(out, "others may be live") || strings.Contains(out, "no reservation") {
		t.Fatalf("older service: %q", out)
	}
}
