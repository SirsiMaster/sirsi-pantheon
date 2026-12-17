package main

import (
	"fmt"
	"os"
	"sync"

	"github.com/SirsiMaster/sirsi-pantheon/internal/router"
)

// Shared verification that a registered thread's recorded process anchor is
// this process or one of its ancestors with the same start time (the
// (pid, start_time) identity of ADR-024 Amendment 1). Used by the shared-Gemma
// producer and by `sirsi maat submit`; sirsi-maat-run's verify_runtime applies
// the same rule to the same row.

// submitAnchorMaxHops mirrors sirsi-maat-run verify_runtime's ancestry bound.
const submitAnchorMaxHops = 64

// anchorProbe is the injectable process-inspection seam (Rule A16/A21).
type anchorProbe struct {
	parent func(pid int) (int, error)
	start  func(pid int) string
}

var (
	anchorProbeMu sync.RWMutex
	anchorProbeFn = anchorProbe{
		parent: func(pid int) (int, error) {
			p, err := lookupAnchorProcess(pid)
			return p.parentPID, err
		},
		start: router.PIDStartTimeOf,
	}
)

func getAnchorProbe() anchorProbe {
	anchorProbeMu.RLock()
	defer anchorProbeMu.RUnlock()
	return anchorProbeFn
}

func setAnchorProbe(p anchorProbe) {
	anchorProbeMu.Lock()
	defer anchorProbeMu.Unlock()
	anchorProbeFn = p
}

// anchorIsSelfOrAncestor walks from the current process up the parent chain,
// bounded by maxHops and cycle-safe, and reports whether pid is on it.
func anchorIsSelfOrAncestor(pid, maxHops int, parent func(int) (int, error)) bool {
	seen := map[int]bool{}
	for cur := os.Getpid(); cur > 1 && !seen[cur] && len(seen) < maxHops; {
		if cur == pid {
			return true
		}
		seen[cur] = true
		next, err := parent(cur)
		if err != nil {
			return false
		}
		cur = next
	}
	return false
}

// verifyThreadAnchor checks that the row's anchor is this process or an
// ancestor with the recorded start signature. The Darwin signature is only
// second-resolution, so a match reduces but does not eliminate PID-reuse risk.
func verifyThreadAnchor(t router.Thread, maxHops int) error {
	if t.PID <= 1 || t.StartTime == "" {
		return fmt.Errorf("registration lacks a concrete process anchor")
	}
	probe := getAnchorProbe()
	if !anchorIsSelfOrAncestor(t.PID, maxHops, probe.parent) {
		return fmt.Errorf("registered anchor pid %d is not this process's ancestry", t.PID)
	}
	if probe.start(t.PID) != t.StartTime {
		return fmt.Errorf("registered anchor pid %d start identity changed", t.PID)
	}
	return nil
}

// Reuse the registration resolver rather than treating a Codex Desktop
// code-mode host (a broker child, not a tool ancestor) as somebody else's PID.
// Ambiguity, missing start identity and PID reuse still fail closed.
func sharedGemmaRuntimeOwned(t router.Thread, origin string, ancestor func(int) bool, resolve func(string) (int, error), start func(int) string) bool {
	if t.PID <= 1 || t.StartTime == "" || start(t.PID) != t.StartTime {
		return false
	}
	if ancestor(t.PID) {
		return true
	}
	if t.Surface != "codex" || origin != "Codex Desktop" {
		return false
	}
	anchor, err := resolve("codex")
	return err == nil && anchor == t.PID && start(t.PID) == t.StartTime
}

func sharedGemmaAncestor(pid int) bool {
	return anchorIsSelfOrAncestor(pid, maxAnchorAncestryHops, getAnchorProbe().parent)
}
