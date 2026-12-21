package dashboard

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/maat"
	"github.com/SirsiMaster/sirsi-pantheon/internal/maat/casebook"
)

func receiptFixture() (casebook.Case, maat.HistoricalReceiptProjection) {
	ref := &maat.PreflightReceiptReference{ReceiptSHA256: strings.Repeat("a", 64), ActionSHA256: strings.Repeat("b", 64), RegistrySHA256: strings.Repeat("c", 64), StoreBinding: maat.ReceiptStoreBinding{State: "initialized", StoreUUID: "b3c515a2-4773-4653-86d1-8a5734c2ee45"}}
	c := casebook.Case{Kind: "failure memory preflight", Evidence: receiptEvidence(ref), Determination: "pass", FailureMemoryReceipt: ref}
	p := maat.HistoricalReceiptProjection{Schema: maat.HistoricalReceiptProjectionSchema, ReceiptSHA256: ref.ReceiptSHA256, ActionManifestSHA256: ref.ActionSHA256, RegistrySnapshotSHA256: ref.RegistrySHA256, HistoricalDecision: maat.PreflightPass, EvaluatedAtUTC: time.Now().UTC(), ReadAtUTC: time.Now().UTC(), RegistryRelation: "same", Freshness: "historical", DetailsWithheld: true}
	return c, p
}

func receiptRequest(method, target string) *http.Request {
	r := httptest.NewRequest(method, target, nil)
	r.Host = "127.0.0.1:9119"
	r.Header.Set("X-Sirsi-Receipt-Read", "1")
	return r
}

func TestMaatHistoricalReceiptHTTPBindingAndFailures(t *testing.T) {
	c, projection := receiptFixture()
	one := int64(1)
	page := casebook.HistorySearchResult{View: casebook.View{Cases: []casebook.Case{c}}, Window: casebook.HistoryWindow{Snapshot: "snapshot", Coverage: maat.HistoryCoverageComplete, EvidenceMatches: &one, EvidenceMatchesComplete: true}}
	reads := 0
	s := New(Config{MaatHistoryFn: func(context.Context, casebook.HistoryQuery) (casebook.HistorySearchResult, error) { return page, nil }, MaatReceiptFn: func(context.Context, casebook.Case) (maat.HistoricalReceiptProjection, error) {
		reads++
		return projection, nil
	}})
	valid := maatHistoricalReceiptPath + "?" + url.Values{"evidence": {c.Evidence}, "snapshot": {"snapshot"}}.Encode()
	request := func(method, target string) *httptest.ResponseRecorder {
		r := httptest.NewRecorder()
		s.handler.ServeHTTP(r, receiptRequest(method, target))
		if r.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("missing no-store for %s", target)
		}
		return r
	}
	r := request(http.MethodGet, valid)
	var got maat.HistoricalReceiptProjection
	if r.Code != http.StatusOK || json.Unmarshal(r.Body.Bytes(), &got) != nil || got.ReceiptSHA256 != c.FailureMemoryReceipt.ReceiptSHA256 || got.ActionAuthorized || !got.DetailsWithheld || reads != 1 {
		t.Fatalf("valid receipt: status=%d body=%s reads=%d", r.Code, r.Body, reads)
	}
	for _, target := range []string{maatHistoricalReceiptPath, valid + "&extra=1", valid + "&snapshot=other", maatHistoricalReceiptPath + "?evidence=bad&snapshot=snapshot"} {
		if r := request(http.MethodGet, target); r.Code != http.StatusBadRequest {
			t.Fatalf("invalid %s: %d", target, r.Code)
		}
	}
	if r := request(http.MethodPost, valid); r.Code != http.StatusMethodNotAllowed {
		t.Fatalf("post: %d", r.Code)
	}
	if reads != 1 {
		t.Fatalf("invalid input opened receipt: %d", reads)
	}
	for name, mutate := range map[string]func(){
		"changed-snapshot": func() { page.Window.Snapshot = "other" },
		"partial":          func() { page.Window.Coverage = maat.HistoryCoveragePartial; page.Window.NextCursor = "" },
		"duplicate":        func() { n := int64(2); page.Window.EvidenceMatches = &n },
		"integrity":        func() { page.Integrity.InvalidCount = 1 },
		"legacy": func() {
			ref := *c.FailureMemoryReceipt
			ref.StoreBinding.State = "legacy-explicit"
			page.View.Cases[0].FailureMemoryReceipt = &ref
		},
		"false-authority": func() { projection.ActionAuthorized = true },
	} {
		t.Run(name, func(t *testing.T) {
			page = casebook.HistorySearchResult{View: casebook.View{Cases: []casebook.Case{c}}, Window: casebook.HistoryWindow{Snapshot: "snapshot", Coverage: maat.HistoryCoverageComplete, EvidenceMatches: &one, EvidenceMatchesComplete: true}}
			_, projection = receiptFixture()
			mutate()
			if r := request(http.MethodGet, valid); r.Code == http.StatusOK {
				t.Fatalf("accepted %s: %s", name, r.Body)
			}
		})
	}
}

