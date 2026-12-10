//go:build darwin

package routerstore

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Wake-on-arrival tests (docs/ROUTER_M1_SPOOL_WAKE.md). Every arrival test
// raises the poll interval to 5 s so only a directory wake can explain a fast
// result; the 150 ms backstop would otherwise hide a dead waker.

const wakeLongPoll = 5 * time.Second

func startWakeRelay(t *testing.T, spool string, poll time.Duration) *Relay {
	t.Helper()
	svc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"result":[]}`))
	}))
	t.Cleanup(svc.Close)
	rl := &Relay{Spool: spool, Base: svc.URL, Token: "t", Log: slog.New(slog.NewTextHandler(&strings.Builder{}, nil)), Client: svc.Client(), now: time.Now, poll: poll}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = rl.Serve(ctx); close(done) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Error("relay did not stop")
		}
	})
	return rl
}

func publishWakeReq(t *testing.T, spool, lane, id string) string {
	t.Helper()
	p := filepath.Join(spool, lane, "req", id+".json")
	if err := writeAtomic(p, spoolRequest{Method: "ListAll", Headers: map[string]string{}, Body: []byte(`{"args":[]}`)}, 0o600); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(spool, lane, "res", id+".json")
}

func waitForFile(t *testing.T, path string, within time.Duration) time.Duration {
	t.Helper()
	start := time.Now()
	for time.Since(start) < within {
		if _, err := os.Stat(path); err == nil {
			return time.Since(start)
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("%s not served within %s", path, within)
	return 0
}

func mkWakeLane(t *testing.T, spool, lane string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(spool, lane, "req"), 0o700); err != nil {
		t.Fatal(err)
	}
}

func TestWakeArrivalWakesRelay(t *testing.T) {
	spool := t.TempDir()
	mkWakeLane(t, spool, "lane-a")
	startWakeRelay(t, spool, wakeLongPoll)
	time.Sleep(400 * time.Millisecond) // relay is idle, parked in its 5 s wait
	res := publishWakeReq(t, spool, "lane-a", "1-1-a")
	if el := waitForFile(t, res, time.Second); el > 800*time.Millisecond {
		t.Fatalf("relay took %s to pick up an arrival", el)
	}
}

func TestWakeArrivalWakesClient(t *testing.T) {
	spool := t.TempDir()
	tr := newSpoolTransport(spool, "lane-c")
	tr.poll = wakeLongPoll
	go func() {
		req := filepath.Join(spool, "lane-c", "req")
		for i := 0; i < 500; i++ {
			files, _ := filepath.Glob(filepath.Join(req, "*.json"))
			if len(files) == 1 {
				time.Sleep(300 * time.Millisecond) // client is parked in its 5 s wait
				id := strings.TrimSuffix(filepath.Base(files[0]), ".json")
				_ = writeAtomic(filepath.Join(spool, "lane-c", "res", id+".json"), spoolResponse{Status: 200, Body: []byte(`{"result":[]}`)}, 0o600)
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
	req, _ := http.NewRequest(http.MethodPost, "http://spool/v1/call/ListAll", strings.NewReader(`{"args":[]}`))
	start := time.Now()
	resp, err := tr.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if el := time.Since(start); el > 900*time.Millisecond {
		t.Fatalf("client took %s to see its response", el)
	}
}

func TestWakeBackstopWorksWithWakeDisabled(t *testing.T) {
	t.Setenv(spoolWakeEnv, "0")
	spool := t.TempDir()
	startWakeRelay(t, spool, 20*time.Millisecond)
	tr := newSpoolTransport(spool, "lane-b")
	tr.poll = 20 * time.Millisecond
	req, _ := http.NewRequest(http.MethodPost, "http://spool/v1/call/ListAll", strings.NewReader(`{"args":[]}`))
	resp, err := tr.RoundTrip(req)
	if err != nil {
		t.Fatalf("poll-only round trip failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
}

func TestWakeNoSpinUnderEventStream(t *testing.T) {
	spool := t.TempDir()
	mkWakeLane(t, spool, "lane-n")
	rl := startWakeRelay(t, spool, wakeLongPoll)
	time.Sleep(300 * time.Millisecond)
	idleBase := rl.scans.Load()
	time.Sleep(600 * time.Millisecond)
	if n := rl.scans.Load() - idleBase; n > 1 {
		t.Fatalf("idle relay scanned %d times in 600 ms with a %s poll", n, wakeLongPoll)
	}
	// Events that are not requests: each wake costs one bounded pass, no more.
	base := rl.scans.Load()
	const events = 100
	for i := 0; i < events; i++ {
		if err := os.WriteFile(filepath.Join(spool, "lane-n", "req", "junk"+string(rune('a'+i%26))+".tmp"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond)
	if n := rl.scans.Load() - base; n > events+3 {
		t.Fatalf("discovery spun: %d scans for %d events", n, events)
	}
	// And it goes quiet again once the stream stops.
	quiet := rl.scans.Load()
	time.Sleep(600 * time.Millisecond)
	if n := rl.scans.Load() - quiet; n > 1 {
		t.Fatalf("relay kept scanning after the stream stopped: %d", n)
	}
}

func TestWakeLateLaneIsServed(t *testing.T) {
	spool := t.TempDir()
	startWakeRelay(t, spool, wakeLongPoll)
	time.Sleep(300 * time.Millisecond)
	mkWakeLane(t, spool, "lane-late")
	res := publishWakeReq(t, spool, "lane-late", "1-1-l")
	if el := waitForFile(t, res, time.Second); el > 800*time.Millisecond {
		t.Fatalf("late lane took %s", el)
	}
}

func TestWakeReplacedReqDirIsServed(t *testing.T) {
	spool := t.TempDir()
	mkWakeLane(t, spool, "lane-r")
	startWakeRelay(t, spool, wakeLongPoll)
	time.Sleep(300 * time.Millisecond)
	waitForFile(t, publishWakeReq(t, spool, "lane-r", "1-1-a"), time.Second)
	time.Sleep(300 * time.Millisecond)
	if err := os.RemoveAll(filepath.Join(spool, "lane-r", "req")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond) // relay saw the delete while req/ is absent
	mkWakeLane(t, spool, "lane-r")
	res := publishWakeReq(t, spool, "lane-r", "1-2-b")
	if el := waitForFile(t, res, time.Second); el > 800*time.Millisecond {
		t.Fatalf("recreated req/ took %s", el)
	}
}

func TestDirWakerFileCreationWakes(t *testing.T) {
	dir := t.TempDir()
	w, err := newDirWaker()
	if err != nil || w == nil {
		t.Fatalf("waker: %v %v", w, err)
	}
	defer w.close()
	if err := w.add("k", dir); err != nil {
		t.Fatal(err)
	}
	if !w.has("k") {
		t.Fatal("key not registered")
	}
	if err := w.add("k", dir); err != nil { // idempotent
		t.Fatal(err)
	}
	// An event raised BEFORE the wait is not lost (EV_CLEAR keeps it queued).
	if err := os.WriteFile(filepath.Join(dir, "a"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if !w.wait(context.Background(), 5*time.Second) || time.Since(start) > time.Second {
		t.Fatalf("a queued event did not wake the waker (%s)", time.Since(start))
	}
	go func() { time.Sleep(50 * time.Millisecond); _ = os.WriteFile(filepath.Join(dir, "b"), nil, 0o600) }()
	start = time.Now()
	if !w.wait(context.Background(), 5*time.Second) || time.Since(start) > time.Second {
		t.Fatalf("file creation did not wake the waker (%s)", time.Since(start))
	}
}

func TestDirWakerDropsReplacedDirectory(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "d")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	w, _ := newDirWaker()
	defer w.close()
	if err := w.add("d", dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if !w.wait(context.Background(), 2*time.Second) {
		t.Fatal("delete did not wake")
	}
	if w.has("d") {
		t.Fatal("stale key kept after the directory was deleted")
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := w.add("d", dir); err != nil || !w.has("d") {
		t.Fatalf("re-register recreated dir: %v", err)
	}
	go func() { time.Sleep(50 * time.Millisecond); _ = os.WriteFile(filepath.Join(dir, "x"), nil, 0o600) }()
	if !w.wait(context.Background(), 2*time.Second) {
		t.Fatal("recreated directory does not wake")
	}
	if err := w.add("missing", filepath.Join(parent, "nope")); err == nil {
		t.Fatal("add of a missing directory must fail, leaving the poll backstop")
	}
}

func TestDirWakerHonoursContext(t *testing.T) {
	dir := t.TempDir()
	w, _ := newDirWaker()
	defer w.close()
	_ = w.add("k", dir)
	done, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	if w.wait(done, 5*time.Second) || time.Since(start) > 100*time.Millisecond {
		t.Fatalf("canceled context must return at once (%s)", time.Since(start))
	}
	dl, cancel2 := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel2()
	start = time.Now()
	if w.wait(dl, 5*time.Second) || time.Since(start) > time.Second {
		t.Fatalf("deadline must cap the wait (%s)", time.Since(start))
	}
	var nilw *dirWaker
	start = time.Now()
	if nilw.wait(context.Background(), 30*time.Millisecond) || time.Since(start) < 25*time.Millisecond {
		t.Fatal("nil waker must just sleep")
	}
	nilw.close()
}
