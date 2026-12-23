package main

import (
	"errors"
	"os"
	"testing"
	"time"
)

// runStop drives serveUntilStop with one tick, then a signal, and reports
// whether the tick alone ended it.
func runStop(t *testing.T, busy, replaced func() bool) (byTick bool) {
	t.Helper()
	sig := make(chan os.Signal)
	ticks := make(chan time.Time)
	done := make(chan struct{})
	cleaned := 0
	go func() {
		serveUntilStop(sig, ticks, busy, replaced, func() { cleaned++ })
		close(done)
	}()
	ticks <- time.Now()
	select {
	case <-done:
		byTick = true
	case <-time.After(100 * time.Millisecond):
		sig <- os.Interrupt
		<-done
	}
	if cleaned != 1 {
		t.Fatalf("cleanup ran %d times", cleaned)
	}
	return byTick
}

func TestSelfRestart(t *testing.T) {
	no := func() bool { return false }
	yes := func() bool { return true }
	watch := func(replaced bool, err error) func() (func() bool, error) {
		return func() (func() bool, error) {
			if err != nil {
				return nil, err
			}
			return func() bool { return replaced }, nil
		}
	}
	for _, tc := range []struct {
		name          string
		launchd, busy bool
		replaced      bool
		err           error
		want          bool
	}{
		{name: "replaced under launchd leaves", launchd: true, replaced: true, want: true},
		{name: "replaced in a terminal stays", replaced: true},
		{name: "not replaced stays", launchd: true},
		{name: "unidentified image stays", launchd: true, replaced: true, err: errors.New("fixture")},
		{name: "running action holds the restart", launchd: true, replaced: true, busy: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			busy := no
			if tc.busy {
				busy = yes
			}
			if got := runStop(t, busy, selfReplacedCheck(tc.launchd, watch(tc.replaced, tc.err))); got != tc.want {
				t.Fatalf("left on the tick = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestStartedByLaunchd(t *testing.T) {
	for _, tc := range []struct {
		ppid    int
		service string
		want    bool
	}{
		{1, "ai.sirsi.router.surface", true},
		{1, "ai.sirsi.hapi", true},
		{1, "0", false},                                  // left running by a shell
		{1, "application.com.apple.Terminal.1.2", false}, // opened as an app
		{1, "", false},
		{4242, "ai.sirsi.hapi", false}, // started from another program
	} {
		if got := startedByLaunchd(tc.ppid, tc.service); got != tc.want {
			t.Errorf("startedByLaunchd(%d, %q) = %v", tc.ppid, tc.service, got)
		}
	}
}

func TestRestartDueWaitsWhileHolding(t *testing.T) {
	now := time.Unix(0, 0)
	holding, asked := true, 0
	due := restartDue(func() bool { return holding }, func() bool { asked++; return true }, func() time.Time { return now })
	now = now.Add(time.Hour)
	if due() || asked != 0 {
		t.Fatal("must not leave while a process is paused")
	}
	holding = false
	if !due() {
		t.Fatal("must leave once nothing is paused")
	}
	now = now.Add(selfRestartEvery / 2)
	if due() || asked != 1 {
		t.Fatal("must check at most once per interval")
	}
}
