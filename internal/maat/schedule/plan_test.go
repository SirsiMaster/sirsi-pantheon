package schedule

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/guard"
)

func TestShouldDefer_PressureGatesFirst_NoCoveringReservation(t *testing.T) {
	l := fixedLedger("2026-09-24T10:00:00Z")
	SetPressureFn(func() (guard.PressureLevel, string) { return guard.PressureCritical, "kernel-dispatch" })
	defer SetPressureFn(nil)

	defer_, cur, err := l.ShouldDefer("m1")
	if err != nil {
		t.Fatal(err)
	}
	if !defer_ {
		t.Fatal("Critical memory pressure must defer even with no covering reservation (2026-09-26 stall)")
	}
	if cur != nil {
		t.Fatalf("no reservation covers m1, want nil, got %+v", cur)
	}
}

func TestShouldDefer_NormalPressure_FallsBackToRegimeCheck(t *testing.T) {
	l := fixedLedger("2026-09-24T10:00:00Z")
	SetPressureFn(func() (guard.PressureLevel, string) { return guard.PressureNormal, "kernel-dispatch" })
	defer SetPressureFn(nil)

	if _, err := l.Reserve(mkReq("m1", "claude-io", "2026-09-24T09:00:00Z", "2026-09-24T11:00:00Z", RegimeQuiet), false); err != nil {
		t.Fatal(err)
	}
	defer_, cur, err := l.ShouldDefer("m1")
	if err != nil {
		t.Fatal(err)
	}
	if !defer_ || cur == nil || cur.Holder != "claude-io" {
		t.Fatalf("normal pressure must fall back to the existing regime check, got defer=%v cur=%+v", defer_, cur)
	}
}

func TestShouldDefer_NormalPressure_NoReservation_NoDefer(t *testing.T) {
	l := fixedLedger("2026-09-24T10:00:00Z")
	SetPressureFn(func() (guard.PressureLevel, string) { return guard.PressureNormal, "kernel-dispatch" })
	defer SetPressureFn(nil)

	defer_, cur, err := l.ShouldDefer("m1")
	if err != nil {
		t.Fatal(err)
	}
	if defer_ || cur != nil {
		t.Fatalf("free machine, normal pressure — want no defer, got defer=%v cur=%+v", defer_, cur)
	}
}