func TestMaatHistoricalReceiptDoesNotEscapeCloudOrTailnet(t *testing.T) {
	c, _ := receiptFixture()
	url := maatHistoricalReceiptPath + "?" + url.Values{"evidence": {c.Evidence}, "snapshot": {"snapshot"}}.Encode()
	for name, handler := range map[string]http.Handler{
		"cloud":   cloudBoardOnly(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Fatal("cloud reached receipt handler") })),
		"tailnet": tailnetOnly(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Fatal("tailnet reached receipt handler") }), nil, false),
	} {
		t.Run(name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, url, nil)
			r.Header.Set(tailnetUserHeader, "user@sirsi.ai")
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if w.Code != http.StatusNotFound {
				t.Fatalf("status=%d", w.Code)
			}
		})
	}
}

func TestMaatHistoricalReceiptSanitizesProducerErrors(t *testing.T) {
	c, _ := receiptFixture()
	one := int64(1)
	s := New(Config{MaatHistoryFn: func(context.Context, casebook.HistoryQuery) (casebook.HistorySearchResult, error) {
		return casebook.HistorySearchResult{View: casebook.View{Cases: []casebook.Case{c}}, Window: casebook.HistoryWindow{Snapshot: "s", Coverage: maat.HistoryCoverageComplete, EvidenceMatches: &one, EvidenceMatchesComplete: true}}, nil
	}, MaatReceiptFn: func(context.Context, casebook.Case) (maat.HistoricalReceiptProjection, error) {
		return maat.HistoricalReceiptProjection{}, errors.New("private /path")
	}})
	r := httptest.NewRecorder()
	s.handler.ServeHTTP(r, receiptRequest(http.MethodGet, maatHistoricalReceiptPath+"?"+url.Values{"evidence": {c.Evidence}, "snapshot": {"s"}}.Encode()))
	if r.Code != http.StatusServiceUnavailable || strings.Contains(r.Body.String(), "/path") {
		t.Fatalf("response: %d %s", r.Code, r.Body)
	}
}

