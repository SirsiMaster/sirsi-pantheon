package router

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

// A lost fence is contention, not corruption: the pass must be re-run. The
// pre-fix behavior was a single attempt whose error reached the caller as
// "OS-truth sweep incomplete", which is byte-identical to "nothing to reap".
func TestRetryOnLostFenceRedoesUntilItWins(t *testing.T) {
	calls := 0
	out, err := retryOnLostFence(func() ([]ReapedThread, error) {
		calls++
		if calls < 3 {
			return nil, fmt.Errorf("thread %q mutation %w", "thr-x", ErrLostLifecycleFence)
		}
		return []ReapedThread{{ThreadID: "thr-x"}}, nil
	})
	if err != nil {
		t.Fatalf("want success after contention clears, got %v", err)
	}
	if calls != 3 {
		t.Fatalf("want 3 attempts, got %d", calls)
	}
	if len(out) != 1 {
		t.Fatalf("want the winning pass's result, got %v", out)
	}
}

// The retry is scoped to the fence signal only. Any other failure is returned
// on the first attempt — retrying a real error just delays the report.
func TestRetryOnLostFenceDoesNotRetryOtherErrors(t *testing.T) {
	calls := 0
	boom := errors.New("store is unreadable")
	_, err := retryOnLostFence(func() ([]ReapedThread, error) {
		calls++
		return nil, boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("want the original error, got %v", err)
	}
	if calls != 1 {
		t.Fatalf("want 1 attempt for a non-fence error, got %d", calls)
	}
}

// Contention that never clears must still surface — a retry budget that
// silently swallowed the last failure would reinstate the exact false
// "nothing to reap" reading this change exists to remove.
func TestRetryOnLostFenceSurfacesPersistentContention(t *testing.T) {
	calls := 0
	_, err := retryOnLostFence(func() ([]ReapedThread, error) {
		calls++
		return nil, fmt.Errorf("thread %q mutation %w", "thr-y", ErrLostLifecycleFence)
	})
	if !errors.Is(err, ErrLostLifecycleFence) {
		t.Fatalf("want the fence error surfaced after the budget, got %v", err)
	}
	if calls != 3 {
		t.Fatalf("want the full budget of 3 attempts, got %d", calls)
	}
}

// retryOnLostFenceErr is retryOnLostFence's counterpart for a plain-error
// pass (lifecycle-fence-lost: setThreadConsumerCapable had NO retry at all,
// unlike the two reap passes above). Same three behaviors, same budget.

func TestRetryOnLostFenceErrRedoesUntilItWins(t *testing.T) {
	calls := 0
	err := retryOnLostFenceErr(func() error {
		calls++
		if calls < 3 {
			return fmt.Errorf("thread %q mutation %w", "thr-x", ErrLostLifecycleFence)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("want success after contention clears, got %v", err)
	}
	if calls != 3 {
		t.Fatalf("want 3 attempts, got %d", calls)
	}
}

func TestRetryOnLostFenceErrDoesNotRetryOtherErrors(t *testing.T) {
	calls := 0
	boom := errors.New("store is unreadable")
	err := retryOnLostFenceErr(func() error {
		calls++
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("want the original error, got %v", err)
	}
	if calls != 1 {
		t.Fatalf("want 1 attempt for a non-fence error, got %d", calls)
	}
}

// Negative control for the fix itself: delete retryOnLostFenceErr's wiring
// out of setThreadConsumerCapable (revert to a single LoadThreadRegistry +
// mutate + SaveThreadRegistry call) and this test still passes unchanged,
// because it exercises the helper directly — so it alone does not prove the
// production call site uses it. TestRetryOnLostFenceErrSurfacesPersistentContention
// pins the budget; the wiring itself is verified by reading
// setThreadConsumerCapable's body, which now has no bare load-mutate-save
// path left to regress to silently.
func TestRetryOnLostFenceErrSurfacesPersistentContention(t *testing.T) {
	calls := 0
	err := retryOnLostFenceErr(func() error {
		calls++
		return fmt.Errorf("thread %q mutation %w", "thr-y", ErrLostLifecycleFence)
	})
	if !errors.Is(err, ErrLostLifecycleFence) {
		t.Fatalf("want the fence error surfaced after the budget, got %v", err)
	}
	if calls != 3 {
		t.Fatalf("want the full budget of 3 attempts, got %d", calls)
	}
}

// loseFenceTimes makes the mutators see ErrLostLifecycleFence on their first n
// saves, then behaves normally. Each retry reloads, so the final save is
// derived from fresh state.
func loseFenceTimes(t *testing.T, n int) *int {
	t.Helper()
	orig := getSaveThreadRegistryFn()
	calls := 0
	setSaveThreadRegistryFn(func(root string, reg *ThreadRegistry) error {
		calls++
		if calls <= n {
			return fmt.Errorf("thread mutation %w", ErrLostLifecycleFence)
		}
		return orig(root, reg)
	})
	t.Cleanup(func() { setSaveThreadRegistryFn(nil) })
	return &calls
}

// SuspendThread and ResumeThread used to abort on the first lost fence; they now
// redo against the fresh load like the reap passes (task fence-retry-all-mutators).
func TestSuspendResumeSurviveLostFence(t *testing.T) {
	root := t.TempDir()
	thr := mustRegister(t, root, "claude-pantheon", 4301)

	calls := loseFenceTimes(t, 2)
	s, err := SuspendThread(root, thr.ThreadID, nil)
	if err != nil || s.Status != ThreadStatusSuspended {
		t.Fatalf("SuspendThread after 2 lost fences: err=%v status=%v (calls=%d)", err, s, *calls)
	}
	if *calls != 3 {
		t.Errorf("expected 3 save attempts, got %d", *calls)
	}

	*calls = 0
	if _, err := ResumeThread(root, thr.ThreadID); err != nil {
		t.Fatalf("ResumeThread after lost fence: %v", err)
	}
}

// The retry budget is finite: a fence that never clears still surfaces.
func TestSuspendThreadGivesUpAfterBudget(t *testing.T) {
	root := t.TempDir()
	thr := mustRegister(t, root, "claude-pantheon", 4302)
	loseFenceTimes(t, 100)
	if _, err := SuspendThread(root, thr.ThreadID, nil); !errors.Is(err, ErrLostLifecycleFence) {
		t.Fatalf("want ErrLostLifecycleFence after the budget, got %v", err)
	}
}

func TestRetryOnLostFenceDoesNotRetryUnknownReleaseOutcome(t *testing.T) {
	calls := 0
	_, err := retryOnLostFence(func() ([]ReapedThread, error) {
		calls++
		return nil, releaseWriteError("fixture", ErrLostLifecycleFence)
	})
	var outcome *ReleaseOutcomeError
	if calls != 1 || !errors.Is(err, ErrReleaseOutcomeUnknown) || errors.Is(err, ErrLostLifecycleFence) || !errors.As(err, &outcome) || !errors.Is(outcome.Cause(), ErrLostLifecycleFence) || !strings.Contains(err.Error(), "write may have applied") || !strings.Contains(err.Error(), "may be delivered later") || !strings.Contains(err.Error(), "retain the unknown outcome") {
		t.Fatalf("calls=%d err=%v", calls, err)
	}
}
