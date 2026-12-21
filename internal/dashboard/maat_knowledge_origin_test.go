package dashboard

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/SirsiMaster/sirsi-pantheon/internal/maat/knowledge"
)

func knowledgeRequest(target string) *http.Request { return casebookRequest(target) }

func TestMaatKnowledgeActualConfiguredListener(t *testing.T) {
	ts := httptest.NewUnstartedServer(nil)
	_, portText, err := net.SplitHostPort(ts.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		t.Fatal(err)
	}
	s := New(Config{Port: port, MaatKnowledgeReadFn: func(context.Context, MaatKnowledgeReadRequest) (any, error) {
		return map[string]any{"items": []any{}}, nil
	}})
	ts.Config.Handler = s.handler
	ts.Start()
	defer ts.Close()
	resp, err := ts.Client().Get(ts.URL + "/api/maat/knowledge?query=retained")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("status=%d headers=%v", resp.StatusCode, resp.Header)
	}
}

func TestMaatKnowledgeOriginBoundary(t *testing.T) {
	reads := 0
	s := New(Config{MaatKnowledgeReadFn: func(context.Context, MaatKnowledgeReadRequest) (any, error) {
		reads++
		return map[string]any{"fixture": "retained private knowledge"}, nil
	}})
	id := strings.Repeat("a", 64)
	for _, query := range []string{"?query=retained", "?mode=detail&id=" + id, "?mode=history&id=" + id} {
		for name, mutate := range map[string]func(*http.Request){
			"rebound": func(r *http.Request) {
				r.Host = "attacker.example:9119"
				r.Header.Set("Origin", "http://attacker.example:9119")
				r.Header.Set("Sec-Fetch-Site", "same-origin")
			},
			"foreign-origin": func(r *http.Request) { r.Header.Set("Origin", "https://foreign.example") },
			"cross-site":     func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") },
			"wrong-port":     func(r *http.Request) { r.Host = "localhost:12345" },
			"forged-tailnet-header": func(r *http.Request) {
				r.Host = "attacker.example:9119"
				r.Header.Set(tailnetUserHeader, "user@sirsi.ai")
			},
		} {
			r := knowledgeRequest("/api/maat/knowledge" + query)
			mutate(r)
			w := httptest.NewRecorder()
			s.handler.ServeHTTP(w, r)
			if w.Code != http.StatusForbidden || w.Header().Get("Cache-Control") != "no-store" || reads != 0 {
				t.Fatalf("%s %s status=%d reads=%d", name, query, w.Code, reads)
			}
		}
	}
	r := knowledgeRequest("/api/maat/knowledge?query=retained")
	r.Header.Set("Origin", "http://127.0.0.1:9119")
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	w := httptest.NewRecorder()
	s.handler.ServeHTTP(w, r)
	if w.Code != http.StatusOK || reads != 1 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("local status=%d reads=%d", w.Code, reads)
	}
	tailnet := tailnetOnly(s.handler, nil, false)
	r = httptest.NewRequest(http.MethodGet, "https://mac.example.ts.net/api/maat/knowledge?query=retained", nil)
	w = httptest.NewRecorder()
	tailnet.ServeHTTP(w, r)
	if w.Code != http.StatusForbidden || reads != 1 {
		t.Fatalf("unauthenticated tailnet status=%d reads=%d", w.Code, reads)
	}
	r.Header.Set(tailnetUserHeader, "user@sirsi.ai")
	r.Header.Set("Origin", "https://mac.example.ts.net")
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	w = httptest.NewRecorder()
	tailnet.ServeHTTP(w, r)
	if w.Code != http.StatusOK || reads != 2 {
		t.Fatalf("admitted tailnet status=%d reads=%d", w.Code, reads)
	}
}

func TestMaatKnowledgeLegacyProducerAlsoProtected(t *testing.T) {
	reads := 0
	s := New(Config{MaatKnowledgeFn: func(string) (knowledge.View, error) { reads++; return knowledge.View{}, nil }})
	r := knowledgeRequest("/api/maat/knowledge")
	r.Host = "attacker.example:9119"
	w := httptest.NewRecorder()
	s.handler.ServeHTTP(w, r)
	if w.Code != http.StatusForbidden || reads != 0 {
		t.Fatalf("legacy status=%d reads=%d", w.Code, reads)
	}
}
