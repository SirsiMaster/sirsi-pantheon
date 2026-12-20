package liveness

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// fakeService answers /health "ok" and records every other request, so a test
// can assert the scheduled path never reaches a completion endpoint (which is
// what loads the model).
type fakeService struct {
	*httptest.Server
	mu    sync.Mutex
	other []string
}

func newFakeService(t *testing.T) *fakeService {
	t.Helper()
	f := &fakeService{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/health" {
			_, _ = w.Write([]byte("ok"))
			return
		}
		f.mu.Lock()
		f.other = append(f.other, r.Method+" "+r.URL.Path)
		f.mu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"OK"},"finish_reason":"stop"}],"usage":{"completion_tokens":1}}`))
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeService) nonHealth() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.other...)
}

// The scheduled path must ask only /health: zero completion requests, and a
// service with no model loaded (health ok, nothing else) is healthy, no alarm.
func TestScheduledGemmaCheckSendsNoCompletion(t *testing.T) {
	svc := newFakeService(t)
	home := homeWithPort(t, svc.URL)

	if status, detail := ProbeGemmaState(home); status != GemmaHealthy {
		t.Fatalf("health ok must be healthy, got %v (%s)", status, detail)
	}
	if f := probeGemma(home); !f.OK {
		t.Fatalf("health ok with no model loaded raised an alarm: %+v", f)
	}
	for _, f := range currentLivenessFindings(home) {
		if f.Check == "gemma-broker" && !f.OK {
			t.Fatalf("scheduled run alarmed on a loaded-nothing service: %+v", f)
		}
	}
	if got := svc.nonHealth(); len(got) != 0 {
		t.Fatalf("scheduled path sent non-health requests (would load the model): %v", got)
	}
}

// A person who asks for it gets the generation probe, and it does hit the
// completion endpoint (proves the explicit path is still wired).
func TestExplicitGenerationProbeStillGenerates(t *testing.T) {
	svc := newFakeService(t)
	home := homeWithPort(t, svc.URL)
	if f := probeGemmaGeneration(home); !f.OK {
		t.Fatalf("explicit generation probe failed: %+v", f)
	}
	got := svc.nonHealth()
	if len(got) == 0 || !strings.Contains(got[0], "/v1/chat/completions") {
		t.Fatalf("explicit probe sent %v, want a chat completion", got)
	}
}

// A service that does not answer is still reported, exactly as before.
func TestScheduledGemmaCheckStillReportsDeadService(t *testing.T) {
	svc := newFakeService(t)
	home := homeWithPort(t, svc.URL)
	installFakeBrokerPlist(t, home)
	t.Setenv("HOME", home)
	svc.Close()
	if status, _ := ProbeGemmaState(home); status != GemmaDown {
		t.Fatalf("closed port must be Down, got %v", status)
	}
	if f := probeGemma(home); f.OK {
		t.Fatalf("dead installed service must alarm, got %+v", f)
	}
}

// A service that answers but errors on /health is wedged, not healthy.
func TestScheduledGemmaCheckErroringHealthIsWedged(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	if status, _ := ProbeGemmaState(homeWithPort(t, srv.URL)); status != GemmaWedged {
		t.Fatalf("HTTP 500 on /health must be wedged, got %v", status)
	}
}
