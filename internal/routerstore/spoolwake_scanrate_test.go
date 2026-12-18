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
	"sync"
	"testing"
	"time"
)

// Scan-rate tests: one lane's event must not make the relay rescan every other
// lane's req/ (measured on the M1 2026-12-18: ~13 opens/s/lane against a 6.7/s
// backstop, because each directory event triggered a full pass over all lanes).

type reqReads struct {
	mu sync.Mutex
	n  map[string]int
}

func (r *reqReads) read(path string) ([]os.DirEntry, error) {
	if filepath.Base(path) == "req" {
		r.mu.Lock()
		r.n[filepath.Base(filepath.Dir(path))]++
		r.mu.Unlock()
	}
	return os.ReadDir(path)
}

func (r *reqReads) get(lane string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.n[lane]
}

func startCountingRelay(t *testing.T, spool string, poll time.Duration) (*Relay, *reqReads) {
	t.Helper()
	svc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"result":[]}`))
	}))
	t.Cleanup(svc.Close)
	c := &reqReads{n: map[string]int{}}
	rl := &Relay{Spool: spool, Base: svc.URL, Token: "t", Log: slog.New(slog.NewTextHandler(&strings.Builder{}, nil)), Client: svc.Client(), now: time.Now, poll: poll, readDirFn: c.read}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = rl.Serve(ctx); close(done) }()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	return rl, c
}

func TestRelayReqScanRateBoundedPerLane(t *testing.T) {
	for _, wake := range []string{"1", "0"} {
		t.Run("wake="+wake, func(t *testing.T) {
			t.Setenv(spoolWakeEnv, wake)
			const lanes, window, poll = 11, time.Second, 150 * time.Millisecond
			spool := t.TempDir()
			for i := 0; i < lanes; i++ {
				mkWakeLane(t, spool, "lane-"+string(rune('a'+i)))
			}
			_, c := startCountingRelay(t, spool, poll)
			time.Sleep(200 * time.Millisecond)
			base := map[string]int{}
			for i := 0; i < lanes; i++ {
				l := "lane-" + string(rune('a'+i))
				base[l] = c.get(l)
			}
			// lane-a takes a stream of non-request events (the relay's own
			// tmp+rename traffic looks the same to a directory watch).
			end := time.Now().Add(window)
			for i := 0; time.Now().Before(end); i++ {
				p := filepath.Join(spool, "lane-a", "req", "junk.tmp")
				if err := os.WriteFile(p, nil, 0o600); err != nil {
					t.Fatal(err)
				}
				_ = os.Remove(p)
				time.Sleep(5 * time.Millisecond)
			}
			max := int(window/poll) + 3
			for i := 1; i < lanes; i++ {
				l := "lane-" + string(rune('a'+i))
				n := c.get(l) - base[l]
				if i == 1 {
					t.Logf("%s: %d req/ reads in %s (%.1f/s)", l, n, window, float64(n)/window.Seconds())
				}
				if n > max {
					t.Fatalf("%s: %d req/ reads in %s with a %s poll (max %d): other lanes' events rescan it", l, n, window, poll, max)
				}
			}
		})
	}
}

// An arrival on a quiet lane is still served promptly while another lane's
// event stream is running, and with the backstop alone (wake off).
func TestRelayArrivalServedAmidOtherLaneEvents(t *testing.T) {
	spool := t.TempDir()
	mkWakeLane(t, spool, "lane-a")
	mkWakeLane(t, spool, "lane-b")
	startCountingRelay(t, spool, wakeLongPoll)
	time.Sleep(300 * time.Millisecond)
	stop := make(chan struct{})
	go func() {
		for {
			select {
			case <-stop:
				return
			default:
			}
			p := filepath.Join(spool, "lane-a", "req", "junk.tmp")
			_ = os.WriteFile(p, nil, 0o600)
			_ = os.Remove(p)
			time.Sleep(5 * time.Millisecond)
		}
	}()
	defer close(stop)
	res := publishWakeReq(t, spool, "lane-b", "1-1-b")
	el := waitForFile(t, res, time.Second)
	t.Logf("arrival pickup amid other-lane events: %s", el)
	if el > 800*time.Millisecond {
		t.Fatalf("arrival took %s", el)
	}
}

// A lane that only a poll can reach (wake never fires for it) is still found
// within about one poll even while another lane's events keep arriving.
func TestRelayBackstopNotStarvedByEventStream(t *testing.T) {
	spool := t.TempDir()
	mkWakeLane(t, spool, "lane-a")
	mkWakeLane(t, spool, "lane-b")
	const poll = 200 * time.Millisecond
	startCountingRelay(t, spool, poll)
	time.Sleep(300 * time.Millisecond)
	// Plant the request with the lane's req/ unwatched-equivalent: a plain
	// write that the stream below keeps masking with other events.
	stop := make(chan struct{})
	go func() {
		for {
			select {
			case <-stop:
				return
			default:
			}
			p := filepath.Join(spool, "lane-a", "req", "junk.tmp")
			_ = os.WriteFile(p, nil, 0o600)
			_ = os.Remove(p)
			time.Sleep(2 * time.Millisecond)
		}
	}()
	defer close(stop)
	res := publishWakeReq(t, spool, "lane-b", "1-1-s")
	if el := waitForFile(t, res, 3*poll); el > 3*poll {
		t.Fatalf("starved: %s", el)
	}
}
