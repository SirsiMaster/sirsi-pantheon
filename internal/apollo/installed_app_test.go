package apollo

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/gemma"
)

type appRoundTrip func(*http.Request) (*http.Response, error)

func (f appRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

const fixtureRoute = InstalledAppModel + "@apollo:2.3.14"

var fixtureModelList = `{"data":[{"id":"` + InstalledAppModel + `","model":"` + InstalledAppModel + `","engine":"apollo:2.3.33","backend":"apollo"}]}`

func appRequestFixture() InstalledAppRequest {
	return InstalledAppRequest{Model: InstalledAppModel, Mode: "plain", MaxOutputTokens: 64, Messages: []ChatMessage{{Role: "user", Content: "fixture only"}}}
}

func appResponseFixture(mode string) string {
	drafter := `"Apollo head fixture"`
	if mode == "plain" {
		drafter = "null"
	}
	return `{"model":"` + InstalledAppModel + `","apollo":{"mode":"` + mode + `","arithmetic":"MLX-certified","exact":true,"guarantee":"exact","drafter":` + drafter + `},"choices":[{"index":0,"message":{"role":"assistant","content":"fixture answer"},"finish_reason":"stop"}]}`
}

// fakeApp is an in-process stand-in for the installed app. It never opens a
// socket, so no test can reach the real loopback port.
type fakeApp struct {
	t                    *testing.T
	list                 string
	listStatus, chatCode int
	chat                 string
	gets, posts          int
	wire                 installedAppWireRequest
}

func newFakeApp(t *testing.T, chat string) *fakeApp {
	return &fakeApp{t: t, list: fixtureModelList, listStatus: 200, chatCode: 200, chat: chat}
}

func (f *fakeApp) client() *http.Client {
	return &http.Client{Transport: appRoundTrip(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("Authorization") != "" {
			f.t.Fatalf("credential sent: %v", r)
		}
		reply := func(code int, body string) (*http.Response, error) {
			return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
		}
		switch {
		case r.Method == http.MethodGet && r.URL.String() == installedAppEndpoint+"/models":
			f.gets++
			return reply(f.listStatus, f.list)
		case r.Method == http.MethodPost && r.URL.String() == installedAppEndpoint+"/chat/completions":
			f.posts++
			if err := json.NewDecoder(r.Body).Decode(&f.wire); err != nil {
				f.t.Fatal(err)
			}
			return reply(f.chatCode, f.chat)
		}
		f.t.Fatalf("unbound request: %s %s", r.Method, r.URL)
		return nil, nil
	})}
}

func TestInstalledAppModesWireAndResponse(t *testing.T) {
	for _, mode := range []string{"plain", "flash"} {
		t.Run(mode, func(t *testing.T) {
			in := appRequestFixture()
			in.Mode = mode
			app := newFakeApp(t, appResponseFixture(mode))
			got, err := chatInstalledApp(context.Background(), app.client(), in)
			if err != nil {
				t.Fatal(err)
			}
			w := app.wire
			if app.gets != 1 || app.posts != 1 || w.Model != InstalledAppModel || w.Apollo.Mode != mode || w.Stream || w.Temperature != 0 || w.MaxTokens != 64 {
				t.Fatalf("gets=%d posts=%d wire=%+v", app.gets, app.posts, w)
			}
			if got.Route != InstalledAppModel || got.Tier != mode || got.Mode != mode || got.Text != "fixture answer" || got.Guarantee != "exact" || !got.Exact || got.AdmissionOwner != "installed Apollo service" {
				t.Fatalf("result=%+v", got)
			}
		})
	}
}

func TestInstalledAppAcceptsOnlySharedModelNames(t *testing.T) {
	for name, model := range map[string]string{"exact": InstalledAppModel, "versioned": InstalledAppModel + "@apollo:2.3.33"} {
		t.Run(name, func(t *testing.T) {
			app := newFakeApp(t, strings.Replace(appResponseFixture("plain"), `"model":"`+InstalledAppModel+`"`, `"model":"`+model+`"`, 1))
			if _, err := chatInstalledApp(context.Background(), app.client(), appRequestFixture()); err != nil {
				t.Fatal(err)
			}
		})
	}
	for name, model := range map[string]string{"foreign": "mlx-community/gemma-4-12B-it-8bit", "retired": "mlx-community/Qwen3.5-9B-4bit", "other suffix": InstalledAppModel + "@mlx-lm", "prefix only": InstalledAppModel + "x"} {
		t.Run("refuses "+name, func(t *testing.T) {
			app := newFakeApp(t, strings.Replace(appResponseFixture("plain"), `"model":"`+InstalledAppModel+`"`, `"model":"`+model+`"`, 1))
			if _, err := chatInstalledApp(context.Background(), app.client(), appRequestFixture()); err == nil {
				t.Fatalf("accepted reply from %s", model)
			}
		})
	}
}

