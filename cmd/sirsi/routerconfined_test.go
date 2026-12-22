package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/SirsiMaster/sirsi-pantheon/internal/completionproof/entryfixture"
	"github.com/SirsiMaster/sirsi-pantheon/internal/work"
)

func TestConfinedResolveCurrentAgent(t *testing.T) {
	tests := []struct {
		name        string
		root, envID string
		override    string
		want        string
		wantRefusal bool
	}{
		{"confined mismatch refused", "/r", "claude-mail", "claude-home", "", true},
		{"confined match ok", "/r", "claude-mail", "claude-mail", "claude-mail", false},
		{"confined empty env refused", "/r", "", "x", "", true},
		{"unconfined mismatch warns", "", "a", "b", "b", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(bodyFileRootEnv, tc.root)
			t.Setenv("SIRSI_AGENT_ID", tc.envID)
			got, how := resolveCurrentAgent(t.TempDir(), tc.override)
			if got != tc.want {
				t.Fatalf("got %q (%s), want %q", got, how, tc.want)
			}
			if tc.wantRefusal && !strings.Contains(how, "refused") {
				t.Errorf("reason %q lacks \"refused\"", how)
			}
		})
	}
}

func TestConfinedRouterShowScope(t *testing.T) {
	tests := []struct {
		name     string
		root     string
		item     work.Item
		wantErr  bool
		wantGet  bool
		wantShow bool
	}{
		{"confined to-me", "/r", work.Item{To: "claude-mail", From: "ra"}, false, true, true},
		{"confined from-me", "/r", work.Item{To: "ra", From: "claude-mail"}, false, true, true},
		{"confined other", "/r", work.Item{To: "claude-home", From: "ra"}, true, true, false},
		{"unconfined", "", work.Item{To: "claude-home", From: "ra"}, false, false, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(bodyFileRootEnv, tc.root)
			t.Setenv("SIRSI_AGENT_ID", "claude-mail")
			var gets, shows int
			cmd := newRouterShowCmd(
				func(string) (string, error) { shows++; return "MD", nil },
				func(string) (work.Item, error) { gets++; return tc.item, nil },
			)
			var out bytes.Buffer
			cmd.SetOut(&out)
			err := cmd.RunE(cmd, []string{"id"})
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
			if (gets > 0) != tc.wantGet {
				t.Errorf("get calls = %d, wantGet %v", gets, tc.wantGet)
			}
			if (shows > 0) != tc.wantShow {
				t.Errorf("show calls = %d, wantShow %v", shows, tc.wantShow)
			}
			if tc.wantShow && out.String() != "MD" {
				t.Errorf("output %q", out.String())
			}
		})
	}
}

func TestConfinedProofPath(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	for _, p := range []string{filepath.Join(root, "p.json"), filepath.Join(outside, "o.json")} {
		if err := os.WriteFile(p, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(root, "link.json")
	if err := os.Symlink(filepath.Join(outside, "o.json"), link); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name, env, proof string
		wantErr          bool
	}{
		{"absolute inside", root, filepath.Join(root, "p.json"), false},
		{"absolute outside", root, filepath.Join(outside, "o.json"), true},
		{"relative", root, "p.json", true},
		{"dotdot escape", root, filepath.Join(root, "..", filepath.Base(outside), "o.json"), true},
		{"symlink escape", root, link, true},
		{"unconfined", "", "/etc/passwd", false},
		{"unconfined relative", "", "p.json", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(bodyFileRootEnv, tc.env)
			if err := confineProofPath(tc.proof); (err != nil) != tc.wantErr {
				t.Fatalf("err=%v wantErr=%v", err, tc.wantErr)
			}
		})
	}
}

// runRouterCmd parses args into cmd's real flags and runs it, restoring every flag afterwards.
func runRouterCmd(t *testing.T, cmd *cobra.Command, args ...string) error {
	t.Helper()
	type saved struct {
		value   string
		changed bool
	}
	prior := map[string]saved{}
	cmd.Flags().VisitAll(func(f *pflag.Flag) { prior[f.Name] = saved{f.Value.String(), f.Changed} })
	t.Cleanup(func() {
		cmd.Flags().VisitAll(func(f *pflag.Flag) {
			_ = f.Value.Set(prior[f.Name].value)
			f.Changed = prior[f.Name].changed
		})
	})
	if err := cmd.ParseFlags(args); err != nil {
		t.Fatal(err)
	}
	return cmd.RunE(cmd, cmd.Flags().Args())
}

// respond must refuse a non-recipient BEFORE sending: the store gains no response item.
func TestRespondNonRecipientSendsNothing(t *testing.T) {
	f := entryfixture.New(t, entryfixture.Cases()[0])
	reg := filepath.Join(os.Getenv("SIRSI_ROUTER_REPO"), ".agents", "idea-router", "agents.json")
	if err := os.WriteFile(reg, []byte(`{"agents":{`+
		`"completion-entry-fixture":{"id":"completion-entry-fixture","type":"codex","repo":"/owned-fixture","workstream":"fixture","wake":{"mechanism":"none"}},`+
		`"bystander":{"id":"bystander","type":"codex","repo":"/owned-fixture","workstream":"fixture","wake":{"mechanism":"none"}}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SIRSI_AGENT_ID", "bystander")
	before, err := f.Store.ListAll(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	err = runRouterCmd(t, routerRespondCmd, "--agent", "bystander", "--result", "not mine", f.ID)
	if err == nil || !strings.Contains(err.Error(), "nothing sent") {
		t.Fatalf("want pre-send refusal, got %v", err)
	}
	after, err := f.Store.ListAll(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != len(before) {
		t.Fatalf("refused respond still sent: %d items before, %d after", len(before), len(after))
	}
}

// In a confined lane, close --proof outside the lane root is refused and the item stays open,
// even though the proof itself is valid (the "completed" fixture case closes when unconfined).
func TestCloseConfinedProofOutsideRootRefused(t *testing.T) {
	f := entryfixture.New(t, entryfixture.Cases()[0])
	t.Setenv(bodyFileRootEnv, t.TempDir())
	before, err := f.Store.Get(f.ID)
	if err != nil {
		t.Fatal(err)
	}
	err = runRouterCmd(t, routerCloseCmd, "--agent", entryfixture.Agent, "--proof", f.Proof, "--result", "done", f.ID)
	if err == nil || !strings.Contains(err.Error(), "--proof must be a file inside") {
		t.Fatalf("want confined --proof refusal, got %v", err)
	}
	f.AssertUnchanged(t, before)
}
