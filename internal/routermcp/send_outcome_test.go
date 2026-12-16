package routermcp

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

func TestRouterSendReportsCommittedProjectionFailure(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permission control requires a non-root user")
	}
	for _, duplicate := range []bool{false, true} {
		name := "new"
		if duplicate {
			name = "deduplicated"
		}
		t.Run(name, func(t *testing.T) {
			home, repo := t.TempDir(), t.TempDir()
			t.Setenv("HOME", home)
			for _, kv := range os.Environ() {
				key, _, _ := strings.Cut(kv, "=")
				if strings.HasPrefix(key, "SIRSI_") {
					t.Setenv(key, "")
				}
			}
			t.Setenv("SIRSI_ALLOW_SCHEMA_MIGRATE", "1")
			t.Setenv("SIRSI_ROUTER_DB", filepath.Join(home, "router.db"))
			t.Setenv(routercfg.StoreWakeEnv, "0")
			root := filepath.Join(repo, ".agents", "idea-router")
			items := filepath.Join(root, "items")
			if err := os.MkdirAll(items, 0700); err != nil {
				t.Fatal(err)
			}
			registry := `{"agents":{"owned-mcp":{"id":"owned-mcp","type":"codex","repo":"/tmp","workstream":"fixture","wake":{"mechanism":"none"}},"fixture-peer":{"id":"fixture-peer","type":"codex","repo":"/tmp","workstream":"fixture","wake":{"mechanism":"none"}}}}`
			if err := os.WriteFile(filepath.Join(root, "agents.json"), []byte(registry), 0600); err != nil {
				t.Fatal(err)
			}
			s := newServer("owned-mcp", repo)
			s.reg.set("owned-inert-thread", "owned-mcp")
			args := map[string]interface{}{"to": "fixture-peer", "title": "Fixture audit", "instructions": "isolated test", "type": "review"}
			refused := callClaimTool(t, s, "router_send", map[string]interface{}{"to": "missing-peer", "title": "Refused", "instructions": "isolated test", "type": "review"})
			if !refused.IsError || strings.Contains(claimText(refused), "committed item") {
				t.Fatalf("precommit refusal misreported: %s", claimText(refused))
			}
			if duplicate {
				first := callClaimTool(t, s, "router_send", args)
				if first.IsError {
					t.Fatalf("first send: %s", claimText(first))
				}
				store, err := routerstore.OpenPath(os.Getenv("SIRSI_ROUTER_DB"))
				if err != nil {
					t.Fatal(err)
				}
				rows, err := store.ListAll(context.Background())
				_ = store.Close()
				if err != nil || len(rows) != 1 {
					t.Fatalf("initial rows=%v err=%v", rows, err)
				}
				file := filepath.Join(items, rows[0].ID+".md")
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
			result := callClaimTool(t, s, "router_send", args)
			if !result.IsError {
				t.Fatalf("expected error result: %s", claimText(result))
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
			text := claimText(result)
			if !strings.Contains(text, rows[0].ID) || !strings.Contains(text, "do not retry") {
				t.Fatalf("misleading result: %s", text)
			}
			if duplicate && !strings.Contains(text, "existing item") {
				t.Fatalf("deduplication not reported: %s", text)
			}
		})
	}
}

func TestRouterSendReportsUnknownAfterLostCommitResponse(t *testing.T) {
	home, repo := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	for _, kv := range os.Environ() {
		key, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(key, "SIRSI_") {
			t.Setenv(key, "")
		}
	}
	t.Setenv("SIRSI_ALLOW_SCHEMA_MIGRATE", "1")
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
	root := filepath.Join(repo, ".agents", "idea-router")
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	registry := `{"agents":{"owned-mcp":{"id":"owned-mcp","type":"codex","repo":"/tmp","workstream":"fixture","wake":{"mechanism":"none"}},"fixture-peer":{"id":"fixture-peer","type":"codex","repo":"/tmp","workstream":"fixture","wake":{"mechanism":"none"}}}}`
	if err := os.WriteFile(filepath.Join(root, "agents.json"), []byte(registry), 0600); err != nil {
		t.Fatal(err)
	}
	s := newServer("owned-mcp", repo)
	s.reg.set("owned-inert-thread", "owned-mcp")
	result := callClaimTool(t, s, "router_send", map[string]interface{}{"to": "fixture-peer", "title": "Lost response", "instructions": "isolated test", "type": "review"})
	rows, err := backend.ListAll(context.Background())
	if err != nil || len(rows) != 1 {
		t.Fatalf("expected one committed row, got %v; err=%v; response=%s", rows, err, claimText(result))
	}
	text := claimText(result)
	if !result.IsError || !strings.Contains(text, "outcome may be unknown") || strings.Contains(text, "nothing appended") || strings.Contains(text, "committed item") {
		t.Fatalf("unknown outcome misreported: %s", text)
	}
}
