package routerstore

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// Two same-second sends with the same ID must not erase the first result.
// The clock and database are synthetic and isolated from the real router.
func TestLegacySendCollisionPreservesClosedItem(t *testing.T) {
	s := newTestStore(t)
	id, err := s.Send("sender", "recipient", "same title", "review", "first")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AckItem(id); err != nil {
		t.Fatal(err)
	}
	if err := s.CloseItem(id, "retained result"); err != nil {
		t.Fatal(err)
	}
	before, err := s.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	secondID, sendErr := s.Send("sender", "recipient", "same title", "review", "second")
	after, err := s.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	if after.Status != before.Status || after.Result != before.Result || after.AckedAt != before.AckedAt || after.Instructions != before.Instructions {
		t.Fatalf("same-ID send erased existing recipient state: before=(%q,%q,%q,%q), after=(%q,%q,%q,%q)", before.Status, before.Result, before.AckedAt, before.Instructions, after.Status, after.Result, after.AckedAt, after.Instructions)
	}
	if sendErr == nil || secondID != "" {
		t.Fatalf("ambiguous second send must refuse: id=%q err=%v", secondID, sendErr)
	}
	items, err := s.ListAll(t.Context())
	if err != nil || len(items) != 1 {
		t.Fatalf("collision created a duplicate: items=%+v err=%v", items, err)
	}
}

// A same-ID retry after a lost Send response must not create another delivery.
type discardFirstSendResponse struct{ done atomic.Bool }

func (d *discardFirstSendResponse) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err == nil && req.URL.Path == "/v1/call/Send" && d.done.CompareAndSwap(false, true) {
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		return nil, errors.New("synthetic lost send response")
	}
	return resp, err
}
func TestLegacySendLostResponseDoesNotDuplicate(t *testing.T) {
	s := newTestStore(t)
	now := time.Now().UTC().Truncate(time.Second)
	s.now = func() time.Time { return now }
	h, err := Handler(s, ServerOptions{Token: "fixture", now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	client := NewRemoteStore(srv.URL, "fixture")
	client.sessionDir = ""
	client.now = func() time.Time { return now }
	client.client.Transport = &discardFirstSendResponse{}
	if _, err := client.Send("sender", "recipient", "same title", "review", "body"); err == nil {
		t.Fatal("expected a lost response")
	}
	if _, err := client.Send("sender", "recipient", "same title", "review", "body"); err == nil {
		t.Fatal("uncertain retry must refuse")
	}
	items, err := s.ListAll(t.Context())
	if err != nil || len(items) != 1 {
		t.Fatalf("retry duplicated a delivery: items=%+v err=%v", items, err)
	}
}
