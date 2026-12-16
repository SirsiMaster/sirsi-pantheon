package stacklab

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHubModelRefusesRedirectWithoutForwardingAccountToken(t *testing.T) {
	received := make(chan string, 1)
	destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received <- r.Header.Get("Authorization")
		_ = json.NewEncoder(w).Encode(HubModel{Repo: "mlx-community/Qwen3.8-27B-4bit", Revision: testRev,
			Files: []HubFile{{Name: "config.json", Size: 10, SHA256: testSum}}})
	}))
	defer destination.Close()
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, destination.URL, http.StatusFound)
	}))
	defer hub.Close()
	fallback := make(chan struct{}, 1)
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fallback <- struct{}{}
	}))
	defer second.Close()
	configuredRedirectCalled := false
	client := hub.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error {
		configuredRedirectCalled = true
		return nil
	}
	c := &HubClient{URLs: []string{hub.URL, second.URL}, Token: "fixture-token", HTTP: client}
	_, err := c.Resolve(context.Background(), "hub:mlx-community/Qwen3.8-27B-4bit@"+testRev)
	if err == nil {
		t.Error("redirected listing was admitted")
	}
	select {
	case token := <-received:
		t.Errorf("redirect destination was contacted (authorization present: %t)", token != "")
	default:
	}
	select {
	case <-fallback:
		t.Error("HTTP response incorrectly triggered transport failover")
	default:
	}
	if configuredRedirectCalled {
		t.Error("caller redirect policy was invoked")
	}
	_ = client.CheckRedirect(nil, nil)
	if !configuredRedirectCalled {
		t.Error("caller HTTP client was mutated")
	}
}