func TestMaatHistoricalReceiptHTTPWithRealJournalAndStore(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	if _, err := maat.InitializeDefaultStore(); err != nil {
		t.Fatal(err)
	}
	store, err := maat.OpenDefaultStore()
	if err != nil {
		t.Fatal(err)
	}
	scope := maat.Scope{Component: "private-component", Profile: "private-profile", Operation: "private-operation"}
	receipt, err := store.Preflight(scope)
	if err != nil {
		t.Fatal(err)
	}
	retained, err := store.RetainPreflightReceipt(receipt)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	journal := &maat.FileDecisionJournal{Path: filepath.Join(home, "decisions.jsonl")}
	if err := maat.ProjectFailureMemoryPreflight(journal, retained); err != nil {
		t.Fatal(err)
	}
	history := func(ctx context.Context, q casebook.HistoryQuery) (casebook.HistorySearchResult, error) {
		q.Context = ctx
		return casebook.SearchHistory(journal, q)
	}
	initial, err := history(context.Background(), casebook.HistoryQuery{Query: casebook.Query{Limit: 50}, Scope: maat.HistoryScopeAll})
	if err != nil || initial.Window.Coverage != maat.HistoryCoverageComplete || len(initial.View.Cases) != 1 {
		t.Fatalf("initial history: %+v %v", initial.Window, err)
	}
	c := initial.View.Cases[0]
	s := New(Config{MaatHistoryFn: history, MaatReceiptFn: casebook.ReadHistoricalReceipt})
	target := maatHistoricalReceiptPath + "?" + url.Values{"evidence": {c.Evidence}, "snapshot": {initial.Window.Snapshot}}.Encode()
	w := httptest.NewRecorder()
	s.handler.ServeHTTP(w, receiptRequest(http.MethodGet, target))
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "private-") || strings.Contains(w.Body.String(), home) {
		t.Fatalf("real journal/store: status=%d body=%s", w.Code, w.Body)
	}
	var got maat.HistoricalReceiptProjection
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got.ReceiptSHA256 != retained.Reference().ReceiptSHA256 || got.ActionAuthorized || !got.DetailsWithheld {
		t.Fatalf("projection: %+v %v", got, err)
	}
	original, err := os.ReadFile(journal.Path)
	if err != nil {
		t.Fatal(err)
	}
	if err := journal.Append(maat.Decision{Time: time.Now().UTC().Format(time.RFC3339Nano), Host: "fixture", Kind: "allocation", Requester: "fixture", Assessed: "fixture", Determination: "pass", Why: "append"}); err != nil {
		t.Fatal(err)
	}
	w = httptest.NewRecorder()
	s.handler.ServeHTTP(w, receiptRequest(http.MethodGet, target))
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "snapshot_changed") {
		t.Fatalf("appended history: %d %s", w.Code, w.Body)
	}
	tampered := bytes.Replace(original, []byte("private-component"), []byte("private-componeNt"), 1)
	if bytes.Equal(tampered, original) || len(tampered) != len(original) {
		t.Fatal("tamper fixture did not preserve length")
	}
	if err := os.WriteFile(journal.Path, tampered, 0600); err != nil {
		t.Fatal(err)
	}
	w = httptest.NewRecorder()
	s.handler.ServeHTTP(w, receiptRequest(http.MethodGet, target))
	if w.Code == http.StatusOK {
		t.Fatalf("tampered prefix accepted: %s", w.Body)
	}
}

func TestMaatHistoricalReceiptBrowserBoundaryAndConcurrentLimit(t *testing.T) {
	c, projection := receiptFixture()
	one := int64(1)
	started, release := make(chan struct{}), make(chan struct{})
	s := New(Config{MaatHistoryFn: func(ctx context.Context, _ casebook.HistoryQuery) (casebook.HistorySearchResult, error) {
		close(started)
		select {
		case <-release:
		case <-ctx.Done():
			return casebook.HistorySearchResult{}, ctx.Err()
		}
		return casebook.HistorySearchResult{View: casebook.View{Cases: []casebook.Case{c}}, Window: casebook.HistoryWindow{Snapshot: "s", Coverage: maat.HistoryCoverageComplete, EvidenceMatches: &one, EvidenceMatchesComplete: true}}, nil
	}, MaatReceiptFn: func(context.Context, casebook.Case) (maat.HistoricalReceiptProjection, error) { return projection, nil }})
	target := maatHistoricalReceiptPath + "?" + url.Values{"evidence": {c.Evidence}, "snapshot": {"s"}}.Encode()
	for name, modify := range map[string]func(*http.Request){
		"missing-header": func(r *http.Request) { r.Header.Del("X-Sirsi-Receipt-Read") },
		"cross-site":     func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") },
		"foreign-origin": func(r *http.Request) { r.Header.Set("Origin", "https://foreign.example") },
		"rebound-host": func(r *http.Request) {
			r.Host = "attacker.example:9119"
			r.Header.Set("Origin", "http://attacker.example:9119")
			r.Header.Set("Sec-Fetch-Site", "same-origin")
		},
		"unserved-port": func(r *http.Request) { r.Host = "localhost:12345"; r.Header.Set("Origin", "http://localhost:12345") },
	} {
		t.Run(name, func(t *testing.T) {
			r := receiptRequest(http.MethodGet, target)
			modify(r)
			w := httptest.NewRecorder()
			s.handler.ServeHTTP(w, r)
			if w.Code != http.StatusForbidden {
				t.Fatalf("status=%d", w.Code)
			}
		})
	}
	select {
	case <-started:
		t.Fatal("rejected request reached history")
	default:
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	canceledRequest := receiptRequest(http.MethodGet, target).WithContext(canceled)
	canceledResult := httptest.NewRecorder()
	s.handler.ServeHTTP(canceledResult, canceledRequest)
	if canceledResult.Code != http.StatusServiceUnavailable {
		t.Fatalf("canceled read status=%d", canceledResult.Code)
	}
	select {
	case <-started:
		t.Fatal("canceled request reached history")
	default:
	}
	preflight := httptest.NewRequest(http.MethodOptions, target, nil)
	preflight.Header.Set("Origin", "https://foreign.example")
	preflight.Header.Set("Access-Control-Request-Headers", "x-sirsi-receipt-read")
	preflightResult := httptest.NewRecorder()
	s.handler.ServeHTTP(preflightResult, preflight)
	if preflightResult.Code != http.StatusMethodNotAllowed || preflightResult.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("cross-origin preflight accepted: %d", preflightResult.Code)
	}
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		w := httptest.NewRecorder()
		s.handler.ServeHTTP(w, receiptRequest(http.MethodGet, target))
		done <- w
	}()
	<-started
	w := httptest.NewRecorder()
	s.handler.ServeHTTP(w, receiptRequest(http.MethodGet, target))
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("concurrent read status=%d", w.Code)
	}
	close(release)
	if w := <-done; w.Code != http.StatusOK {
		t.Fatalf("first read status=%d body=%s", w.Code, w.Body)
	}
}

