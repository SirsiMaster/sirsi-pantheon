package routerstore

import (
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func TestPostgresPrototypeBoundCompletionAndOrdinaryStateWrite(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires disposable PostgreSQL fixture")
	}
	s := openTestStore(t)
	if err := s.AddTask(Task{Agent: "lane", TaskID: "first", Subject: "fixture"}); err != nil {
		t.Fatal(err)
	}
	lease, err := s.ClaimTask("lane", "first", "worker", "thread", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	r := Receipt{Kind: "pr", Value: "SirsiMaster/sirsi-pantheon#1", Tier: "router-verified", VerifiedAt: time.Now().UTC().Format(time.RFC3339)}
	if err := s.completeTaskLeaseTx("lane", "first", lease.Token, r, false); err != nil {
		t.Fatal(err)
	}
	obs, err := s.observeBoundReceipt("lane", "first")
	if err != nil || obs.rowIdentity == "" {
		t.Fatalf("binding: %+v %v", obs, err)
	}
	b, _ := json.Marshal(r)
	if _, err := s.exec(`UPDATE state SET value=? WHERE key=?`, string(b), receiptKey("lane", "first")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.observeBoundReceipt("lane", "first"); !errors.Is(err, ErrReceiptUnverifiable) {
		t.Fatalf("same-value write kept binding: %v", err)
	}
}

func TestPostgresPrototypeDuplicateAndInvalidFenceRollBack(t *testing.T) {
	if pgTestDSN() == "" {
		t.Skip("requires disposable PostgreSQL fixture")
	}
	s := openTestStore(t)
	r := Receipt{Kind: "ci", Value: "SirsiMaster/sirsi-pantheon#1@0123456789012345678901234567890123456789", Tier: "router-verified", VerifiedAt: time.Now().UTC().Format(time.RFC3339)}
	for _, id := range []string{"first", "second"} {
		if err := s.AddTask(Task{Agent: "lane", TaskID: id, Subject: id}); err != nil {
			t.Fatal(err)
		}
	}
	first, err := s.ClaimTask("lane", "first", "worker", "thread", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.completeTaskLeaseTx("lane", "first", first.Token, r, false); err != nil {
		t.Fatal(err)
	}
	second, err := s.ClaimTask("lane", "second", "worker", "thread", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.completeTaskLeaseTx("lane", "second", "wrong", r, false); !errors.Is(err, ErrLeaseInvalid) {
		t.Fatalf("invalid lease: %v", err)
	}
	var used *receiptUsedError
	if err := s.completeTaskLeaseTx("lane", "second", second.Token, r, false); !errors.As(err, &used) {
		t.Fatalf("duplicate: %v", err)
	}
	task, err := s.GetTask("lane", "second")
	if err != nil || task.Status != "in-progress" {
		t.Fatalf("duplicate left task changed: %+v %v", task, err)
	}
}
