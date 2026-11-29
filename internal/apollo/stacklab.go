package apollo

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// StackLabStore is the plain-English answer to "what is in this Mac's Stack
// Lab": the models in ~/.sirsi/stacklab/models, the hub it copies from, copies
// in flight, and the engines Apollo can run. `sirsi stacklab store` and the
// Pantheon Stack Lab screen render it.
type StackLabStore struct {
	SchemaVersion string        `json:"schema_version"`
	Headline      string        `json:"headline"`
	Advice        string        `json:"advice,omitempty"`
	StoreDir      string        `json:"store_dir"`
	TotalBytes    int64         `json:"total_bytes"`
	Models        []StoreModel  `json:"models"`
	Hub           StoreHub      `json:"hub"`
	MovingNow     []StoreCopy   `json:"moving_now"`
	RecentCopies  []StoreCopy   `json:"recent_copies"`
	Engines       []StoreEngine `json:"engines"`
	ReadAt        time.Time     `json:"read_at"`
}

type StoreModel struct {
	FriendlyModel
	SizeBytes     int64    `json:"size_bytes"`
	ApolloDefault bool     `json:"apollo_default"`
	ServedBy      []string `json:"served_by"`
}

type StoreHub struct {
	URLs       []string `json:"urls"`
	Reachable  bool     `json:"reachable"`
	URL        string   `json:"url,omitempty"`
	ViaMercury bool     `json:"via_mercury"`
	Detail     string   `json:"detail"`
}

type StoreCopy struct {
	Model string `json:"model"`
	Bytes int64  `json:"bytes,omitempty"`
	When  string `json:"when"`
	State string `json:"state"`
}

type StoreEngine struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Exact       bool   `json:"exact"`
	Description string `json:"description"`
}

// ReadStackLabStore never reads or forwards the Stack Lab account token: the
// hub check is an unauthenticated request, and any HTTP answer means "reachable".
func ReadStackLabStore(home string) StackLabStore {
	root := filepath.Join(home, ".sirsi", "stacklab")
	s := StackLabStore{SchemaVersion: "stacklab-store/v1", StoreDir: filepath.Join(root, "models"),
		Models: []StoreModel{}, MovingNow: []StoreCopy{}, RecentCopies: []StoreCopy{}, Engines: []StoreEngine{}, ReadAt: time.Now().UTC()}

	defaultID := ""
	if o := ReadOverview(home); o.DefaultModel != nil {
		defaultID = o.DefaultModel.ID
	}
	servedBy := map[string][]string{}
	var models struct {
		Data []routerModel `json:"data"`
	}
	if getJSON("/v1/models", &models) == nil {
		for _, m := range models.Data {
			if !strings.Contains(m.ID, "@") {
				continue
			}
			servedBy[m.Model] = append(servedBy[m.Model], engineName(m.Engine))
		}
	}

	entries, _ := os.ReadDir(s.StoreDir)
	for _, e := range entries {
		name, ok := strings.CutPrefix(e.Name(), "models--")
		if !ok || !e.IsDir() {
			continue
		}
		id := strings.Replace(name, "--", "/", 1)
		size := dirSize(filepath.Join(s.StoreDir, e.Name()))
		if size < 1<<20 { // an emptied (returned) or just-started checkout
			continue
		}
		m := StoreModel{FriendlyModel: *friendlyModel(id), SizeBytes: size, ApolloDefault: id == defaultID, ServedBy: servedBy[id]}
		if m.ServedBy == nil {
			m.ServedBy = []string{}
		}
		s.Models = append(s.Models, m)
		s.TotalBytes += size
	}
	sort.Slice(s.Models, func(i, j int) bool {
		if s.Models[i].ApolloDefault != s.Models[j].ApolloDefault {
			return s.Models[i].ApolloDefault
		}
		return s.Models[i].Name < s.Models[j].Name
	})

	s.Hub = readHub(root)
	s.MovingNow, s.RecentCopies = readCopies(root)
	s.Engines = readEngines()

	noun := "models"
	if len(s.Models) == 1 {
		noun = "model"
	}
	s.Headline = fmt.Sprintf("%d %s on this Mac (%.0f GB)", len(s.Models), noun, float64(s.TotalBytes)/1e9)
	switch {
	case len(s.Hub.URLs) == 0:
		s.Advice = "This Mac has no Stack Lab account, so it cannot copy new models. Set it up from Apollo › Fleet Care."
	case !s.Hub.Reachable:
		s.Advice = "The hub is not answering, so new models cannot be copied right now. Models already here keep working."
	}
	return s
}

func dirSize(dir string) int64 {
	var total int64
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if info, err := d.Info(); err == nil {
				total += info.Size()
			}
		}
		return nil
	})
	return total
}