func TestInstalledAppRequestRefusalsBeforeHTTP(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*InstalledAppRequest)
	}{
		{"retired flash-max", func(r *InstalledAppRequest) { r.Mode = "flash-max" }},
		{"retired mlx-certified", func(r *InstalledAppRequest) { r.Mode = "mlx-certified" }},
		{"unsupported mode", func(r *InstalledAppRequest) { r.Mode = "auto" }},
		{"zero output", func(r *InstalledAppRequest) { r.MaxOutputTokens = 0 }},
		{"excess output", func(r *InstalledAppRequest) { r.MaxOutputTokens = 4097 }},
		{"no message", func(r *InstalledAppRequest) { r.Messages = nil }},
		{"wrong role", func(r *InstalledAppRequest) { r.Messages[0].Role = "tool" }},
		{"oversize prompt", func(r *InstalledAppRequest) { r.Messages[0].Content = strings.Repeat("x", 32769) }},
		{"invalid UTF8", func(r *InstalledAppRequest) { r.Messages[0].Content = string([]byte{255}) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := appRequestFixture()
			tc.mutate(&in)
			app := newFakeApp(t, appResponseFixture("plain"))
			if _, err := chatInstalledApp(context.Background(), app.client(), in); err == nil {
				t.Fatal("accepted unsupported request")
			}
			if app.gets != 0 || app.posts != 0 {
				t.Fatalf("invalid request reached HTTP: gets=%d posts=%d", app.gets, app.posts)
			}
		})
	}
}

func TestInstalledAppResponseRefusals(t *testing.T) {
	base := appResponseFixture("plain")
	for _, tc := range []struct {
		name, body string
		status     int
	}{
		{"wrong mode", strings.Replace(base, `"mode":"plain"`, `"mode":"flash"`, 1), 200},
		{"missing mode", strings.Replace(base, `"mode":"plain",`, "", 1), 200},
		{"exact false", strings.Replace(base, `"exact":true`, `"exact":false`, 1), 200},
		{"exact missing", strings.Replace(base, `"exact":true,`, "", 1), 200},
		{"guarantee not exact", strings.Replace(base, `"guarantee":"exact"`, `"guarantee":"deterministic"`, 1), 200},
		{"guarantee missing", strings.Replace(base, `"guarantee":"exact",`, "", 1), 200},
		{"foreign model", strings.Replace(base, `"model":"`+InstalledAppModel+`"`, `"model":"foreign"`, 1), 200},
		{"missing content", strings.Replace(base, `"content":"fixture answer"`, `"other":"fixture answer"`, 1), 200},
		{"incomplete", strings.Replace(base, `"finish_reason":"stop"`, `"finish_reason":null`, 1), 200},
		{"tool output", strings.Replace(base, `"content":"fixture answer"`, `"content":"fixture answer","tool_calls":[{}]`, 1), 200},
		{"choice drift", strings.Replace(base, `"index":0`, `"index":1`, 1), 200},
		{"trailing JSON", base + `{}`, 200},
		{"malformed", `{`, 200},
		{"oversize", strings.Repeat("x", 4*1024*1024+1), 200},
		{"refusal", base, 503},
		{"redirect", base, 307},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := newFakeApp(t, tc.body)
			app.chatCode = tc.status
			if _, err := chatInstalledApp(context.Background(), app.client(), appRequestFixture()); err == nil {
				t.Fatal("accepted bad response")
			}
			if app.posts != 1 {
				t.Fatalf("retried %d times", app.posts)
			}
		})
	}
}

// A model that is not listed must never get a completion: a completion is what
// would make Apollo load it ("no model should be automatically loaded").
func TestInstalledAppSendsNoCompletionUnlessModelListed(t *testing.T) {
	for _, tc := range []struct {
		name, list string
		status     int
	}{
		{"not listed", `{"data":[{"id":"mlx-community/gemma-4-12B-it-8bit","backend":"apollo"}]}`, 200},
		{"empty list", `{"data":[]}`, 200},
		{"wrong backend", `{"data":[{"id":"` + InstalledAppModel + `","backend":"mlx-lm"}]}`, 200},
		{"other model only", `{"data":[{"id":"mlx-community/Qwen3.5-9B-4bit","backend":"apollo-qwen"}]}`, 200},
		{"list refused", fixtureModelList, 503},
		{"malformed list", `{`, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := newFakeApp(t, appResponseFixture("plain"))
			app.list, app.listStatus = tc.list, tc.status
			if _, err := chatInstalledApp(context.Background(), app.client(), appRequestFixture()); err == nil || !strings.Contains(err.Error(), "no request sent") {
				t.Fatalf("err=%v", err)
			}
			if app.gets != 1 || app.posts != 0 {
				t.Fatalf("gets=%d posts=%d: a completion was sent for an unlisted model", app.gets, app.posts)
			}
		})
	}
}

