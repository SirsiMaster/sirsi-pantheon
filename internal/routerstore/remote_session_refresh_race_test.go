package routerstore

import (
	"context"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestLateReadSessionRejectionPreservesNewerSession(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseOld := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseOld()
	rs := newRemoteStore("http://fixture.invalid", "", &callerBinding{agent: "fixture"})
	rs.sessionDir = t.TempDir()
	rs.session = Session{ID: "old", Secret: "fixture"}
	var requests atomic.Int32
	rs.client = &http.Client{Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		status, body := http.StatusOK, `{}`
		if strings.HasSuffix(req.URL.Path, "/MintSession") {
			body = `{"result":[{"id":"unexpected","secret":"fixture"}]}`
		} else if requests.Add(1) == 1 {
			close(entered)
			<-release
			status, body = http.StatusUnauthorized, `{"error":{"name":"ErrSessionUnknown","message":"fixture"}}`
		}
		return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	result := make(chan error, 1)
	go func() { result <- rs.callCtx(context.Background(), "Get", nil) }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("old read did not start")
	}
	rs.mu.Lock()
	rs.session = Session{ID: "newer", Secret: "fixture"}
	rs.sessionEpoch++
	rs.mu.Unlock()
	if err := os.WriteFile(rs.sessionPath(), []byte(`{"id":"newer"}`), 0600); err != nil {
		t.Fatal(err)
	}
	releaseOld()
	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("read recovery: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("read did not finish")
	}
	rs.mu.Lock()
	id := rs.session.ID
	rs.mu.Unlock()
	if id != "newer" {
		t.Fatalf("late read cleared newer session: %q", id)
	}
	if got, err := os.ReadFile(rs.sessionPath()); err != nil || string(got) != `{"id":"newer"}` {
		t.Fatalf("late read changed newer cache: %v", err)
	}
}