func readHub(root string) StoreHub {
	// Only the non-secret fields of account.json are decoded.
	var account struct {
		HubURLs    []string `json:"hub_urls"`
		MercurySrc string   `json:"mercury_src"`
	}
	h := StoreHub{URLs: []string{}}
	if b, err := os.ReadFile(filepath.Join(root, "account.json")); err == nil && json.Unmarshal(b, &account) == nil { //nolint:gosec // fixed path under home
		h.URLs = append(h.URLs, account.HubURLs...)
		h.ViaMercury = account.MercurySrc != ""
	}
	client := &http.Client{Timeout: 2 * time.Second}
	for _, u := range h.URLs {
		resp, err := client.Get(strings.TrimRight(u, "/") + "/hub/v1/whoami")
		if err == nil {
			_ = resp.Body.Close()
			h.Reachable, h.URL = true, u
			break
		}
	}
	switch {
	case len(h.URLs) == 0:
		h.Detail = "No hub is set up for this Mac."
	case h.Reachable && h.ViaMercury:
		h.Detail = "Reachable. New models are copied from the Studio's master library over Mercury (Thunderbolt), checked file by file."
	case h.Reachable:
		h.Detail = "Reachable. New models are copied from the hub and checked file by file."
	default:
		h.Detail = "Not answering right now."
	}
	return h
}

func readCopies(root string) (moving, recent []StoreCopy) {
	moving, recent = []StoreCopy{}, []StoreCopy{}
	jobs, _ := filepath.Glob(filepath.Join(root, "jobs", "*.json"))
	for _, path := range jobs {
		info, err := os.Stat(path)
		// A job runs exactly while its .lock is flocked (apollo-router checkout_job.go). The .json alone lies when
		// the job was killed: 2.3.17 M5 showed a dead copy as "Copying now … (running)".
		if err != nil || !jobLockHeld(strings.TrimSuffix(path, ".json")+".lock") {
			continue
		}
		var job struct {
			Ref   string `json:"ref"`
			State string `json:"state"`
		}
		b, err := os.ReadFile(path) //nolint:gosec // path under ~/.sirsi/stacklab/jobs
		if err != nil || json.Unmarshal(b, &job) != nil || job.State == "verified" || job.State == "failed" || job.State == "done" {
			continue
		}
		moving = append(moving, StoreCopy{Model: friendlyModel(baseRef(job.Ref)).Name, When: info.ModTime().Format(time.RFC3339), State: job.State})
	}

	f, err := os.Open(filepath.Join(root, "checkouts.jsonl"))
	if err != nil {
		return moving, recent
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		var ev struct {
			TS    string `json:"ts"`
			Op    string `json:"op"`
			Repo  string `json:"repo"`
			Bytes int64  `json:"bytes"`
		}
		if json.Unmarshal(sc.Bytes(), &ev) != nil || ev.Op != "checkout" || ev.Bytes < 1<<20 {
			continue
		}
		recent = append(recent, StoreCopy{Model: friendlyModel(ev.Repo).Name, Bytes: ev.Bytes, When: ev.TS, State: "copied"})
	}
	if len(recent) > 5 {
		recent = recent[len(recent)-5:]
	}
	for i, j := 0, len(recent)-1; i < j; i, j = i+1, j-1 { // newest first
		recent[i], recent[j] = recent[j], recent[i]
	}
	return moving, recent
}

func baseRef(ref string) string {
	model, _, _ := strings.Cut(ref, "@")
	return model
}

func readEngines() []StoreEngine {
	var engines struct {
		Data []struct {
			ID      string `json:"id"`
			Kind    string `json:"kind"`
			Version string `json:"version"`
			Exact   bool   `json:"exact"`
		} `json:"data"`
	}
	out := []StoreEngine{}
	if getJSON("/v1/engines", &engines) != nil {
		return out
	}
	for _, e := range engines.Data {
		desc := "Comparison engine. Its answers can differ run to run."
		if e.Exact {
			desc = "Apollo's own engine. Same answer every time."
		} else if e.Kind == "mlx-lm" {
			desc = "Apple's MLX, the reference Apollo is checked against."
		}
		out = append(out, StoreEngine{ID: e.ID, Name: engineName(e.ID), Exact: e.Exact, Description: desc})
	}
	return out
}

// engineName turns "apollo:2.3.15" into "Apollo 2.3.15", "apple-mlx:0.32.4"
// into "Apple MLX 0.32.4" and "omlx:0.7.0" into "oMLX 0.7.0".
func engineName(id string) string {
	kind, version, _ := strings.Cut(id, ":")
	names := map[string]string{"apollo": "Apollo", "apple-mlx": "Apple MLX", "omlx": "oMLX"}
	if n, ok := names[kind]; ok {
		kind = n
	}
	return strings.TrimSpace(kind + " " + version)
}
