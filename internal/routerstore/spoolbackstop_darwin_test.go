//go:build darwin

package routerstore

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The full pass is only a backstop once every lane dir and req/ is registered
// with the waker: 1 s then, 150 ms otherwise.

func backstopLanes(t *testing.T, spool string, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		mkWakeLane(t, spool, "lane-"+string(rune('a'+i)))
	}
}

func scansIn(rl *Relay, d time.Duration) int {
	before := rl.scans.Load()
	time.Sleep(d)
	return int(rl.scans.Load() - before)
}

func TestBackstopIdleFullPassAboutOncePerSecond(t *testing.T) {
	spool := t.TempDir()
	backstopLanes(t, spool, 6)
	rl, _ := startCountingRelay(t, spool, 0)
	time.Sleep(300 * time.Millisecond)
	n := scansIn(rl, 3*time.Second)
	t.Logf("idle full passes in 3s: %d (150 ms poll would be ~20)", n)
	if n < 2 || n > 5 {
		t.Fatalf("%d passes in 3s, want about 3", n)
	}
}

func TestBackstopWakeOffKeepsPoll(t *testing.T) {
	t.Setenv(spoolWakeEnv, "0")
	spool := t.TempDir()
	backstopLanes(t, spool, 3)
	rl, _ := startCountingRelay(t, spool, 0)
	time.Sleep(300 * time.Millisecond)
	n := scansIn(rl, 1500*time.Millisecond)
	t.Logf("wake off, passes in 1.5s: %d", n)
	if n < 8 || n > 13 {
		t.Fatalf("%d passes in 1.5s, want about 10 (one per 150 ms)", n)
	}
}

func TestBackstopFailedRegistrationKeepsPoll(t *testing.T) {
	testWakerAdd = func(key string) (bool, error) {
		if key == "lane-b/req" {
			return false, errors.New("injected: registration failed")
		}
		return true, nil
	}
	t.Cleanup(func() { testWakerAdd = nil }) // runs after the relay stops (LIFO)
	spool := t.TempDir()
	backstopLanes(t, spool, 3)
	rl, _ := startCountingRelay(t, spool, 0)
	time.Sleep(300 * time.Millisecond)
	if n := scansIn(rl, 1500*time.Millisecond); n < 8 {
		t.Fatalf("%d passes in 1.5s with one lane unregistered, want about 10", n)
	}
	res := publishWakeReq(t, spool, "lane-b", "1-1-f")
	if el := waitForFile(t, res, time.Second); el > 400*time.Millisecond {
		t.Fatalf("unregistered lane's request took %s, want about one 150 ms poll", el)
	}
}

func TestBackstopMissedEventStillForwardedWithinASecond(t *testing.T) {
	testWakerAdd = func(string) (bool, error) { return false, nil } // registered, never fires
	t.Cleanup(func() { testWakerAdd = nil })
	spool := t.TempDir()
	backstopLanes(t, spool, 3)
	rl, _ := startCountingRelay(t, spool, 0)
	time.Sleep(300 * time.Millisecond)
	if n := scansIn(rl, 2*time.Second); n > 4 {
		t.Fatalf("%d passes in 2s: the deaf waker should count as covered", n)
	}
	res := publishWakeReq(t, spool, "lane-a", "1-1-m")
	el := waitForFile(t, res, 2*time.Second)
	t.Logf("missed event served after %s", el)
	if el > 1300*time.Millisecond {
		t.Fatalf("missed event took %s, want at most about 1 s", el)
	}
}

func TestBackstopNewLaneAndLateReqPickedUpByEvent(t *testing.T) {
	spool := t.TempDir()
	backstopLanes(t, spool, 2)
	startCountingRelay(t, spool, 0)
	time.Sleep(300 * time.Millisecond)
	for i, mk := range []func(lane string){
		func(lane string) { mkWakeLane(t, spool, lane) },
		func(lane string) { // lane dir first, req/ later
			if err := os.Mkdir(filepath.Join(spool, lane), 0o700); err != nil {
				t.Fatal(err)
			}
			time.Sleep(100 * time.Millisecond)
			mkWakeLane(t, spool, lane)
		},
	} {
		lane := "late-" + string(rune('a'+i))
		time.Sleep(200 * time.Millisecond)
		mk(lane)
		time.Sleep(50 * time.Millisecond)
		res := publishWakeReq(t, spool, lane, "1-1-n")
		if el := waitForFile(t, res, 2*time.Second); el > 600*time.Millisecond {
			t.Fatalf("%s: picked up after %s, want event latency", lane, el)
		}
	}
}

// A request that a drain pause refused stays in req/ with no further event; the
// resume must be followed by a pass within one poll, as before the backstop.
func TestBackstopRequestHeldByDrainRetriedWithinPoll(t *testing.T) {
	spool := t.TempDir()
	backstopLanes(t, spool, 2)
	rl, _ := startCountingRelay(t, spool, 0)
	time.Sleep(300 * time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// Pause right after a full pass, so the next one is a whole backstop away.
	for n := rl.scans.Load(); rl.scans.Load() == n; {
		time.Sleep(time.Millisecond)
	}
	if err := rl.prepareDrain(ctx); err != nil {
		t.Fatal(err)
	}
	res := publishWakeReq(t, spool, "lane-a", "1-1-d")
	time.Sleep(100 * time.Millisecond)
	if _, err := os.Stat(res); err == nil {
		t.Fatal("request forwarded during the drain pause")
	}
	rl.resumeAfterDrain()
	if el := waitForFile(t, res, 2*time.Second); el > 450*time.Millisecond {
		t.Fatalf("held request retried %s after resume, want within about one 150 ms poll", el)
	}
}

func TestBackstopCancelLatency(t *testing.T) {
	rl := &Relay{Spool: t.TempDir(), Base: "http://127.0.0.1:1", Token: "t", now: time.Now,
		Log: slog.New(slog.NewTextHandler(&strings.Builder{}, nil))}
	backstopLanes(t, rl.Spool, 2)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = rl.Serve(ctx); close(done) }()
	time.Sleep(1300 * time.Millisecond) // past the first covered pass: the 1 s backstop is armed
	start := time.Now()
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("relay did not stop")
	}
	if el := time.Since(start); el > 300*time.Millisecond {
		t.Fatalf("cancel took %s, want about one 150 ms slice", el)
	}
}