func TestMaatHistoricalReceiptLocalAuthorities(t *testing.T) {
	s := New(Config{Port: 9119, AltPorts: []int{8734}})
	for _, authority := range []string{"127.0.0.1:9119", "localhost:9119", "[::1]:8734"} {
		if !s.localReceiptAuthority(authority) {
			t.Fatalf("valid authority rejected: %q", authority)
		}
	}
	for _, authority := range []string{"attacker.example:9119", "127.0.0.1:8735", "localhost", "127.0.0.1:0", "127.0.0.1:65536"} {
		if s.localReceiptAuthority(authority) {
			t.Fatalf("invalid authority accepted: %q", authority)
		}
	}
	defaultHTTP := New(Config{Port: 80})
	for _, authority := range []string{"localhost", "127.0.0.1", "[::1]"} {
		if !defaultHTTP.localReceiptAuthority(authority) {
			t.Fatalf("default HTTP authority rejected: %q", authority)
		}
	}
	for _, authority := range []string{"attacker.example", "[::1", "localhost:bad"} {
		if defaultHTTP.localReceiptAuthority(authority) {
			t.Fatalf("invalid default HTTP authority accepted: %q", authority)
		}
	}
}

func TestMaatHistoricalReceiptContinuesBoundedHistoryAndRejectsDrift(t *testing.T) {
	c, projection := receiptFixture()
	one := int64(1)
	calls := 0
	snapshot := "same"
	failSnapshot := false
	s := New(Config{MaatHistoryFn: func(_ context.Context, q casebook.HistoryQuery) (casebook.HistorySearchResult, error) {
		calls++
		if q.Cursor == "" {
			return casebook.HistorySearchResult{Window: casebook.HistoryWindow{Snapshot: "same", Coverage: maat.HistoryCoveragePartial, NextCursor: "next"}}, nil
		}
		if q.Cursor != "next" {
			t.Fatalf("unexpected cursor %q", q.Cursor)
		}
		if failSnapshot {
			return casebook.HistorySearchResult{}, maat.ErrHistorySnapshotChanged
		}
		return casebook.HistorySearchResult{View: casebook.View{Cases: []casebook.Case{c}}, Window: casebook.HistoryWindow{Snapshot: snapshot, Coverage: maat.HistoryCoverageComplete, EvidenceMatches: &one, EvidenceMatchesComplete: true}}, nil
	}, MaatReceiptFn: func(context.Context, casebook.Case) (maat.HistoricalReceiptProjection, error) { return projection, nil }})
	target := maatHistoricalReceiptPath + "?" + url.Values{"evidence": {c.Evidence}, "snapshot": {"same"}}.Encode()
	w := httptest.NewRecorder()
	s.handler.ServeHTTP(w, receiptRequest(http.MethodGet, target))
	if w.Code != http.StatusOK || calls != 2 {
		t.Fatalf("continuation: status=%d calls=%d body=%s", w.Code, calls, w.Body)
	}
	snapshot = "changed"
	calls = 0
	w = httptest.NewRecorder()
	s.handler.ServeHTTP(w, receiptRequest(http.MethodGet, target))
	if w.Code != http.StatusConflict || calls != 2 {
		t.Fatalf("drift: status=%d calls=%d body=%s", w.Code, calls, w.Body)
	}
	snapshot = "same"
	failSnapshot = true
	calls = 0
	w = httptest.NewRecorder()
	s.handler.ServeHTTP(w, receiptRequest(http.MethodGet, target))
	if w.Code != http.StatusConflict || calls != 2 {
		t.Fatalf("producer snapshot error: status=%d calls=%d body=%s", w.Code, calls, w.Body)
	}
}