// A build booking must never hide a live quiet or loaded booking on the same
// machine, whatever order they were booked in or who holds them.
func TestShouldDefer_AnyLiveQuietOrLoadedBooking(t *testing.T) {
	SetPressureFn(func() (guard.PressureLevel, string) { return guard.PressureNormal, "fixture" })
	t.Cleanup(func() { SetPressureFn(nil) })

	const from, to = "2026-09-24T09:00:00Z", "2026-09-24T11:00:00Z"
	book := func(t *testing.T, l *Ledger, holder, start, end string, regime Regime) string {
		t.Helper()
		res, err := l.Reserve(mkReq("m5", holder, start, end, regime), false)
		if err != nil || res.Reservation == nil || res.Reservation.Status != StatusActive {
			t.Fatalf("booking %s %s: %+v %v", holder, regime, res, err)
		}
		return res.Reservation.ID
	}
	release := func(t *testing.T, l *Ledger, id string) {
		t.Helper()
		if _, err := l.Release(id); err != nil {
			t.Fatal(err)
		}
	}

	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, l *Ledger) (wantID string) // "" means do not defer
	}{
		{"build first then quiet", func(t *testing.T, l *Ledger) string {
			book(t, l, "ci", from, to, RegimeBuild)
			return book(t, l, "bench", from, to, RegimeQuiet)
		}},
		{"quiet first then build", func(t *testing.T, l *Ledger) string {
			id := book(t, l, "bench", from, to, RegimeQuiet)
			book(t, l, "ci", from, to, RegimeBuild)
			return id
		}},
		{"same holder, build older than quiet", func(t *testing.T, l *Ledger) string {
			// Booked beside another holder, so both rows carry the floor share
			// and neither outranks the other once that holder releases.
			other := book(t, l, "ci", from, to, RegimeBuild)
			book(t, l, "bench", from, to, RegimeBuild)
			id := book(t, l, "bench", from, to, RegimeQuiet)
			release(t, l, other)
			return id
		}},
		{"loaded", func(t *testing.T, l *Ledger) string {
			book(t, l, "ci", from, to, RegimeBuild)
			return book(t, l, "bench", from, to, RegimeLoaded)
		}},
		{"latest end wins", func(t *testing.T, l *Ledger) string {
			book(t, l, "a", from, to, RegimeQuiet)
			id := book(t, l, "b", from, "2026-09-24T12:00:00Z", RegimeQuiet)
			book(t, l, "c", from, "2026-09-24T11:30:00Z", RegimeLoaded)
			return id
		}},
		{"open end counts as latest", func(t *testing.T, l *Ledger) string {
			book(t, l, "a", from, to, RegimeQuiet)
			id := book(t, l, "b", from, "", RegimeQuiet)
			book(t, l, "c", from, "2026-09-25T12:00:00Z", RegimeLoaded)
			return id
		}},
		{"released quiet", func(t *testing.T, l *Ledger) string {
			book(t, l, "ci", from, to, RegimeBuild)
			release(t, l, book(t, l, "bench", from, to, RegimeQuiet))
			return ""
		}},
		{"ended quiet", func(t *testing.T, l *Ledger) string {
			book(t, l, "ci", from, to, RegimeBuild)
			book(t, l, "bench", from, "2026-09-24T09:59:00Z", RegimeQuiet)
			return ""
		}},
		{"expired lease on quiet", func(t *testing.T, l *Ledger) string {
			build := mkReq("m5", "ci", from, to, RegimeBuild)
			build.LeaseTTLSec = 3600
			if _, err := l.Reserve(build, false); err != nil {
				t.Fatal(err)
			}
			book(t, l, "bench", from, to, RegimeQuiet) // 120 s lease
			later := at("2026-09-24T10:05:00Z")
			l.WithClock(func() time.Time { return later })
			return ""
		}},
		{"only build", func(t *testing.T, l *Ledger) string {
			book(t, l, "ci", from, to, RegimeBuild)
			return ""
		}},
		{"future quiet", func(t *testing.T, l *Ledger) string {
			book(t, l, "ci", from, to, RegimeBuild)
			book(t, l, "bench", "2026-09-24T12:00:00Z", "2026-09-24T13:00:00Z", RegimeQuiet)
			return ""
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := fixedLedger("2026-09-24T10:00:00Z")
			want := tc.setup(t, l)
			got, cur, err := l.ShouldDefer("m5")
			if err != nil {
				t.Fatal(err)
			}
			if got != (want != "") {
				t.Fatalf("defer=%v, want %v (cur=%+v)", got, want != "", cur)
			}
			if want != "" && (cur == nil || cur.ID != want) {
				t.Fatalf("cur=%+v, want id %s", cur, want)
			}
		})
	}
}

// Memory pressure always defers, and still names a live quiet or loaded booking
// so a runner waits for it (a measurement can be what causes the pressure).
func TestShouldDefer_PressureStillNamesQuietBooking(t *testing.T) {
	SetPressureFn(func() (guard.PressureLevel, string) { return guard.PressureWarn, "fixture" })
	t.Cleanup(func() { SetPressureFn(nil) })

	for _, tc := range []struct {
		name    string
		regimes []Regime
		want    string // holder of the returned reservation, "" for nil
	}{
		{"quiet", []Regime{RegimeBuild, RegimeQuiet}, "h1"},
		{"loaded", []Regime{RegimeLoaded}, "h0"},
		{"build only", []Regime{RegimeBuild}, ""},
		{"no booking", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := fixedLedger("2026-09-24T10:00:00Z")
			for i, regime := range tc.regimes {
				if _, err := l.Reserve(mkReq("m5", fmt.Sprintf("h%d", i), "2026-09-24T09:00:00Z", "2026-09-24T11:00:00Z", regime), false); err != nil {
					t.Fatal(err)
				}
			}
			got, cur, err := l.ShouldDefer("m5")
			holder := ""
			if cur != nil {
				holder = cur.Holder
			}
			if err != nil || !got || holder != tc.want {
				t.Fatalf("defer=%v holder=%q err=%v, want defer=true holder=%q", got, holder, err, tc.want)
			}
		})
	}

	broken := newFakeStore()
	l := NewLedger(broken)
	if err := broken.SetState(stateKey, "not json"); err != nil {
		t.Fatal(err)
	}
	for name, l := range map[string]*Ledger{"ledger error": l, "nil store": NewLedger(nil)} {
		if got, cur, err := l.ShouldDefer("m5"); err != nil || !got || cur != nil {
			t.Fatalf("%s: defer=%v cur=%+v err=%v, want true, nil, nil", name, got, cur, err)
		}
	}
}

