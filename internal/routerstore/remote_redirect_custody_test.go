package routerstore

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestMutationRedirectDoesNotReplayRequest(t *testing.T) {
	for _, status := range []int{http.StatusMovedPermanently, http.StatusFound, http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var first, second atomic.Int32
			destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				second.Add(1)
				_, _ = io.WriteString(w, `{}`)
			}))
			defer destination.Close()
			origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				first.Add(1) // The first service may already have applied the mutation.
				http.Redirect(w, r, destination.URL+"?token=fixture-sensitive", status)
			}))
			defer origin.Close()
			rs := &RemoteStore{base: origin.URL, client: origin.Client()}
			err := rs.do(context.Background(), "AckItem", nil, nil)
			if first.Load() != 1 || second.Load() != 0 || !errors.Is(err, ErrRemoteOutcomeUnknown) {
				t.Fatalf("redirect replay or outcome mismatch: origin=%d destination=%d err=%v", first.Load(), second.Load(), err)
			}
			if rs.client.CheckRedirect != nil {
				t.Fatal("mutation call changed the shared client")
			}
			if strings.Contains(err.Error(), "fixture-sensitive") {
				t.Fatal("redirect location leaked into error")
			}
		})
	}
}

func TestPureReadKeepsExistingRedirectBehavior(t *testing.T) {
	var visits atomic.Int32
	destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		visits.Add(1)
		_, _ = io.WriteString(w, `{"result":[{"lease_id":"fixture"}]}`)
	}))
	defer destination.Close()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, destination.URL, http.StatusTemporaryRedirect)
	}))
	defer origin.Close()
	rs := &RemoteStore{base: origin.URL, client: origin.Client()}
	var result *TaskLease
	if err := rs.do(context.Background(), "Get", nil, nil, &result); err != nil || visits.Load() != 1 || result == nil {
		t.Fatalf("read redirect behavior changed: visits=%d err=%v", visits.Load(), err)
	}
}

func TestMalformedMutationRedirectIsUnknownAndDoesNotExposeLocation(t *testing.T) {
	var visits atomic.Int32
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		visits.Add(1)
		w.Header().Set("Location", "http://bad%zz/fixture-sensitive")
		w.WriteHeader(http.StatusTemporaryRedirect)
	}))
	defer origin.Close()
	rs := &RemoteStore{base: origin.URL, client: origin.Client()}
	err := rs.do(context.Background(), "AckItem", nil, nil)
	if visits.Load() != 1 || !errors.Is(err, ErrRemoteOutcomeUnknown) {
		t.Fatalf("unexpected mutation outcome: visits=%d error=%v", visits.Load(), err)
	}
	if strings.Contains(err.Error(), "fixture-sensitive") {
		t.Fatal("malformed redirect location leaked into error")
	}
}

func TestCommittedMutationRedirectDoesNotRepeatAtDestination(t *testing.T) {
	store := newTestStore(t)
	record := ThreadRecord{ThreadID: "fixture-thread", Agent: "fixture", Host: "fixture-host", Status: "active", LastSeenAt: time.Now().UTC().Format(time.RFC3339Nano), Payload: []byte(`{}`)}
	var destinationCalls atomic.Int32
	destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		destinationCalls.Add(1)
		_, _ = io.WriteString(w, `{"result":[true]}`)
	}))
	defer destination.Close()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		applied, err := store.UpsertThreadCAS(record)
		if err != nil || !applied {
			t.Errorf("fixture write failed: %v", err)
		}
		http.Redirect(w, r, destination.URL, http.StatusTemporaryRedirect)
	}))
	defer origin.Close()
	rs := &RemoteStore{base: origin.URL, client: origin.Client()}
	var applied bool
	err := rs.do(context.Background(), "UpsertThreadCAS", []any{record}, nil, &applied)
	if !errors.Is(err, ErrRemoteOutcomeUnknown) || destinationCalls.Load() != 0 {
		t.Fatalf("unexpected redirect outcome: calls=%d err=%v", destinationCalls.Load(), err)
	}
	got, err := store.GetThreadRecord(record.ThreadID)
	if err != nil || got.Status != "active" {
		t.Fatalf("first write not observed: %v", err)
	}
}
