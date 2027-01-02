package mercury

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestStartSendsOneQualifiedRun(t *testing.T) {
	var calls atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != "POST" || r.URL.Path != "/api/run" || r.Header.Get("X-Mercury-Run") != "1" || r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("unexpected request: %s %s %v", r.Method, r.URL, r.Header)
		}
		var body struct {
			Kind, Trip, Transport, Engine, Decode string
			Seconds                               int
			Legs                                  []struct {
				Path []string
				Hops []struct{ Cables []string }
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Kind != "mercury" || body.Trip != "oneway" || body.Transport != "tcp" || body.Engine != "mercury" || body.Decode != "cpu" || body.Seconds != 60 || len(body.Legs) != 1 || len(body.Legs[0].Hops) != 1 || body.Legs[0].Path[0] != "M5" || body.Legs[0].Hops[0].Cables[0] != "en2" {
			t.Errorf("bad request body: %+v %v", body, err)
		}
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"id":"run9"}`))
	}))
	defer s.Close()
	result := New(s.URL+"/api/v1/dashboard").Start(context.Background(), StartRequest{From: "M5", To: "M1", Cables: []string{"en2"}, Seconds: 60, Transport: "tcp"})
	if result.State != "accepted" || result.JobID != "run9" || calls.Load() != 1 {
		t.Fatalf("result %+v calls %d", result, calls.Load())
	}
}

func TestStartFailClosedAndNeverRetriesUnknown(t *testing.T) {
	var calls atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		c, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			_ = c.Close()
		}
	}))
	defer s.Close()
	c := New(s.URL + "/api/v1/dashboard")
	valid := StartRequest{From: "M5", To: "M1", Cables: []string{"en2"}, Seconds: 60, Transport: "tcp"}
	if got := c.Start(context.Background(), valid); got.State != "unknown" || calls.Load() != 1 {
		t.Fatalf("unknown %+v calls=%d", got, calls.Load())
	}
	valid.From = "--bad"
	if got := c.Start(context.Background(), valid); got.State != "invalid" || calls.Load() != 1 {
		t.Fatalf("invalid %+v calls=%d", got, calls.Load())
	}
	c.Endpoint = "http://8.8.8.8/api/v1/dashboard"
	valid.From = "M5"
	if got := c.Start(context.Background(), valid); got.State != "invalid" || calls.Load() != 1 {
		t.Fatalf("public %+v calls=%d", got, calls.Load())
	}
}

func TestStartRejectsRedirectAndDoesNotEchoPeerText(t *testing.T) {
	var destinationCalls atomic.Int32
	destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		destinationCalls.Add(1)
		w.WriteHeader(http.StatusAccepted)
	}))
	defer destination.Close()
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, destination.URL, http.StatusTemporaryRedirect)
	}))
	defer source.Close()
	spec := StartRequest{From: "M1", To: "M5", Cables: []string{"en1"}, Seconds: 60, Transport: "tcp"}
	result := New(source.URL+"/api/v1/dashboard").Start(context.Background(), spec)
	if result.State != "unknown" || destinationCalls.Load() != 0 {
		t.Fatalf("redirect: %+v destination calls %d", result, destinationCalls.Load())
	}
}

func TestStartMalformedSuccessIsUnknown(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"id":"../bad"}`))
	}))
	defer s.Close()
	result := New(s.URL+"/api/v1/dashboard").Start(context.Background(), StartRequest{From: "M1", To: "M5", Cables: []string{"en1"}, Seconds: 60, Transport: "tcp"})
	if result.State != "unknown" || result.JobID != "" {
		t.Fatalf("malformed accepted result %+v", result)
	}
}
