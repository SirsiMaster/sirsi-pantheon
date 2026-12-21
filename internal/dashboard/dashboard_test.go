package dashboard

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SirsiMaster/sirsi-pantheon/internal/ledger"
	"github.com/SirsiMaster/sirsi-pantheon/internal/maat"
	"github.com/SirsiMaster/sirsi-pantheon/internal/maat/casebook"
	"github.com/SirsiMaster/sirsi-pantheon/internal/maat/knowledge"
	"github.com/SirsiMaster/sirsi-pantheon/internal/notify"
	"github.com/SirsiMaster/sirsi-pantheon/internal/stele"
)

// testServer creates a dashboard Server with the given config and returns
// an httptest.Server plus a cleanup function.
func testServer(t *testing.T, cfg Config) *httptest.Server {
	t.Helper()
	s := New(cfg)
	return httptest.NewServer(s.srv.Handler)
}

func TestMaatCasebook_ProjectionAndFilters(t *testing.T) {
	t.Parallel()
	ts := testServer(t, Config{MaatCasebookFn: func(q casebook.Query) (casebook.View, error) {
		if q.Status != casebook.StatusOpen || q.Kind != "allocation" || q.Text != "m5" || q.Limit != 3 {
			t.Fatalf("query = %+v", q)
		}
		return casebook.View{Cases: []casebook.Case{{ID: "maat-case-1", Status: casebook.StatusOpen}}, Summary: casebook.Summary{Total: 1, Open: 1}}, nil
	}})
	defer ts.Close()

	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/maat/casebook?q=m5&kind=allocation&status=open&limit=3", nil)
	req.Host = "127.0.0.1:9119"
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/maat/casebook = %d, want 200", resp.StatusCode)
	}
	var got casebook.View
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if got.Summary.Open != 1 || len(got.Cases) != 1 {
		t.Fatalf("casebook = %+v", got)
	}
}

func TestMaatCasebook_RejectsUnknownStatus(t *testing.T) {
	t.Parallel()
	ts := testServer(t, Config{MaatCasebookFn: func(casebook.Query) (casebook.View, error) { return casebook.View{}, nil }})
	defer ts.Close()
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/maat/casebook?status=unknown", nil)
	req.Host = "127.0.0.1:9119"
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("GET /api/maat/casebook?status=unknown = %d, want 400", resp.StatusCode)
	}
}

func TestMaatKnowledge_ProjectionAndFilter(t *testing.T) {
	t.Parallel()
	ts := testServer(t, Config{MaatKnowledgeFn: func(query string) (knowledge.View, error) {
		if query != "receipt" {
			t.Fatalf("query = %q, want receipt", query)
		}
		return knowledge.View{Items: []knowledge.Item{{Title: "Release receipt"}}, Total: 1, Withheld: 2}, nil
	}})
	defer ts.Close()

	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/maat/knowledge?q=receipt", nil)
	req.Host = "127.0.0.1:9119"
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/maat/knowledge = %d, want 200", resp.StatusCode)
	}
	var got knowledge.View
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if got.Total != 1 || got.Withheld != 2 || len(got.Items) != 1 || got.Items[0].Title != "Release receipt" {
		t.Fatalf("knowledge = %+v", got)
	}
}

func TestMaatKnowledge_UnavailableIsHonest(t *testing.T) {
	t.Parallel()
	ts := testServer(t, Config{})
	defer ts.Close()
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/maat/knowledge", nil)
	req.Host = "127.0.0.1:9119"
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("GET /api/maat/knowledge without producer = %d, want 503", resp.StatusCode)
	}
}

func TestMaatDecisions_Projection(t *testing.T) {
	t.Parallel()
	ts := testServer(t, Config{MaatDecisionsFn: func(limit int) ([]maat.Decision, error) {
		if limit != 3 {
			t.Errorf("limit = %d, want 3", limit)
		}
		return []maat.Decision{{
			Time: "2026-09-26T10:00:00Z", Host: "m5", Kind: "reservation grant", Requester: "codex-pantheon", Resource: "m5",
			Assessed: "free", Determination: "grant", Why: "no overlap",
		}}, nil
	}})
	defer ts.Close()

	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/maat/decisions?limit=3", nil)
	req.Host = "127.0.0.1:9119"
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/maat/decisions = %d, want 200", resp.StatusCode)
	}
	var got []maat.Decision
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Determination != "grant" || got[0].Why != "no overlap" {
		t.Fatalf("projection = %+v", got)
	}
}

