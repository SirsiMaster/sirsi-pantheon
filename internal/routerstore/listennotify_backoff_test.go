package routerstore

import (
	"context"
	"sync"
	"testing"
	"time"
)

// fakeWait scripts Wait answers and records when each call happened.
type fakeWait struct {
	mu    sync.Mutex
	calls []time.Time
	woke  func(n int) bool // n = 0-based call index
}

func (f *fakeWait) wait(_ context.Context, _ string, _ time.Duration) (bool, *LanePinAttestation, error) {
	f.mu.Lock()
	n := len(f.calls)
	f.calls = append(f.calls, time.Now())
	f.mu.Unlock()
	return f.woke(n), &LanePinAttestation{Enforced: true, Verdict: string(LanePinMatch)}, nil
}

func (f *fakeWait) times() []time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]time.Time(nil), f.calls...)
}

func shrinkBackoff(t *testing.T, base, limit time.Duration) {
	t.Helper()
	ob, oc := notifyWokeBackoffBase, notifyWokeBackoffCap
	notifyWokeBackoffBase, notifyWokeBackoffCap = base, limit
	t.Cleanup(func() { notifyWokeBackoffBase, notifyWokeBackoffCap = ob, oc })
}

func startLoop(t *testing.T, f *fakeWait, onWait func(*LanePinAttestation, error)) (<-chan struct{}, context.CancelFunc, <-chan struct{}) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	ch, err := listenNotifyLoop(ctx, "agent", onWait, f.wait)
	if err != nil {
		t.Fatal(err)
	}
	closed := make(chan struct{})
	go func() {
		for range ch {
		}
		close(closed)
	}()
	return ch, cancel, closed
}

// A server that always answers "woke" must not be hammered: Waits are spaced by
// 1x, 2x, 4x... of the base, capped, and the first pulse is delivered at once.
func TestListenNotifyAttestedBacksOffOnConsecutiveWakes(t *testing.T) {
	shrinkBackoff(t, 40*time.Millisecond, 160*time.Millisecond)
	f := &fakeWait{woke: func(int) bool { return true }}
	ctx, cancel := context.WithCancel(context.Background())
	out, err := listenNotifyLoop(ctx, "agent", nil, f.wait)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	select {
	case <-out:
		if d := time.Since(start); d > 30*time.Millisecond {
			t.Fatalf("first pulse took %s, want immediate", d)
		}
	case <-time.After(time.Second):
		t.Fatal("no pulse")
	}
	time.Sleep(700 * time.Millisecond)
	cancel()
	for range out { // loop has exited (channel closed) before the knobs are restored
	}
	// gaps 40,80,160,160,... ⇒ at most ~6 Waits in 700ms; unthrottled would be thousands.
	if n := len(f.times()); n > 7 || n < 3 {
		t.Fatalf("%d Waits in 700ms with base 40ms cap 160ms, want 3..7", n)
	}
	ts := f.times()
	if gap := ts[2].Sub(ts[1]); gap < 70*time.Millisecond {
		t.Fatalf("second backoff gap %s, want ~80ms (doubling)", gap)
	}
}

// The lane-pin attestation window is 2*NotifyPollInterval+30s = 60s (router's
// informerAttestFresh, pinned by TestInformerAttestWindowCoversNotifyBackoff). The
// worst gap between attestations is the backoff cap, then a Wait that finds an empty
// inbox and long-polls a full NotifyPollInterval, plus a round trip budgeted at 10s.
// At least 15s of slack must remain, and the window must not exceed 60s.
func TestNotifyBackoffCapFitsAttestWindow(t *testing.T) {
	window := 2*NotifyPollInterval + 30*time.Second
	worst := notifyWokeBackoffCap + NotifyPollInterval + 10*time.Second
	if window > time.Minute || window-worst < 15*time.Second {
		t.Fatalf("backoff cap %s + long-poll %s + 10s RTT = %s against a %s attestation window: want window <= 60s and >= 15s slack",
			notifyWokeBackoffCap, NotifyPollInterval, worst, window)
	}
}

// An idle Wait sends no byte until it returns, so through a relay it must finish inside
// the relay's response-header wait, with a few seconds for the round trips.
func TestNotifyPollFitsRelayHeaderTimeout(t *testing.T) {
	if margin := relayHeaderTimeout - NotifyPollInterval; margin < 3*time.Second {
		t.Fatalf("NotifyPollInterval %s leaves %s under relayHeaderTimeout %s, want >= 3s: every idle poll through a relay would fail",
			NotifyPollInterval, margin, relayHeaderTimeout)
	}
}

// A not-woke answer resets the backoff to the base.
func TestListenNotifyAttestedResetsAfterNotWoke(t *testing.T) {
	shrinkBackoff(t, 40*time.Millisecond, 400*time.Millisecond)
	// woke, woke, woke, not-woke, woke, woke...
	f := &fakeWait{woke: func(n int) bool { return n != 3 }}
	ctx, cancel := context.WithCancel(context.Background())
	out, err := listenNotifyLoop(ctx, "agent", nil, f.wait)
	if err != nil {
		t.Fatal(err)
	}
	closed := make(chan struct{})
	go func() {
		for range out {
		}
		close(closed)
	}()
	time.Sleep(900 * time.Millisecond)
	cancel()
	<-closed
	ts := f.times()
	if len(ts) < 6 {
		t.Fatalf("only %d Waits", len(ts))
	}
	// call 3 is not-woke (no wait after it); call 4 follows immediately, call 5 after the BASE gap.
	if gap := ts[4].Sub(ts[3]); gap > 30*time.Millisecond {
		t.Fatalf("Wait after a not-woke was delayed %s", gap)
	}
	if gap := ts[5].Sub(ts[4]); gap < 30*time.Millisecond || gap > 70*time.Millisecond {
		t.Fatalf("backoff after reset = %s, want ~base 40ms (not the grown 160ms)", gap)
	}
}

// Canceling ctx during the backoff wait ends the loop promptly.
func TestListenNotifyAttestedCancelInterruptsBackoff(t *testing.T) {
	shrinkBackoff(t, 5*time.Second, 30*time.Second)
	f := &fakeWait{woke: func(int) bool { return true }}
	_, cancel, closed := startLoop(t, f, nil)
	time.Sleep(100 * time.Millisecond) // now inside the 5s wait
	cancel()
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("loop did not stop promptly when ctx was canceled during backoff")
	}
}

// The attestation is reported on every Wait, backoff or not.
func TestListenNotifyAttestedReportsEveryWait(t *testing.T) {
	shrinkBackoff(t, 20*time.Millisecond, 40*time.Millisecond)
	f := &fakeWait{woke: func(int) bool { return true }}
	var mu sync.Mutex
	reports := 0
	_, cancel, closed := startLoop(t, f, func(att *LanePinAttestation, err error) {
		if att == nil || err != nil {
			t.Errorf("onWait got att=%v err=%v", att, err)
		}
		mu.Lock()
		reports++
		mu.Unlock()
	})
	time.Sleep(300 * time.Millisecond)
	cancel()
	<-closed
	mu.Lock()
	defer mu.Unlock()
	if n := len(f.times()); reports != n || n < 3 {
		t.Fatalf("reports=%d waits=%d, want equal and >=3", reports, n)
	}
}
