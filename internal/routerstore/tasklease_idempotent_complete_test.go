package routerstore

import (
	"errors"
	"testing"
	"time"
)

// A completion that committed but whose reply was lost must be safe to retry:
// same lease token, same receipt -> success, not "lease token invalid".
func TestCompleteTaskLeaseRetryAfterCommitIsSuccess(t *testing.T) {
	s := newTestStore(t)
	_ = s.MarkRequirementAudit("codex-home", "proof://empty")
	if err := s.AddTask(Task{Agent: "codex-home", TaskID: "A", Subject: "first"}); err != nil {
		t.Fatal(err)
	}
	lease, err := s.ClaimNextTask("codex-home", "worker", "thr", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	const receipt = "pr:SirsiMaster/fixture#3"
	if err := s.CompleteTaskLease("codex-home", "A", lease.Token, receipt); err != nil {
		t.Fatal(err)
	}
	if err := s.CompleteTaskLease("codex-home", "A", lease.Token, receipt); err != nil {
		t.Fatalf("retry of a committed completion must succeed, got %v", err)
	}
	// Control: a DIFFERENT receipt on an already-done task is still refused.
	if err := s.CompleteTaskLease("codex-home", "A", lease.Token, "pr:SirsiMaster/fixture#4"); !errors.Is(err, ErrLeaseInvalid) {
		t.Fatalf("a different receipt must not ride a finished task, got %v", err)
	}
}
