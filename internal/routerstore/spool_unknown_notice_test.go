package routerstore

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fixedTransport answers every request with one status and body.
type fixedTransport struct {
	status int
	body   string
}

func (t fixedTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: t.status, Body: io.NopCloser(strings.NewReader(t.body)), Header: make(http.Header)}, nil
}

// wantOneUnknownNotice checks the lane holds exactly one notice for id, worded
// as unknown, and that it travels outside the "undelivered" field, which older
// lane CLIs print as NOT delivered.
func wantOneUnknownNotice(t *testing.T, rl *Relay, id string) {
	t.Helper()
	ns := rl.noticesFor("x")
	if len(ns) != 1 || ns[0].ID != id || ns[0].To != "a" || ns[0].Title != "b" {
		t.Fatalf("want exactly one notice for %s, got %+v", id, ns)
	}
	text := FormatUndelivered(ns)
	if !strings.Contains(text, "may or may not have arrived") || !strings.Contains(text, "Check before sending again") ||
		strings.Contains(strings.ToLower(text), "not delivered") || strings.Contains(text, "refused") || strings.Contains(text, "expired") {
		t.Fatalf("wrong wording: %s", text)
	}
	if err := os.MkdirAll(filepath.Join(rl.Spool, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	publishedResponse(t, rl, "x", "r1")
	raw, err := os.ReadFile(filepath.Join(rl.Spool, "x", "res", "r1.json"))
	if err != nil {
		t.Fatal(err)
	}
	var wire struct{ Undelivered, Unconfirmed []UndeliveredNotice }
	if err := json.Unmarshal(raw, &wire); err != nil || len(wire.Undelivered) != 0 || len(wire.Unconfirmed) != 1 {
		t.Fatalf("unknown notice on the wrong field: %v %s", err, raw)
	}
}

func TestUnknownOutboxOutcomeTellsSender(t *testing.T) {
	for name, rt := range map[string]fixedTransport{
		"502":             {http.StatusBadGateway, `{}`},
		"unconfirmed 200": {http.StatusOK, ""},
	} {
		t.Run(name, func(t *testing.T) {
			rl, lane, _ := honestRelay(t, rt)
			seedSendGuarded(t, lane, "001-x", "a", "b")
			rl.drainOutbox(context.Background(), "x")
			if !exists(filepath.Join(lane, "failed", "001-x.json")) {
				t.Fatal("envelope must be parked")
			}
			wantOneUnknownNotice(t, rl, "001-x")

			// A restart keeps the one notice and adds none.
			next := &Relay{Spool: rl.Spool, Log: rl.Log}
			next.loadNotices()
			next.recoverInflight()
			wantOneUnknownNotice(t, next, "001-x")
		})
	}
}

// The envelope cannot be parked, so it stays in inflight/ and the next relay's
// startup recovery sees it again. The sender is still told only once.
func TestRetainedUnknownOutcomeIsNotNotifiedTwice(t *testing.T) {
	rl, lane, _ := honestRelay(t, fixedTransport{http.StatusBadGateway, `{}`})
	seedSendGuarded(t, lane, "001-x", "a", "b")
	if err := os.MkdirAll(filepath.Join(lane, "failed", "001-x.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	rl.drainOutbox(context.Background(), "x")
	if !exists(filepath.Join(lane, "inflight", "001-x.json")) {
		t.Fatal("fixture: envelope should be retained inflight")
	}
	next := &Relay{Spool: rl.Spool, Log: rl.Log}
	next.loadNotices()
	next.recoverInflight()
	wantOneUnknownNotice(t, next, "001-x")
}

// The lane client picks unknown notices up from the response it reads.
func TestUnknownNoticeReachesTheLaneClient(t *testing.T) {
	rl, _, _ := honestRelay(t, fixedTransport{http.StatusOK, `{}`})
	rl.recordUndelivered("x", "unknown-wire-001", spoolRequest{Method: "Send"}, 0)
	TakeUndeliveredNotices()
	req, err := http.NewRequest(http.MethodPost, "http://svc.invalid/v1/call/Send", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		resp, err := newSpoolTransport(rl.Spool, "x").RoundTrip(req)
		if err == nil {
			err = resp.Body.Close()
		}
		done <- err
	}()
	deadline := time.After(10 * time.Second)
	for {
		rl.serveOnce()
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
			for _, n := range TakeUndeliveredNotices() {
				if n.ID == "unknown-wire-001" && n.Unknown {
					return
				}
			}
			t.Fatal("client never saw the unknown notice")
		case <-deadline:
			t.Fatal("no response")
		case <-time.After(10 * time.Millisecond):
		}
	}
}