func TestMaatHistoricalReceiptContinuesRealJournal(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	if _, err := maat.InitializeDefaultStore(); err != nil {
		t.Fatal(err)
	}
	store, err := maat.OpenDefaultStore()
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := store.Preflight(maat.Scope{Component: "pantheon", Profile: "local-macos", Operation: "inert-deep-history"})
	if err != nil {
		t.Fatal(err)
	}
	retained, err := store.RetainPreflightReceipt(receipt)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	journal := &maat.FileDecisionJournal{Path: filepath.Join(home, "deep-history.jsonl")}
	if err := maat.ProjectFailureMemoryPreflight(journal, retained); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(journal.Path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	enc := json.NewEncoder(f)
	for i := 0; i < 2012; i++ {
		row := maat.Decision{Time: time.Date(2026, 9, 1, 0, i, 0, 0, time.UTC).Format(time.RFC3339Nano), Host: "inert", Kind: "allocation", Requester: "fixture", Assessed: "fixture", Determination: "pass", Why: strings.Repeat("x", 3000)}
		if err := enc.Encode(row); err != nil {
			_ = f.Close()
			t.Fatal(err)
		}
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	evidence, err := receipt.EvidenceReference()
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	history := func(ctx context.Context, q casebook.HistoryQuery) (casebook.HistorySearchResult, error) {
		calls++
		q.Context = ctx
		return casebook.SearchHistory(journal, q)
	}
	query := casebook.HistoryQuery{Query: casebook.Query{Limit: 2}, Scope: maat.HistoryScopeAll, Evidence: evidence}
	var page casebook.HistorySearchResult
	for n := 0; n < 128; n++ {
		page, err = history(context.Background(), query)
		if err != nil {
			t.Fatal(err)
		}
		if page.Window.Coverage == maat.HistoryCoverageComplete {
			break
		}
		if page.Window.NextCursor == "" {
			t.Fatal("partial scan has no continuation")
		}
		query.Cursor = page.Window.NextCursor
	}
	if page.Window.Coverage != maat.HistoryCoverageComplete || len(page.View.Cases) != 1 || calls < 2 {
		t.Fatalf("expected real multi-step history: calls=%d window=%+v", calls, page.Window)
	}
	s := New(Config{MaatHistoryFn: history, MaatReceiptFn: casebook.ReadHistoricalReceipt})
	target := maatHistoricalReceiptPath + "?" + url.Values{"evidence": {evidence}, "snapshot": {page.Window.Snapshot}}.Encode()
	calls = 0
	w := httptest.NewRecorder()
	s.handler.ServeHTTP(w, receiptRequest(http.MethodGet, target))
	if w.Code != http.StatusOK || calls < 2 {
		t.Fatalf("continued receipt: status=%d calls=%d body=%s", w.Code, calls, w.Body)
	}
}
