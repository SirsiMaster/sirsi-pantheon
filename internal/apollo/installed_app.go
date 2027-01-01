package apollo

// This bridge consumes the installed Apollo app, not the signed native fleet
// profile. Apollo owns admission, model switching and idle teardown on this
// route. Pantheon never starts a worker or falls back to another model/tier.
import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/SirsiMaster/sirsi-pantheon/internal/gemma"
)

const (
	// The shared Gemma. Apollo checks its own checkpoint, tokenizer and template,
	// so Pantheon pins none of them: the signed app, the model id in the
	// /v1/models list and the exact-arithmetic fields of the reply are the check.
	InstalledAppModel    = gemma.SharedModel
	installedAppEndpoint = "http://127.0.0.1:8520/v1"
	// The app is bound by its code signature, not per-release file hashes:
	// bundle id ai.sirsi.apollo, signed by a Developer ID Application leaf
	// (Apple Developer ID CA) of team 9D382WV988. codesign --strict --deep
	// checks every sealed file and nested helper, so any changed byte, a
	// re-signed copy or another team's app refuses. Same requirement as the
	// app's designated requirement.
	installedAppRequirement = `anchor apple generic and identifier "ai.sirsi.apollo" and certificate 1[field.1.2.840.113635.100.6.2.6] and certificate leaf[field.1.2.840.113635.100.6.1.13] and certificate leaf[subject.OU] = "9D382WV988"`
)

var (
	installedAppVersionPattern = regexp.MustCompile(`^[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3}$`)
	installedAppRoutePattern   = regexp.MustCompile(`^` + regexp.QuoteMeta(InstalledAppModel) + `@apollo:[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3}$`)
	installedAppSuffixPattern  = regexp.MustCompile(`@apollo:[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3}$`)
)

// InstalledAppProfile is the signed installed app's binding, not a resident-model
// observation or a numerical certification. Precision includes activation dtype.
type InstalledAppProfile struct {
	Version  string   `json:"version"`
	Model    string   `json:"model"`
	Route    string   `json:"route"`
	Endpoint string   `json:"endpoint"`
	Modes    []string `json:"modes"`
}

func installedAppProfile(version string) InstalledAppProfile {
	return InstalledAppProfile{
		Version: version, Model: InstalledAppModel, Route: InstalledAppModel + "@apollo:" + version,
		Endpoint: installedAppEndpoint, Modes: []string{"plain", "flash"},
	}
}

// IsInstalledAppModel accepts the exact shared model id and any
// model@apollo:X.Y.Z route. The request itself always names the bare model id.
func IsInstalledAppModel(model string) bool {
	return model == InstalledAppModel || installedAppRoutePattern.MatchString(model)
}

// InstalledApp reads only fixed installation locations. It accepts no profile,
// endpoint, model path or environment override. Merely finding a listener never
// qualifies an app; only the signed bundle does.
func InstalledApp(home string) (InstalledAppProfile, error) {
	for _, bundle := range []string{filepath.Join(home, "Applications", "Apollo.app"), "/Applications/Apollo.app"} {
		if _, err := os.Lstat(bundle); os.IsNotExist(err) {
			continue
		}
		// The first existing installation is authoritative. Never hide drift
		// in the per-user app by finding a stale system-wide copy instead.
		version, err := verifyInstalledApp(bundle)
		if err != nil {
			return InstalledAppProfile{}, fmt.Errorf("installed Apollo binding unavailable: %w", err)
		}
		return installedAppProfile(version), nil
	}
	return InstalledAppProfile{}, fmt.Errorf("installed Apollo app is unavailable")
}