// A full-share build booked first must not hide the floor-share quiet booking
// beside it from conflict-check or from coverage.
func TestConflictAndCoverage_QuietBesideBuild(t *testing.T) {
	SetPressureFn(func() (guard.PressureLevel, string) { return guard.PressureNormal, "fixture" })
	t.Cleanup(func() { SetPressureFn(nil) })
	SetActivityProbe(func(string) ([]Actor, error) {
		return []Actor{
			{Kind: "bench", Detail: "stray"},
			{Kind: "build", Detail: "compile", Owner: "ci"}, // admitted co-tenant, never an intruder
		}, nil
	})
	t.Cleanup(func() { SetActivityProbe(probeProcesses) })

	for _, order := range [][]Regime{{RegimeBuild, RegimeQuiet}, {RegimeQuiet, RegimeBuild}} {
		l := fixedLedger("2026-09-24T10:00:00Z")
		ids := map[Regime]string{}
		for _, regime := range order {
			holder := map[Regime]string{RegimeBuild: "ci", RegimeQuiet: "bench"}[regime]
			res, err := l.Reserve(mkReq("m5", holder, "2026-09-24T09:00:00Z", "2026-09-24T11:00:00Z", regime), false)
			if err != nil {
				t.Fatal(err)
			}
			ids[regime] = res.Reservation.ID
		}
		rep, err := l.CheckConflicts("m5", "m5")
		if err != nil {
			t.Fatal(err)
		}
		if rep.Clean || rep.Reservation != ids[RegimeQuiet] || len(rep.Intruders) != 1 || rep.Intruders[0].Detail != "stray" {
			t.Errorf("%v: conflict-check = %+v", order, rep)
		}
		cov, err := l.Coverage("m5", 24)
		if err != nil {
			t.Fatal(err)
		}
		if cov.Current == nil || cov.Current.ID != ids[RegimeQuiet] {
			t.Errorf("%v: coverage current = %+v", order, cov.Current)
		}
	}
}

// A run wrapper's build row carries the exempt PID; the quiet row booked inside
// that run has none. The holder's own processes must not invalidate its
// measurement, and another holder's exempt PID must exempt nothing.
func TestCheckConflicts_ExemptPIDFromSameHoldersOtherRow(t *testing.T) {
	SetPressureFn(func() (guard.PressureLevel, string) { return guard.PressureNormal, "fixture" })
	t.Cleanup(func() { SetPressureFn(nil) })
	SetProcessAncestryFn(func() (map[int]int, error) {
		return map[int]int{200: 100, 600: 500, 100: 1, 500: 1, 999: 1}, nil
	})
	t.Cleanup(func() { SetProcessAncestryFn(nil) })
	SetActivityProbe(func(string) ([]Actor, error) {
		return []Actor{
			{Kind: "bench", Detail: "own", PID: 200},
			{Kind: "bench", Detail: "other", PID: 600},
			{Kind: "bench", Detail: "stray", PID: 999},
		}, nil
	})
	t.Cleanup(func() { SetActivityProbe(probeProcesses) })

	l := fixedLedger("2026-09-24T10:00:00Z")
	var ids []string
	for _, b := range []struct {
		holder string
		regime Regime
		pid    int
	}{{"other", RegimeBuild, 500}, {"bench", RegimeBuild, 100}, {"bench", RegimeQuiet, 0}} {
		req := mkReq("m5", b.holder, "2026-09-24T09:00:00Z", "2026-09-24T11:00:00Z", b.regime)
		req.ExemptPID = b.pid
		res, err := l.Reserve(req, false)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, res.Reservation.ID)
	}

	check := func(primary string) {
		t.Helper()
		rep, err := l.CheckConflicts("m5", "m5")
		if err != nil {
			t.Fatal(err)
		}
		var got []int
		for _, a := range rep.Intruders {
			got = append(got, a.PID)
		}
		if rep.Reservation != ids[2] || !slices.Equal(got, []int{600, 999}) {
			t.Errorf("%s primary: reservation %s intruders %v, want %s [600 999]", primary, rep.Reservation, got, ids[2])
		}
	}
	check("other holder's build")
	if _, err := l.Release(ids[0]); err != nil {
		t.Fatal(err)
	}
	check("own build")
}
