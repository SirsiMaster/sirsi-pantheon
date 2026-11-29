package routerstore

import (
	"net/url"
	"testing"
	"time"
)

func prototypeService(t *testing.T) *SQLiteStore {
	t.Helper()
	dsn := pgTestDSN()
	if dsn == "" {
		t.Skip("requires disposable PostgreSQL fixture")
	}
	u, err := url.Parse(dsn)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") {
		t.Fatal("test requires an isolated PostgreSQL URL")
	}
	// The test cluster uses trust authentication. Switch only the role and
	// preserve the caller's database, socket, port and connection options.
	u.User = url.User("router_service")
	if u.Host == "" {
		u.Host = "localhost"
	}
	s, err := OpenPostgres(u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}
func prototypeSeed(t *testing.T, s *SQLiteStore, agent, id string) *TaskLease {
	t.Helper()
	if err := s.AddTask(Task{Agent: agent, TaskID: id, Subject: "fixture"}); err != nil {
		t.Fatal(err)
	}
	lease, err := s.ClaimTask(agent, id, "fixture-worker", "fixture-thread", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	return lease
}
func prototypeReceipt() Receipt {
	return Receipt{Kind: "pr", Value: "SirsiMaster/sirsi-pantheon#999999999", Tier: "router-verified", VerifiedAt: time.Now().UTC().Format(time.RFC3339)}
}
