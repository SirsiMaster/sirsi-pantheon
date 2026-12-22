package routerstore

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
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

type legacyCancellationFixture struct {
	once     sync.Once
	done     chan struct{}
	started  chan *http.Request
	canceled chan *http.Request
}

func (t *legacyCancellationFixture) RoundTrip(req *http.Request) (*http.Response, error) {
	t.started <- req
	<-t.done // Deliberately ignores context and Request.Cancel.
	return nil, context.Canceled
}

func (t *legacyCancellationFixture) CancelRequest(req *http.Request) {
	select {
	case t.canceled <- req:
	default:
	}
	t.once.Do(func() { close(t.done) })
}

func TestMutationRedirectWrapperPreservesLegacyCancellation(t *testing.T) {
	transport := &legacyCancellationFixture{done: make(chan struct{}), started: make(chan *http.Request, 1), canceled: make(chan *http.Request, 1)}
	t.Cleanup(func() { transport.once.Do(func() { close(transport.done) }) })
	rs := &RemoteStore{base: "http://fixture.invalid", client: &http.Client{Transport: transport, Timeout: 100 * time.Millisecond}}
	done := make(chan error, 1)
	go func() { done <- rs.do(context.Background(), "AckItem", nil, nil) }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("legacy cancellation returned no error")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("legacy cancellation did not return promptly")
	}
	select {
	case req := <-transport.started:
		select {
		case canceled := <-transport.canceled:
			if canceled != req {
				t.Fatal("cancellation received a different request")
			}
		default:
			t.Fatal("legacy cancellation was not forwarded")
		}
	default:
		t.Fatal("legacy transport did not start")
	}
}

func TestMutationRedirectWrapperPreservesSpoolDeadline(t *testing.T) {
	root := t.TempDir()
	transport := newSpoolTransport(root, "fixture")
	transport.wait = 3 * time.Second
	rs := &RemoteStore{base: "http://spool", client: &http.Client{Transport: transport, Timeout: 100 * time.Millisecond}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- rs.do(ctx, "AckItem", nil, nil) }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("spool cancellation returned no error")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("spool cancellation did not return promptly")
	}
	files, globErr := filepath.Glob(filepath.Join(root, "fixture", "req", "*.json"))
	if globErr != nil || len(files) != 0 {
		t.Fatalf("unconsumed request remains: count=%d err=%v", len(files), globErr)
	}
}

func TestMutationRedirectWrapperPreservesHTTPDeadline(t *testing.T) {
	release := make(chan struct{})
	canceled := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		select {
		case <-r.Context().Done():
			canceled <- struct{}{}
		case <-release:
		}
	}))
	defer server.Close()
	defer close(release)
	client := server.Client()
	client.Timeout = 100 * time.Millisecond
	rs := &RemoteStore{base: server.URL, client: client}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- rs.do(ctx, "AckItem", nil, nil) }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("HTTP cancellation returned no error")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("HTTP cancellation did not return promptly")
	}
	select {
	case <-canceled:
	case <-time.After(time.Second):
		t.Fatal("fixture server did not observe cancellation")
	}
}
