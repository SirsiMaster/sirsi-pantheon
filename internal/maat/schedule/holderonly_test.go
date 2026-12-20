package schedule

import (
	"encoding/json"
	"testing"
	"time"
)

func TestForeignMutations(t *testing.T) {
	now := time.Date(2026, 12, 19, 22, 0, 0, 0, time.UTC)
	hb := now.Format(time.RFC3339)
	live := Reservation{ID: "a", Holder: "claude-inference", Status: StatusActive, HeartbeatAt: hb, LeaseTTLSec: 120}
	lapsed := Reservation{ID: "b", Holder: "claude-inference", Status: StatusActive, HeartbeatAt: now.Add(-time.Hour).Format(time.RFC3339), LeaseTTLSec: 120}
	doc := func(rows ...Reservation) string {
		b, _ := json.Marshal(map[string]any{"reservations": rows})
		return string(b)
	}
	with := func(r Reservation, f func(*Reservation)) Reservation { f(&r); return r }
	l := NewLedger(nil).WithClock(func() time.Time { return now })

	cases := []struct {
		name  string
		next  string
		agent string
		want  int
	}{
		{"foreign release refused", doc(with(live, func(r *Reservation) { r.Status = StatusReleased }), lapsed), "mercury", 1},
		{"foreign heartbeat refused", doc(with(live, func(r *Reservation) { r.HeartbeatAt = "later" }), lapsed), "mercury", 1},
		{"foreign drop refused", doc(lapsed), "mercury", 1},
		{"holder release allowed", doc(with(live, func(r *Reservation) { r.Status = StatusReleased }), lapsed), "claude-inference", 0},
		{"other agent without a reserver stamp refused", doc(with(live, func(r *Reservation) { r.Status = StatusReleased }), lapsed), "lane-x", 1}, // not the holder, no ReservedBy
		{"lapsed lease projected expired by anyone", doc(live, with(lapsed, func(r *Reservation) { r.Status = StatusExpired })), "mercury", 0},
		{"live lease cannot be 'expired' by a foreigner", doc(with(live, func(r *Reservation) { r.Status = StatusExpired }), lapsed), "mercury", 1},
		{"contamination mark by anyone", doc(with(live, func(r *Reservation) { r.InvalidatedBy = "mercury load" }), lapsed), "mercury", 0},
		{"contamination mark cannot smuggle a release", doc(with(live, func(r *Reservation) { r.InvalidatedBy = "x"; r.Cores = 9 }), lapsed), "mercury", 1},
		{"new row from anyone", doc(live, lapsed, Reservation{ID: "c", Holder: "mercury", Status: StatusActive}), "mercury", 0},
	}
	for _, c := range cases {
		ids, err := l.ForeignMutations(doc(live, lapsed), c.next, c.agent)
		if err != nil || len(ids) != c.want {
			t.Errorf("%s: ids=%v err=%v, want %d", c.name, ids, err, c.want)
		}
	}
	// A reserver stamped by the service counts as a holder.
	stamped := with(live, func(r *Reservation) { r.ReservedBy = "lane-x" })
	ids, _ := l.ForeignMutations(doc(stamped), doc(with(stamped, func(r *Reservation) { r.Status = StatusReleased })), "lane-x")
	if len(ids) != 0 {
		t.Errorf("reserver must be allowed: %v", ids)
	}
}
