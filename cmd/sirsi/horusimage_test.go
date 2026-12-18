package main

import (
	"os"
	"testing"
	"time"
)

func runLoop(t *testing.T, duty func() error, replaced func() bool, wantReturn bool) {
	t.Helper()
	ticks := make(chan time.Time, 1)
	ticks <- time.Now() // a pending tick would keep a non-yielding loop running
	done := make(chan struct{})
	finished := make(chan error, 1)
	go func() {
		finished <- superviseLoop(done, func() error { return nil }, make(chan os.Signal), ticks, duty, replaced)
	}()
	select {
	case err := <-finished:
		if !wantReturn || err != nil {
			t.Fatalf("returned=%v err=%v, wantReturn=%v", true, err, wantReturn)
		}
	case <-time.After(300 * time.Millisecond):
		if wantReturn {
			t.Fatal("supervise did not return after replacement")
		}
	}
	close(done)
}

func TestSuperviseYieldsWhenImageReplaced(t *testing.T) {
	duties := 0
	runLoop(t, func() error { duties++; return nil }, func() bool { return true }, true)
	if duties != 1 {
		t.Fatalf("duties = %d, want exactly 1 before yield", duties)
	}
}

func TestSuperviseKeepsRunningWhenNotReplaced(t *testing.T) {
	runLoop(t, func() error { return nil }, func() bool { return false }, false)
}

func TestSuperviseFinishesDutyBeforeYield(t *testing.T) {
	var replacedNow, completed bool
	duty := func() error {
		replacedNow = true // replacement lands mid-duty
		time.Sleep(20 * time.Millisecond)
		completed = true
		return nil
	}
	check := func() bool {
		if replacedNow && !completed {
			t.Error("image checked/yielded before the duty completed")
		}
		return replacedNow
	}
	runLoop(t, duty, check, true)
	if !completed {
		t.Fatal("duty did not complete")
	}
}
