package router

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/SirsiMaster/sirsi-pantheon/internal/liveness"
)

// The supervisor's gemma-liveness duty runs every 2 minutes with the DEFAULT
// probe. Against a service that answers /health but has no model loaded it must
// send no completion, start nothing and restart nothing.
func TestGemmaLivenessDutyNoModelLoadedIsQuietAndLoadsNothing(t *testing.T) {
	var other, health atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			health.Add(1)
			_, _ = w.Write([]byte("ok"))
			return
		}
		other.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.MkdirAll(filepath.Join(home, ".sirsi"), 0o755); err != nil {
		t.Fatal(err)
	}
	port := strings.TrimPrefix(srv.URL, "http://127.0.0.1:")
	if err := os.WriteFile(filepath.Join(home, ".sirsi/gemma-server.port"), []byte(port), 0o644); err != nil {
		t.Fatal(err)
	}

	oldP, oldS := getGemmaProbeFn(), getGemmaServeFn()
	oldQ, oldA, oldD := getIsQuarantinedFn(), getApolloProvidesFn(), getGemmaDisabledLabelsFn()
	t.Cleanup(func() {
		setGemmaProbeFn(oldP)
		setGemmaServeFn(oldS)
		setIsQuarantinedFn(oldQ)
		setApolloProvidesFn(oldA)
		setGemmaDisabledLabelsFn(oldD)
	})
	setGemmaProbeFn(liveness.ProbeGemmaState) // the production default, explicitly
	var served atomic.Int32
	setGemmaServeFn(func(bool) error { served.Add(1); return nil })
	setIsQuarantinedFn(func(string) bool { return false })
	setApolloProvidesFn(func(string) (bool, error) { return false, nil })
	setGemmaDisabledLabelsFn(func() (map[string]bool, error) { return map[string]bool{}, nil })

	if err := RunGemmaLivenessDuty("", ""); err != nil {
		t.Fatalf("duty: %v", err)
	}
	if health.Load() == 0 {
		t.Fatal("duty never asked /health")
	}
	if other.Load() != 0 {
		t.Fatalf("duty sent %d non-health requests (would load the model)", other.Load())
	}
	if served.Load() != 0 {
		t.Fatalf("duty started/restarted the service %d times for a healthy no-model state", served.Load())
	}
}
