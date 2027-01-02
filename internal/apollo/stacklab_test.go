package apollo

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadStackLabStore(t *testing.T) {
	router := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"sirsi/gemma-4-12B-it-abliterated-8bit@apollo:2.3.15","model":"sirsi/gemma-4-12B-it-abliterated-8bit","engine":"apollo:2.3.15","backend":"apollo","exact":true}]}`))
		case "/v1/deployments":
			_, _ = w.Write([]byte(`[{"name":"Apollo 12B Flash","model":"sirsi/gemma-4-12B-it-abliterated-8bit@apollo:2.3.15","engine":"apollo:2.3.15","mode":"flash","default":true}]`))
		case "/v1/engines":
			_, _ = w.Write([]byte(`{"data":[{"id":"apollo:2.3.15","kind":"apollo","version":"2.3.15","exact":true},{"id":"apple-mlx:0.32.4","kind":"mlx-lm","version":"0.32.4","exact":false}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer router.Close()
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusUnauthorized) }))
	defer hub.Close()
	old := RouterBase
	RouterBase = router.URL
	defer func() { RouterBase = old }()

	home := t.TempDir()
	root := filepath.Join(home, ".sirsi", "stacklab")
	snap := filepath.Join(root, "models", "models--sirsi--gemma-4-12B-it-abliterated-8bit", "snapshots", "abc")
	empty := filepath.Join(root, "models", "models--mlx-community--returned", "snapshots", "def")
	for _, d := range []string{snap, empty} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	write := func(path, body string) {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(snap, "model.safetensors"), strings.Repeat("x", 2<<20))
	write(filepath.Join(root, "account.json"), `{"token":"never-read","hub_urls":["`+hub.URL+`"],"mercury_src":"studio:/hub"}`)
	write(filepath.Join(root, "checkouts.jsonl"), `{"ts":"2026-11-29T01:00:00Z","op":"checkout","repo":"sirsi/gemma-4-12B-it-abliterated-8bit","bytes":12684783100}
{"ts":"2026-11-29T01:01:00Z","op":"return","repo":"x/y"}
`)

	// A job whose .json still says "running" but whose lock nobody holds was killed: not "Copying now".
	if err := os.MkdirAll(filepath.Join(root, "jobs"), 0o700); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(root, "jobs", "d66db90b48e9e102.json"), `{"ref":"sirsi-apollo/gemma31-q8-f5f3dc92@97cb71ed","state":"running"}`)
	write(filepath.Join(root, "jobs", "d66db90b48e9e102.lock"), "")

	s := ReadStackLabStore(home)
	if len(s.MovingNow) != 0 {
		t.Fatalf("dead job shown as copying: %+v", s.MovingNow)
	}
	if len(s.Models) != 1 || !s.Models[0].ApolloDefault || s.Models[0].Variant != "abliterated" || s.Models[0].ServedBy[0] != "Apollo 2.3.15" {
		t.Fatalf("models = %+v", s.Models)
	}
	if !s.Hub.Reachable || !s.Hub.ViaMercury || s.Advice != "" {
		t.Fatalf("hub = %+v advice %q", s.Hub, s.Advice)
	}
	if len(s.RecentCopies) != 1 || len(s.Engines) != 2 || s.Engines[1].Name != "Apple MLX 0.32.4" {
		t.Fatalf("copies %+v engines %+v", s.RecentCopies, s.Engines)
	}
	if strings.Contains(strings.ToLower(s.Engines[0].Description), "same answer every time") {
		t.Fatalf("engine description makes an unqualified repeatability claim: %q", s.Engines[0].Description)
	}
}