// The retired model name must not come back.
func TestInstalledAppModelIsTheSharedGemma(t *testing.T) {
	if InstalledAppModel != gemma.SharedModel {
		t.Fatalf("InstalledAppModel = %q, want gemma.SharedModel %q", InstalledAppModel, gemma.SharedModel)
	}
	for _, id := range []string{"qwen3.5-9b", "mlx-community/Qwen3.5-9B-4bit", "mlx-community/Qwen3.5-9B-4bit@apollo:2.3.14"} {
		if IsInstalledAppModel(id) {
			t.Fatalf("retired model %s accepted", id)
		}
	}
	profile := installedAppProfile("2.3.14")
	b, _ := json.Marshal(profile)
	if strings.Contains(strings.ToLower(string(b)), "qwen") || strings.Join(profile.Modes, ",") != "plain,flash" {
		t.Fatalf("profile still names Qwen or retired modes: %s", b)
	}
}

func TestInstalledAppTransportFailureNotRetried(t *testing.T) {
	calls := 0
	client := &http.Client{Transport: appRoundTrip(func(r *http.Request) (*http.Response, error) { calls++; return nil, errors.New("fixture disconnect") })}
	if _, err := chatInstalledApp(context.Background(), client, appRequestFixture()); err == nil || calls != 1 {
		t.Fatalf("err=%v calls=%d", err, calls)
	}
}

func TestInstalledAppCatalogPreservesGemma(t *testing.T) {
	gemma := Engine{ID: "apollo-local-sne", MachineID: "this-mac", Provider: "SNE", ResidentModel: "mlx-community/gemma-4-12B-it-8bit", State: "configured"}
	got := withInstalledAppEngine([]Engine{gemma}, installedAppProfile("2.3.14"))
	if len(got) != 2 || got[0] != gemma {
		t.Fatalf("legacy engine changed: %+v", got)
	}
	profile := got[1].InstalledProfile
	if got[1].ID != "apollo-app-gemma" || got[1].ResidentModel != "" || profile == nil || profile.Model != InstalledAppModel || profile.Route != fixtureRoute || got[1].Endpoint != installedAppEndpoint {
		t.Fatalf("unbound app profile %+v", got[1])
	}
}

func TestInstalledAppHTTPTransportCannotLeaveLoopback(t *testing.T) {
	client := installedAppHTTPClient()
	defer client.CloseIdleConnections()
	transport, ok := client.Transport.(*http.Transport)
	if !ok || transport.Proxy != nil || client.Timeout != 120*time.Second {
		t.Fatal("transport is not fixed, proxy-free and bounded")
	}
	if client.CheckRedirect(&http.Request{}, nil) != http.ErrUseLastResponse {
		t.Fatal("redirects enabled")
	}
	for _, addr := range []string{"example.com:8520", "127.0.0.1:8621", "127.0.0.2:8520", "[::1]:8520"} {
		if conn, err := transport.DialContext(context.Background(), "tcp", addr); err == nil {
			if conn != nil {
				_ = conn.Close()
			}
			t.Fatalf("allowed alternate address %s", addr)
		}
	}
}

func TestInstalledAppCancellationIsNotRetried(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	app := newFakeApp(t, "")
	inner := app.client().Transport
	posts := 0
	client := &http.Client{Transport: appRoundTrip(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet {
			return inner.RoundTrip(r)
		}
		posts++
		cancel()
		<-r.Context().Done()
		return nil, r.Context().Err()
	})}
	if _, err := chatInstalledApp(ctx, client, appRequestFixture()); err == nil || !errors.Is(err, context.Canceled) || posts != 1 {
		t.Fatalf("err=%v posts=%d", err, posts)
	}
}