func TestMaatDecisions_UnavailableIsHonest(t *testing.T) {
	t.Parallel()
	ts := testServer(t, Config{})
	defer ts.Close()
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/maat/decisions", nil)
	req.Host = "127.0.0.1:9119"
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("GET /api/maat/decisions without producer = %d, want 503", resp.StatusCode)
	}
}

func openTestNotifyStore(t *testing.T) *notify.Store {
	t.Helper()
	store, err := notify.Open(filepath.Join(t.TempDir(), "test-notify.db"))
	if err != nil {
		t.Fatalf("open notify store: %v", err)
	}
	t.Cleanup(func() { store.Close() })
	return store
}

func writeTestStele(t *testing.T, entries []stele.Entry) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "stele.jsonl")
	var lines []string
	for _, e := range entries {
		b, _ := json.Marshal(e)
		lines = append(lines, string(b))
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0644); err != nil {
		t.Fatalf("write stele: %v", err)
	}
	return path
}

// ── HTML Page Tests ──────────────────────────────────────────────────

func TestOverview_HTTP200(t *testing.T) {
	t.Parallel()
	ts := testServer(t, Config{})
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/classic")
	if err != nil {
		t.Fatalf("GET /: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("GET / = %d, want 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/html") {
		t.Fatalf("Content-Type = %q, want text/html", ct)
	}
}

func TestOverview_WithStats(t *testing.T) {
	t.Parallel()
	ts := testServer(t, Config{
		StatsFn: func() ([]byte, error) {
			return json.Marshal(map[string]interface{}{
				"ram_percent":  42.5,
				"ram_pressure": "low",
			})
		},
	})
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/classic")
	if err != nil {
		t.Fatalf("GET /: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("GET / = %d, want 200", resp.StatusCode)
	}
}

func TestScanPage_HTTP200(t *testing.T) {
	t.Parallel()
	ts := testServer(t, Config{StelePath: filepath.Join(t.TempDir(), "nonexistent.jsonl")})
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/scan")
	if err != nil {
		t.Fatalf("GET /scan: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("GET /scan = %d, want 200", resp.StatusCode)
	}
}

func TestGhostsPage_HTTP200(t *testing.T) {
	t.Parallel()
	ts := testServer(t, Config{StelePath: filepath.Join(t.TempDir(), "nonexistent.jsonl")})
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/ghosts")
	if err != nil {
		t.Fatalf("GET /ghosts: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("GET /ghosts = %d, want 200", resp.StatusCode)
	}
}

func TestGuardPage_HTTP200(t *testing.T) {
	t.Parallel()
	ts := testServer(t, Config{})
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/guard")
	if err != nil {
		t.Fatalf("GET /guard: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("GET /guard = %d, want 200", resp.StatusCode)
	}
}

func TestNotificationsPage_HTTP200(t *testing.T) {
	t.Parallel()
	ts := testServer(t, Config{})
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/notifications")
	if err != nil {
		t.Fatalf("GET /notifications: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("GET /notifications = %d, want 200", resp.StatusCode)
	}
}

func TestHorusPage_HTTP200(t *testing.T) {
	t.Parallel()
	ts := testServer(t, Config{StelePath: filepath.Join(t.TempDir(), "nonexistent.jsonl")})
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/horus")
	if err != nil {
		t.Fatalf("GET /horus: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("GET /horus = %d, want 200", resp.StatusCode)
	}
}

func TestVaultPage_HTTP200(t *testing.T) {
	t.Parallel()
	ts := testServer(t, Config{StelePath: filepath.Join(t.TempDir(), "nonexistent.jsonl")})
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/vault")
	if err != nil {
		t.Fatalf("GET /vault: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("GET /vault = %d, want 200", resp.StatusCode)
	}
}

func TestNotFound(t *testing.T) {
	t.Parallel()
	ts := testServer(t, Config{})
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/nonexistent-page")
	if err != nil {
		t.Fatalf("GET /nonexistent: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 404 {
		t.Fatalf("GET /nonexistent = %d, want 404", resp.StatusCode)
	}
}

// ── API Tests ────────────────────────────────────────────────────────

func TestAPIStats_NilStatsFn(t *testing.T) {
	t.Parallel()
	ts := testServer(t, Config{})
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/api/stats")
	if err != nil {
		t.Fatalf("GET /api/stats: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("nil StatsFn = %d, want 503", resp.StatusCode)
	}
}

func TestAPIStats_ReturnsJSON(t *testing.T) {
	t.Parallel()
	ts := testServer(t, Config{
		StatsFn: func() ([]byte, error) {
			return json.Marshal(map[string]interface{}{
				"ram_percent": 55.2,
				"deity_count": 3,
			})
		},
	})
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/api/stats")
	if err != nil {
		t.Fatalf("GET /api/stats: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("GET /api/stats = %d, want 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "application/json") {
		t.Fatalf("Content-Type = %q, want application/json", ct)
	}

	var body map[string]interface{}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode JSON: %v", err)
	}
	if body["ram_percent"] != 55.2 {
		t.Fatalf("ram_percent = %v, want 55.2", body["ram_percent"])
	}
}

func TestAPINotifications_NilStore(t *testing.T) {
	t.Parallel()
	ts := testServer(t, Config{})
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/api/notifications")
	if err != nil {
		t.Fatalf("GET /api/notifications: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("nil NotifyDB = %d, want 503", resp.StatusCode)
	}
}

func TestAPINotifications_ReturnsArray(t *testing.T) {
	t.Parallel()
	store := openTestNotifyStore(t)
	_ = store.Record(notify.Notification{
		Source: "anubis", Action: "scan", Severity: "success", Summary: "test",
	})

	ts := testServer(t, Config{NotifyDB: store})
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/api/notifications?limit=10")
	if err != nil {
		t.Fatalf("GET /api/notifications: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("GET /api/notifications = %d, want 200", resp.StatusCode)
	}

	var results []notify.Notification
	if err := json.NewDecoder(resp.Body).Decode(&results); err != nil {
		t.Fatalf("decode JSON: %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("len(results) = %d, want 1", len(results))
	}
	if results[0].Source != "anubis" {
		t.Fatalf("source = %q, want anubis", results[0].Source)
	}
}

func TestAPINotifications_FilterBySource(t *testing.T) {
	t.Parallel()
	store := openTestNotifyStore(t)
	_ = store.Record(notify.Notification{Source: "anubis", Action: "scan", Severity: "success", Summary: "a"})
	_ = store.Record(notify.Notification{Source: "isis", Action: "guard", Severity: "info", Summary: "b"})

	ts := testServer(t, Config{NotifyDB: store})
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/api/notifications?source=isis")
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	defer resp.Body.Close()

	var results []notify.Notification
	_ = json.NewDecoder(resp.Body).Decode(&results)
	if len(results) != 1 || results[0].Source != "isis" {
		t.Fatalf("filter by source: got %d results, first source=%q", len(results), results[0].Source)
	}
}

func TestAPIStele_MissingFile(t *testing.T) {
	t.Parallel()
	ts := testServer(t, Config{StelePath: filepath.Join(t.TempDir(), "nonexistent.jsonl")})
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/api/stele")
	if err != nil {
		t.Fatalf("GET /api/stele: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("missing stele = %d, want 200 (empty array)", resp.StatusCode)
	}

	var results []stele.Entry
	if err := json.NewDecoder(resp.Body).Decode(&results); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(results) != 0 {
		t.Fatalf("len = %d, want 0", len(results))
	}
}

func TestAPIStele_WithEntries(t *testing.T) {
	t.Parallel()
	entries := []stele.Entry{
		{Seq: 0, Type: stele.TypeAnubisScan, Deity: "anubis", Data: map[string]string{"items": "12"}},
		{Seq: 1, Type: stele.TypeKaHunt, Deity: "ka", Data: map[string]string{"ghosts": "3"}},
		{Seq: 2, Type: stele.TypeAnubisScan, Deity: "anubis", Data: map[string]string{"items": "7"}},
	}
	stelePath := writeTestStele(t, entries)

	ts := testServer(t, Config{StelePath: stelePath})
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/api/stele?limit=2")
	if err != nil {
		t.Fatalf("GET /api/stele: %v", err)
	}
	defer resp.Body.Close()

	var results []stele.Entry
	_ = json.NewDecoder(resp.Body).Decode(&results)
	if len(results) != 2 {
		t.Fatalf("limit=2: got %d", len(results))
	}
	// Newest first
	if results[0].Seq != 2 {
		t.Fatalf("first entry seq = %d, want 2 (newest)", results[0].Seq)
	}
}

func TestAPIStele_TypeFilter(t *testing.T) {
	t.Parallel()
	entries := []stele.Entry{
		{Seq: 0, Type: stele.TypeAnubisScan, Deity: "anubis"},
		{Seq: 1, Type: stele.TypeKaHunt, Deity: "ka"},
		{Seq: 2, Type: stele.TypeAnubisScan, Deity: "anubis"},
	}
	stelePath := writeTestStele(t, entries)

	ts := testServer(t, Config{StelePath: stelePath})
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/api/stele?type=" + stele.TypeKaHunt)
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	defer resp.Body.Close()

	var results []stele.Entry
	_ = json.NewDecoder(resp.Body).Decode(&results)
	if len(results) != 1 {
		t.Fatalf("type filter: got %d, want 1", len(results))
	}
	if results[0].Type != stele.TypeKaHunt {
		t.Fatalf("type = %q, want %q", results[0].Type, stele.TypeKaHunt)
	}
}

// ── Graceful Nil Degradation Tests ───────────────────────────────────

func TestPages_NilDataSources(t *testing.T) {
	t.Parallel()
	// All data sources nil — every page should still return 200.
	ts := testServer(t, Config{StelePath: filepath.Join(t.TempDir(), "none.jsonl")})
	defer ts.Close()

	pages := []string{"/", "/scan", "/ghosts", "/guard", "/notifications", "/horus", "/vault"}
	for _, p := range pages {
		resp, err := http.Get(ts.URL + p)
		if err != nil {
			t.Fatalf("GET %s: %v", p, err)
		}
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Errorf("nil sources: GET %s = %d, want 200", p, resp.StatusCode)
		}
	}
}

// ── SSE Event Stream Tests ───────────────────────────────────────────

func TestAPIEvents_SSE(t *testing.T) {
	t.Parallel()
	eb := NewEventBuffer(64)
	eb.Push(Event{Type: "output", Data: `{"line":"hello"}`})
	eb.Push(Event{Type: "complete", Data: `{"status":"ok"}`})

	ts := testServer(t, Config{Events: eb})
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/api/events")
	if err != nil {
		t.Fatalf("GET /api/events: %v", err)
	}
	defer resp.Body.Close()

	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("Content-Type = %q, want text/event-stream", ct)
	}
}

func TestEventBuffer_PushRead(t *testing.T) {
	t.Parallel()
	eb := NewEventBuffer(4)
	eb.Push(Event{Type: "a", Data: "1"})
	eb.Push(Event{Type: "b", Data: "2"})
	eb.Push(Event{Type: "c", Data: "3"})

	events := eb.Since(0)
	if len(events) != 3 {
		t.Fatalf("Since(0) = %d events, want 3", len(events))
	}
	if events[0].Type != "a" {
		t.Fatalf("first event = %q, want a", events[0].Type)
	}

	events = eb.Since(2)
	if len(events) != 1 {
		t.Fatalf("Since(2) = %d events, want 1", len(events))
	}
	if events[0].Type != "c" {
		t.Fatalf("Since(2)[0] = %q, want c", events[0].Type)
	}
}

func TestEventBuffer_Overflow(t *testing.T) {
	t.Parallel()
	eb := NewEventBuffer(2)
	eb.Push(Event{Type: "a", Data: "1"})
	eb.Push(Event{Type: "b", Data: "2"})
	eb.Push(Event{Type: "c", Data: "3"}) // evicts "a"

	events := eb.Since(0)
	// Oldest available is "b" (seq 1)
	if len(events) != 2 {
		t.Fatalf("overflow Since(0) = %d, want 2", len(events))
	}
	if events[0].Type != "b" {
		t.Fatalf("overflow first = %q, want b", events[0].Type)
	}
}

// ── Browser Opener Test ──────────────────────────────────────────────

func TestSetOpenBrowserFn(t *testing.T) {
	t.Parallel()
	old := getOpenBrowserFn()
	defer SetOpenBrowserFn(old)

	var called string
	SetOpenBrowserFn(func(url string) error {
		called = url
		return nil
	})

	fn := getOpenBrowserFn()
	_ = fn("http://test")
	if called != "http://test" {
		t.Fatalf("injected fn not called, got %q", called)
	}
}

// ── Module API Tests ─────────────────────────────────────────────────

func TestAPIDoctor_ReturnsJSON(t *testing.T) {
	t.Parallel()
	ts := testServer(t, Config{})
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/api/doctor")
	if err != nil {
		t.Fatalf("GET /api/doctor: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("GET /api/doctor = %d, want 200", resp.StatusCode)
	}

	var body map[string]interface{}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if _, ok := body["score"]; !ok {
		t.Fatal("doctor response missing score field")
	}
}

func TestAPISlay_InvalidTarget(t *testing.T) {
	t.Parallel()
	ts := testServer(t, Config{})
	defer ts.Close()

	resp, err := http.Post(ts.URL+"/api/slay?target=invalid_target", "", nil)
	if err != nil {
		t.Fatalf("POST /api/slay: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid target = %d, want 400", resp.StatusCode)
	}
}

func TestAPISlay_RequiresPost(t *testing.T) {
	t.Parallel()
	ts := testServer(t, Config{})
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/api/slay?target=node")
	if err != nil {
		t.Fatalf("GET /api/slay: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET slay = %d, want 405", resp.StatusCode)
	}
}

func TestAPIGuardStats_ReturnsJSON(t *testing.T) {
	t.Parallel()
	ts := testServer(t, Config{})
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/api/guard/stats")
	if err != nil {
		t.Fatalf("GET /api/guard/stats: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("guard stats = %d, want 200", resp.StatusCode)
	}
}

func TestAPIVaultStats_NoVault(t *testing.T) {
	t.Parallel()
	ts := testServer(t, Config{})
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/api/vault/stats")
	if err != nil {
		t.Fatalf("GET /api/vault/stats: %v", err)
	}
	defer resp.Body.Close()
	// Should return 200 with empty/error JSON, not crash
	if resp.StatusCode != 200 {
		t.Fatalf("vault stats = %d, want 200", resp.StatusCode)
	}
}

func TestAPIVaultSearch_MissingQuery(t *testing.T) {
	t.Parallel()
	ts := testServer(t, Config{})
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/api/vault/search")
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("missing q = %d, want 400", resp.StatusCode)
	}
}

func TestAPIVaultPrune_RequiresPost(t *testing.T) {
	t.Parallel()
	ts := testServer(t, Config{})
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/api/vault/prune")
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET prune = %d, want 405", resp.StatusCode)
	}
}

func TestAPIClean_RequiresPost(t *testing.T) {
	t.Parallel()
	ts := testServer(t, Config{})
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/api/clean")
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET clean = %d, want 405", resp.StatusCode)
	}
}

func TestAPIRunStatus_NoRunner(t *testing.T) {
	t.Parallel()
	ts := testServer(t, Config{})
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/api/run/status")
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("run status = %d, want 200", resp.StatusCode)
	}
	var body map[string]interface{}
	json.NewDecoder(resp.Body).Decode(&body)
	if body["running"] != false {
		t.Fatalf("expected running=false, got %v", body["running"])
	}
}

func TestAPIRun_RequiresPost(t *testing.T) {
	t.Parallel()
	ts := testServer(t, Config{})
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/api/run?cmd=scan")
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET run = %d, want 405", resp.StatusCode)
	}
}

func TestAPIGhostClean_RequiresPost(t *testing.T) {
	t.Parallel()
	ts := testServer(t, Config{})
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/api/ghosts/clean")
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET ghosts/clean = %d, want 405", resp.StatusCode)
	}
}

// ── /api/ledger Tests (A26 Nexus seam) ─────────────────────────────────────

func TestAPILedger_NilFn_Returns503(t *testing.T) {
	t.Parallel()
	ts := testServer(t, Config{}) // LedgerFn not wired
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/api/ledger")
	if err != nil {
		t.Fatalf("GET /api/ledger: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("GET /api/ledger (nil fn) = %d, want 503", resp.StatusCode)
	}
}

func TestAPILedger_Wired_ReturnsBoardSummaryJSON(t *testing.T) {
	t.Parallel()
	want := ledger.BoardSummary{
		TotalTasks:   3,
		DoneTasks:    1,
		ActiveTasks:  2,
		PctDone:      33,
		OpenItems:    5,
		BlockedItems: 2,
		GeneratedAt:  "2026-08-05T00:00:00Z",
	}
	ts := testServer(t, Config{
		LedgerFn: func() (ledger.BoardSummary, error) { return want, nil },
	})
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/api/ledger")
	if err != nil {
		t.Fatalf("GET /api/ledger: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/ledger = %d, want 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "application/json") {
		t.Fatalf("Content-Type = %q, want application/json", ct)
	}
	var got ledger.BoardSummary
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatalf("decode BoardSummary: %v", err)
	}
	if got.TotalTasks != want.TotalTasks || got.DoneTasks != want.DoneTasks ||
		got.OpenItems != want.OpenItems || got.BlockedItems != want.BlockedItems {
		t.Fatalf("BoardSummary mismatch: got %+v, want %+v", got, want)
	}
}

func TestAPILedger_FnError_Returns500(t *testing.T) {
	t.Parallel()
	ts := testServer(t, Config{
		LedgerFn: func() (ledger.BoardSummary, error) {
			return ledger.BoardSummary{}, fmt.Errorf("simulated ledger error")
		},
	})
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/api/ledger")
	if err != nil {
		t.Fatalf("GET /api/ledger: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("GET /api/ledger (fn error) = %d, want 500", resp.StatusCode)
	}
}

func TestAPIFabric_NilFn_Returns503(t *testing.T) {
	t.Parallel()
	ts := testServer(t, Config{})
	defer ts.Close()
	resp, err := http.Get(ts.URL + "/api/fabric")
	if err != nil {
		t.Fatalf("GET /api/fabric: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("GET /api/fabric = %d, want 503", resp.StatusCode)
	}
}

func TestAPIFabric_WiredReturnsCanonicalBoard(t *testing.T) {
	t.Parallel()
	want := ledger.FabricBoard{Work: ledger.FabricWork{Done: 2, Open: 3, Total: 5}, Messages: ledger.FabricMessages{Open: 7}, Build: "v1", GeneratedAt: "2026-08-05T00:00:00Z"}
	ts := testServer(t, Config{FabricFn: func() (ledger.FabricBoard, error) { return want, nil }})
	defer ts.Close()
	resp, err := http.Get(ts.URL + "/api/fabric")
	if err != nil {
		t.Fatalf("GET /api/fabric: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/fabric = %d, want 200", resp.StatusCode)
	}
	var got ledger.FabricBoard
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatalf("decode FabricBoard: %v", err)
	}
	if got.Work != want.Work || got.Messages != want.Messages || got.Build != want.Build {
		t.Fatalf("FabricBoard mismatch: got %+v, want %+v", got, want)
	}
}

func TestAPIFabric_FnErrorReturns500(t *testing.T) {
	t.Parallel()
	ts := testServer(t, Config{FabricFn: func() (ledger.FabricBoard, error) {
		return ledger.FabricBoard{}, fmt.Errorf("simulated fabric error")
	}})
	defer ts.Close()
	resp, err := http.Get(ts.URL + "/api/fabric")
	if err != nil {
		t.Fatalf("GET /api/fabric: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("GET /api/fabric = %d, want 500", resp.StatusCode)
	}
}

// ── Footer port truthfulness ───────────────────────────────────────────────

// TestPageShell_FooterShowsRuntimePort pins the fix for a display that lied
// about its own address: the sidebar footer renders "LOCAL NODE • 127.0.0.1:%d"
// from pageShell's port argument, NOT the DashboardPort package constant.
// Before this, `sirsi dashboard --port 8080` served a working UI that told the
// operator the node was on 9119 — the same shape as a probe reading a default
// instead of the canonical runtime value.
func TestPageShell_FooterShowsRuntimePort(t *testing.T) {
	t.Parallel()

	const custom = 8080
	if custom == DashboardPort {
		t.Fatal("test port must differ from DashboardPort or this proves nothing")
	}

	html := pageShell("Test", "home", "<p>body</p>", custom)

	if !strings.Contains(html, fmt.Sprintf("127.0.0.1:%d", custom)) {
		t.Errorf("footer does not show the runtime port %d", custom)
	}
	if strings.Contains(html, fmt.Sprintf("127.0.0.1:%d", DashboardPort)) {
		t.Errorf("footer still shows the DashboardPort constant %d instead of the runtime port", DashboardPort)
	}
}
