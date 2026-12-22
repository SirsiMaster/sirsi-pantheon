package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/spf13/cobra"
)

func TestGemmaStatusRoutesWithoutGeneration(t *testing.T) {
	statusCalls, promptCalls := 0, 0
	root := &cobra.Command{Use: "gemma", RunE: func(*cobra.Command, []string) error {
		promptCalls++
		return nil
	}}
	root.AddCommand(newGemmaStatusCmd(func(*cobra.Command) error { statusCalls++; return nil }))
	root.SetArgs([]string{"status"})
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	if statusCalls != 1 || promptCalls != 0 {
		t.Fatalf("status calls=%d prompt calls=%d", statusCalls, promptCalls)
	}
	actual, _, err := gemmaCmd.Find([]string{"status"})
	if err != nil || actual == gemmaCmd || actual.Name() != "status" {
		t.Fatalf("production command routing: command=%v err=%v", actual, err)
	}
}

func TestGemmaStatusRejectsExtraArguments(t *testing.T) {
	called := false
	root := &cobra.Command{Use: "gemma", SilenceErrors: true, SilenceUsage: true}
	root.AddCommand(newGemmaStatusCmd(func(*cobra.Command) error { called = true; return nil }))
	root.SetArgs([]string{"status", "unexpected"})
	if err := root.Execute(); err == nil || called {
		t.Fatalf("extra argument: err=%v status called=%t", err, called)
	}
}

func TestGemmaStatusJSONReportsQuarantine(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	path := filepath.Join(home, "Library", "LaunchAgents", "ai.sirsi.gemma-broker.plist.quarantined")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := gemmaServeStatus(&out, home, true, false); err != nil {
		t.Fatal(err)
	}
	var got gemmaServiceStatus
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("status is not JSON: %v", err)
	}
	if got.State != "quarantine_marker_present" || got.QuarantinePath != path || got.Endpoint != "" {
		t.Fatalf("unexpected quarantine report: %+v", got)
	}
}

func TestGemmaStatusObservationsAndSync(t *testing.T) {
	for _, tc := range []struct {
		name, endpoint, wantState string
		syncRequested, wantSync   bool
	}{
		{"unavailable", "", "no_http_200", false, false},
		{"responding-read-only", "http://127.0.0.1:1", "endpoint_responding", false, false},
		{"responding-legacy", "http://127.0.0.1:1", "endpoint_responding", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			synced := false
			err := gemmaServeStatusWith(&out, "/fixture", true, tc.syncRequested, false, "", nil, func(string) string { return tc.endpoint }, func(string) { synced = true })
			if err != nil {
				t.Fatal(err)
			}
			var got gemmaServiceStatus
			if err := json.Unmarshal(out.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if got.State != tc.wantState || got.Endpoint != tc.endpoint || got.CandidateScope != "saved_broker_port_if_valid_then_default_v1_models" || synced != tc.wantSync || (got.PIDSync != "") != tc.wantSync {
				t.Fatalf("status=%+v synced=%t", got, synced)
			}
		})
	}
}

func TestGemmaStatusMarkerUnknownDoesNotProbe(t *testing.T) {
	var out bytes.Buffer
	probed := false
	err := gemmaServeStatusWith(&out, "/fixture", true, false, false, "/fixture/marker", errors.New("permission denied"), func(string) string { probed = true; return "" }, func(string) {})
	var got gemmaServiceStatus
	if err != nil || json.Unmarshal(out.Bytes(), &got) != nil || got.State != "quarantine_marker_unknown" || probed {
		t.Fatalf("status=%s probed=%t err=%v", out.String(), probed, err)
	}
}

