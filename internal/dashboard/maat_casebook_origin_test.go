package dashboard

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/SirsiMaster/sirsi-pantheon/internal/maat/casebook"
)

func casebookRequest(target string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, target, nil)
	r.Host = "127.0.0.1:9119"
	return r
}

func TestMaatCasebookRejectsUntrustedBrowserBeforeReading(t *testing.T) {
	reads := 0
	s := New(Config{MaatHistoryFn: func(context.Context, casebook.HistoryQuery) (casebook.HistorySearchResult, error) {
		reads++
		return casebook.HistorySearchResult{}, nil
	}})
	for _, tc := range []struct {
		name   string
		change func(*http.Request)
	}{
		{"rebound-host", func(r *http.Request) {
			r.Host = "attacker.example:9119"
			r.Header.Set("Origin", "http://attacker.example:9119")
			r.Header.Set("Sec-Fetch-Site", "same-origin")
		}},
		{"wrong-port", func(r *http.Request) { r.Host = "localhost:12345" }},
		{"cross-site", func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") }},
		{"same-site", func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "same-site") }},
		{"foreign-origin", func(r *http.Request) { r.Header.Set("Origin", "https://foreign.example") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := casebookRequest("/api/maat/casebook")
			tc.change(req)
			w := httptest.NewRecorder()
			s.handler.ServeHTTP(w, req)
			if w.Code != http.StatusForbidden || w.Header().Get("Access-Control-Allow-Origin") != "" || w.Header().Get("Cache-Control") != "no-store" || reads != 0 {
				t.Fatalf("status=%d headers=%v reads=%d", w.Code, w.Header(), reads)
			}
		})
	}
	req := casebookRequest("/api/maat/casebook")
	req.Header.Set("Origin", "http://127.0.0.1:9119")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	w := httptest.NewRecorder()
	s.handler.ServeHTTP(w, req)
	if w.Code != http.StatusOK || reads != 1 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("same-origin status=%d reads=%d headers=%v", w.Code, reads, w.Header())
	}
}

func TestMaatCasebookDoesNotEscapeCloudOrTailnet(t *testing.T) {
	for name, handler := range map[string]http.Handler{
		"cloud":   cloudBoardOnly(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Fatal("cloud reached casebook") })),
		"tailnet": tailnetOnly(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Fatal("tailnet reached casebook") }), nil, false),
	} {
		t.Run(name, func(t *testing.T) {
			r := casebookRequest(maatCasebookPath)
			r.Header.Set(tailnetUserHeader, "user@sirsi.ai")
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if w.Code != http.StatusNotFound || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("status=%d headers=%v", w.Code, w.Header())
			}
		})
	}
}
