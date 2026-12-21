package dashboard

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/SirsiMaster/sirsi-pantheon/internal/maat"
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
		{"navigation", func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "none") }},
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

func TestMaatCasebookActualConfiguredListener(t *testing.T) {
	ts := httptest.NewUnstartedServer(nil)
	_, portText, err := net.SplitHostPort(ts.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		t.Fatal(err)
	}
	s := New(Config{Port: port, MaatHistoryFn: func(context.Context, casebook.HistoryQuery) (casebook.HistorySearchResult, error) {
		return casebook.HistorySearchResult{}, nil
	}})
	ts.Config.Handler = s.handler
	ts.Start()
	defer ts.Close()
	resp, err := ts.Client().Get(ts.URL + maatCasebookPath)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("actual listener status=%d", resp.StatusCode)
	}
}

func TestMaatHistoryTailnetRequiresAdmittedIdentity(t *testing.T) {
	reads := 0
	s := New(Config{
		MaatHistoryFn: func(context.Context, casebook.HistoryQuery) (casebook.HistorySearchResult, error) {
			reads++
			return casebook.HistorySearchResult{}, nil
		},
		MaatDecisionsFn: func(int) ([]maat.Decision, error) { reads++; return nil, nil },
	})
	tailnet := tailnetOnly(s.handler, nil, false)
	for _, path := range []string{maatCasebookPath, maatDecisionsPath} {
		for _, login := range []string{"", "attacker@example.com"} {
			r := httptest.NewRequest(http.MethodGet, "https://mac.example.ts.net"+path, nil)
			if login != "" {
				r.Header.Set(tailnetUserHeader, login)
			}
			w := httptest.NewRecorder()
			tailnet.ServeHTTP(w, r)
			if w.Code != http.StatusForbidden || reads != 0 {
				t.Fatalf("path=%s login=%q status=%d reads=%d", path, login, w.Code, reads)
			}
		}
		// Supplying an identity header directly to the local listener is not admission.
		r := httptest.NewRequest(http.MethodGet, "http://attacker.example:9119"+path, nil)
		r.Header.Set(tailnetUserHeader, "user@sirsi.ai")
		w := httptest.NewRecorder()
		s.handler.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden || reads != 0 {
			t.Fatalf("local forged header: %s status=%d reads=%d", path, w.Code, reads)
		}
	}
	for i, path := range []string{maatCasebookPath, maatDecisionsPath} {
		r := httptest.NewRequest(http.MethodGet, "https://mac.example.ts.net"+path, nil)
		r.Header.Set(tailnetUserHeader, "user@sirsi.ai")
		r.Header.Set("Origin", "https://mac.example.ts.net")
		r.Header.Set("Sec-Fetch-Site", "same-origin")
		w := httptest.NewRecorder()
		tailnet.ServeHTTP(w, r)
		if w.Code != http.StatusOK || reads != i+1 || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("tailnet path=%s status=%d reads=%d", path, w.Code, reads)
		}
	}
	for _, path := range []string{maatCasebookPath, maatDecisionsPath} {
		r := casebookRequest(path)
		w := httptest.NewRecorder()
		cloudBoardOnly(s.handler).ServeHTTP(w, r)
		if w.Code != http.StatusNotFound || reads != 2 {
			t.Fatalf("cloud path=%s status=%d reads=%d", path, w.Code, reads)
		}
	}
}

func TestMaatDecisionsUsesLocalHistoryBoundary(t *testing.T) {
	reads := 0
	s := New(Config{MaatDecisionsFn: func(int) ([]maat.Decision, error) {
		reads++
		return nil, nil
	}})
	for _, change := range []func(*http.Request){
		func(r *http.Request) { r.Host = "attacker.example:9119"; r.Header.Set("Sec-Fetch-Site", "same-origin") },
		func(r *http.Request) { r.Header.Set("Origin", "https://foreign.example") },
		func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "none") },
	} {
		r := casebookRequest(maatDecisionsPath)
		change(r)
		w := httptest.NewRecorder()
		s.handler.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden || reads != 0 {
			t.Fatalf("status=%d reads=%d", w.Code, reads)
		}
	}
	w := httptest.NewRecorder()
	s.handler.ServeHTTP(w, casebookRequest(maatDecisionsPath))
	if w.Code != http.StatusOK || reads != 1 {
		t.Fatalf("local status=%d reads=%d", w.Code, reads)
	}
}
