package schedule

import (
	"sort"
	"sync"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/guard"
)

// pressureFn is the injectable seam for this host's live memory pressure
// (A16/A21: mutex-guarded, mirrors router.SetLoadAvgFn). guard.CurrentPressure
// samples the CALLING host's own kernel, never a remote one — ShouldDefer is
// always called BY the machine it's checking (a runner asks "should I defer"
// about itself), so that is the correct scope; Reserve/Extend can run on a
// different machine than the resource they reserve and are deliberately left
// unwired here.
var (
	pressureMu sync.RWMutex
	pressureFn = guard.CurrentPressure
)

// SetPressureFn installs a test double for the memory-pressure reader.
// Passing nil restores the real guard.CurrentPressure default.
func SetPressureFn(fn func() (guard.PressureLevel, string)) {
	pressureMu.Lock()
	defer pressureMu.Unlock()
	if fn != nil {
		pressureFn = fn
		return
	}
	pressureFn = guard.CurrentPressure
}

func getPressureFn() func() (guard.PressureLevel, string) {
	pressureMu.RLock()
	defer pressureMu.RUnlock()
	return pressureFn
}

// Coverage is the per-resource usage read-model the dashboard consumes: the live
// holder, the queue, upcoming/active windows, utilization over the horizon, and
// conflicts caught in the last day. Computed on read from the ledger; stored
// nowhere.
type Coverage struct {
	Resource        string        `json:"resource"`
	HorizonHours    int           `json:"horizon_hours"`
	Now             string        `json:"now"`
	Current         *Reservation  `json:"current,omitempty"`    // live holder covering now
	Queued          []Reservation `json:"queued,omitempty"`     // waiting behind the current holder
	Upcoming        []Reservation `json:"upcoming,omitempty"`   // active reservations starting later
	ReservedMinutes int           `json:"reserved_minutes"`     // reserved time inside the horizon
	UtilizationPct  int           `json:"utilization_pct"`      // reserved / horizon
	ConflictsCaught int           `json:"conflicts_caught_24h"` // invalidated blocks in the last 24h
	FreeFrom        string        `json:"free_from,omitempty"`  // when the resource next becomes free
}

// Coverage builds the read-model for one resource over the next horizon hours.
func (l *Ledger) Coverage(resource string, horizonHours int) (Coverage, error) {
	if horizonHours <= 0 {
		horizonHours = 24
	}
	reservations, _, err := l.load()
	if err != nil {
		return Coverage{}, err
	}
	now := l.now()
	horizonEnd := now.Add(time.Duration(horizonHours) * time.Hour)
	cov := Coverage{Resource: resource, HorizonHours: horizonHours, Now: now.Format(time.RFC3339)}

	var live []Reservation
	var reservedIntervals [][2]time.Time
	for _, r := range reservations {
		if !sameResource(r.Resource, resource) {
			continue
		}
		if r.InvalidatedBy != "" {
			if end, err := time.Parse(time.RFC3339, r.EstEnd); err == nil && now.Sub(end) <= 24*time.Hour {
				cov.ConflictsCaught++
			}
		}
		if r.Status == StatusInvalidated {
			continue
		}
		if r.Status == StatusQueued {
			cov.Queued = append(cov.Queued, r)
			continue
		}
		if r.Status != StatusActive || r.leaseExpired(now) {
			continue
		}
		s, e := parseWindow(r)
		if !now.Before(s) && now.Before(e) {
			live = append(live, r)
		} else if s.After(now) {
			cov.Upcoming = append(cov.Upcoming, r)
		}
		// clip to horizon for utilization
		cs, ce := s, e
		if cs.Before(now) {
			cs = now
		}
		if ce.After(horizonEnd) {
			ce = horizonEnd
		}
		if ce.After(cs) {
			reservedIntervals = append(reservedIntervals, [2]time.Time{cs, ce})
		}
	}

	if hold := latestMeasurement(live); hold != nil {
		cov.Current = hold
	} else if len(live) != 0 {
		cur := primaryHolder(live)
		cov.Current = &cur
	}

	cov.ReservedMinutes = int(mergedMinutes(reservedIntervals))
	total := float64(horizonHours * 60)
	if total > 0 {
		cov.UtilizationPct = int(float64(cov.ReservedMinutes) / total * 100)
	}
	sort.Slice(cov.Upcoming, func(i, j int) bool { return cov.Upcoming[i].Start < cov.Upcoming[j].Start })
	sort.Slice(cov.Queued, func(i, j int) bool { return cov.Queued[i].Priority > cov.Queued[j].Priority })
	if cov.Current != nil {
		_, e := parseWindow(*cov.Current)
		cov.FreeFrom = e.Format(time.RFC3339)
	}
	return cov, nil
}

