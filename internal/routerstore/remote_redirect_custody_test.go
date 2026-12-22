package routerstore

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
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
				http.Redirect(w, r, destination.URL, status)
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
