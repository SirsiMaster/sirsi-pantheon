package apollo

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// RouterBase is the installed Apollo app's local router (Apollo 2.x). Every
// Mac with Apollo serves it on loopback; tests point it at a fake server.
var RouterBase = "http://127.0.0.1:8520"

// Overview is the plain-English answer to "is Apollo working on this Mac,
// what is it running, and how fast is it": the Pantheon Apollo screen and
// `sirsi apollo overview` render it. Every number comes from Apollo itself.
type Overview struct {
	SchemaVersion  string            `json:"schema_version"`
	State          string            `json:"state"` // running | not_running | not_installed
	Headline       string            `json:"headline"`
	Advice         string            `json:"advice,omitempty"`
	Version        string            `json:"version,omitempty"`
	Endpoint       string            `json:"endpoint"`
	DefaultModel   *FriendlyModel    `json:"default_model,omitempty"`
	Deployment     *OverviewDeploy   `json:"default_deployment,omitempty"`
	Modes          []OverviewMode    `json:"modes"`
	LastAnswer     *OverviewAnswer   `json:"last_answer,omitempty"`
	ActiveRequests int               `json:"active_requests"`
	Machines       []OverviewMachine `json:"machines"`
	ReadAt         time.Time         `json:"read_at"`
	Sources        map[string]string `json:"sources"`
}

type FriendlyModel struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Variant     string `json:"variant"` // abliterated | original
	VariantNote string `json:"variant_note"`
}

type OverviewDeploy struct {
	Name         string   `json:"name"`
	Mode         string   `json:"mode"`
	State        string   `json:"state"`
	SelfTestOK   *bool    `json:"self_test_ok,omitempty"`
	SelfTestTokS *float64 `json:"self_test_tokens_per_second,omitempty"`
}

type OverviewMode struct {
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	Detail  string   `json:"detail"`
	Default bool     `json:"default"`
	For     []string `json:"for,omitempty"`
}

type OverviewAnswer struct {
	Model           string  `json:"model"`
	Mode            string  `json:"mode,omitempty"`
	TokensPerSecond float64 `json:"tokens_per_second"`
	EndedAt         int64   `json:"ended_at"`
}

type OverviewMachine struct {
	ID             string   `json:"id"`
	Name           string   `json:"name"`
	ThisMac        bool     `json:"this_mac"`
	Chip           string   `json:"chip,omitempty"`
	MemoryGB       float64  `json:"memory_gb,omitempty"`
	Online         bool     `json:"online"`
	ApolloVersion  string   `json:"apollo_version,omitempty"`
	ServiceHealthy bool     `json:"service_healthy"`
	Deployments    []string `json:"deployments"`
	CheckedAt      string   `json:"checked_at,omitempty"`
}

// apolloModes are every Apollo mode, in display order. A Mac lists the ones
// its installed models can run (modesByBackend).
var apolloModes = []OverviewMode{
	{ID: "plain", Name: "Plain", Detail: "Standard mode. Same answer every time."},
	{ID: "flash", Name: "Flash", Detail: "Faster. Drafts ahead, and gives the same answer as Plain."},
	{ID: "flash-max", Name: "Flash-Max", Detail: "Fastest; same answer every time, but not identical to Apple's MLX."},
	{ID: "mlx-certified", Name: "MLX-certified", Detail: "Matches Apple's MLX output exactly, for checking results."},
}

// modesByBackend: Apollo's Gemma engine ("apollo") runs Plain and Flash; its
// Qwen engine ("apollo-qwen") runs Flash-Max (its default), MLX-certified and Plain.
var modesByBackend = map[string][]string{
	"apollo":      {"plain", "flash"},
	"apollo-qwen": {"plain", "flash-max", "mlx-certified"},
}

// availableModes lists the modes this Mac's exact Apollo routes can run, each
// with the model families it applies to (e.g. "Gemma", "Qwen").
func availableModes(models []routerModel, defaultMode string) []OverviewMode {
	families := map[string][]string{}
	for _, m := range models {
		if !m.Exact || strings.Contains(m.ID, "@") {
			continue
		}
		family, _, _ := strings.Cut(friendlyModel(m.Model).Name, " ")
		for _, mode := range modesByBackend[m.Backend] {
			if !contains(families[mode], family) {
				families[mode] = append(families[mode], family)
			}
		}
	}
	out := []OverviewMode{}
	for _, mode := range apolloModes {
		if f, ok := families[mode.ID]; ok {
			sort.Strings(f)
			mode.For = f
			mode.Default = mode.ID == strings.ToLower(defaultMode)
			out = append(out, mode)
		}
	}
	return out
}

func contains(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}

var overviewClient = &http.Client{Timeout: 3 * time.Second}

func getJSON(path string, into any) error {
	resp, err := overviewClient.Get(RouterBase + path)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: HTTP %d", path, resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(into)
}

type routerModel struct {
	ID      string `json:"id"`
	Model   string `json:"model"`
	Engine  string `json:"engine"`
	Backend string `json:"backend"`
	Exact   bool   `json:"exact"`
	Default bool   `json:"default"`
}