// mergedMinutes returns the total minutes covered by the union of intervals
// (overlaps counted once).
func mergedMinutes(intervals [][2]time.Time) int64 {
	if len(intervals) == 0 {
		return 0
	}
	sort.Slice(intervals, func(i, j int) bool { return intervals[i][0].Before(intervals[j][0]) })
	var total time.Duration
	curStart, curEnd := intervals[0][0], intervals[0][1]
	for _, iv := range intervals[1:] {
		if iv[0].After(curEnd) {
			total += curEnd.Sub(curStart)
			curStart, curEnd = iv[0], iv[1]
			continue
		}
		if iv[1].After(curEnd) {
			curEnd = iv[1]
		}
	}
	total += curEnd.Sub(curStart)
	return int64(total.Minutes())
}

// ShouldDefer reports whether a self-hosted CI runner (or any low-priority
// background job) on `machine` must defer right now, because ANY live quiet or
// loaded measurement reservation covers that machine, OR because this host's
// own live memory pressure is at Warn/Critical. Build-regime reservations do
// not force a deferral on the regime check (they are the runners themselves),
// and never hide a quiet or loaded one booked beside them, but pressure still
// applies regardless of regime. A runner calls this before starting a job (P3).
//
// Under pressure the answer is always defer, never an error: the ledger is read
// only to name a quiet or loaded booking, so that a runner keeps waiting for a
// measurement that is itself causing the pressure. An unreadable or missing
// ledger must not mask pressure (2026-09-26: the stall that motivated this had
// no covering reservation at all); the reservation is then nil, and a runner
// does not wait on pressure alone.
//
// The returned reservation is the quiet/loaded one ending last (an open end is
// latest), or, with no pressure and nothing forcing a deferral, the primary
// live holder.
func (l *Ledger) ShouldDefer(machine string) (bool, *Reservation, error) {
	if UnderPressure() {
		var hold *Reservation
		if l.store != nil {
			_, hold, _ = l.liveMeasurement(machine) // hold is nil on error
		}
		return true, hold, nil
	}
	live, hold, err := l.liveMeasurement(machine)
	if err != nil || len(live) == 0 {
		return false, nil, err
	}
	if hold != nil {
		return true, hold, nil
	}
	cur := primaryHolder(live)
	return false, &cur, nil
}

// UnderPressure reports whether this host's memory pressure is Warn or worse.
func UnderPressure() bool {
	level, _ := getPressureFn()()
	return level >= guard.PressureWarn
}

// liveMeasurement returns the live holders of machine and, among them, the
// quiet or loaded booking ending last (nil when there is none).
func (l *Ledger) liveMeasurement(machine string) (live []Reservation, hold *Reservation, err error) {
	live, err = l.LiveHolders(machine)
	if err != nil {
		return nil, nil, err
	}
	return live, latestMeasurement(live), nil
}

// latestMeasurement returns the quiet or loaded booking in live ending last, or nil.
func latestMeasurement(live []Reservation) (hold *Reservation) {
	for i, r := range live {
		if (r.Regime == RegimeQuiet || r.Regime == RegimeLoaded) && (hold == nil || endsLater(r, *hold)) {
			hold = &live[i]
		}
	}
	return hold
}

// endsLater reports whether a's stated end is after b's; no end counts as latest.
func endsLater(a, b Reservation) bool {
	ae, aerr := time.Parse(time.RFC3339, a.EstEnd)
	be, berr := time.Parse(time.RFC3339, b.EstEnd)
	if berr != nil {
		return false
	}
	return aerr != nil || ae.After(be)
}
