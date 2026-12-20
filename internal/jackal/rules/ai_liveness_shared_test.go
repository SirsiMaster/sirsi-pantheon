package rules

import (
	"path/filepath"
	"testing"
)

// The two models shared across every Mac stay live on a Mac whose conf is
// missing or names a different model.
func TestSirsiGemmaLivePaths_SharedModelsAlwaysLive(t *testing.T) {
	tmp := t.TempDir() // no ~/.sirsi/gemma-model.conf at all
	got := sirsiGemmaLivePaths(tmp)
	hub := filepath.Join(tmp, ".cache", "huggingface", "hub")
	for _, want := range []string{
		filepath.Join(hub, "models--sirsi--gemma-4-12B-it-abliterated-8bit"),
		filepath.Join(hub, "models--sirsi--Qwen4-35B-A3B-abliterated-4bit-g64"),
	} {
		found := false
		for _, p := range got {
			found = found || p == want
		}
		if !found {
			t.Errorf("sirsiGemmaLivePaths(no conf) = %v, missing shared model %q", got, want)
		}
	}
}