func TestGemmaStatusNonRegularMarkerIsUnknown(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, "Library", "LaunchAgents", "ai.sirsi.gemma-broker.plist.quarantined")
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
	present, gotPath, markerErr := gemmaStatusMarker(home)
	probed := false
	var out bytes.Buffer
	err := gemmaServeStatusWith(&out, home, true, false, present, gotPath, markerErr, func(string) string { probed = true; return "" }, func(string) {})
	var got gemmaServiceStatus
	if err != nil || markerErr == nil || json.Unmarshal(out.Bytes(), &got) != nil || got.State != "quarantine_marker_unknown" || probed {
		t.Fatalf("status=%s markerErr=%v probed=%t err=%v", out.String(), markerErr, probed, err)
	}
}

func TestGemmaStatusProbeDoesNotFollowRedirect(t *testing.T) {
	redirected := false
	destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { redirected = true; w.WriteHeader(http.StatusOK) }))
	defer destination.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, destination.URL, http.StatusFound) }))
	defer server.Close()
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".sirsi"), 0o700); err != nil {
		t.Fatal(err)
	}
	port := server.URL[len("http://127.0.0.1:"):]
	if err := os.WriteFile(gemmaPortPath(home), []byte(port), 0o600); err != nil {
		t.Fatal(err)
	}
	// Avoid the actual default port while exercising the production HTTP probe.
	got := gemmaStatusServerBaseWith(home, func(base string) bool {
		if base != server.URL {
			return false
		}
		return gemmaStatusPing(base)
	})
	if got != "" || redirected {
		t.Fatalf("base=%q redirected=%t", got, redirected)
	}
}

func TestGemmaStatusProbeAcceptsDirectModelsResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	if !gemmaStatusPing(server.URL) {
		t.Fatal("direct local models response was not recognized")
	}
}

func TestGemmaStatusProbeRejectsNon200AndConnectionFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	base := server.URL
	if gemmaStatusPing(base) {
		server.Close()
		t.Fatal("HTTP 503 was reported as HTTP 200")
	}
	server.Close()
	if gemmaStatusPing(base) {
		t.Fatal("connection failure was reported as HTTP 200")
	}
}

func TestGemmaStatusPromptEscape(t *testing.T) {
	for _, args := range [][]string{{"--", "status"}, {"--task", "draft", "--", "status", "update"}} {
		var prompt []string
		root := &cobra.Command{Use: "gemma", RunE: func(_ *cobra.Command, args []string) error { prompt = args; return nil }}
		root.Flags().String("task", "", "")
		root.AddCommand(newGemmaStatusCmd(func(*cobra.Command) error { t.Fatal("status handler called"); return nil }))
		root.SetArgs(args)
		if err := root.Execute(); err != nil {
			t.Fatal(err)
		}
		want := args[len(args)-1:]
		if len(args) > 2 {
			want = []string{"status", "update"}
		}
		if !reflect.DeepEqual(prompt, want) {
			t.Fatalf("args=%v prompt=%v want=%v", args, prompt, want)
		}
	}
}

func TestGemmaStatusActualRootJSON(t *testing.T) {
	if os.Getenv("PANTHEON_GEMMA_STATUS_FIXTURE") == "1" && len(os.Args) == 2 && os.Args[1] == "-test.run=^TestGemmaStatusActualRootJSON$" {
		rootCmd.SetArgs([]string{"gemma", "status", "--json"})
		if err := rootCmd.Execute(); err != nil {
			os.Exit(2)
		}
		os.Exit(0)
	}
	home := t.TempDir()
	path := filepath.Join(home, "Library", "LaunchAgents", "ai.sirsi.gemma-broker.plist.quarantined")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestGemmaStatusActualRootJSON$")
	cmd.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin", "PANTHEON_GEMMA_STATUS_FIXTURE=1"}
	out, err := cmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			t.Fatalf("root command: %v stderr=%q", err, exitErr.Stderr)
		}
		t.Fatalf("root command: %v", err)
	}
	var got gemmaServiceStatus
	if err := json.Unmarshal(out, &got); err != nil || got.State != "quarantine_marker_present" || got.QuarantinePath != path {
		t.Fatalf("root JSON=%q status=%+v err=%v", out, got, err)
	}
}
