package main

import (
	"testing"
	"time"
)

// The resident loop ticks every 60s; the escalation pass (whole task ledger) must run on the first
// tick and then at most once per laneEscalationInterval.
func TestEscalationDueGatesTheResidentLoop(t *testing.T) {
	start := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	var last time.Time
	runs := 0
	for tick := 0; tick < 60; tick++ { // one hour of 60s ticks
		now := start.Add(time.Duration(tick) * time.Minute)
		if escalationDue(last, now) {
			last = now
			runs++
		}
	}
	if runs != 6 {
		t.Fatalf("escalation ran %d times in an hour of 60s ticks, want 6 (every 10 min)", runs)
	}
	if !escalationDue(time.Time{}, start) {
		t.Fatal("the first tick must run the escalation pass")
	}
}