// verifyInstalledApp checks the bundle's code signature against the fixed
// requirement, then reads its (sealed) version. Tools run by absolute path.
func verifyInstalledApp(bundle string) (string, error) {
	info, err := os.Lstat(bundle)
	if err != nil {
		return "", fmt.Errorf("read installed Apollo bundle: %w", err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("installed Apollo bundle %s is not a directory", bundle)
	}
	if out, err := exec.Command("/usr/bin/codesign", "--verify", "--strict", "--deep", "-R="+installedAppRequirement, bundle).CombinedOutput(); err != nil {
		return "", fmt.Errorf("%s is not the Developer ID-signed ai.sirsi.apollo of team 9D382WV988: %s", bundle, strings.TrimSpace(string(out)))
	}
	out, err := exec.Command("/usr/bin/plutil", "-extract", "CFBundleShortVersionString", "raw", "-o", "-", filepath.Join(bundle, "Contents", "Info.plist")).Output()
	version := strings.TrimSpace(string(out))
	if err != nil || !installedAppVersionPattern.MatchString(version) {
		return "", fmt.Errorf("installed Apollo bundle has no X.Y.Z version")
	}
	return version, nil
}

type InstalledAppRequest struct {
	Model           string
	Mode            string // "plain", "flash", or "" to pick from the app model list
	Messages        []ChatMessage
	MaxOutputTokens uint32
}

type installedAppWireRequest struct {
	Model       string        `json:"model"`
	Messages    []ChatMessage `json:"messages"`
	MaxTokens   uint32        `json:"max_tokens"`
	Temperature int           `json:"temperature"`
	Stream      bool          `json:"stream"`
	Apollo      struct {
		Mode string `json:"mode"`
	} `json:"apollo"`
	Template struct {
		EnableThinking bool `json:"enable_thinking"`
	} `json:"chat_template_kwargs"`
}

type InstalledAppResult struct {
	Contract       string `json:"contract"`
	Route          string `json:"route"`
	Model          string `json:"model"`
	Mode           string `json:"mode"`
	Tier           string `json:"tier"`
	Guarantee      string `json:"guarantee"`
	Exact          bool   `json:"exact"`
	Text           string `json:"text"`
	FinishReason   string `json:"finish_reason"`
	AdmissionOwner string `json:"admission_owner"`
}

func appWireRequest(in InstalledAppRequest) (installedAppWireRequest, error) {
	var out installedAppWireRequest
	model := installedAppSuffixPattern.ReplaceAllString(in.Model, "")
	if model == "" || len(model) > 256 || in.MaxOutputTokens == 0 || in.MaxOutputTokens > 4096 {
		return out, fmt.Errorf("Apollo app request requires a model id and 1..4096 output tokens")
	}
	if in.Mode != "" && in.Mode != "plain" && in.Mode != "flash" {
		return out, fmt.Errorf("Apollo app mode must be plain or flash (no mode fallback)")
	}
	if len(in.Messages) != 1 || in.Messages[0].Role != "user" || len(in.Messages[0].Content) == 0 || len(in.Messages[0].Content) > 32768 || !utf8.ValidString(in.Messages[0].Content) {
		return out, fmt.Errorf("Apollo app requires one UTF-8 user message of 1..32768 bytes")
	}
	out.Model, out.Messages, out.MaxTokens = model, in.Messages, in.MaxOutputTokens
	out.Apollo.Mode = in.Mode
	return out, nil
}

// ChatInstalledApp never retries a POST, follows a redirect, uses an HTTP proxy,
// or resolves a hostname. Context cancellation closes the request; the existing
// Apollo service owns model admission/cancellation/cleanup, not native fences.
func ChatInstalledApp(ctx context.Context, home string, in InstalledAppRequest) (InstalledAppResult, error) {
	if _, err := appWireRequest(in); err != nil {
		return InstalledAppResult{}, err
	}
	if _, err := InstalledApp(home); err != nil {
		return InstalledAppResult{}, err
	}
	client := installedAppHTTPClient()
	defer client.CloseIdleConnections()
	return chatInstalledApp(ctx, client, in)
}

func installedAppHTTPClient() *http.Client {
	transport := &http.Transport{Proxy: nil, DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
		if network != "tcp" || address != "127.0.0.1:8520" {
			return nil, fmt.Errorf("Apollo app transport refused a non-installed destination")
		}
		return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "tcp", "127.0.0.1:8520")
	}}
	return &http.Client{Transport: transport, Timeout: 120 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
}

// InstalledAppLists reports (nil) that the signed installed app lists model.
// It only reads GET /v1/models, which loads nothing.
func InstalledAppLists(ctx context.Context, home, model string) error {
	if _, err := InstalledApp(home); err != nil {
		return err
	}
	client := installedAppHTTPClient()
	defer client.CloseIdleConnections()
	_, err := installedAppListedModel(ctx, client, installedAppSuffixPattern.ReplaceAllString(model, ""))
	return err
}