func TestInstalledAppSignatureBinding(t *testing.T) {
	// An unsigned bundle with a valid version refuses (and so does any Mac without codesign).
	root := filepath.Join(t.TempDir(), "Apollo.app")
	if err := os.MkdirAll(filepath.Join(root, "Contents", "MacOS"), 0700); err != nil {
		t.Fatal(err)
	}
	plist := `<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict><key>CFBundleIdentifier</key><string>ai.sirsi.apollo</string><key>CFBundleShortVersionString</key><string>2.3.14</string><key>CFBundleExecutable</key><string>Apollo</string></dict></plist>`
	if err := os.WriteFile(filepath.Join(root, "Contents", "Info.plist"), []byte(plist), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "Contents", "MacOS", "Apollo"), []byte("fixture"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := verifyInstalledApp(root); err == nil {
		t.Fatal("accepted unsigned bundle")
	}
	if err := os.Symlink(root, root+"-link"); err != nil {
		t.Fatal(err)
	}
	if _, err := verifyInstalledApp(root + "-link"); err == nil {
		t.Fatal("accepted symlinked bundle")
	}
	for _, want := range []string{`identifier "ai.sirsi.apollo"`, `leaf[subject.OU] = "9D382WV988"`, "anchor apple generic", "6.2.6", "6.1.13"} {
		if !strings.Contains(installedAppRequirement, want) {
			t.Fatalf("requirement lost %q", want)
		}
	}
	// Positive control where the real signed app is installed (CI runners and fleet Macs).
	if home, _ := os.UserHomeDir(); home != "" {
		if _, err := os.Stat(filepath.Join(home, "Applications", "Apollo.app")); err == nil {
			p, err := InstalledApp(home)
			if err != nil || p.Route != InstalledAppModel+"@apollo:"+p.Version {
				t.Fatalf("installed signed Apollo refused: %+v %v", p, err)
			}
		}
	}
}

func TestInstalledAppModelIDs(t *testing.T) {
	for _, id := range []string{InstalledAppModel, fixtureRoute, InstalledAppModel + "@apollo:2.2.0", InstalledAppModel + "@apollo:2.3.9"} {
		if !IsInstalledAppModel(id) {
			t.Fatalf("missing explicit alias %s", id)
		}
		in := appRequestFixture()
		in.Model = id
		if wire, err := appWireRequest(in); err != nil || wire.Model != InstalledAppModel {
			t.Fatalf("%s sent as %q (%v)", id, wire.Model, err)
		}
	}
	for _, id := range []string{"mlx-community/gemma-4-12B-it-8bit", InstalledAppModel + "@mlx-lm", InstalledAppModel + "@apollo:2.3", InstalledAppModel + "@apollo:../x"} {
		if IsInstalledAppModel(id) {
			t.Fatalf("accepted %s", id)
		}
	}
}

// Any model the app lists is sent under its own id. Exact listings are held to
// exactness; others are reported as not exact. The default mode avoids a flash
// the app lists as unavailable.
func TestInstalledAppServesEveryListedModel(t *testing.T) {
	const qwen = "sirsi/Qwen4-35B-A3B-abliterated-4bit-g64"
	list := func(extra string) string {
		return `{"data":[{"id":"` + qwen + `",` + extra + `}]}`
	}
	exactList := list(`"backend":"apollo-qwen","exact":true,"unavailable":{"flash":"Flash is off"}`)
	exactReply := strings.Replace(appResponseFixture("plain"), InstalledAppModel, qwen, 1)
	plainReply := `{"model":"` + qwen + `","choices":[{"index":0,"message":{"role":"assistant","content":"fixture answer"},"finish_reason":"stop"}]}`
	for _, tc := range []struct {
		name, list, reply, tier string
		exact, refused          bool
	}{
		{name: "exact", list: exactList, reply: exactReply, tier: "plain", exact: true},
		{name: "exact listing, unmarked reply", list: exactList, reply: plainReply, refused: true},
		{name: "not exact", list: list(`"backend":"mlx-lm","exact":false`), reply: plainReply, tier: "mlx-lm"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := newFakeApp(t, tc.reply)
			app.list = tc.list
			in := appRequestFixture()
			in.Model, in.Mode = qwen+"@apollo:2.3.44", ""
			got, err := chatInstalledApp(context.Background(), app.client(), in)
			if app.posts != 1 || app.wire.Model != qwen || app.wire.Apollo.Mode != "plain" {
				t.Fatalf("posts=%d wire=%+v err=%v", app.posts, app.wire, err)
			}
			if tc.refused {
				if err == nil {
					t.Fatal("accepted a reply not marked exact")
				}
				return
			}
			if err != nil || got.Route != qwen || got.Mode != "plain" || got.Tier != tc.tier || got.Exact != tc.exact || (got.Guarantee == "exact") != tc.exact {
				t.Fatalf("got=%+v err=%v", got, err)
			}
		})
	}
}
