package apollo

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFriendlyModel(t *testing.T) {
	for id, want := range map[string][2]string{
		"sirsi/gemma-4-12B-it-abliterated-8bit":    {"Gemma 4 12B (8-bit)", "abliterated"},
		"mlx-community/gemma-4-12B-it-8bit":        {"Gemma 4 12B (8-bit)", "original"},
		"sirsi/Qwen3.8-27B-abliterated-4bit":       {"Qwen 3.8 27B (4-bit)", "abliterated"},
		"mlx-community/Qwen3.5-9B-4bit":            {"Qwen 3.5 9B (4-bit)", "original"},
		"mlx-community/Qwen3.8-27B-MTP-8bit":       {"Qwen 3.8 27B MTP (8-bit)", "helper"},
		"sirsi-apollo/gemma-4-12B-it-qat-q4g32":    {"Gemma 4 12B (4-bit, quantization-aware)", "original"},
		"sirsi-comparators/unsloth-gemma4-12b-qat": {"Gemma 4 12B (quantization-aware), Unsloth build", "comparison"},
		"sirsi-apollo/gemma31-q8-f5f3dc92":         {"Gemma 4 31B (8-bit) — two-Mac split weights", "original"},
	} {
		if f := friendlyModel(id); f.Name != want[0] || f.Variant != want[1] {
			t.Errorf("%s = %q/%q, want %q/%q", id, f.Name, f.Variant, want[0], want[1])
		}
	}
}

// Shapes copied from the live Apollo 2.3.15 router on the M5 (11-28).
func TestReadOverviewFromRouter(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"mlx-community/gemma-4-12B-it-8bit","model":"mlx-community/gemma-4-12B-it-8bit","engine":"apollo:2.3.15","backend":"apollo","exact":true,"default":true},{"id":"sirsi/gemma-4-12B-it-abliterated-8bit","model":"sirsi/gemma-4-12B-it-abliterated-8bit","engine":"apollo:2.3.15","backend":"apollo","exact":true,"default":true},{"id":"mlx-community/Qwen3.5-9B-4bit","model":"mlx-community/Qwen3.5-9B-4bit","engine":"apollo:2.3.15","backend":"apollo-qwen","exact":true,"default":true},{"id":"mlx-community/gemma-4-12B-it-4bit","model":"mlx-community/gemma-4-12B-it-4bit","engine":"apple-mlx:0.32.4","backend":"mlx-lm","exact":false,"default":true}]}`))
		case "/v1/deployments":
			_, _ = w.Write([]byte(`[{"name":"Apollo 12B Flash","model":"sirsi/gemma-4-12B-it-abliterated-8bit@apollo:2.3.14","engine":"apollo:2.3.14","mode":"flash","default":true,"state":"standby","self_test":{"ok":true,"tok_s":67.9}}]`))
		case "/v1/activity":
			_, _ = w.Write([]byte(`{"active":[],"recent":[{"model":"x@apple-mlx:0.32.4","engine":"apple-mlx:0.32.4","phase":"done","decode_tok_s":0,"ended_at":20},{"model":"mlx-community/Qwen3.8-27B-4bit","engine":"apollo:2.3.15","mode":"plain","phase":"done","decode_tok_s":30.84,"ended_at":10}]}`))
		case "/v1/fleet":
			_, _ = w.Write([]byte(`{"machine":"m5","fleet":{"machines":{"m5":{"online":true,"system":{"chip":"Apple M5 Max","memory_gb":48},"app":{"present":true,"version":"2.3.15"},"services":[{"label":"ai.sirsi.apollo.service","healthy":true}],"deployments":[{"name":"Apollo 12B Flash","state":"standby"}]},"m1":{"online":true,"system":{"chip":"Apple M1 Pro","memory_gb":16},"app":{"version":"2.3.15"}}}}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	old := RouterBase
	RouterBase = srv.URL
	defer func() { RouterBase = old }()

	home := t.TempDir()
	o := readOverview(home, []string{filepath.Join(home, "Applications", "Apollo.app")})
	if o.State != "running" || o.Version != "2.3.15" || o.Headline != "Apollo 2.3.15 is running on this Mac" {
		t.Fatalf("%+v", o)
	}
	if o.DefaultModel == nil || o.DefaultModel.ID != "sirsi/gemma-4-12B-it-abliterated-8bit" || o.DefaultModel.Variant != "abliterated" {
		t.Fatalf("default model = %+v", o.DefaultModel)
	}
	if o.LastAnswer != nil { // the only Apollo answer is hours old and too short to measure
		t.Fatalf("last answer = %+v", o.LastAnswer)
	}
	if len(o.Machines) != 2 || !o.Machines[0].ThisMac || o.Machines[0].Name != "M5 (this Mac)" || !o.Machines[0].ServiceHealthy {
		t.Fatalf("machines = %+v", o.Machines)
	}
	var names []string
	for _, m := range o.Modes {
		names = append(names, m.Name)
		for _, claim := range []string{"same answer", "every time", "matches apple's mlx output exactly", "identical to apple's mlx"} {
			if strings.Contains(strings.ToLower(m.Detail), claim) {
				t.Errorf("mode %s makes an unqualified output claim: %q", m.ID, m.Detail)
			}
		}
	}
	if strings.Join(names, ",") != "Plain,Flash,Flash-Max,MLX-certified" || !o.Modes[1].Default || o.Modes[0].Default ||
		strings.Join(o.Modes[0].For, ",") != "Gemma,Qwen" || strings.Join(o.Modes[2].For, ",") != "Qwen" {
		t.Fatalf("modes = %+v", o.Modes)
	}
}

