package mcp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SirsiMaster/sirsi-pantheon/internal/routercfg"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
)

func clearRouterSubmitFixtureEnv(t *testing.T) {
	t.Helper()
	for _, kv := range os.Environ() {
		key, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(key, "SIRSI_") {
			t.Setenv(key, "")
		}
	}
}

func TestRouterSubmitReportsCommittedProjectionFailure(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permission control requires a non-root user")
	}
	for _, duplicate := range []bool{false, true} {
		name := "new"
		if duplicate {
			name = "deduplicated"
		}
		t.Run(name, func(t *testing.T) {
			clearRouterSubmitFixtureEnv(t)
			root := setupRouterRepoRoot(t)
			t.Setenv("HOME", t.TempDir())
			t.Setenv("SIRSI_ALLOW_SCHEMA_MIGRATE", "1")
			t.Setenv(routercfg.StoreWakeEnv, "0")
			args := map[string]interface{}{"type": "review", "author": "claude-pantheon", "addressed_to": "codex-pantheon", "title": "Fixture audit", "content": "isolated test"}
			refused, err := handleRouterSubmit(map[string]interface{}{"type": "review", "author": "claude-pantheon", "addressed_to": "missing-peer", "title": "Refused", "content": "isolated test"})
			if err != nil || refused == nil || !refused.IsError || strings.Contains(resultText(t, refused), "committed item") {
				t.Fatalf("precommit refusal misreported: %v %v", refused, err)
			}
			items := filepath.Join(root, ".agents", "idea-router", "items")
			if duplicate {
				first, err := handleRouterSubmit(args)
				if err != nil || first.IsError {
					t.Fatalf("first send: %v %v", first, err)
				}
				id := extractDocID(t, resultText(t, first))
				file := filepath.Join(items, id+".md")
				if err := os.Chmod(file, 0400); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(file, 0600) })
			} else {
				if err := os.Chmod(items, 0500); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(items, 0700) })
			}
			result, err := handleRouterSubmit(args)
			if err != nil || result == nil || !result.IsError {
				t.Fatalf("expected error result: %v %v", result, err)
			}
			store, err := routerstore.OpenPath(os.Getenv("SIRSI_ROUTER_DB"))
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			rows, err := store.ListAll(context.Background())
			if err != nil || len(rows) != 1 {
				t.Fatalf("rows=%v err=%v", rows, err)
			}
			text := resultText(t, result)
			if !strings.Contains(text, rows[0].ID) || !strings.Contains(text, "do not retry") || strings.Contains(text, "Dispatch refused") {
				t.Fatalf("misleading result: %s", text)
			}
			if duplicate && !strings.Contains(text, "existing item") {
				t.Fatalf("deduplication not reported: %s", text)
			}
		})
	}
}

func TestRouterSubmitReportsUnknownAfterLostCommitResponse(t *testing.T) {
	t.Setenv("SIRSI_ROUTER_SPKI_PIN", "inherited-invalid-pin")
	clearRouterSubmitFixtureEnv(t)
	setupRouterRepoRoot(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("SIRSI_ALLOW_SCHEMA_MIGRATE", "1")
	t.Setenv("SIRSI_AGENT_ID", "claude-pantheon")
	t.Setenv("SIRSI_THREAD_ID", "")
	t.Setenv(routercfg.StoreWakeEnv, "1")
	backend, err := routerstore.OpenPath(filepath.Join(home, "server.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = backend.Close() })
	handler, err := routerstore.Handler(backend, routerstore.ServerOptions{Token: "fixture-token"})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/call/SendGuarded" {
			handler.ServeHTTP(w, r)
			return
		}
		recorded := httptest.NewRecorder()
		handler.ServeHTTP(recorded, r)
		if recorded.Code != http.StatusOK {
			w.WriteHeader(recorded.Code)
			_, _ = w.Write(recorded.Body.Bytes())
			return
		}
		http.Error(w, "fixture lost the committed response", http.StatusServiceUnavailable)
	}))
	t.Cleanup(server.Close)
	t.Setenv("SIRSI_ROUTER_URL", server.URL)
	t.Setenv("SIRSI_ROUTER_TOKEN", "fixture-token")
	result, err := handleRouterSubmit(map[string]interface{}{"type": "review", "author": "claude-pantheon", "addressed_to": "codex-pantheon", "title": "Lost response", "content": "isolated test"})
	if err != nil || result == nil {
		t.Fatalf("handler: %v %v", result, err)
	}
	rows, err := backend.ListAll(context.Background())
	if err != nil || len(rows) != 1 {
		t.Fatalf("expected one committed row, got %v; err=%v; response=%s", rows, err, resultText(t, result))
	}
	text := resultText(t, result)
	if !result.IsError || !strings.Contains(text, "outcome may be unknown") || strings.Contains(text, "Dispatch refused") || strings.Contains(text, "committed item") {
		t.Fatalf("unknown outcome misreported: %s", text)
	}
}