type routerDeployment struct {
	Name     string `json:"name"`
	Model    string `json:"model"`
	Engine   string `json:"engine"`
	Mode     string `json:"mode"`
	Default  bool   `json:"default"`
	State    string `json:"state"`
	SelfTest *struct {
		OK   *bool    `json:"ok"`
		TokS *float64 `json:"tok_s"`
	} `json:"self_test"`
}

type activityRow struct {
	Model   string  `json:"model"`
	Engine  string  `json:"engine"`
	Mode    string  `json:"mode"`
	Phase   string  `json:"phase"`
	TokS    float64 `json:"decode_tok_s"`
	EndedAt float64 `json:"ended_at"`
}

type fleetMachine struct {
	Online    bool   `json:"online"`
	CheckedAt string `json:"checked_at"`
	System    struct {
		Chip     string  `json:"chip"`
		MemoryGB float64 `json:"memory_gb"`
	} `json:"system"`
	App struct {
		Present bool   `json:"present"`
		Version string `json:"version"`
	} `json:"app"`
	Services []struct {
		Label   string `json:"label"`
		Healthy bool   `json:"healthy"`
	} `json:"services"`
	Deployments []struct {
		Name  string `json:"name"`
		State string `json:"state"`
	} `json:"deployments"`
}

// ReadOverview asks the installed Apollo router; when it is down it falls
// back to Fleet Care's last local state.json so the screen still says what
// is installed and what to do.
func ReadOverview(home string) Overview {
	o := Overview{SchemaVersion: "apollo-overview/v1", Endpoint: RouterBase + "/v1", Modes: []OverviewMode{},
		Machines: []OverviewMachine{}, ReadAt: time.Now().UTC(), Sources: map[string]string{}}

	var models struct {
		Data []routerModel `json:"data"`
	}
	if err := getJSON("/v1/models", &models); err != nil {
		o.Sources["models"] = err.Error()
		local, ok := readFleetState(home)
		if ok && local.App.Present {
			o.State, o.Version = "not_running", local.App.Version
			o.Headline = "Apollo " + local.App.Version + " is installed but not answering"
			o.Advice = "Open Apollo from your Applications folder. If it still does not answer, open Apollo › Fleet Care and choose Repair."
			o.Machines = append(o.Machines, machineFrom("this-mac", local, true))
		} else {
			o.State = "not_installed"
			o.Headline = "Apollo is not installed on this Mac"
			o.Advice = "Install Apollo from the Sirsi Stack Lab, then reopen this screen."
		}
		return o
	}
	o.Sources["models"] = "GET " + RouterBase + "/v1/models"
	o.State = "running"

	defaultMode := ""
	var deployments []routerDeployment
	if err := getJSON("/v1/deployments", &deployments); err == nil {
		o.Sources["deployments"] = "GET " + RouterBase + "/v1/deployments"
		for _, d := range deployments {
			if !d.Default {
				continue
			}
			dep := &OverviewDeploy{Name: d.Name, Mode: modeName(d.Mode), State: d.State}
			if d.SelfTest != nil {
				dep.SelfTestOK, dep.SelfTestTokS = d.SelfTest.OK, d.SelfTest.TokS
			}
			o.Deployment = dep
			o.DefaultModel = friendlyModel(baseModel(d.Model))
			o.Version = engineVersion(d.Engine)
			defaultMode = d.Mode
			break
		}
	}
	o.Modes = availableModes(models.Data, defaultMode)
	for _, m := range models.Data {
		v := engineVersion(m.Engine)
		if v == "" {
			continue
		}
		if o.Version == "" {
			o.Version = v
		}
		if o.DefaultModel == nil && m.Default && m.Exact && !strings.Contains(m.ID, "@") {
			o.DefaultModel = friendlyModel(m.Model)
		}
	}

	var activity struct {
		Active []activityRow `json:"active"`
		Recent []activityRow `json:"recent"`
	}
	if err := getJSON("/v1/activity", &activity); err == nil {
		o.Sources["activity"] = "GET " + RouterBase + "/v1/activity"
		o.ActiveRequests = len(activity.Active)
		var newest *activityRow
		for i := range activity.Recent {
			r := &activity.Recent[i]
			if r.Phase == "done" && r.TokS > 0 && engineVersion(r.Engine) != "" && (newest == nil || r.EndedAt > newest.EndedAt) {
				newest = r
			}
		}
		if newest != nil {
			o.LastAnswer = &OverviewAnswer{Model: friendlyModel(baseModel(newest.Model)).Name, Mode: modeName(newest.Mode), TokensPerSecond: newest.TokS, EndedAt: int64(newest.EndedAt)}
		}
	}

	var fleet struct {
		Machine string `json:"machine"`
		Fleet   struct {
			Machines map[string]fleetMachine `json:"machines"`
		} `json:"fleet"`
	}
	if err := getJSON("/v1/fleet", &fleet); err == nil && len(fleet.Fleet.Machines) > 0 {
		o.Sources["machines"] = "GET " + RouterBase + "/v1/fleet"
		for id, m := range fleet.Fleet.Machines {
			o.Machines = append(o.Machines, machineFrom(id, m, id == fleet.Machine))
		}
	} else if local, ok := readFleetState(home); ok {
		o.Sources["machines"] = "Fleet Care state.json"
		o.Machines = append(o.Machines, machineFrom("this-mac", local, true))
	}
	sort.Slice(o.Machines, func(i, j int) bool {
		if o.Machines[i].ThisMac != o.Machines[j].ThisMac {
			return o.Machines[i].ThisMac
		}
		return o.Machines[i].Name < o.Machines[j].Name
	})

	o.Headline = "Apollo " + o.Version + " is running on this Mac"
	if o.Version == "" {
		o.Headline = "Apollo is running on this Mac"
	}
	if o.Deployment != nil && o.Deployment.SelfTestOK != nil && !*o.Deployment.SelfTestOK {
		o.Advice = "Apollo's last self-test failed. Open Apollo › Fleet Care and choose Repair."
	}
	return o
}

