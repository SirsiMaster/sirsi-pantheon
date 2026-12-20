package main

import (
	"os"
	"path/filepath"
	"testing"
)

// A non-empty conf beats the selected profile's model; the profile's model is
// used only when no flag, env or conf is set.
func TestGemmaSelectedLocalEndpointConfBeatsProfile(t *testing.T) {
	const shared = "sirsi/gemma-4-12B-it-abliterated-8bit"
	const profileModel = "mlx-community/gemma-4-12B-it-8bit"
	for _, c := range []struct{ name, conf, want string }{
		{"conf beats profile", shared + "\n", shared},
		{"no conf: profile model", "", profileModel},
		{"blank conf: profile model", "  \n", profileModel},
	} {
		t.Run(c.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("GEMMA_MODEL", "")
			old := gemmaModelFlag
			gemmaModelFlag = ""
			t.Cleanup(func() { gemmaModelFlag = old })
			if err := os.MkdirAll(filepath.Join(home, ".sirsi"), 0o755); err != nil {
				t.Fatal(err)
			}
			if c.conf != "" {
				if err := os.WriteFile(filepath.Join(home, ".sirsi", "gemma-model.conf"), []byte(c.conf), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			profile := filepath.Join(t.TempDir(), "selected.json")
			if err := os.WriteFile(profile, []byte(`{"endpoint":"http://127.0.0.1:8477/v1","model":"`+profileModel+`","context_tokens":4096,"output_tokens":1024,"streaming":false,"request_timeout_seconds":510}`), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("SIRSI_LOCAL_PROFILE", profile)
			base, model := gemmaSelectedLocalEndpoint(home)
			if base == "" || model != c.want {
				t.Fatalf("gemmaSelectedLocalEndpoint = (%q, %q), want model %q", base, model, c.want)
			}
		})
	}
}
