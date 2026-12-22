package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
