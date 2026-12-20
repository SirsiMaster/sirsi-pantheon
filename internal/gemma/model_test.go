package gemma

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestResolveModel(t *testing.T) {
	const other = "mlx-community/gemma-4-31B-it-qat-4bit"
	const qwen = "sirsi/Qwen4-35B-A3B-abliterated-4bit-g64"
	const small = "mlx-community/gemma-4-4B-it-4bit"
	list := func(ids ...string) string {
		s := `{"data":[`
		for i, id := range ids {
			if i > 0 {
				s += ","
			}
			s += `{"id":"` + id + `"}`
		}
		return s + `]}`
	}
	cases := []struct {
		name  string
		body  string // "" = server down
		conf  string
		env   string
		flag  string
		large bool
		want  string
	}{
		{name: "constant present, with engine duplicates", body: list(qwen+"@apollo:2.3.33", other, SharedModel+"@apollo:2.3.33", SharedModel, qwen), want: SharedModel},
		{name: "only another gemma present", body: list(qwen, other), want: other},
		{name: "engine-suffixed gemma alone is not a plain id", body: list(qwen, other+"@apollo:2.3.33"), want: SharedModel},
		{name: "only Qwen present falls through to the constant", body: list(qwen), want: SharedModel},
		{name: "only Qwen present falls through to the conf", body: list(qwen), conf: "mlx-community/some-conf-model\n", want: "mlx-community/some-conf-model"},
		{name: "conf names a listed smaller Gemma: conf wins", body: list(SharedModel, small), conf: small + "\n", want: small},
		{name: "conf names an unlisted model: shared Gemma wins", body: list(SharedModel, small), conf: "mlx-community/some-conf-model\n", want: SharedModel},
		{name: "conf names an unlisted model, other Gemma only: that Gemma wins", body: list(qwen, other), conf: "mlx-community/some-conf-model\n", want: other},
		{name: "Apollo down: conf wins", conf: small + "\n", want: small},
		{name: "server down falls through to the conf", conf: "mlx-community/some-conf-model\n", want: "mlx-community/some-conf-model"},
		{name: "server down, no conf, the constant", want: SharedModel},
		{name: "malformed JSON falls through", body: "{not json", want: SharedModel},
		{name: "env override wins over Apollo", body: list(SharedModel), env: "env/model", conf: "c/m", want: "env/model"},
		{name: "flag wins over env", body: list(SharedModel), env: "env/model", flag: "flag/model", want: "flag/model"},
		{name: "--max conf wins over Apollo", body: list(SharedModel), large: true, want: "max/model"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("GEMMA_MODEL", c.env)
			if err := os.MkdirAll(filepath.Join(home, ".sirsi"), 0o755); err != nil {
				t.Fatal(err)
			}
			if c.conf != "" {
				if err := os.WriteFile(filepath.Join(home, ".sirsi", "gemma-model.conf"), []byte(c.conf), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if c.large {
				if err := os.WriteFile(filepath.Join(home, ".sirsi", "gemma-model-max.conf"), []byte("max/model\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}

			var mu sync.Mutex
			var seen []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				seen = append(seen, r.Method+" "+r.URL.Path)
				mu.Unlock()
				_, _ = w.Write([]byte(c.body))
			}))
			u, _ := url.Parse(srv.URL)
			if err := os.WriteFile(filepath.Join(home, ".sirsi", "gemma-server.port"), []byte(u.Port()+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if c.body == "" {
				srv.Close() // port file now points at a dead port
			} else {
				defer srv.Close()
			}

			if got := ResolveModel(home, c.flag, c.large); got != c.want {
				t.Fatalf("ResolveModel = %q, want %q", got, c.want)
			}
			mu.Lock()
			defer mu.Unlock()
			for _, s := range seen {
				if s != "GET /v1/models" {
					t.Fatalf("resolving a name made request %q; only GET /v1/models is allowed", s)
				}
			}
		})
	}
}