// The transport seam is private and only tests replace it. The URL is fixed even
// in fixtures; no production caller can provide an alternate endpoint/client.
func chatInstalledApp(ctx context.Context, client *http.Client, in InstalledAppRequest) (InstalledAppResult, error) {
	var result InstalledAppResult
	wire, err := appWireRequest(in)
	if err != nil {
		return result, err
	}
	// GET /v1/models loads nothing. Without a listed model no completion is
	// sent, so a missing model can never trigger a load.
	listed, err := installedAppListedModel(ctx, client, wire.Model)
	if err != nil {
		return result, err
	}
	// The shared Gemma is always held to exactness; any other model is held to it
	// when the app lists it as exact, and is otherwise reported as not exact.
	exact := wire.Model == InstalledAppModel || listed.Exact
	if wire.Apollo.Mode == "" {
		// Chosen before sending, never a retry or fallback.
		wire.Apollo.Mode = "flash"
		if !exact || listed.Unavailable["flash"] != "" {
			wire.Apollo.Mode = "plain"
		}
	}
	raw, err := json.Marshal(wire)
	if err != nil {
		return result, fmt.Errorf("encode Apollo app request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, installedAppEndpoint+"/chat/completions", bytes.NewReader(raw))
	if err != nil {
		return result, fmt.Errorf("prepare Apollo app request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return result, fmt.Errorf("Apollo app request failed (not retried): %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return result, fmt.Errorf("Apollo app refused request: HTTP %d (not retried)", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024+1))
	if err != nil {
		return result, fmt.Errorf("read Apollo app response: %w", err)
	}
	if len(data) > 4*1024*1024 {
		return result, fmt.Errorf("Apollo app response exceeds 4 MiB")
	}
	var body struct {
		Model  string `json:"model"`
		Apollo struct {
			Mode      string `json:"mode"`
			Guarantee string `json:"guarantee"`
			Exact     *bool  `json:"exact"`
		} `json:"apollo"`
		Choices []struct {
			Index   int `json:"index"`
			Message struct {
				Role      string          `json:"role"`
				Content   *string         `json:"content"`
				ToolCalls json.RawMessage `json:"tool_calls"`
			} `json:"message"`
			Finish string `json:"finish_reason"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(data, &body); err != nil {
		return result, fmt.Errorf("decode Apollo app response: %w", err)
	}
	// NOT YET CONFIRMED from a live reply: whether the top-level model carries an
	// "@apollo:<version>" suffix. Both forms are accepted until one is seen.
	if body.Model != wire.Model && !strings.HasPrefix(body.Model, wire.Model+"@apollo:") {
		return result, fmt.Errorf("Apollo app answered with model %q, not %s", body.Model, wire.Model)
	}
	if body.Apollo.Mode != wire.Apollo.Mode && (exact || body.Apollo.Mode != "") {
		return result, fmt.Errorf("Apollo app answered in mode %q, not the requested %q", body.Apollo.Mode, wire.Apollo.Mode)
	}
	if exact && (body.Apollo.Exact == nil || !*body.Apollo.Exact || body.Apollo.Guarantee != "exact") {
		return result, fmt.Errorf("Apollo app reply is not marked exact")
	}
	if len(body.Choices) != 1 || body.Choices[0].Index != 0 {
		return result, fmt.Errorf("Apollo app returned an invalid choice set")
	}
	c := body.Choices[0]
	if c.Message.Role != "assistant" || c.Message.Content == nil || (len(c.Message.ToolCalls) != 0 && string(c.Message.ToolCalls) != "null" && string(c.Message.ToolCalls) != "[]") || (c.Finish != "stop" && c.Finish != "length") {
		return result, fmt.Errorf("Apollo app returned an incomplete or unsupported text completion")
	}
	tier, guarantee := body.Apollo.Mode, "exact"
	if !exact {
		guarantee = ""
		if tier == "" {
			tier = listed.Backend
		}
	}
	return InstalledAppResult{Contract: "sirsi.apollo.installed-loopback.v1", Route: wire.Model, Model: body.Model, Mode: wire.Apollo.Mode, Tier: tier, Guarantee: guarantee, Exact: exact, Text: *c.Message.Content, FinishReason: c.Finish, AdmissionOwner: "installed Apollo service"}, nil
}

type installedAppListEntry struct {
	ID          string            `json:"id"`
	Backend     string            `json:"backend"`
	Exact       bool              `json:"exact"`
	Unavailable map[string]string `json:"unavailable"`
}

// installedAppListedModel asks GET /v1/models, which loads nothing, and returns
// the entry for model. The shared Gemma must be on the "apollo" backend. Engine
// versions are not compared; they change with every Apollo release.
func installedAppListedModel(ctx context.Context, client *http.Client, model string) (installedAppListEntry, error) {
	var none installedAppListEntry
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, installedAppEndpoint+"/models", nil)
	if err != nil {
		return none, fmt.Errorf("prepare Apollo app model list: %w", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return none, fmt.Errorf("Apollo app model list failed; no request sent: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return none, fmt.Errorf("Apollo app model list refused: HTTP %d; no request sent", resp.StatusCode)
	}
	var list struct {
		Data []installedAppListEntry `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&list); err != nil {
		return none, fmt.Errorf("decode Apollo app model list; no request sent: %w", err)
	}
	for _, m := range list.Data {
		if m.ID == model && (model != InstalledAppModel || m.Backend == "apollo") {
			return m, nil
		}
	}
	return none, fmt.Errorf("the installed Apollo app does not list %s; no request sent", model)
}
