package routerstore

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestSessionThreadObservationBoundSnapshot(t *testing.T) {
	for _, tc := range []struct {
		name, host, tokenMachine, sessionHost, rowHost, payloadHost, payloadMachine, mutation string
		want                                                                                  bool
	}{
		{"physical", "old-host", "machine-1", "machine-1", "old-host", "old-host", "machine-1", "", true},
		{"adopted alias", "old-host", "machine-1", "old-host", "machine-1", "", "machine-1", "", true},
		{"logical cloud", "cloud-fixture", "", "cloud-fixture", "cloud-fixture", "cloud-fixture", "", "", true},
		{"foreign cloud", "cloud-fixture", "", "cloud-fixture", "cloud-other", "cloud-other", "", "", false},
		{"foreign machine", "old-host", "machine-1", "old-host", "old-host", "old-host", "machine-2", "", false},
		{"status mismatch", "old-host", "machine-1", "old-host", "old-host", "old-host", "machine-1", "status", false},
		{"stale", "old-host", "machine-1", "old-host", "old-host", "old-host", "machine-1", "stale", false},
		{"revoked token", "old-host", "machine-1", "old-host", "old-host", "old-host", "machine-1", "token", false},
		{"revoked session", "old-host", "machine-1", "old-host", "old-host", "old-host", "machine-1", "session", false},
		{"different token", "old-host", "machine-1", "old-host", "old-host", "old-host", "machine-1", "wrong-token", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := OpenPath(filepath.Join(t.TempDir(), "test.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = s.Close() }()
			_, tok, err := s.MintHostToken(tc.host, "test")
			if err != nil {
				t.Fatal(err)
			}
			if tc.tokenMachine != "" {
				if _, err := s.exec(`UPDATE host_tokens SET machine_id=? WHERE token_id=?`, tc.tokenMachine, tok.ID); err != nil {
					t.Fatal(err)
				}
			}
			sess, err := s.mintSessionForToken(tok.ID, tc.sessionHost, "agent", "runtime", "thread")
			if err != nil {
				t.Fatal(err)
			}
			payload, err := json.Marshal(map[string]any{"thread_id": "thread", "agent_id": "agent", "status": "active", "host": tc.payloadHost, "machine_id": tc.payloadMachine, "pid": 42, "start_time": "fixture"})
			if err != nil {
				t.Fatal(err)
			}
			record := ThreadRecord{ThreadID: "thread", Agent: "agent", Status: "active", Host: tc.rowHost, LastSeenAt: time.Now().UTC().Format(time.RFC3339Nano), Payload: payload}
			if err := s.UpsertThreads([]ThreadRecord{record}); err != nil {
				t.Fatal(err)
			}
			switch tc.mutation {
			case "status":
				_, err = s.exec(`UPDATE threads SET status='closed' WHERE thread_id='thread'`)
			case "stale":
				_, err = s.exec(`UPDATE threads SET last_seen_at='2020-01-01T00:00:00Z' WHERE thread_id='thread'`)
			case "token":
				_, err = s.exec(`UPDATE host_tokens SET revoked='yes' WHERE token_id=?`, tok.ID)
			case "session":
				_, err = s.exec(`UPDATE sessions SET revoked='yes' WHERE session_id=?`, sess.ID)
			case "wrong-token":
				_, err = s.exec(`UPDATE sessions SET token_id='other' WHERE session_id=?`, sess.ID)
			}
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.WithValue(context.Background(), sessionThreadActorKey{}, sessionThreadActor{Session: sess, TokenID: tok.ID})
			got, err := s.ObserveSessionThread(ctx)
			if (err == nil) != tc.want {
				t.Fatalf("got %+v err=%v want success %v", got, err, tc.want)
			}
			if tc.want && (got.ThreadID != "thread" || got.PID != 42 || got.Agent != "agent") {
				t.Fatalf("wrong projection %+v", got)
			}
		})
	}
}

func TestSessionThreadObservationRefusesUnstampedCaller(t *testing.T) {
	s, err := OpenPath(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if _, err := s.ObserveSessionThread(context.Background()); err == nil {
		t.Fatal("unstamped caller accepted")
	}
}

func TestSessionThreadObservationScopedHTTP(t *testing.T) {
	t.Setenv("CODEX_SESSION_ID", "")
	t.Setenv("CODEX_THREAD_ID", "")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	f := newScopedFixture(t, []string{"cloud-a"})
	payload := []byte(`{"thread_id":"own","agent_id":"cloud-a","status":"active","host":"cloud-host","pid":42,"start_time":"fixture"}`)
	record := ThreadRecord{ThreadID: "own", Agent: "cloud-a", Host: f.host, Status: "active", LastSeenAt: time.Now().UTC().Format(time.RFC3339Nano), Payload: payload}
	if err := f.backend.UpsertThreads([]ThreadRecord{record}); err != nil {
		t.Fatal(err)
	}
	client := f.client("cloud-a")
	client.threadID = "own"
	defer func() { _ = client.Close() }()
	got, err := client.ObserveSessionThread(context.Background())
	if err != nil || got.ThreadID != "own" || got.Binding != "cloud-named-host" || got.PID != 42 {
		t.Fatalf("own call: %+v %v", got, err)
	}
	if _, err := f.backend.exec(`UPDATE threads SET status='closed' WHERE thread_id='own'`); err != nil {
		t.Fatal(err)
	}
	if _, err := client.ObserveSessionThread(context.Background()); err == nil {
		t.Fatal("closed envelope accepted")
	}
}

func TestSessionThreadObservationBootstrapHTTPRefused(t *testing.T) {
	t.Setenv("CODEX_SESSION_ID", "")
	t.Setenv("CODEX_THREAD_ID", "")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	f := newScopedFixture(t, []string{"cloud-a"})
	client := NewMemoryOnlyRemoteStore(f.url, "t0k")
	client.host, client.agent, client.threadID = f.host, "cloud-a", "own"
	defer func() { _ = client.Close() }()
	if _, err := client.ObserveSessionThread(context.Background()); err == nil {
		t.Fatal("bootstrap accepted")
	}
}

// Cancellation is an operational error, not a claim that a token is revoked.
func TestSessionThreadObservationPreservesCancellation(t *testing.T) {
	s, err := OpenPath(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	ctx = context.WithValue(ctx, sessionThreadActorKey{}, sessionThreadActor{Session: Session{ID: "id", ThreadID: "thread"}, TokenID: "token"})
	if _, err := s.ObserveSessionThread(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("lost cancellation: %v", err)
	}
}

// A host token can mint a session naming a same-host sibling. This documents
// the trust boundary: the response alone is not proof of process ownership.
func TestSessionThreadObservationAllowsTokenHolderSibling(t *testing.T) {
	s, err := OpenPath(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	_, tok, err := s.MintHostToken("cloud-fixture", "test")
	if err != nil {
		t.Fatal(err)
	}
	sess, err := s.mintSessionForToken(tok.ID, "cloud-fixture", "agent", "runtime", "sibling")
	if err != nil {
		t.Fatal(err)
	}
	payload := []byte(`{"thread_id":"sibling","agent_id":"agent","status":"active","host":"cloud-fixture","pid":42,"start_time":"fixture"}`)
	if err := s.UpsertThreads([]ThreadRecord{{ThreadID: "sibling", Agent: "agent", Host: "cloud-fixture", Status: "active", LastSeenAt: time.Now().UTC().Format(time.RFC3339Nano), Payload: payload}}); err != nil {
		t.Fatal(err)
	}
	ctx := context.WithValue(context.Background(), sessionThreadActorKey{}, sessionThreadActor{Session: sess, TokenID: tok.ID})
	got, err := s.ObserveSessionThread(ctx)
	if err != nil || got.ThreadID != "sibling" {
		t.Fatalf("host credential boundary: %+v %v", got, err)
	}
}