func readFleetState(home string) (fleetMachine, bool) {
	var m fleetMachine
	b, err := os.ReadFile(filepath.Join(home, ".sirsi", "apollo", "fleet", "state.json")) //nolint:gosec // fixed path under home
	if err != nil || json.Unmarshal(b, &m) != nil {
		return m, false
	}
	return m, true
}

func machineFrom(id string, m fleetMachine, thisMac bool) OverviewMachine {
	out := OverviewMachine{ID: id, Name: machineName(id), ThisMac: thisMac, Chip: m.System.Chip, MemoryGB: m.System.MemoryGB,
		Online: m.Online, ApolloVersion: m.App.Version, CheckedAt: m.CheckedAt, Deployments: []string{}}
	if thisMac && out.Name != "This Mac" {
		out.Name += " (this Mac)"
	}
	for _, s := range m.Services {
		if s.Label == "ai.sirsi.apollo.service" {
			out.ServiceHealthy = s.Healthy
		}
	}
	for _, d := range m.Deployments {
		out.Deployments = append(out.Deployments, d.Name+" ("+d.State+")")
	}
	return out
}

func machineName(id string) string {
	switch strings.ToLower(id) {
	case "studio":
		return "Studio"
	case "this-mac":
		return "This Mac"
	}
	return strings.ToUpper(id)
}

func engineVersion(engine string) string {
	if v, ok := strings.CutPrefix(engine, "apollo:"); ok {
		return v
	}
	return ""
}

func baseModel(id string) string {
	model, _, _ := strings.Cut(id, "@")
	return model
}

func modeName(mode string) string {
	for _, m := range apolloModes {
		if strings.EqualFold(m.ID, mode) {
			return m.Name
		}
	}
	return mode
}

var (
	bitsPattern   = regexp.MustCompile(`(?i)-(\d+)bit$`)
	family        = regexp.MustCompile(`^(?i)(qwen|gemma|llama|glm)-?`)
	abliterated   = regexp.MustCompile(`(?i)-abliterated`)
	instructTuned = regexp.MustCompile(`(?i)-it(-|$)`)
)

// friendlyModel turns "sirsi/gemma-4-12B-it-abliterated-8bit" into
// "Gemma 4 12B (8-bit)" plus whether it is Sirsi's abliterated build.
func friendlyModel(id string) *FriendlyModel {
	f := &FriendlyModel{ID: id, Variant: "original", VariantNote: "The model maker's original weights."}
	name := id
	if _, after, ok := strings.Cut(name, "/"); ok {
		name = after
	}
	bits := ""
	if m := bitsPattern.FindStringSubmatch(name); m != nil {
		bits = " (" + m[1] + "-bit)"
		name = strings.TrimSuffix(name, m[0])
	}
	if strings.Contains(strings.ToLower(name), "abliterated") {
		f.Variant = "abliterated"
		f.VariantNote = "Sirsi's abliterated build: answers without the original model's built-in refusals."
		name = abliterated.ReplaceAllString(name, "")
	}
	name = instructTuned.ReplaceAllString(name, "$1")
	if m := family.FindStringSubmatch(name); m != nil {
		name = strings.ToUpper(m[1][:1]) + strings.ToLower(m[1][1:]) + "-" + name[len(m[0]):]
	}
	f.Name = strings.ReplaceAll(strings.ReplaceAll(name, "-", " "), "qat", "QAT") + bits
	switch org, _, _ := strings.Cut(id, "/"); {
	case strings.Contains(strings.ToUpper(name), "MTP"):
		f.Variant, f.VariantNote = "helper", "Speed-up helper for Flash-Max; not a chat model on its own."
	case strings.Contains(org, "comparators"):
		f.Variant, f.VariantNote = "comparison", "Kept only to compare against; Apollo does not answer with it."
	}
	return f
}
