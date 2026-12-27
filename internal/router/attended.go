package router

import (
	"sync"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/routercfg"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
)

// Attended-session liveness (A36 §mechanical enforcement).
//
// The headless build worker defers items younger than SIRSI_WORKER_MIN_AGE so
// it never races an attended session that is already handling them: it is an
// anti-stall BACKSTOP, not a racer. That deferral was unconditional, so when NO
// attended session existed the item still waited the full window with a
// healthy, polling worker deliberately declining it — the mechanical shape of
// "the agent stopped and nothing noticed". Every surface reads green
// throughout: launchctl says running, the worker log shows a normal cadence,
// and the item is simply open.
//
// This turns the constant into a condition: defer only while there is somebody
// to defer TO.

// IsAttendedSurface reports whether a surface is an ATTENDED agent session — an
// interactive session that claims fresh inbox items itself.
//
// This is deliberately NARROWER than "consumer-capable". surfaceWorker is
// non-resident and watches its inbox (WatcherFor: pull-loop, WatchesInbox
// true), so every capability-shaped predicate — including AgentArmed — counts
// the headless backstop worker as a live consumer. Used to gate the worker's
// own deferral that inverts into a deadlock: the worker sees itself as the
// attended session it is supposed to be backing up, defers to itself forever,
// and the item is never processed at all. That is strictly worse than the
// unconditional wait it replaces.
//
// Resident UI surfaces (menubar/TUI/macapp) are excluded for the separate
// reason codex-pantheon ruled on PR #389: a resident heartbeats but does not
// consume, so its liveness is not evidence that anything will claim the item.
func IsAttendedSurface(surface string) bool {
	switch surface {
	case surfaceClaude, surfaceCodex:
		return true
	default:
		return false
	}
}

// AttendedSessionLive reports whether agentID has a live attended session that
// can be expected to claim fresh inbox items.
//
// ADR-079 D1: an attended session is live on a fresh heartbeat. Loop evidence
// is not required — ADR-065 retired the per-lane watch loop, so requiring it
// meant no Claude session could ever read as attended. Registration already
// refuses one-shot `--print` workers (ADR-024 Am.1 §2) and wake loops register
// as surfaceWorker, so a fresh claude/codex record is a real interactive
// session. This is a dispatch-suppression fence, not proof of delivery.
//
// Fail direction: an unreadable registry reads as NOT ATTENDED (false), so the
// worker takes the item.
//
// The earlier reasoning here was that returning true is "conservative" because
// it degrades to the previous unconditional wait. That is exactly backwards
// under A36/ADR-057. Returning true fabricates an attended consumer out of an
// authority failure: the registry is the only thing that can say whether a
// human-attended session exists, and when it cannot answer, inventing a "yes"
// re-creates the fixed idle window this function exists to remove — the item
// sits unclaimed while every surface reports that someone is handling it.
// Silently waiting is not the safe default; it is the failure mode.
//
// Taking the item is the recoverable direction. Its cost is a build session
// that may duplicate an operator's work, which is visible and bounded. The
// cost of the other direction is work that is never picked up at all and no
// signal that anything is wrong. This is now the same fail-closed direction as
// AgentArmed: an unreadable authority must surface as absence, never presence.
func AttendedSessionLive(routerRoot, agentID string) bool {
	// A wake loop asks this on every pass, and the live list is hundreds of
	// kilobytes. Reread only the one thread that last answered yes, and judge
	// that fresh row by the same rule; any other answer reads the whole list.
	key := routerRoot + "\x00" + agentID
	if id, ok := attendedSeen.Load(key); ok && routercfg.StoreWake() {
		if reg, err := loadThreadRow(id.(string)); err == nil && attendedBy(reg, agentID) != nil {
			return true
		}
		attendedSeen.Delete(key)
	}
	reg, err := LoadLiveThreadRegistry(routerRoot)
	if err != nil {
		return false
	}
	t := attendedBy(reg, agentID)
	if t != nil && t.ThreadID != "" {
		attendedSeen.Store(key, t.ThreadID)
	}
	return t != nil
}

// attendedSeen maps root+agent to the thread id that last proved it attended.
var attendedSeen sync.Map

func loadThreadRow(threadID string) (*ThreadRegistry, error) {
	store, err := routerstore.ResolveReadOnlyLocal()
	if err != nil {
		return nil, err
	}
	defer store.Close()
	return loadThreadRegistryOneStore(store, threadID)
}

func attendedThreadLive(reg *ThreadRegistry, agentID string) bool {
	return attendedBy(reg, agentID) != nil
}

// attendedBy returns a thread in reg that makes agentID attended, or nil.
func attendedBy(reg *ThreadRegistry, agentID string) *Thread {
	now := time.Now().UTC()
	for _, t := range reg.SortedThreads() {
		if t == nil || t.AgentID != agentID {
			continue
		}
		if t.Status.IsTerminal() || t.Status.IsParked() {
			continue
		}
		if IsAttendedSurface(t.Surface) && !t.IsStale(now, DefaultThreadStaleAfter) && !isOwnConsumerRecord(t) {
			return t
		}
	}
	return nil
}

// A one-shot `codex exec` consumer registers its own session (it needs the record
// for task claims) and then exits, leaving a fresh-heartbeat claude/codex record
// that read as an attended session for ~3 minutes after every run. The loop that
// dispatched the worker knows its pid and start time, so the record it left is
// never an attended session — running or gone. A real session cannot match: it
// never had a (pid, start time) this process dispatched. Any missing or differing
// piece keeps today's behavior (counts as attended).
//
// The list is in memory and per process: it lives only in a wake-loop/informer
// process, so `sirsi thread attended` and PingLane (other processes) are
// unaffected. After a loop restart it starts empty, so today's short hold applies
// once; a still-running consumer is re-added when adopted from its marker.
const ownConsumerMax = 32

type ownConsumer struct {
	pid   int
	start string
}

var (
	ownConsumerMu   sync.Mutex
	ownConsumerList []ownConsumer
)

// noteOwnConsumer remembers a consumer this process dispatched or adopted. start
// must come from getPIDStartFn, the same probe registration records. An unknown
// start time is not remembered: without it the match could not be exact.
func noteOwnConsumer(pid int, start string) {
	if pid < minAgentPID || start == "" {
		return
	}
	ownConsumerMu.Lock()
	defer ownConsumerMu.Unlock()
	for _, c := range ownConsumerList {
		if c.pid == pid && c.start == start {
			return
		}
	}
	ownConsumerList = append(ownConsumerList, ownConsumer{pid, start})
	if len(ownConsumerList) > ownConsumerMax {
		ownConsumerList = append([]ownConsumer(nil), ownConsumerList[len(ownConsumerList)-ownConsumerMax:]...)
	}
}

// isOwnConsumerRecord reports whether t is the session record of a consumer this
// process started: same host, same pid, same recorded start time.
func isOwnConsumerRecord(t *Thread) bool {
	if t.PID < minAgentPID || t.StartTime == "" || t.Host == "" {
		return false
	}
	if host, err := routerstore.ThreadOwnerHost(); err != nil || host != t.Host {
		return false
	}
	if t.MachineID != "" && !SameMachine(t.MachineID, MachineID()) {
		return false
	}
	ownConsumerMu.Lock()
	defer ownConsumerMu.Unlock()
	for _, c := range ownConsumerList {
		if c.pid == t.PID && c.start == t.StartTime {
			return true
		}
	}
	return false
}
