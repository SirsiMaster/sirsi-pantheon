package dispatch

import (
	"path/filepath"
	"testing"

	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
)

// The shipped registry's aliases must pass the same validation the live router
// applies; a bad alias otherwise surfaces only after it is pinned on every host.
func TestShippedRegistryAliasesResolve(t *testing.T) {
	t.Setenv("SIRSI_ROUTER_URL", "")
	store, err := routerstore.OpenPath(filepath.Join(t.TempDir(), "router.db"))
	if err != nil {
		t.Fatal(err)
	}
	f := New(filepath.Join("..", "..", ".agents", "idea-router"), store)
	t.Cleanup(func() { _ = f.Close() })
	aliases, err := f.Aliases()
	if err != nil {
		t.Fatalf("shipped registry aliases invalid: %v", err)
	}
	for _, name := range []string{"codex-sirsinexusapp", "rpa", "RPA"} {
		if got := aliases[name]; got != "sirsi-software-admin" {
			t.Fatalf("alias %q → %q, want sirsi-software-admin", name, got)
		}
	}
	// Owner 2026-11-28: FinalWishes authority moved from codex-finalwishes to
	// claude-finalwishes-m5; mail to the old name must land with the successor.
	if got := aliases["codex-finalwishes"]; got != "claude-finalwishes-m5" {
		t.Fatalf("alias codex-finalwishes → %q, want claude-finalwishes-m5", got)
	}
	if got := aliases["codex-finalwishes-web"]; got != "claude-finalwishes-m5" {
		t.Fatalf("alias codex-finalwishes-web → %q, want claude-finalwishes-m5", got)
	}
	for _, name := range []string{"codex-finalwishes-media-generation", "codex-fw-estate-repair"} {
		if got := aliases[name]; got != "claude-finalwishes-m5" {
			t.Fatalf("alias %s → %q, want claude-finalwishes-m5", name, got)
		}
	}
}