func TestFallbackMachineIsNamedThisMacOnce(t *testing.T) {
	if m := machineFrom("this-mac", fleetMachine{}, true); m.Name != "This Mac" {
		t.Fatalf("name = %q", m.Name)
	}
}

func TestReadOverviewRouterDown(t *testing.T) {
	old := RouterBase
	RouterBase = "http://127.0.0.1:1"
	defer func() { RouterBase = old }()
	home := t.TempDir()
	o := readOverview(home, []string{filepath.Join(home, "Applications", "Apollo.app")})
	if o.State != "not_installed" || !strings.Contains(o.Advice, "Install Apollo") {
		t.Fatalf("%+v", o)
	}
}

func TestReadOverviewDoesNotCallPresentAppUninstalledWhenFleetStateMissing(t *testing.T) {
	old := RouterBase
	RouterBase = "http://127.0.0.1:1"
	defer func() { RouterBase = old }()
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, "Applications", "Apollo.app"), 0700); err != nil {
		t.Fatal(err)
	}
	o := ReadOverview(home)
	if o.State != "unknown" || strings.Contains(o.Advice, "Install Apollo") {
		t.Fatalf("present but unverified app was reported absent: %+v", o)
	}
}

func TestReadOverviewDoesNotCallInaccessibleLocationAbsent(t *testing.T) {
	old := RouterBase
	RouterBase = "http://127.0.0.1:1"
	defer func() { RouterBase = old }()
	home := t.TempDir()
	parent := filepath.Join(home, "not-a-directory")
	if err := os.WriteFile(parent, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	o := readOverview(home, []string{filepath.Join(parent, "Apollo.app")})
	if o.State != "unknown" {
		t.Fatalf("unreadable location was reported absent: %+v", o)
	}
}

func TestRecentSpeedIsTheMedianOfMeasurableAnswersInTheLastHour(t *testing.T) {
	now := time.Unix(1795920000, 0)
	row := func(tok int, speed float64, ago time.Duration) activityRow {
		return activityRow{Model: "sirsi/gemma-4-12B-it-abliterated-8bit", Engine: "apollo:2.3.15", Phase: "done", OutputTokens: tok, TokS: speed, EndedAt: float64(now.Add(-ago).Unix())}
	}
	rows := []activityRow{row(1, 1.0, time.Minute), row(64, 60, 2*time.Minute), row(200, 70, 5*time.Minute), row(40, 66, 10*time.Minute), row(500, 99, 2*time.Hour)}
	if a := recentSpeed(rows, now); a == nil || a.TokensPerSecond != 66 || a.Answers != 3 {
		t.Fatalf("speed = %+v", a)
	}
	if a := recentSpeed(rows[:1], now); a != nil {
		t.Fatalf("a 1-token answer must not produce a speed: %+v", a)
	}
}

func TestRecipeNamesAndUninstalledDeployments(t *testing.T) {
	for _, id := range []string{"gemma4--12b", "gemma4-", "gemma4--"} {
		if got := recipeName(id); got != id {
			t.Errorf("malformed recipe %q = %q, want unchanged", id, got)
		}
	}
	for id, want := range map[string]string{"gemma4-12b-4bit": "Gemma 4 12B (4-bit)", "qwen3-8b": "Qwen 3 8B", "gemma4-e4b": "Gemma 4 E4B", "gemma4-12b-flash": "Gemma 4 12B Flash", "Apollo 12B Flash": "Apollo 12B Flash"} {
		if got := recipeName(id); got != want {
			t.Errorf("%s = %q, want %q", id, got, want)
		}
	}
	var m fleetMachine
	if err := json.Unmarshal([]byte(`{"deployments":[{"name":"gemma4-12b-4bit","state":"standby","self_test_ok":false},{"name":"gemma4-e4b","state":"standby"},{"name":"qwen3-8b","state":"standby","self_test_ok":true}],"recipes":[{"name":"gemma4-12b-4bit","cached":true},{"name":"gemma4-e4b","cached":false},{"name":"qwen3-8b","cached":true}]}`), &m); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(machineFrom("m1", m, false).Deployments, "; ")
	if got != "Gemma 4 12B (4-bit) (standby, self-test failing); Gemma 4 E4B: model not installed; Qwen 3 8B (standby)" {
		t.Fatal(got)
	}
}
