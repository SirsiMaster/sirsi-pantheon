// Package router — wake.go
//
// Wake-or-declare-unavailable (PR#2 router hardening). The honest-liveness work
// (#79/#80) and the stranded-inbox surface (#85) tell us WHICH agents have work
// waiting and whether they are armed. This file closes the loop: on a SUPERVISOR
// or DOCTOR tick (never on `router send`), it walks every open inbox item and for
// each one either (a) confirms the target is armed and leaves it, (b) wakes the
// target via an explicitly-configured, reachable adapter exactly once, or (c)
// records wake_status:wake-unavailable on the item itself — so a stranded item is
// never silent and never blind-spawned.
//
// Design constraints (claude-home bind 2026-06-19, codex SME):
//  1. Wake fires from a supervisor/doctor pass, not inside router send.
//  2. LaunchAgent pull-loops are pull-loop watchers, armed by HEARTBEAT freshness
//     — never the loop-monitor pgrep gate (#79/#80 stays Claude-only).
//  3. Interactive claude-* are never daemonized/blind-spawned — if unarmed they
//     are routed via the claude-home conduit or marked wake-unavailable.
//  4. cli-spawn is EXPLICIT-only: a legacy Command array (WakeMechanism()'s
//     cli-spawn default) must NOT trigger a wake.
//  5. The mechanism enum carries launchagent + none (wakemechanism.go).
//  6. Delivery truth is additive item frontmatter, not a sidecar (work.SetWake).
//  7. Idempotency: item wake_attempted_at + (for LaunchAgent) label/pidfile/flock.
package router

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/dispatch"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routercfg"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
	"github.com/SirsiMaster/sirsi-pantheon/internal/work"

	"github.com/SirsiMaster/sirsi-pantheon/internal/maat/knownfail"
	"github.com/SirsiMaster/sirsi-pantheon/internal/version"
)

// Wake status values recorded on an item's wake_status frontmatter field.
const (
	WakeStatusPending     = "pending"
	WakeStatusAttempted   = "wake-attempted"
	WakeStatusUnavailable = "wake-unavailable"
	WakeStatusArmed       = "armed"
)

// DefaultWakeRetryAfter bounds re-invocation: once an item records a
// wake_attempted_at, the pass will not invoke its adapter again until this long
// has elapsed. Keeps repeated supervisor ticks from spawning a worker per tick.
const DefaultWakeRetryAfter = 10 * time.Minute

// inboxUnion lists open items for agent (all agents if agent==""), unioning the
// store with the files when the ADR-036/037 cutover is active so store-only
// items are visible to the internal/router surfaces (node-status, supervisor,
// wake pass). Default-off it is exactly work.ListInbox — byte-identical — and if
// the store cannot open it degrades to files rather than failing the surface.
func inboxUnion(routerRoot, agent string) ([]work.Item, error) {
	if !routercfg.StoreWake() {
		return work.ListInbox(routerRoot, agent)
	}
	f, err := dispatch.OpenRoot(routerRoot)
	if err != nil {
		// FAIL CLOSED. Post-cutover the store is the authority and the files are a
		// frozen legacy copy; degrading to them on a store-open failure resurrects
		// closed work through pull/wake/plan/board — reproducing the exact P0 this
		// path was fixed for, precisely when the store is unavailable. The facade's
		// own read methods fail closed for the same reason; this must match them.
		return nil, fmt.Errorf("router: store unavailable and the cutover makes it the sole authority (refusing to read frozen legacy files): %w", err)
	}
	defer func() { _ = f.Close() }()
	return f.Inbox(agent)
}

// inboxUnionAll reads EVERY open item once and partitions by recipient.
//
// The supervisor used to call inboxUnion(routerRoot, id) inside its per-agent
// loop, and each call is a full dispatch.OpenRoot → Inbox → Close. With 22
// registered agents that is 22 SQLite open/close cycles PER TICK, every tick,
// each one dirtying WAL and journal pages — measured at ~2.1 GB/day of disk
// writes, enough that the kernel filed a disk-writes report (claude-home,
// router item 20260731-105700).
//
// The work is identical: one open, one read, partition in memory. Agents with
// no items get an empty slice rather than being absent, so callers keep their
// existing "every registered agent appears" contract.
func inboxUnionAll(routerRoot string, agentIDs []string) (map[string][]work.Item, error) {
	all, err := inboxUnion(routerRoot, "")
	if err != nil {
		return nil, err
	}
	byAgent := make(map[string][]work.Item, len(agentIDs))
	for _, id := range agentIDs {
		byAgent[id] = nil
	}
	for _, it := range all {
		if _, tracked := byAgent[it.To]; tracked {
			byAgent[it.To] = append(byAgent[it.To], it)
		}
	}
	return byAgent, nil
}

// OpenItems is inboxUnion for callers outside this package (the CLI's ctr,
// conduit-tick, and plan surfaces). Every reader of open work must go through
// ONE cutover-aware entry point — a surface still calling work.ListInbox
// directly reads the frozen legacy files and reports closed items as open.
func OpenItems(routerRoot, agent string) ([]work.Item, error) {
	return inboxUnion(routerRoot, agent)
}

// RecentItems is AllItems bounded to open work plus items closed within `window`:
// the work board's pace and turnaround only look back a week, so reading the whole
// history (13k+ rows, 6-20 s per call on the service) every refresh was pure cost.
func RecentItems(routerRoot string, window time.Duration) ([]work.Item, error) {
	if !routercfg.StoreWake() {
		return work.ListAll(routerRoot)
	}
	f, err := dispatch.OpenRoot(routerRoot)
	if err != nil {
		return nil, fmt.Errorf("router: store unavailable and the cutover makes it the sole authority (refusing to read frozen legacy files): %w", err)
	}
	defer func() { _ = f.Close() }()
	return f.ListRecent(time.Now().Add(-window))
}

// AllItems is OpenItems for whole-corpus readers (the work board's pace and
// turnaround stats), which need closed items too.
func AllItems(routerRoot string) ([]work.Item, error) {
	if !routercfg.StoreWake() {
		return work.ListAll(routerRoot)
	}
	f, err := dispatch.OpenRoot(routerRoot)
	if err != nil {
		return nil, fmt.Errorf("router: store unavailable and the cutover makes it the sole authority (refusing to read frozen legacy files): %w", err)
	}
	defer func() { _ = f.Close() }()
	return f.ListAll()
}

// AgentWakeHealth (the readiness verdict) is defined in nodestatus.go — it is the
// per-agent wake-readiness type the node-status surface already exposes. The wake
// pass reuses it so the surfaced readiness and the acted-on readiness are one type.

// ExplicitWakeMechanism returns ONLY the explicitly-configured wake mechanism.
// Unlike AgentConfig.WakeMechanism(), it never infers cli-spawn from a bare
// Command array: a legacy command agent has declared no wake intent and must
// never be blind-spawned on a tick (constraint 4). Returns "" for such agents.
func ExplicitWakeMechanism(cfg AgentConfig) string {
	return strings.TrimSpace(cfg.Wake.Mechanism)
}

// isInteractiveSpawn reports a delivery capability, not a model vendor. New
// registrations declare wake.session_mode. The Claude fallback preserves the
// fail-closed behavior of legacy records until they are migrated.
func isInteractiveSpawn(cfg AgentConfig) bool {
	switch strings.TrimSpace(cfg.Wake.SessionMode) {
	case "interactive":
		return true
	case "headless":
		return false
	default:
		return strings.EqualFold(strings.TrimSpace(cfg.Type), "claude")
	}
}

// ProbeWakeReadiness probes whether cfg can be woken right now without
// blind-spawning. It is the HONEST, explicit-only readiness the wake pass acts
// on (and node-status can surface): unlike the legacy permissive view, a bare
// command array is NOT treated as wakeable.
func ProbeWakeReadiness(cfg AgentConfig) AgentWakeHealth {
	mech := ExplicitWakeMechanism(cfg)
	h := AgentWakeHealth{AgentID: cfg.ID, Mechanism: mech}
	switch mech {
	case "":
		h.Detail = "no explicit wake mechanism — legacy command agents are never blind-spawned (set wake.mechanism to enable)"
	case WakeNone:
		// A35: "wake.mechanism=none" only says no wake ADAPTER. Consumer-mode
		// lanes (nearly all of them, by design) are delivered by consumer.command
		// via the wake loop, so reporting them as "wake disabled" turned the
		// normal delivery path into a false outage and masked real failures.
		// Scope: this reads the declaration only; whether the loop is alive is
		// the stranded-inbox / armed-watcher checks' job.
		if len(cfg.Consumer.Command) > 0 || strings.TrimSpace(cfg.Consumer.Mode) == "resident" {
			h.ConsumerDelivered = true
			h.Detail = "delivered by consumer.command via the wake loop (no wake adapter by design)"
		} else {
			h.Detail = "wake disabled (mechanism: none)"
		}
	case WakeCLISpawn:
		switch {
		case isInteractiveSpawn(cfg):
			h.Detail = fmt.Sprintf("interactive %s agent — not blind-spawned; arm its /loop or route via claude-home conduit", cfg.Type)
		case len(cfg.Command) == 0:
			h.Detail = "cli-spawn configured but command array is empty"
		default:
			if _, err := exec.LookPath(cfg.Command[0]); err != nil {
				h.Detail = fmt.Sprintf("cli-spawn command %q not found in PATH", cfg.Command[0])
			} else {
				h.Ready, h.Adapter, h.Detail = true, WakeCLISpawn, "explicit cli-spawn ready"
			}
		}
	case WakeAPICall:
		if strings.TrimSpace(cfg.Wake.Endpoint) == "" {
			h.Detail = "api-call configured but wake.endpoint is empty"
		} else {
			h.Ready, h.Adapter, h.Detail = true, WakeAPICall, cfg.Wake.Endpoint
		}
	case WakeMCPNotification:
		// MCP wake is not yet wired in the pull-model CLI — there is no invoker
		// that can deliver an MCP notification, so readiness MUST report not-ready.
		// The doctor's report view and the acted-on pass must agree; claiming
		// "ready" here while the invoker always fails is dishonest readiness
		// (codex SME #89, finding 3). Wire an adapter before flipping this.
		h.Detail = "mcp-notification wake is not yet wired in the pull-model CLI — use launchagent or api-call"
	case WakeSessionMessage:
		// Reached only when no live session armed the lane (ADR-079 D4): a closed
		// interactive session cannot be resurrected locally. Say so, not "unsupported".
		h.Detail = "needs-owner: no live attended session for this session-message lane; a closed interactive session cannot be resurrected locally"
	case WakeLaunchAgent:
		label := WakeLaunchAgentLabel(cfg.ID)
		if !launchAgentInstalled(label) {
			h.Detail = fmt.Sprintf("launchagent %s not installed — run `sirsi router wake-install %s`", label, cfg.ID)
		} else {
			h.Ready, h.Adapter, h.Detail = true, WakeLaunchAgent, label
		}
	default:
		h.Detail = fmt.Sprintf("unsupported wake mechanism %q", mech)
	}
	return h
}

// WakeInvoke performs the side effect of waking an agent via the named adapter.
// Injectable (Rule A16) + mutex-guarded (Rule A21) so the wake pass is testable
// without spawning real processes or making network calls.
type WakeInvoke func(cfg AgentConfig, adapter string) error

var (
	wakeInvokeMu sync.RWMutex
	wakeInvokeFn WakeInvoke = defaultWakeInvoke
)

func getWakeInvoke() WakeInvoke {
	wakeInvokeMu.RLock()
	defer wakeInvokeMu.RUnlock()
	return wakeInvokeFn
}

func setWakeInvoke(fn WakeInvoke) {
	wakeInvokeMu.Lock()
	defer wakeInvokeMu.Unlock()
	if fn == nil {
		fn = defaultWakeInvoke
	}
	wakeInvokeFn = fn
}

// launchctlTimeout bounds every launchctl subprocess this package spawns.
//
// `launchctl kickstart -k` against a label sitting at `state = spawn scheduled`
// never returns: -k means kill-then-start, and with nothing running it blocks
// waiting for a spawn that will not come. That is the RESTING state of an
// interval-driven wake agent, not a corrupt one, so bootout+bootstrap buys a
// single iteration and the next pass hangs again. Observed 2026-07-29: one
// `sirsi router doctor --fix` stuck 18m15s in wait4 on this exact call, leaving
// orphaned launchctl clients behind that blocked forever after their parent died.
//
// A doctor that never returns is strictly worse than one that reports a label it
// could not reach, so the deadline is short and the failure is explicit.
// A var, not a const, purely so the deadline test can shorten it — the timeout
// path is only real if a test can drive a child that actually outlives it.
var launchctlTimeout = 15 * time.Second

// runLaunchctl runs launchctl under a hard deadline. On expiry CommandContext
// kills the child, which is what keeps hung clients from accumulating.
func runLaunchctl(args ...string) error {
	return runBounded("launchctl", args...)
}

// runBounded runs name under launchctlTimeout and wraps context.DeadlineExceeded
// on expiry so callers (and tests) can tell a timeout from a real exit status.
// Run returning at all means the child was killed and reaped by CommandContext.
//
// Split out from runLaunchctl so the deadline is exercisable with a command that
// genuinely blocks; any launchctl invocation the test could reach either returns
// immediately or hangs the test suite for the full production bound.
func runBounded(name string, args ...string) error {
	return runBoundedContext(context.Background(), name, args...)
}
func runBoundedContext(parent context.Context, name string, args ...string) error {
	ctx, cancel := context.WithTimeout(parent, launchctlTimeout)
	defer cancel()
	err := exec.CommandContext(ctx, name, args...).Run()
	if ctx.Err() == context.DeadlineExceeded {
		// Deliberately says nothing about launchd state. This helper also carries
		// print, bootout, and the checker probes, and a timeout there tells us
		// only that launchctl did not answer — asserting a `spawn scheduled` label
		// would be inventing an unobserved state, which is the same class of
		// mistake as the "parked" diagnosis this change removed. Callers that
		// actually know the operation add their own context.
		return fmt.Errorf("%s %s: no response in %s: %w",
			name, strings.Join(args, " "), launchctlTimeout, context.DeadlineExceeded)
	}
	return err
}

// wakeChildEnv builds a spawned worker's environment: the launcher's, MINUS the
// two Rule-of-Ra identity variables, plus the worker's own cfg.Env. A child
// must take its audience from its OWN registered thread (cfg.Env), never
// inherit the launcher's ambient identity — otherwise a worker spawned by a
// process that carries SIRSI_AGENT_ID/SIRSI_THREAD_ID (e.g. the supervisor,
// which now binds its own identity for the Rule of Ra) would mint a session
// attributed to the launcher, or keep the launcher's thread with its own agent
// (an invalid tuple). Scrubbing both before the overlay makes cfg.Env the sole
// source of a child's identity (SSA 2026-09-10, PR #730).
func wakeChildEnv(base []string, cfg AgentConfig) []string {
	out := make([]string, 0, len(base)+len(cfg.Env))
	for _, kv := range base {
		if strings.HasPrefix(kv, "SIRSI_AGENT_ID=") || strings.HasPrefix(kv, "SIRSI_THREAD_ID=") {
			continue
		}
		out = append(out, kv)
	}
	for k, v := range cfg.Env {
		out = append(out, k+"="+v)
	}
	return out
}

func defaultWakeInvoke(cfg AgentConfig, adapter string) error {
	// Before spawning, and before a kickstart -k of the lane's running loop.
	if IsLaneQuarantined(cfg.ID) {
		return fmt.Errorf("wake %s: lane is quarantined on this Mac", cfg.ID)
	}
	switch adapter {
	case WakeCLISpawn:
		if len(cfg.Command) == 0 {
			return fmt.Errorf("cli-spawn: empty command")
		}
		cmd := exec.Command(cfg.Command[0], cfg.Command[1:]...)
		cmd.Dir = cfg.Cwd
		cmd.Env = wakeChildEnv(os.Environ(), cfg)
		// Detach (Unix Setsid) + Release so the nudged worker survives this
		// short-lived doctor tick and leaves no zombie — the established
		// cmd/sirsi router-event spawn pattern (codex SME #89, finding 2).
		cmd.SysProcAttr = detachedSysProcAttr()
		if err := cmd.Start(); err != nil {
			return err
		}
		return cmd.Process.Release()
	case WakeAPICall:
		req, err := http.NewRequest(http.MethodPost, cfg.Wake.Endpoint, nil)
		if err != nil {
			return err
		}
		if cfg.Wake.Auth != "" {
			req.Header.Set("Authorization", cfg.Wake.Auth)
		}
		resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 300 {
			return fmt.Errorf("api-call: wake endpoint returned %s", resp.Status)
		}
		return nil
	case WakeLaunchAgent:
		// The pull-loop is resident; kick it to poll immediately.
		label := WakeLaunchAgentLabel(cfg.ID)
		target := fmt.Sprintf("gui/%d/%s", os.Getuid(), label)
		if err := runLaunchctl("kickstart", "-k", target); err != nil {
			// Only here do we know the operation was a kickstart -k, which is the
			// one that blocks when the label has a spawn scheduled but nothing
			// running. runBounded stays silent about launchd state precisely so
			// this inference lives where it is actually warranted.
			if errors.Is(err, context.DeadlineExceeded) {
				return fmt.Errorf("wake %s: launchctl kickstart -k %s did not return in %s — "+
					"the label likely has a spawn scheduled with nothing running yet: %w",
					cfg.ID, target, launchctlTimeout, err)
			}
			return err
		}
		return nil
	default:
		// Includes mcp-notification: ProbeWakeReadiness never yields it as a
		// ready adapter (not yet wired), so this is the honest failure if reached.
		return fmt.Errorf("no invoker for adapter %q", adapter)
	}
}

// WakeOutcome is one item's result in a wake pass.
type WakeOutcome struct {
	ItemID  string `json:"item_id"`
	AgentID string `json:"agent_id"`
	Adapter string `json:"adapter,omitempty"`
	Detail  string `json:"detail,omitempty"`
}

// WakePassReport summarizes one wake-or-declare-unavailable pass.
type WakePassReport struct {
	Armed       []WakeOutcome `json:"armed,omitempty"`
	Attempted   []WakeOutcome `json:"attempted,omitempty"`
	Unavailable []WakeOutcome `json:"unavailable,omitempty"`
}

// WakePass runs one wake-or-declare-unavailable pass over every OPEN inbox item.
// This is the supervisor/doctor-tick wake (constraint 1): it is never called from
// `router send`. For each item, by its target agent:
//   - armed (a non-terminal, heartbeat-FRESH thread exists) → annotate armed, no spawn.
//   - unarmed + WakeHealth.Ready → invoke the adapter ONCE (idempotent via the
//     item's wake_attempted_at), annotate wake-attempted.
//   - unarmed + !Ready → annotate wake-unavailable + wake_error (never blind-spawn).
//
// "Armed" is heartbeat freshness only (constraint 2) — it deliberately does NOT
// consult the loop-monitor pgrep gate, so it never widens #79/#80 to pull-loops.
func WakePass(routerRoot string, now time.Time) (WakePassReport, error) {
	return WakePassFiltered(routerRoot, now, nil)
}

// WakePassFiltered is WakePass restricted to the items `allow` accepts. A nil
// filter is allow-all, so WakePass is byte-identical. The continuous work loop
// (ADR-039 P3) passes a filter of exactly the gate-cleared, dispatch-authorized
// item ids, so a wake pass can never touch an owner-gated item.
func WakePassFiltered(routerRoot string, now time.Time, allow func(work.Item) bool) (WakePassReport, error) {
	var rep WakePassReport
	if now.IsZero() {
		now = time.Now().UTC()
	}

	reg, err := LoadRegistry(routerRoot)
	if err != nil {
		return rep, fmt.Errorf("load agents: %w", err)
	}
	threadReg, err := LoadLiveThreadRegistry(routerRoot)
	if err != nil {
		return rep, fmt.Errorf("load threads: %w", err)
	}

	// "Armed" means SOMETHING WILL DRAIN THIS INBOX — not merely that some
	// process for this agent is alive.
	//
	// This used to be heartbeat freshness alone, over any thread of any surface.
	// A wake loop with nothing to dispatch heartbeats identically to one that
	// works the queue, so a watch-only loop credited its own lane as armed and
	// this pass then SKIPPED it — the loop manufactured the evidence that
	// suppressed its own rescue, and claude-deck sat at 5 open items behind a
	// green heartbeat while doctor reported "already-armed" (review finding 4).
	//
	// IsInboxConsumer is the honest predicate: agent-session surfaces count (they
	// are the consumer), observer/worker surfaces must have resolved a declared
	// consumer capability.
	armed := armedAgents(threadReg, now)

	// Post-cutover (ADR-036/037) open items live only as store rows, and a
	// store-only item has no file to annotate — so both the READ (which items are
	// waiting) and the WRITE (idempotent wake_status) must go through the facade,
	// which unions files+store and routes SetWake to whichever holds the item.
	// Default-off stays byte-identical: f == nil → the exact legacy file calls.
	var f *dispatch.Facade
	if routercfg.StoreWake() {
		repoRoot := filepath.Dir(filepath.Dir(routerRoot)) // <repo> from <repo>/.agents/idea-router
		// FAIL CLOSED (rs-33 M0b): under store-wake the service is authoritative.
		// If it cannot be opened, return the error — do NOT fall back to the file
		// inbox (empty on a service host), which would silently wake NOTHING and
		// report success over a real backlog. WakePass also fails closed at the
		// thread-load stage above (same resolution); this is the independent
		// backstop for the item-open stage, proven load-bearing if the thread-load
		// stage is ever made tolerant (see TestWakePassFailsClosedOnBrokenServiceStore).
		fac, ferr := dispatch.Open(repoRoot)
		if ferr != nil {
			return rep, fmt.Errorf("wake pass: open service store: %w", ferr)
		}
		f = fac
		defer func() { _ = f.Close() }()
	}
	setWake := func(id string, ann work.WakeAnnotation) {
		if f != nil {
			_ = f.SetWake(id, ann)
			return
		}
		_ = work.SetWake(routerRoot, id, ann)
	}

	var items []work.Item
	if f != nil {
		items, err = f.Inbox("") // all open items (store ∪ files)
	} else {
		items, err = work.ListInbox(routerRoot, "") // all open items
	}
	if err != nil {
		return rep, fmt.Errorf("list inbox: %w", err)
	}
	sort.Slice(items, func(i, j int) bool { return items[i].ID < items[j].ID })

	invoke := getWakeInvoke()
	// One wake per agent per pass. The adapter nudges an agent, not an item —
	// once its pull-loop is kicked it drains its whole inbox — so invoking per
	// item made an agent with N stranded items cost N identical adapter calls.
	// With a blocking launchctl that turned 16 items into 16 sequential hangs.
	// Items still each get their own annotation below; only the side effect is
	// shared, so a failed wake still marks every one of that agent's items.
	invoked := map[string]error{}
	for _, item := range items {
		agentID := item.To
		if agentID == "" {
			continue
		}
		// The continuous loop's gate/authorization filter: skip any item not
		// explicitly cleared for dispatch (owner-gated items never pass).
		if allow != nil && !allow(item) {
			continue
		}

		if armed[agentID] {
			// Idempotent: only WRITE when the status actually changes to armed.
			// Re-writing an already-armed item every pass bumps its mtime, and
			// when items/ is a launchd WatchPath (the conduit mesh) that would
			// self-trigger an endless tick loop. A steady state produces no writes.
			if item.WakeStatus != WakeStatusArmed {
				setWake(item.ID, work.WakeAnnotation{Status: WakeStatusArmed})
			}
			rep.Armed = append(rep.Armed, WakeOutcome{ItemID: item.ID, AgentID: agentID})
			continue
		}

		var health AgentWakeHealth
		if cfg, lerr := reg.Lookup(agentID); lerr != nil {
			health = AgentWakeHealth{Detail: fmt.Sprintf("agent %q not registered", agentID)}
		} else {
			health = ProbeWakeReadiness(*cfg)
		}

		if health.ConsumerDelivered {
			// Declared consumer path: not an outage and not spawnable here. An item
			// an earlier pass marked wake-unavailable carries a FALSE mark for this
			// lane: clear it once (same only-on-change rule as the armed branch, so
			// a steady state writes nothing).
			if item.WakeStatus == WakeStatusUnavailable {
				setWake(item.ID, work.WakeAnnotation{Status: WakeStatusArmed})
			}
			rep.Armed = append(rep.Armed, WakeOutcome{ItemID: item.ID, AgentID: agentID, Detail: health.Detail})
			continue
		}

		if !health.Ready {
			// Idempotent (same reason as the armed branch): only write on change.
			if item.WakeStatus != WakeStatusUnavailable {
				setWake(item.ID, work.WakeAnnotation{Status: WakeStatusUnavailable, Error: health.Detail})
			}
			rep.Unavailable = append(rep.Unavailable, WakeOutcome{ItemID: item.ID, AgentID: agentID, Detail: health.Detail})
			continue
		}

		// Idempotency: don't re-invoke while a prior attempt is still fresh.
		if item.WakeStatus == WakeStatusAttempted && item.WakeAttemptedAt != "" {
			if at, perr := time.Parse(time.RFC3339, item.WakeAttemptedAt); perr == nil && now.Sub(at) < DefaultWakeRetryAfter {
				rep.Attempted = append(rep.Attempted, WakeOutcome{ItemID: item.ID, AgentID: agentID, Adapter: health.Adapter, Detail: "already attempted (idempotent skip)"})
				continue
			}
		}

		cfg, _ := reg.Lookup(agentID) // Ready implies registered
		ann := work.WakeAnnotation{Status: WakeStatusAttempted, AttemptedAt: now.Format(time.RFC3339), Adapter: health.Adapter}
		ierr, alreadyInvoked := invoked[agentID]
		if !alreadyInvoked {
			ierr = invoke(*cfg, health.Adapter)
			invoked[agentID] = ierr
		}
		if ierr != nil {
			ann = work.WakeAnnotation{Status: WakeStatusUnavailable, Error: fmt.Sprintf("%s adapter failed: %v", health.Adapter, ierr)}
			setWake(item.ID, ann)
			rep.Unavailable = append(rep.Unavailable, WakeOutcome{ItemID: item.ID, AgentID: agentID, Adapter: health.Adapter, Detail: ann.Error})
			continue
		}
		setWake(item.ID, ann)
		rep.Attempted = append(rep.Attempted, WakeOutcome{ItemID: item.ID, AgentID: agentID, Adapter: health.Adapter})
	}
	return rep, nil
}

// armedAgents returns the agents whose inbox something will drain: a fresh,
// non-terminal, non-quarantined thread that IsInboxConsumer and whose process is
// not provably gone. Shared by WakePassFiltered and SuperviseOnce so the two
// can never disagree about which lane is already running (the supervisor's
// `launchctl kickstart -k` kills a live loop and wipes its in-memory back-off).
func armedAgents(threadReg *ThreadRegistry, now time.Time) map[string]bool {
	armed := map[string]bool{}
	thisMachine := MachineID()
	for _, t := range threadReg.SortedThreads() {
		if t.Status.IsTerminal() || t.Status == ThreadStatusQuarantined || t.IsStale(now, DefaultThreadStaleAfter) {
			continue
		}
		// Two independent ways a thread can be fresh-looking and still not be
		// draining its inbox. Both must demote, so this is a UNION of the two
		// fixes that landed either side of this merge — taking one would have
		// silently dropped the other's guarantee.

		// (1) A watcher that never dispatches is not armed. RunWakeLoop used to
		// heartbeat beside an inbox forever without consuming it, and that
		// heartbeat marked the agent armed — the loop manufactured the evidence
		// that suppressed its own rescue.
		if !t.IsInboxConsumer() {
			continue
		}

		// (2) HEARTBEAT FRESHNESS IS NOT LIVENESS when the process is PROVABLY
		// gone. A record keeps its last heartbeat for the whole stale window, so
		// a worker that died mid-window still reads "armed" and its inbox is
		// never woken. Observed live 2026-08-03: the claude-pantheon worker died
		// at 21:21Z, 24 launchd jobs sat down ~15 hours, and CTR reported the
		// lane heartbeat-fresh the entire time.
		//
		// Same asymmetry ReapDeadThreads and ReconcileExits already use: ONLY a
		// gone/defunct pid demotes. PIDUnknown (unreadable table, EPERM) and
		// foreign-machine records keep the old heartbeat behavior rather than
		// stranding a lane on a probe failure, and a record with no pid at all —
		// the normal shape for an app-hosted session — is untouched.
		if t.PID > 0 && SameMachine(t.MachineID, thisMachine) &&
			getPIDStateFn()(t.PID) == PIDGone {
			continue // provably dead: not armed, so its inbox gets woken
		}
		armed[t.AgentID] = true
	}
	return armed
}

// tickOffset is a lane's fixed delay between its first pass and its second,
// in (0, interval]: never later than the normal cadence.
func tickOffset(agentID string, interval time.Duration) time.Duration {
	h := fnv.New64a()
	_, _ = h.Write([]byte(agentID))
	return time.Duration(h.Sum64()%uint64(interval)) + 1
}

// DefaultWakeLoopInterval is the pull-loop heartbeat cadence (A27 bounded ≥60s).
const DefaultWakeLoopInterval = 60 * time.Second

// RunWakeLoop is the foreground bounded pull-loop for a worker/headless agent
// (A27: "a bounded headless pull loop over items/ plus sirsi thread heartbeat").
// It registers a concrete pull-loop thread (surface=worker, bound to THIS
// process's pid, so it stays armed by heartbeat freshness and is not OS-reaped
// between heartbeats), then each interval pulls the agent's inbox and heartbeats.
// It runs until ctx is canceled (SIGTERM/SIGINT from launchd), then closes the
// thread. It is meant to be RUN BY the wake LaunchAgent — external automation
// (A26 Automation Boundary) — and does NOT self-daemonize: it is a plain
// foreground loop, not a reintroduced daemon verb.
// wakeLoopHeartbeatLog bounds how long a running loop may stay silent. Chosen
// so a reader of the log can distinguish "quiet" from "dead" within one
// coffee-length gap, without turning the file into a tick log.
const wakeLoopHeartbeatLog = 15 * time.Minute

// dispatchFailureBackoff holds the dispatch slot when a consumer could not even
// START. There is no process to observe in that case, so a bounded pause is the
// only available instrument — the tight-error-loop half of the PR #199 lesson.
var dispatchFailureBackoff = 30 * time.Second

// closedChan is an already-closed channel, so a failed dispatch records a run
// that is complete on arrival.
func closedChan() chan struct{} {
	c := make(chan struct{})
	close(c)
	return c
}

// setThreadConsumerCapable persists whether a thread can drain its agent's
// inbox. Written once at loop start rather than every heartbeat: it is a
// property of the loop's configuration, not of a tick.
// Retries on a lost lifecycle fence (lifecycle-fence-lost): the original
// single-attempt load-mutate-save here had NO retry at all, unlike the reap
// passes PR #619 protects with retryOnLostFence. Under measured fleet-wide
// write contention against ~150 thread records (fence-retry-budget-
// underprovisioned — a different thread loses its fence on every run, not
// one wedged thread), a single attempt frequently lost the race and the
// write was silently dropped: 109 occurrences in wake-claude-finalwishes.log
// and 83 in wake-claude-nexus.log AFTER #619 was live, all from this call
// site, none from the reap passes #619 already covers. A consumer-capable
// lane then read as watch-only until the next lucky write won.
func setThreadConsumerCapable(routerRoot, threadID string, capable bool) error {
	return setThreadFields(routerRoot, threadID, func(t *Thread) { t.ConsumerCapable = capable })
}

// setThreadAnswerRole persists whether this worker thread's lane granted it the answering role.
func setThreadAnswerRole(routerRoot, threadID string, granted bool) error {
	return setThreadFields(routerRoot, threadID, func(t *Thread) { t.AnswerRole = granted })
}

// setThreadFields applies set to one thread record with the fence-safe write described above.
func setThreadFields(routerRoot, threadID string, set func(*Thread)) error {
	return setThreadFieldsWithRegistry(routerRoot, threadID, set, loadThreadRegistryOne, SaveThreadRegistry)
}

func setThreadFieldsWithRegistry(routerRoot, threadID string, set func(*Thread), load func(string, string) (*ThreadRegistry, error), save func(string, *ThreadRegistry) error) error {
	return retryOnLostFenceErr(func() error {
		reg, err := load(routerRoot, threadID)
		if err != nil {
			return err
		}
		for _, t := range reg.Threads {
			if t != nil && t.ThreadID == threadID {
				set(t)
				// The CAS fence's primary branch is last_seen_at strictly
				// advancing; every OTHER lifecycle mutator in this package
				// bumps it as part of its write. This one did not, so it fell
				// through to the CAS's fallback branch — same last_seen_at,
				// requiring the new payload to sort byte-greater than the old
				// one, which is not "is this newer", just an accident of JSON
				// field encoding, and can fail PERMANENTLY regardless of
				// retry count when it doesn't hold. That is the deeper half
				// of lifecycle-fence-lost: the retry above fixes transient
				// contention; this fixes a write that could never win the
				// fence at all. Confirmed by reproduction: register
				// immediately followed by this call failed all 3 retry
				// attempts identically until LastSeenAt was added here, and
				// removing only this line (retry still wired) reproduces the
				// same 3/3 failure — this is the fix, not the retry alone.
				t.LastSeenAt = time.Now().UTC()
				return save(routerRoot, reg)
			}
		}
		return fmt.Errorf("thread %s not found", threadID)
	})
}

// consumerRun tracks ONE dispatched consumer process for its whole lifetime.
//
// The first cut of this fix used a 10-minute timer as its re-dispatch authority,
// because Setsid+Release deliberately discards the process handle — so the loop
// could not tell "still working" from "died", and a slow-but-healthy agent got a
// second consumer dispatched on top of it. A timer is not dispatch authority
// (codex-pantheon review of #389, finding 3).
//
// So the handle is KEPT and reaped: Setsid still detaches the child from the
// terminal/session, but we never Release, and a goroutine Waits. `done` closing
// is real completion, not an elapsed guess.
type consumerRun struct {
	pid  int
	done chan struct{}
	err  error
	tail *ringTail
	// exitedAt is observed after Wait returns; scheduling may make it later
	// than the OS exit. It is published before done closes.
	exitedAt time.Time
	// outputIncomplete means completion could not join the output reader to
	// EOF. It is published before done closes, like err.
	outputIncomplete bool

	// depthAtDispatch is the inbox depth when this consumer started, so its exit
	// can be scored for PROGRESS rather than merely for liveness (#636 C1).
	// -1 means unknown and is scored as progress — an unreadable inbox must never
	// quarantine a healthy lane. See madeProgress in dispatchgate.go.
	depthAtDispatch int

	// startedAt is set only on a run ADOPTED from the durable marker file
	// (done == nil — this process never forked the child, so it cannot Wait
	// on it). running() polls OS-truth liveness instead, recycle-guarded by
	// this start signature.
	startedAt string

	// Stall gate for a RUNNING consumer (SHA 2026-09-14: claude-io's consumer
	// sat in `Ss` for 40+ min on open HTTPS connections, never claimed, acked
	// or closed anything, and the green wake-loop held the slot against its
	// own inbox). progressMark is the last queue fingerprint seen; progressAt is
	// when the run last moved the queue (see observe), not when the fingerprint
	// last changed. stalled latches the one-time kill.
	progressMark string
	progressAt   time.Time
	stalled      bool
	renewedAt    time.Time // newest task-lease renewal that held off the stall kill

	// acted latches once this run is seen making a durable router action: an item it
	// could see closed or newly acknowledged, or a task lease claimed. Scoring counts it
	// as progress, so a lane working long multi-dispatch tasks is not quarantined for an
	// unchanged inbox depth. Arrivals never set it. seen/seenLeased are the last snapshot.
	acted          bool
	seen           map[string]string
	seenLeased     int
	seenActionable int

	// ledgerBase is the lane's own ledger at dispatch. At exit, work finished in between
	// (a task completed, a yield with evidence) is credited via ledgerWorkDone, because
	// claim-then-complete leaves the lease count at its baseline. nil = not sampled.
	ledgerBase *laneLedger
}

type adoptedExitHeartbeatKey struct{}

func publishWakeHeartbeat(ctx context.Context, binding wakeLaneBinding, update HeartbeatUpdate) error {
	if hook, ok := ctx.Value(adoptedExitHeartbeatKey{}).(func(HeartbeatUpdate) error); ok {
		if err := hook(update); err != nil {
			return err
		}
	}
	_, err := binding.heartbeat(update)
	return err
}

// observe compares the inbox and task load with the previous snapshot. It latches acted
// on a close (id gone), a new acknowledgement, or more leased tasks, and reports whether
// the queue moved for the stall clock: an item seen before is gone or its AckedAt changed,
// the leased count changed, or actionable tasks dropped. An arriving item, or a task
// somebody else added, is not movement.
func (r *consumerRun) observe(items []work.Item, tl TaskLoad) (moved bool) {
	cur := make(map[string]string, len(items))
	for _, it := range items {
		cur[it.ID] = it.AckedAt
	}
	if r.seen != nil {
		if tl.Leased > r.seenLeased {
			r.acted = true
		}
		moved = tl.Leased != r.seenLeased || tl.Actionable < r.seenActionable
		for id, ack := range r.seen {
			now, ok := cur[id]
			if !ok || (ack == "" && now != "") {
				r.acted = true
			}
			moved = moved || !ok || now != ack
		}
	}
	r.seen, r.seenLeased, r.seenActionable = cur, tl.Leased, tl.Actionable
	return moved
}

// wakeLoopConsumerStall bounds how long a running consumer may hold the
// dispatch slot with NO durable router action visible in its queue — no item
// claimed/closed, none acknowledged, no task claimed or finished. Work arriving
// for it does not count. Liveness (#636 C1 scores only FINISHED consumers)
// cannot see a blocked `claude --print`; this can. A var so the test can
// shorten it.
var wakeLoopConsumerStall = 30 * time.Minute

// wakeLoopRenewalCap bounds how long task-lease renewals alone can hold off the
// stall kill, counted from the run's last durable action.
var wakeLoopRenewalCap = 2 * time.Hour

// inboxMark fingerprints the open inbox (ids + acked_at). A changed mark is not
// by itself progress — an arrival changes it too; observe decides that.
func inboxMark(items []work.Item) string {
	parts := make([]string, 0, len(items))
	for _, it := range items {
		parts = append(parts, it.ID+"@"+it.AckedAt)
	}
	sort.Strings(parts)
	return strings.Join(parts, "\n")
}

// consumerTailBytes bounds what a failing consumer can put in the log. The
// blackhole this replaces produced a 1.4 MB log carrying only "exit status 1";
// wiring the raw transcript through would trade no information for too much, so
// the last few KB — where the fatal line lives — is what gets kept.
const consumerTailBytes = 4096

// ringTail keeps only the last max bytes written to it.
type ringTail struct {
	mu  sync.Mutex
	buf []byte
	max int
}

func (t *ringTail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if len(t.buf) > t.max {
		t.buf = t.buf[len(t.buf)-t.max:]
	}
	return len(p), nil
}

// String returns the captured tail, or a marker when nothing was captured —
// silence is itself a finding and must not read as "no output field".
func (t *ringTail) String() string {
	if t == nil {
		return "(not captured)"
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if s := strings.TrimSpace(string(t.buf)); s != "" {
		return s
	}
	return "(no output)"
}

// running reports whether the dispatched consumer is still alive.
func (r *consumerRun) running() bool {
	if r == nil {
		return false
	}
	if r.done == nil {
		// An unverified identity is not evidence of exit; do not dispatch a
		// second consumer while the original may still be running.
		return !DeadByOSTruth(PIDStateOf(r.pid, r.startedAt))
	}
	select {
	case <-r.done:
		return false
	default:
		return true
	}
}

// fabricDispatchQuarantined reports (and records, R7/G6) whether the operator
// has stood the whole fabric down via `sirsi router quarantine`. Checked right
// before every consumer dispatch so the marker holds against the loop's own
// restart, not just against the launchd-level revivers (fabricquarantine.go).
func fabricDispatchQuarantined(prefix string, depth int) bool {
	home, err := os.UserHomeDir()
	if err != nil {
		return false // cannot resolve home — fail open, same stance as an unreadable load average
	}
	if !IsFabricQuarantined(home) {
		return false
	}
	log.Printf("%s: dispatch held — fabric quarantined (inbox depth %d)", prefix, depth)
	return true
}

// fabricDispatchOverloaded reports (and records, R7/G6) whether load average
// is at or above the core count, in which case dispatch defers this pass and
// retries next tick rather than piling another lane on an already-saturated
// host (incident 2026-08-06: load average 36 on 18 cores from just 3 lanes).
func fabricDispatchOverloaded(prefix string, depth int) bool {
	hold, load, cores := shouldDeferDispatch()
	if !hold {
		return false
	}
	msg := fmt.Sprintf("%s: dispatch deferred — CPU load %.2f of %d cores (inbox depth %d)",
		prefix, load, cores, depth)
	log.Print(msg)
	RecordHeal(msg)
	return true
}

// railsLockPath is the Ma'at measurement-window marker a benchmark lane holds
// for its run: ~/libsirsimpi/rails.lock, or $MAAT_RAILS_LOCK. The owner's
// maat-window-gate hook reads the same file, so one definition of "window open"
// governs interactive sessions and wake loops alike.
func railsLockPath() string {
	if p := strings.TrimSpace(os.Getenv("MAAT_RAILS_LOCK")); p != "" {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, "libsirsimpi", "rails.lock")
}

// measurementWindowOpen reports (and records) whether a hardware measurement
// window is open on this host, in which case dispatch holds: a consumer started
// mid-window loads the CPU and invalidates the run (2026-09-30: the 19:12
// cablepull quiet reservation on m1 was invalidated by a Claude shell). The
// session already running is left alone; only new dispatches wait.
func measurementWindowOpen(prefix string, depth int) bool {
	holder, open := railsLockHolder()
	if !open {
		return false
	}
	log.Printf("%s: dispatch held — measurement window open (rails.lock held by %q; inbox depth %d)",
		prefix, holder, depth)
	return true
}

// attendedLiveFn is the injectable attended-session probe (Rule A16/A21).
var (
	attendedMu     sync.RWMutex
	attendedLiveFn = AttendedSessionLive
)

func getAttendedLiveFn() func(routerRoot, agentID string) bool {
	attendedMu.RLock()
	defer attendedMu.RUnlock()
	return attendedLiveFn
}

// setAttendedLiveFn installs a probe for tests.
func setAttendedLiveFn(fn func(routerRoot, agentID string) bool) {
	attendedMu.Lock()
	defer attendedMu.Unlock()
	if fn == nil {
		fn = AttendedSessionLive
	}
	attendedLiveFn = fn
}

// wakeLoopConsumerCapable is the capability a wake-loop publishes on its own
// thread. A declared-attended lane's loop always holds dispatch
// (attendedSessionOwnsInbox), so it can never consume: claiming capability there
// made WakePass report the lane armed after its interactive session closed,
// where ADR-079 D4 requires needs-owner. Only the attended session arms it.
// Both publication paths (loop start and the post-exit consumer refresh) use it.
func wakeLoopConsumerCapable(consumer *ResolvedConsumer, attended bool) bool {
	return consumer != nil && !consumer.Resident && !attended
}

// declaredAttendedLane reports whether the registry marks agentID attended. Unlike
// AttendedSessionLive it does not depend on a fresh heartbeat. An unreadable registry
// reads as not declared (same fail direction as AttendedSessionLive).
func declaredAttendedLane(routerRoot, agentID string) bool {
	reg, err := LoadRegistry(routerRoot)
	if err != nil {
		return false
	}
	cfg, err := reg.Lookup(agentID)
	return err == nil && cfg.Attended
}

// attendedSessionOwnsInbox reports whether a live, armed attended session
// (interactive claude/codex) is already consuming this lane's inbox. Dispatching
// a headless consumer on top of it makes two writers act as one lane id — the
// claude-finalwishes-m5 collision, 2026-10-02: a worker acknowledged and worked
// PR #893 while the owner's interactive session never saw it. The attended
// session wins; the worker resumes as soon as it is gone.
func attendedSessionOwnsInbox(routerRoot, agentID, prefix string, depth int) bool {
	return attendedSessionOwnsInboxWith(routerRoot, agentID, prefix, depth, func() bool {
		return getAttendedLiveFn()(routerRoot, agentID)
	})
}

func attendedSessionOwnsInboxWith(routerRoot, agentID, prefix string, depth int, attendedLive func() bool) bool {
	if declaredAttendedLane(routerRoot, agentID) {
		log.Printf("%s: dispatch held — lane is declared attended; a secondary consumer never overrides it (inbox depth %d)", prefix, depth)
		return true
	}
	if !attendedLive() {
		return false
	}
	log.Printf("%s: dispatch held — an attended session is live on this lane (inbox depth %d)", prefix, depth)
	return true
}

// laneGrantsWorker reports whether the lead lane granted its headless worker the
// answering role (registry worker_answers). Read every tick, like
// declaredAttendedLane, so a grant or revoke applies without a restart. An
// unreadable registry reads as no grant: the service refuses an ungranted answer
// anyway, so dispatching one only spends a session that cannot finish.
func laneGrantsWorker(routerRoot, agentID string) bool {
	reg, err := LoadRegistry(routerRoot)
	if err != nil {
		return false
	}
	cfg, err := reg.Lookup(agentID)
	return err == nil && cfg.WorkerAnswers
}

// laneGrantFn is the injectable grant probe (Rule A16/A21): dispatch-mechanics tests
// run with every lane granted; the grant test installs the real probe.
var (
	laneGrantMu sync.RWMutex
	laneGrantFn = laneGrantsWorker
)

func getLaneGrantFn() func(routerRoot, agentID string) bool {
	laneGrantMu.RLock()
	defer laneGrantMu.RUnlock()
	return laneGrantFn
}

// setLaneGrantFn installs a probe for tests; nil restores the registry probe.
func setLaneGrantFn(fn func(routerRoot, agentID string) bool) {
	laneGrantMu.Lock()
	defer laneGrantMu.Unlock()
	if fn == nil {
		fn = laneGrantsWorker
	}
	laneGrantFn = fn
}

// workerLacksAnswerGrant holds dispatch for a lane whose lead has not granted its
// worker the answering role (owner 2026-10-18: lead lanes answer). Without it the
// loop kept spawning sessions that did the work and were then refused at close:
// claude-apollo-m5-rail logged ~150 refused CloseItems overnight on 2026-10-19.
func workerLacksAnswerGrant(routerRoot, agentID, prefix string, depth int) bool {
	if getLaneGrantFn()(routerRoot, agentID) {
		return false
	}
	log.Printf("%s: dispatch held — the lead lane has not granted this worker the answering role (registry worker_answers); its lead answers (inbox depth %d)", prefix, depth)
	return true
}

// railsLockHolder reports, without logging, whether a measurement window is open
// and who holds it. Used by the lane-state publisher so a sender can see a hold
// without the loop spamming its log every tick.
func railsLockHolder() (string, bool) {
	p := railsLockPath()
	if p == "" {
		return "", false
	}
	holder, err := os.ReadFile(p)
	if err != nil {
		return "", false // no lock (or unreadable) — no window
	}
	return strings.TrimSpace(string(holder)), true
}

// loginShellArgv wraps argv so the consumer runs through the operator's login
// shell instead of being exec'd directly.
//
// launchd execs a program with ONLY the plist's EnvironmentVariables and no
// shell at all, so none of the shell startup files run. The consumer CLIs take
// their credentials from what those files export (~/.zshenv), so a directly
// exec'd consumer reported "Not logged in - Please run /login" and exited 1 on
// every single dispatch: 3907 of 4161 across eight lanes, while the very same
// command run by a human in a terminal succeeded every time. The login state
// was never broken; the environment carrying it simply never reached the child.
//
// argv is passed as POSITIONAL PARAMETERS and never interpolated into the
// script text. That is load-bearing, not stylistic: the consumer prompt
// contains backticks and $(...) that a naive `-lc "<command>"` would execute at
// dispatch. `exec` then replaces the shell, so the pid the caller tracks is
// still the consumer itself and the setsid detach is unchanged.
//
// Fails OPEN — an unset or unusable SHELL dispatches exactly as before, the
// same stance as an unreadable load average.
func loginShellArgv(argv []string) []string {
	if len(argv) == 0 {
		return argv
	}
	shell := strings.TrimSpace(os.Getenv("SHELL"))
	if shell == "" {
		return argv
	}
	// Executable bit included deliberately: exec.Command on a non-executable
	// SHELL fails the dispatch outright, which would be failing CLOSED — the
	// opposite of the stance this function documents.
	if info, err := os.Stat(shell); err != nil || info.IsDir() || info.Mode()&0o111 == 0 {
		return argv
	}
	return append([]string{shell, "-lc", `exec "$@"`, shell}, argv...)
}

// dispatchConsumer starts a resolved consumer and returns a handle that
// completes when the process exits.
//
// Setsid without Release is the deliberate combination: the child survives this
// loop's own restart (it is in its own session), while this loop keeps the
// handle it needs to know whether the work is still in flight. cmd.Wait also
// reaps the child, so repeated dispatch cannot accumulate zombies.
func dispatchConsumer(rc *ResolvedConsumer) (*consumerRun, error) {
	return startConsumer(rc, nil)
}

func startConsumer(rc *ResolvedConsumer, slot *os.File) (*consumerRun, error) {
	if rc.Resident {
		return nil, fmt.Errorf("resident consumer is external and must not be spawned")
	}
	spawn := rc.Argv
	if !rc.scopedStore {
		spawn = loginShellArgv(spawn)
	}
	cmd := exec.Command(spawn[0], spawn[1:]...)
	if slot != nil {
		if cmd.Err != nil {
			return nil, cmd.Err
		}
		// The launcher records its own PID before becoming the consumer.
		// Pass only positional arguments and close the receipt before exec.
		cmd = exec.Command("/bin/sh", append([]string{"-c", `printf '%s\n' "$$" >&3 || exit 125; exec 3>&-; exec "$@"`, "dispatch", cmd.Path}, spawn[1:]...)...)
		cmd.ExtraFiles = []*os.File{slot}
	}
	cmd.Dir = rc.Cwd
	cmd.Env = rc.Env
	cmd.SysProcAttr = detachedSysProcAttr()

	// Capture a bounded tail of the child's output. Leaving Stdout/Stderr nil
	// makes exec.Cmd wire both to /dev/null, which destroyed the cause of 94% of
	// fleet-wide dispatch failures at the source (3843/4082 exits with nothing
	// but "exit status 1").
	//
	// An *os.File is handed to the child DIRECTLY — exec starts no copier
	// goroutine for it and cmd.Wait does not block on one. That matters here: the
	// consumer is setsid-detached and may leave grandchildren holding the fd, and
	// with an io.Writer sink Wait would hang until the LAST holder closed it,
	// pinning running() true forever and silently killing re-dispatch.
	pr, pw, perr := os.Pipe()
	if perr != nil {
		return nil, perr
	}
	cmd.Stdout = pw
	cmd.Stderr = pw
	if err := cmd.Start(); err != nil {
		pw.Close()
		pr.Close()
		return nil, err
	}
	pw.Close() // the child holds the only write end now; the reader sees EOF when it goes
	tail := &ringTail{max: consumerTailBytes}
	outputDone := make(chan error, 1)
	go func() {
		defer pr.Close()
		_, err := io.Copy(tail, pr)
		outputDone <- err
		if errors.Is(err, os.ErrDeadlineExceeded) {
			// A descendant still has the output pipe. Keep draining it so this
			// bookkeeping deadline does not break that process's output.
			if pr.SetReadDeadline(time.Time{}) == nil {
				_, _ = io.Copy(tail, pr)
			}
		}
	}()

	run := &consumerRun{pid: cmd.Process.Pid, done: make(chan struct{}), tail: tail}
	go func() {
		run.err = cmd.Wait()
		run.exitedAt = time.Now()
		// Wait for the reader before scoring the exit: otherwise a fast failure
		// can be classified before its final output reaches the tail. Descendants
		// may retain the pipe, so bound the drain after the consumer exits.
		select {
		case err := <-outputDone:
			run.outputIncomplete = err != nil
		default:
			if err := pr.SetReadDeadline(time.Now().Add(100 * time.Millisecond)); err != nil {
				// The reader can finish and close the pipe between the select
				// and SetReadDeadline. Prefer its result when that happened.
				select {
				case err := <-outputDone:
					run.outputIncomplete = err != nil
				default:
					run.outputIncomplete = true
				}
			} else {
				select {
				case err := <-outputDone:
					run.outputIncomplete = err != nil
				case <-time.After(250 * time.Millisecond):
					// A continuously writing descendant must not pin the lane.
					run.outputIncomplete = true
				}
			}
		}
		close(run.done)
	}()
	return run, nil
}

// consumerPIDFilePath is the durable marker for the consumer this wake-loop
// last dispatched for agentID (design constraint 7: "pidfile" idempotency,
// stated at the top of this file but never implemented until this fix).
//
// dispatchConsumer's child is Setsid-detached without Release specifically so
// it survives THIS PROCESS restarting — but a launchctl kickstart -k (or a
// KeepAlive crash-restart) replaces the process outright, and the in-memory
// `run` variable that tracked the dispatch dies with it. The new process
// starts with run == nil and, on its first tick with depth > 0, dispatches a
// SECOND consumer on top of the still-running first one. Observed 2026-08-07:
// two live claude-finalwishes sessions, 480MB each, spawned 65s apart. This
// marker is what lets a restarted loop recognize "already running" instead of
// re-dispatching.
func consumerPIDFilePath(routerRoot, agentID string) string {
	return filepath.Join(routerRoot, "wake-consumer-"+agentID+".pid")
}

// writeConsumerPIDFile records the just-dispatched consumer's (pid, startedAt)
// so a restarted loop or a second dispatcher can find it. It returns the write
// error; admitConsumer (the only spawn path, wake loop and informer alike) treats
// it as fatal and rolls the spawn back. The write is atomic (temp file in the same
// directory, then rename) so a reader never sees a torn marker. The temp name ends
// in ".tmp-*", outside consumerslots' `wake-consumer-*.pid` glob.
func writeConsumerPIDFile(routerRoot, agentID string, pid int, startedAt string) error {
	path := consumerPIDFilePath(routerRoot, agentID)
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	_, werr := tmp.WriteString(strconv.Itoa(pid) + "\n" + startedAt + "\n")
	cerr := tmp.Close()
	err = errors.Join(werr, cerr, os.Chmod(tmp.Name(), 0o644))
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
	}
	return err
}

// clearConsumerPIDFile removes the marker unconditionally. Callers must hold the
// admission lock and know the marker is theirs or dead; an exiting run's cleanup
// uses releaseConsumerMarker (admission.go), which removes it only if it still
// names that run.
func clearConsumerPIDFile(routerRoot, agentID string) {
	_ = os.Remove(consumerPIDFilePath(routerRoot, agentID))
}

// wakeMemoryDiscipline is set only by ApplyWakeLoopMemoryDiscipline, never by RunWakeLoop itself: the
// settings are process-wide, and RunWakeLoop also runs inside test binaries.
var wakeMemoryDiscipline atomic.Bool

// ApplyWakeLoopMemoryDiscipline (owner, 2026-11-04, step A of three): an idle waiter held ~41 MB private
// footprint, mostly Go heap at GOGC=100. Collect harder, cap the soft heap, and have RunWakeLoop hand pages
// back to the OS at each idle tick. Call it ONLY from a process that exists solely to run one wake loop
// (`sirsi router wake-loop`); it changes GC for the whole process. ponytail: interim; the real fix is
// counts-only reads + store event-wait, then one multiplexed waker.
func ApplyWakeLoopMemoryDiscipline() {
	debug.SetGCPercent(25)
	debug.SetMemoryLimit(24 << 20)
	wakeMemoryDiscipline.Store(true)
}

func RunWakeLoop(ctx context.Context, routerRoot, agentID string, interval time.Duration) error {
	if interval <= 0 {
		interval = DefaultWakeLoopInterval
	}
	// Bind the lane before the first store session is resolved. launchd does not
	// supply a lane identity; hostname fallback would share sessions across lanes.
	_ = os.Setenv("SIRSI_AGENT_ID", agentID)
	// A predecessor's thread is not authority to mint the new process's session.
	_ = os.Unsetenv("SIRSI_THREAD_ID")

	// Runtime identity is (machine, PID, start), not the logical lane alone.
	// Reuse only this exact runtime's record. A restarted controller must mint a
	// fresh ID: a reaper holding the old PID snapshot can otherwise reap the new
	// controller after it repoints the old ID. The per-agent launch lock prevents
	// duplicate controllers; the separate consumer marker preserves detached work.
	thr, err := adoptWorkerThread(routerRoot, agentID, os.Getpid())
	if err != nil {
		return fmt.Errorf("adopt wake-loop thread: %w", err)
	}
	if thr == nil {
		host, _ := os.Hostname()
		thr, err = RegisterThread(routerRoot, &Thread{
			ThreadID:      NewThreadID(), // bypass legacy bare-PID/session reuse
			AgentID:       agentID,
			Surface:       surfaceWorker,
			WakeMechanism: WakeLaunchAgent,
			PID:           os.Getpid(),
			Host:          host,
			Status:        ThreadStatusActive,
		})
		if err != nil {
			return fmt.Errorf("register wake-loop thread: %w", err)
		}
	}
	// A returned in-memory record alone is not proof that the service persisted
	// this native generation. Check the authoritative read before any dispatch.
	persisted, err := loadThreadRegistryOne(routerRoot, thr.ThreadID)
	if err != nil {
		return fmt.Errorf("read back wake-loop registration: %w", err)
	}
	bound := persisted.Threads[thr.ThreadID]
	if bound == nil || bound.AgentID != agentID || bound.PID != os.Getpid() ||
		bound.StartTime == "" || bound.StartTime != PIDStartTimeOf(os.Getpid()) ||
		bound.Surface != surfaceWorker || bound.WakeMechanism != WakeLaunchAgent ||
		!SameMachine(bound.MachineID, MachineID()) || bound.Status.IsTerminal() || bound.Status == ThreadStatusSuspended {
		return fmt.Errorf("wake-loop registration does not bind this native controller: %w", ErrHeartbeatThreadUnavailable)
	}
	thr = bound
	_ = os.Setenv("SIRSI_THREAD_ID", thr.ThreadID)
	// Keep the single-lane adapter's bootstrap and store behavior. A shared
	// launcher must supply a separately scoped store for each bound controller.
	return runWakeController(ctx, wakeLaneBinding{root: routerRoot, thread: *thr}, interval)
}

func runWakeController(ctx context.Context, laneBinding wakeLaneBinding, interval time.Duration) error {
	routerRoot, agentID := laneBinding.root, laneBinding.thread.AgentID
	thr := &laneBinding.thread
	loadTasks := laneTaskLoader(ctx)
	defer func() { _, _ = laneBinding.closeThread() }()

	// Resolve again only at a joined/scored idle boundary below. Never mutate
	// a running child's argv, environment, thread binding, or answer grant.
	consumer, answerRole, configErr := laneBinding.loadConsumer()
	if configErr != nil {
		log.Printf("wake-loop %s: WATCH-ONLY: %v", agentID, configErr)
	}
	if thr.AnswerRole != answerRole {
		thr.AnswerRole = answerRole
		if err := laneBinding.setAnswerRole(answerRole); err != nil {
			log.Printf("wake-loop %s: could not record answer role: %v", agentID, err)
		}
	}

	// Publish the capability on the thread record. This is what stops a watch-only
	// loop from crediting its own lane as armed: the armed predicate consults
	// IsInboxConsumer, not heartbeat freshness alone.
	//
	// A RESIDENT consumer never arms this watcher, even when its health check
	// passes. The check runs ONCE at startup and proves only that a binary could
	// print something — `gemma-pantheon`'s is literally
	// `sirsi-gemma-worker.sh --version`, which proves a file exists, not that an
	// external inbox consumer is alive. Crediting the watcher on that basis
	// means: external worker dies at any point after startup, watcher keeps
	// heartbeating as ConsumerCapable, WakePass skips the lane, inbox strands.
	// That is precisely the false-green this change exists to remove, so a
	// resident lane stays WATCH-ONLY here (codex-pantheon, PR #389).
	//
	// The real fix is the inverse: a resident must PUBLISH AND HEARTBEAT ITS OWN
	// consumer-capable thread. Liveness you did not observe is not liveness you
	// can borrow. That is the immediate follow-up, not this PR.
	capable := wakeLoopConsumerCapable(consumer, declaredAttendedLane(routerRoot, agentID))
	if thr.ConsumerCapable != capable {
		thr.ConsumerCapable = capable
		if err := laneBinding.setConsumerCapable(capable); err != nil {
			log.Printf("wake-loop %s: could not record consumer capability: %v", agentID, err)
		}
	}

	// Honest, self-reported lane state published on every heartbeat (router ping).
	if err := checkProviderQuotaStorage(agentID); err != nil {
		return fmt.Errorf("provider quota persistence unavailable; dispatch held: %w", err)
	}
	lane := LaneState{ConsumerDeclared: capable}
	var asked askWatch
	// launchd keeps the process image loaded even after the installed pathname
	// changes. Observe that stable name and yield only at a consumer boundary;
	// KeepAlive then executes the installed generation. Never kill its work.
	loadedImage, imageErr := nativeWakeImageIdentity()
	if imageErr != nil {
		return fmt.Errorf("identify loaded wake executable: %w", imageErr)
	}
	// The service's direct executable argv is the stable installation name.
	// Do not resolve the executing image's renamed predecessor as that name.
	imagePath, imageErr := filepath.Abs(os.Args[0])
	if imageErr != nil {
		return imageErr
	}
	image, imageErr := watchWakeExecutable(imagePath, loadedImage)
	if imageErr != nil {
		return imageErr
	}

	// Loops restarted together would otherwise all wake in the same second.
	tick := time.NewTicker(tickOffset(agentID, interval))
	defer tick.Stop()
	// Default-OFF event-driven early wake (A27): nil unless SIRSI_WAKE_EVENT_TICK=1.
	// It only shortens the final wait below; the ticker stays as the fallback.
	events, stopEvents := laneBinding.startEvents(ctx, interval, os.Getenv(WakeEventTickEnv) == "1")
	defer stopEvents()
	byEvent := false
	log.Printf("wake-loop %s: started (thread=%s pid=%d interval=%s consumer=%v events=%v)",
		agentID, thr.ThreadID, os.Getpid(), interval, consumer != nil, events != nil)
	lastDepth := -1
	lastTasks := 0
	lastParked := 0
	taskReadLogged := false
	acked := ackedConverter{convert: laneBinding.convertItem}
	lastBeat := time.Now()
	holdAttended := cachedAttendedLiveWith(attendedHoldTTL, func(_, _ string) bool { return laneBinding.attendedLive() })
	// The in-flight consumer, or nil. Completion — not elapsed time — is what
	// authorizes the next dispatch.
	//
	// Checked against the durable marker BEFORE the first tick: this process
	// may be a restart (kickstart -k, KeepAlive) of a loop whose own dispatch
	// is still running as a detached, now-unparented child. Adopting it here
	// is what stops the restart from immediately duplicating it.
	var run *consumerRun
	// #636 C1 progress-gate state. `scored` ensures a finished consumer is judged
	// exactly once; without it every subsequent tick would re-count the same exit
	// and quarantine a lane in ten ticks rather than ten dispatches.
	fruitless := 0
	uncertain := 0
	scored := true
	var nextDispatchAllowed time.Time
	var gateLatch dispatchGateLatch
	var quarantinedFP string // consumer fingerprint in force when the lane (re)quarantined
	var drain drainTrial     // observed drain-to-zero since quarantine
	{
		if adopted := adoptRunningConsumer(routerRoot, agentID); adopted != nil {
			run = adopted
			// #642 x #636 C1: a previous process dispatched this run, so its
			// depth-at-dispatch is unrecoverable. -1 (unknown) is required — the
			// zero value would make madeProgress(0, depth) false and march a
			// healthy lane toward quarantine after ten restarts.
			run.depthAtDispatch = -1
			// Its exit must be scored and refreshed like any dispatched run's,
			// never replaced in the same tick under the loaded configuration.
			scored = false
			log.Printf("wake-loop %s: adopted already-running consumer pid %d from durable marker (loop restarted)",
				agentID, adopted.pid)
		}
	}
	for pass := 0; ; pass++ {
		if pass == 1 {
			tick.Reset(interval)
		}
		// Surface the inbox depth into the heartbeat status; the worker surface's
		// own logic processes the items — this loop only proves liveness + watches.
		//
		// Reads go through OpenItems, NOT work.ListInbox. Post-cutover the legacy
		// files are frozen, so reading them here derived the heartbeat status from
		// stale data — a surface reporting on a source nothing writes any more.
		// This was a call site #315 missed while claiming every observer had been
		// routed through the cutover-aware entry point.
		items, lerr := laneBinding.OpenItems()
		// A dispatch and its progress accounting require a complete queue read.
		tload, terr := laneBinding.taskLoad(loadTasks)
		var queueErr error
		if lerr != nil {
			queueErr = fmt.Errorf("inbox read failed: %w", lerr)
		}
		if terr != nil {
			queueErr = errors.Join(queueErr, fmt.Errorf("ledger task read failed: %w", terr))
			if !taskReadLogged {
				log.Printf("wake-loop %s: ledger task read FAILED: %v", agentID, terr)
			}
		} else if tload.Dispatchable != lastTasks {
			if consumer != nil && consumer.OnePass {
				log.Printf("wake-loop %s: %d dispatchable ledger task(s) left to the interactive session (one-pass worker; they do not start it; was %d; %d leased, %d actionable)",
					agentID, tload.Dispatchable, lastTasks, tload.Leased, tload.Actionable)
			} else {
				log.Printf("wake-loop %s: %d dispatchable ledger task(s) now count toward dispatch (was %d; %d leased, %d actionable)",
					agentID, tload.Dispatchable, lastTasks, tload.Leased, tload.Actionable)
			}
			lastTasks = tload.Dispatchable
		}
		taskReadLogged = terr != nil
		if terr == nil && tload.Parked != lastParked {
			log.Printf("wake-loop %s: %d acknowledged item(s) parked (task row blocked or out of retries), not counted toward dispatch (was %d; inbox depth shown %d, dispatch depth %d)",
				agentID, tload.Parked, lastParked, shownDepth(len(items), tload), dispatchDepth(len(items), dispatchLoad(tload, consumer)))
			lastParked = tload.Parked
		}
		// shown is what logs, the heartbeat status and boards report: parked items
		// stay in it. depth is what dispatch, progress scoring and the drain rule use.
		status, shown, lastError := wakeLoopInboxState(shownDepth(len(items), tload), queueErr)
		_, depth, _ := wakeLoopInboxState(dispatchDepth(len(items), dispatchLoad(tload, consumer)), queueErr)
		if lerr != nil {
			log.Printf("wake-loop %s: inbox read FAILED: %v", agentID, lerr)
		}

		noteIncompleteQueueRead(run, queueErr)
		// Acknowledged items with no task for the worker to claim become tasks (ackedconvert.go).
		acked.pass(routerRoot, agentID, time.Now(), items, tload, queueErr == nil && consumer != nil && !consumer.OnePass && !run.running(), func() bool { return declaredAttendedLane(routerRoot, agentID) })

		// Prove this observer still owns a live registration BEFORE dispatching.
		// A closed/reaped/missing/repurposed row is not silently heartbeatable.
		// Returning lets the existing service restart policy register a fresh
		// runtime; no consumer is signaled. Transient failures instead hold new
		// dispatch for this tick while an existing detached consumer keeps running.
		quotaBlocked, quotaErr := providerQuotaBlocked(agentID)
		if quotaErr != nil {
			return fmt.Errorf("read durable provider quota hold: %w", quotaErr)
		}
		if quotaBlocked {
			if lane.LastOutcome != OutcomeProviderQuota {
				lane.LastDetail = ""
			}
			lane.LastOutcome = OutcomeProviderQuota
		} else if lane.LastOutcome == OutcomeProviderQuota {
			lane.LastOutcome = OutcomeNoneYet
			lane.LastDetail = ""
		}
		lane.Hold, lane.HoldUntil, lane.QuarantineScope = currentHoldWith(routerRoot, agentID, fruitless, nextDispatchAllowed, holdAttended)
		lane.AskedSince = asked.look(laneBinding, time.Now())
		if herr := publishWakeHeartbeat(ctx, laneBinding, HeartbeatUpdate{
			Status: status, LastError: &lastError, Lane: &lane,
			ExpectedPID: os.Getpid(), ExpectedStart: thr.StartTime,
		}); herr != nil {
			log.Printf("wake-loop %s: heartbeat FAILED; new dispatch held: %v", agentID, herr)
			if errors.Is(herr, ErrHeartbeatThreadUnavailable) {
				return fmt.Errorf("wake-loop %s lost its observer registration: %w", agentID, herr)
			}
			select {
			case <-ctx.Done():
				return nil
			case <-tick.C:
				continue
			}
		}

		retiredImage := wakeImageReplaced(ctx, image)
		if retiredImage {
			if wakeUpgradeReady(true, run != nil && (run.running() || !scored)) {
				log.Printf("wake-loop %s: installed executable replaced; yielding idle controller for service restart", agentID)
				return nil
			}
			// Keep heartbeating above while existing work finishes, but never
			// dispatch another consumer from the retired image or signal this one.
			if run != nil && run.running() {
				select {
				case <-ctx.Done():
					return nil
				case <-tick.C:
					continue
				}
			}
		}

		// Log on CHANGE, and periodically regardless.
		//
		// Change-only was the first design and it is insufficient: at a constant
		// depth the loop emits one start line and one transition, then can stay
		// silent forever — so a healthy loop at depth 32 and a loop wedged
		// immediately after observing depth 32 leave IDENTICAL forensic records.
		// That is the exact ambiguity this logging exists to remove (codex review
		// of #327). A liveness line is not noise; it is the evidence that the
		// silence means "nothing changed" rather than "nothing is running".
		now := time.Now()
		switch {
		case shown != lastDepth:
			log.Printf("wake-loop %s: inbox depth %d -> %d (status=%s)",
				agentID, lastDepth, shown, status)
			lastDepth = shown
			lastBeat = now
		case now.Sub(lastBeat) >= wakeLoopHeartbeatLog:
			log.Printf("wake-loop %s: alive, inbox depth %d unchanged (status=%s)",
				agentID, shown, status)
			lastBeat = now
		}

		// Dispatch a consumer — EDGE-TRIGGERED, never per tick.
		//
		// `depth > 0` is a LEVEL, not an edge: it stays true for the whole time an
		// agent takes to work its inbox, so "if depth > 0 { dispatch }" would spawn
		// a fresh agent every interval on top of the one already draining. That is
		// the router-cutover fork-storm (PR #199) in slow motion, and each fork here
		// is a whole agent session rather than a `router wait`, so it is far more
		// expensive per iteration.
		//
		// So the gate is the CONSUMER'S OWN LIVENESS, not a clock: dispatch only
		// when nothing is in flight. A slow-but-healthy agent holds the slot for as
		// long as it genuinely needs, and a dead one frees it the instant it exits —
		// neither of which a 10-minute timer could distinguish (review finding 3).
		//
		// A queue read error leaves depth unknown and holds dispatch.
		// Stall gate for the RUNNING consumer: a live process that produces no
		// durable router action within wakeLoopConsumerStall is terminated ONCE
		// (its whole Setsid group), the exact reason is written to the thread
		// record, and the normal exit path below scores it as no-progress — so
		// exactly one replacement is dispatched after the backoff, against the
		// same durable queue. The queue is the truth; the replacement re-pulls it
		// and assumes nothing about what the stale consumer did.
		// The policy itself lives in applyConsumerStall (admission.go), shared with
		// the informer.
		if msg := applyConsumerStall("wake-loop "+agentID, run, items, tload, queueErr, shown, now, wakeLoopConsumerStall, laneBinding.lastRenewal); msg != "" {
			lastError = msg
		}

		// #636 C1 — score the FINISHED consumer for progress before considering
		// another. Liveness alone cannot distinguish "worked and drained" from
		// "exited instantly having done nothing", and only the second one loops.
		var ledgerCur *laneLedger
		if run != nil && run.ledgerBase != nil && !run.running() && !scored && queueErr == nil {
			// An unreadable ledger is unknown, not no-progress: hold scoring (and so
			// dispatch) exactly as an incomplete inbox read does, and retry next tick.
			var lgErr error
			if ledgerCur, lgErr = laneBinding.readLedger(run.ledgerBase.since); lgErr != nil {
				log.Printf("wake-loop %s: ledger read FAILED; exit not scored: %v", agentID, lgErr)
				queueErr = lgErr
			}
		}
		if run != nil && !run.running() && !scored && queueErr == nil {
			scored = true
			if ledgerWorkDone(run.ledgerBase, ledgerCur) {
				run.acted = true
			}
			tailText := ""
			if run.tail != nil {
				tailText = run.tail.String()
			}
			run.observe(items, tload) // an action may have landed between the last tick and exit
			var providerBlocked bool
			var providerErr error
			var ulDetail string
			var ulNext time.Time
			var usageLimited bool
			if run.done != nil && !run.outputIncomplete {
				providerBlocked, providerErr = observeProviderQuotaExit(agentID, tailText, run.err)
				ulDetail, ulNext, usageLimited = usageLimitExitAt(agentID, tailText, run.err, run.exitedAt)
			}
			if providerErr != nil {
				lane.LastOutcome, lane.LastOutcomeAt, lane.LastDetail = OutcomeProviderQuota, time.Now().UTC(), "provider refused work; durable quota hold write failed: "+providerErr.Error()
				_, _ = laneBinding.heartbeat(HeartbeatUpdate{Status: ThreadStatusBlocked, Lane: &lane})
				return fmt.Errorf("persist provider quota hold: %w", providerErr)
			}
			quotaBlocked = quotaBlocked || providerBlocked
			unknownOutput := run.outputIncomplete
			if run.done == nil {
				lane.AdoptedExitObservedAt = time.Now().UTC()
				if run.acted {
					fruitless, uncertain = 0, 0
					lane.LastProgressAt = time.Now().UTC()
				}
				nextDispatchAllowed = time.Now().Add(incompleteOutputBackoff(&uncertain, fruitless, interval))
				if !quotaBlocked {
					lane.LastOutcome = OutcomeExitUnknown
					lane.LastDetail = "adopted consumer exited; exit status and output unavailable"
					lane.LastOutcomeAt = time.Now().UTC()
				}
			} else if run.acted || madeProgress(run.depthAtDispatch, depth) {
				fruitless = 0
				uncertain = 0
				lane.LastOutcome, lane.LastOutcomeAt, lane.LastDetail = OutcomeOK, time.Now().UTC(), ""
				if run.done != nil || run.acted {
					lane.LastProgressAt = time.Now().UTC()
				}
				if providerBlocked {
					lane.LastOutcome, lane.LastDetail = OutcomeProviderQuota, strings.TrimSpace(tailText)
				}
				if usageLimited {
					lane.LastOutcome, lane.LastDetail, nextDispatchAllowed = OutcomeUsageLimit, ulDetail, ulNext
				} else if unknownOutput {
					// Unknown queue depth scores as progress to avoid punishing a healthy lane;
					// this field records that scoring decision, not proof work was done.
					log.Printf("wake-loop %s: consumer output incomplete; provider cause unknown (pid=%d scored_progress=%v exit=%v)", agentID, run.pid, true, run.err)
					if run.err != nil {
						lane.LastOutcome = OutcomeExitedError
					}
					lane.LastDetail = "consumer output incomplete; provider cause unknown"
					nextDispatchAllowed = time.Now().Add(incompleteOutputBackoff(&uncertain, fruitless, interval))
				}
			} else if usageLimited {
				uncertain = 0
				// Temporary: fruitless is neither bumped nor reset, and no durable hold is armed.
				lane.LastOutcome, lane.LastOutcomeAt, lane.LastDetail, nextDispatchAllowed = OutcomeUsageLimit, time.Now().UTC(), ulDetail, ulNext
			} else if unknownOutput {
				log.Printf("wake-loop %s: consumer output incomplete; provider cause unknown (pid=%d scored_progress=%v exit=%v)", agentID, run.pid, false, run.err)
				lane.LastOutcome = OutcomeNoProgress
				if run.err != nil {
					lane.LastOutcome = OutcomeExitedError
				}
				lane.LastOutcomeAt, lane.LastDetail = time.Now().UTC(), "consumer output incomplete; provider cause unknown"
				// Do not count incomplete diagnostics toward a quarantine. Preserve
				// the existing backoff floor and any earlier fruitless count.
				nextDispatchAllowed = time.Now().Add(incompleteOutputBackoff(&uncertain, fruitless, interval))
			} else {
				uncertain = 0
				switch k := knownExitedFailure(tailText, run.err); {
				case k != "":
					lane.LastOutcome = k
				case run.err != nil:
					lane.LastOutcome = OutcomeExitedError
				default:
					lane.LastOutcome = OutcomeNoProgress
				}
				lane.LastOutcomeAt, lane.LastDetail = time.Now().UTC(), strings.TrimSpace(tailText)
				// A recurring failure is recognized, not rediscovered: the catalog says what
				// it is and what the fix is, so the lane and the operator read the answer
				// instead of waiting for a person to diagnose it again.
				if ms := knownfail.Match(tailText); len(ms) > 0 {
					lane.LastDetail = ms[0].Summary(version.Version)
					log.Printf("wake-loop %s: %s", agentID, lane.LastDetail)
				}
				fruitless++
				if fruitless >= wakeLoopFruitlessQuarantine {
					quarantinedFP = consumerFingerprint(consumer, thr.ThreadID)
				}
				wait := wakeLoopBackoff(fruitless, interval)
				nextDispatchAllowed = time.Now().Add(wait)
				log.Printf("wake-loop %s: consumer made NO PROGRESS (depth %d -> %d); "+
					"backing off %s (%d consecutive)", agentID, run.depthAtDispatch, depth, wait, fruitless)
			}
			if run.done == nil {
				// Publish before retirement or replacement; on failure the next tick's
				// ordinary heartbeat retries before either action is permitted.
				lane.Hold, lane.HoldUntil, lane.QuarantineScope = currentHoldWith(routerRoot, agentID, fruitless, nextDispatchAllowed, holdAttended)
				if herr := publishWakeHeartbeat(ctx, laneBinding, HeartbeatUpdate{Status: status, LastError: &lastError, Lane: &lane, ExpectedPID: os.Getpid(), ExpectedStart: thr.StartTime}); herr != nil {
					log.Printf("wake-loop %s: adopted exit heartbeat FAILED; dispatch held: %v", agentID, herr)
					if errors.Is(herr, ErrHeartbeatThreadUnavailable) {
						return fmt.Errorf("wake-loop %s lost its observer registration: %w", agentID, herr)
					}
					select {
					case <-ctx.Done():
						return nil
					case <-tick.C:
						continue
					}
				}
			}
		}
		if retiredImage {
			if run == nil || (!run.running() && scored) {
				return nil
			}
			select {
			case <-ctx.Done():
				return nil
			case <-tick.C:
				continue
			}
		}

		// The exit above must be joined and scored under its old configuration.
		// Refreshing does not clear backoff, quota or spawn-ceiling holds. The one
		// exception is a quarantined lane whose consumer dispatch definition
		// changed since it was quarantined: it gets exactly ONE trial dispatch
		// (the gates below still apply; a no-progress trial re-quarantines it).
		if !run.running() && scored && queueErr == nil {
			consumer, answerRole, configErr = laneBinding.loadConsumer()
			// The drain rule watches DISPATCHABLE work (depth), not the shown depth:
			// a lane quarantined on a stuck item that is now parked must be able to
			// observe zero and earn a trial for new work. The parked count comes from
			// the same RunnableFor read, so a failed read is queueErr (unknown).
			drainedAndNew := drain.observe(fruitless, depth, queueErr)
			if drainedAndNew || quarantineTrialAllowed(fruitless, quarantinedFP, consumer, configErr, thr.ThreadID) {
				fruitless = wakeLoopFruitlessQuarantine - 1
				nextDispatchAllowed = time.Time{}
				gateLatch.quarantineLogged = false
				why := "consumer dispatch definition changed since quarantine"
				if drainedAndNew {
					why = "queue drained to zero since quarantine and new work arrived"
				}
				log.Printf("wake-loop %s: %s; allowing ONE trial dispatch", agentID, why)
			}
			capable = wakeLoopConsumerCapable(consumer, declaredAttendedLane(routerRoot, agentID))
			if configErr != nil {
				lastError = "consumer configuration unavailable: " + configErr.Error()
				log.Printf("wake-loop %s: WATCH-ONLY: %s", agentID, lastError)
			}
			var publicationErr error
			if thr.AnswerRole != answerRole {
				publicationErr = laneBinding.setAnswerRole(answerRole)
				if publicationErr == nil {
					thr.AnswerRole = answerRole
				}
			}
			if publicationErr == nil && thr.ConsumerCapable != capable {
				publicationErr = laneBinding.setConsumerCapable(capable)
				if publicationErr == nil {
					thr.ConsumerCapable = capable
				}
			}
			lane.ConsumerDeclared = capable
			if publicationErr == nil && configErr != nil {
				_, publicationErr = laneBinding.heartbeat(HeartbeatUpdate{Status: ThreadStatusBlocked, LastError: &lastError, Lane: &lane, ExpectedPID: os.Getpid(), ExpectedStart: thr.StartTime})
			}
			if publicationErr != nil {
				// A temporary registry write barrier holds dispatch just like the
				// ordinary heartbeat path; it must not kill an idle observer.
				log.Printf("wake-loop %s: heartbeat FAILED; new dispatch held: %v", agentID, publicationErr)
				if errors.Is(publicationErr, ErrHeartbeatThreadUnavailable) {
					return fmt.Errorf("wake-loop %s lost its observer registration: %w", agentID, publicationErr)
				}
				select {
				case <-ctx.Done():
					return nil
				case <-tick.C:
					continue
				}
			}
		}

		// A lane that cannot make progress is a bug to REPORT, not a spawn to retry.
		//
		// Every gate lives in dispatchGatesOpen (admission.go) — add new gates
		// THERE, never inline here, so the informer shares them.
		if gate := dispatchGatesOpen(dispatchGateInput{
			RouterRoot: routerRoot, AgentID: agentID, ThreadID: thr.ThreadID, AttendedLive: laneBinding.attendedLive,
			Depth: depth, InboxErr: queueErr, QuotaBlocked: quotaBlocked,
			Consumer: consumer, Run: run, Scored: scored,
			Fruitless: fruitless, NextDispatchAllowed: nextDispatchAllowed,
		}, &gateLatch); gate.Open {
			// Report the previous run's exit before starting another, so a consumer
			// that is failing fast leaves a trail rather than looking like progress.
			if run != nil && run.err != nil {
				log.Printf("wake-loop %s: previous consumer (pid %d) exited with error: %v — last output: %s",
					agentID, run.pid, run.err, run.tail)
			}
			baseLedger, baseErr := laneBinding.readLedger(time.Now().Add(-laneLedgerWindow))
			// Spawn through admission (adopt-or-spawn + marker publish under the
			// per-agent flock) so a live informer consumer is adopted, never
			// duplicated. A lock or marker-publish failure takes the
			// start-failure path below.
			next, adopted, derr := admitConsumer(routerRoot, agentID, consumer)
			if errors.Is(derr, errSlotsBusy) {
				log.Printf("wake-loop %s: dispatch held: %v; will retry", agentID, derr)
			} else if derr != nil {
				// A command that fails to START will fail identically next tick, so
				// hold the slot for one retry window rather than tight-looping. This
				// is the only place a timer is still the right instrument: there is no
				// process to observe.
				run = &consumerRun{done: closedChan(), err: derr, depthAtDispatch: -1}
				scored = true // a failed START is not a fruitless RUN; do not score it
				lane.LastOutcome, lane.LastOutcomeAt, lane.LastDetail = OutcomeStartFailed, time.Now().UTC(), derr.Error()
				log.Printf("wake-loop %s: dispatch FAILED (depth %d): %v", agentID, depth, derr)
				select {
				case <-ctx.Done():
					return nil
				case <-time.After(dispatchFailureBackoff):
				}
			} else if adopted {
				// Another dispatcher's live consumer: track it, but its dispatch
				// depth is unknown (-1 scores as progress, never fruitless) and it
				// is not a spawn of ours, so it is not recorded in the rate ledger.
				run = next
				run.depthAtDispatch = -1
				scored = false
				log.Printf("wake-loop %s: adopted live consumer pid %d (depth %d)", agentID, run.pid, depth)
			} else {
				run = next
				run.depthAtDispatch = depth
				run.ledgerBase = baseLedger
				if baseErr != nil {
					// No baseline: ledger work cannot be told from none. Same rule as an
					// unreadable inbox: unknown depth is scored as progress, never fruitless.
					log.Printf("wake-loop %s: ledger baseline read FAILED; this run is not scored: %v", agentID, baseErr)
					run.depthAtDispatch = -1
				}
				run.observe(items, tload)
				scored = false
				// #642: admitConsumer published the durable marker (fail-closed) and
				// set run.startedAt. On exit, drop the marker only if it is still ours.
				releaseMarkerOnExit(routerRoot, agentID, run)
				noteConsumerDispatched(agentID, "wake-loop "+agentID, time.Now())
				log.Printf("wake-loop %s: dispatched consumer pid %d %v (depth %d)",
					agentID, run.pid, consumer.Argv, depth)
			}
		}

		events.observed(shown, queueErr, byEvent, interval)
		byEvent = false
		// Idle boundary: return this tick's garbage to the OS before sleeping, so an idle lane's footprint is
		// its live state, not the high-water mark of its last read. Once per tick (60s), only in a process
		// that opted in via ApplyWakeLoopMemoryDiscipline.
		if wakeMemoryDiscipline.Load() {
			debug.FreeOSMemory()
		}
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		case <-events.hints():
			byEvent = true
		}
	}
}

// wakeLoopInboxState converts a queue observation into durable supervisory
// state. Read failures deliberately use unknown depth (-1): zero means a proven
// empty queue and must never be inferred from an unavailable source.
func wakeLoopInboxState(depth int, readErr error) (ThreadStatus, int, string) {
	if readErr != nil {
		return ThreadStatusBlocked, -1, fmt.Sprintf("wake-loop queue read failed: %v", readErr)
	}
	if depth > 0 {
		return ThreadStatusActive, depth, ""
	}
	return ThreadStatusIdle, 0, ""
}

// adoptWorkerThread reuses only this exact controller's native identity.
// Never repoint a different PID/start onto a previous runtime's row: an old
// reaper snapshot and an old consumer must not own the replacement's identity.
// Dead duplicates belong to the authoritative reaper, not registration.
func adoptWorkerThread(routerRoot, agentID string, pid int) (*Thread, error) {
	reg, err := loadSweepRegistry(routerRoot, "") // non-terminal rows only are adoptable
	if err != nil {
		return nil, err
	}
	thisMachine := MachineID()
	now := time.Now().UTC()
	start := PIDStartTimeOf(pid)
	if start == "" {
		return nil, nil
	}

	var adopted *Thread
	for _, t := range reg.Threads {
		if t == nil || t.AgentID != agentID || t.Surface != surfaceWorker || t.WakeMechanism != WakeLaunchAgent {
			continue
		}
		if t.Status.IsTerminal() || t.Status.IsParked() {
			continue
		}
		if !SameMachine(t.MachineID, thisMachine) {
			continue
		}
		if t.PID != pid || t.StartTime != start {
			continue
		}
		if adopted == nil || t.LastSeenAt.After(adopted.LastSeenAt) {
			adopted = t
		}
	}
	if adopted == nil {
		return nil, nil
	}

	adopted.Status = ThreadStatusActive
	adopted.WakeMechanism = WakeLaunchAgent
	adopted.LastSeenAt = now
	adopted.LastError = ""
	if adopted.MachineID == "" {
		adopted.MachineID = thisMachine
	}
	if err := saveSweptRows(routerRoot, reg, []string{adopted.ThreadID}); err != nil {
		return nil, err
	}
	return adopted, nil
}

// ── LaunchAgent pull-loop install (constraint 2 + 7) ─────────────────────────

const wakeLaunchAgentPrefix = "ai.sirsi.router.wake."

var labelUnsafe = regexp.MustCompile(`[^a-zA-Z0-9.-]+`)

// launchAgentsDirOverride lets tests point the installer at a temp dir instead of
// the real ~/Library/LaunchAgents. Empty in production.
var launchAgentsDirOverride string

func launchAgentsDir() string {
	if launchAgentsDirOverride != "" {
		return launchAgentsDirOverride
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "Library", "LaunchAgents")
}

// WakeLaunchAgentLabel returns the launchd label for an agent's wake pull-loop.
func WakeLaunchAgentLabel(agentID string) string {
	return wakeLaunchAgentPrefix + labelUnsafe.ReplaceAllString(strings.TrimSpace(agentID), "-")
}

func launchAgentInstalled(label string) bool {
	_, err := os.Stat(filepath.Join(launchAgentsDir(), label+".plist"))
	return err == nil
}

// wakeLaunchAgentPlist renders the per-agent pull-loop plist. The loop is the
// LaunchAgent's StartInterval: every interval it pulls the agent's inbox and
// heartbeats — a pull-loop watcher armed by heartbeat freshness, never a
// loop-monitor (constraint 2). Deterministic for a given (label, agent, bin) so
// InstallWakeLaunchAgent is idempotent by content comparison.
//
// ProgramArguments is a DIRECT argv (no `/bin/sh -c`): the loop is the real
// `sirsi router wake-loop <agent>` verb, so there is no shell to break on a path
// with spaces or to inject via a metacharacter-bearing agent id (codex SME #89,
// finding 4 — and finding 1: the prior `thread heartbeat --agent` flag did not
// exist). KeepAlive (not StartInterval) keeps ONE long-lived process whose stable
// pid is not OS-reaped between heartbeats; launchd restarts it if it exits. Both
// values are XML-escaped for the plist text.
func wakeLaunchAgentPlist(label string, cfg AgentConfig, sirsiBin string) string {
	// Observability + crash-loop bounds, learned the hard way (2026-07-07:
	// nine loops dead-respawning ~15k times with NO log file to say why):
	//   - StandardOut/ErrorPath: every start/exit leaves evidence under
	//     ~/.sirsi/logs/wake-<agent>.log.
	//   - ThrottleInterval 60: a crashing loop respawns once a minute, not
	//     at launchd's default burn rate.
	//   - The binary path is absolute (InstallWakeLaunchAgent enforces it).
	//   - EnvironmentVariables/PATH: launchd hands a job the minimal
	//     /usr/bin:/bin:/usr/sbin:/sbin. The loop resolves its DECLARED consumer
	//     with exec.LookPath, so without this every agent whose CLI lives
	//     outside those four dirs resolves to "no consumer" and the loop
	//     degrades to WATCH-ONLY — it heartbeats forever and never dispatches.
	//     That is not a theoretical gap: it is why all 11 codex lanes sat at
	//     wake.mechanism "none" while `codex` (a symlink in ~/.local/bin) was
	//     installed and working. Measured 2026-08-06, codex-pantheon:
	//     `WATCH-ONLY — this lane has NO consumer: consumer command "codex"
	//     not found in PATH`, with 11 items open on the lane.
	home, _ := os.UserHomeDir()
	logPath := filepath.Join(home, ".sirsi", "logs", "wake-"+slugifyLabelPart(cfg.ID)+".log")
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>%s</string>
  <key>EnvironmentVariables</key>
  <dict>
    <key>PATH</key>
    <string>%s</string>%s
  </dict>
  <key>ProgramArguments</key>
  <array>
    <string>%s</string>
    <string>router</string>
    <string>wake-loop</string>
    <string>%s</string>
  </array>
  <key>KeepAlive</key>
  <true/>
  <key>RunAtLoad</key>
  <true/>
  <key>ThrottleInterval</key>
  <integer>60</integer>
  <key>ProcessType</key>
  <string>Background</string>
  <key>StandardOutPath</key>
  <string>%s</string>
  <key>StandardErrorPath</key>
  <string>%s</string>
</dict>
</plist>
`, escapeXML(label), escapeXML(LaunchAgentPATH(sirsiBin)), routerServiceEnvXML(), escapeXML(sirsiBin),
		escapeXML(cfg.ID), escapeXML(logPath), escapeXML(logPath))
}

// routerServiceEnvXML renders SIRSI_ROUTER_URL and SIRSI_ROUTER_TOKEN into the
// plist when the installing process has them (ADR-062, post cut-over). launchd
// runs no shell, so ~/.zshenv never reaches the loop: without this a wake loop on
// a cut-over host would resolve the local (frozen) file and refuse to work. The
// consumer it spawns still runs under a login shell and gets the same values from
// ~/.zshenv; the plist is 0600 because it now carries a bearer token.
func routerServiceEnvXML() string {
	var b strings.Builder
	// SIRSI_RELAY_TRUST_GROUP rides along: a lane installed without it on a
	// group-trusted spool creates 0700 lane directories the relay cannot enter
	// (M5, 2026-09-14: `claude-io/` and `M5.local/` — every call from them
	// waited 30 s unseen).
	for _, k := range []string{"SIRSI_ROUTER_URL", "SIRSI_ROUTER_TOKEN", "SIRSI_RELAY_TRUST_GROUP", "SIRSI_ROUTER_SPKI_PIN"} {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			fmt.Fprintf(&b, "\n    <key>%s</key>\n    <string>%s</string>", k, escapeXML(v))
		}
	}
	return b.String()
}

// LaunchAgentPATH builds the PATH a Sirsi LaunchAgent must export so that
// exec.LookPath can resolve agent CLIs under launchd's minimal default
// environment (/usr/bin:/bin:/usr/sbin:/sbin).
//
// It leads with the sirsi binary's own directory — agent CLIs are typically
// installed alongside it (`codex` is a symlink in ~/.local/bin next to `sirsi`)
// — then ~/.local/bin, common package-manager prefixes, and the system dirs,
// de-duplicated in order.
//
// This is the single definition; internal/setup's supervisor plist delegates
// here. Two copies of this list is how one surface gets the fix and the other
// keeps the bug, which is exactly what happened: the supervisor plist learned
// the minimal-PATH lesson in its own file and the wake plist never did.
func LaunchAgentPATH(binPath string) string {
	dirs := []string{filepath.Dir(binPath)}
	if home, err := os.UserHomeDir(); err == nil {
		dirs = append(dirs, filepath.Join(home, ".local", "bin"))
	}
	dirs = append(dirs,
		"/opt/homebrew/bin", "/usr/local/bin",
		"/usr/bin", "/bin", "/usr/sbin", "/sbin",
	)
	seen := make(map[string]bool, len(dirs))
	uniq := make([]string, 0, len(dirs))
	for _, d := range dirs {
		if d == "" || d == "." || seen[d] {
			continue
		}
		seen[d] = true
		uniq = append(uniq, d)
	}
	return strings.Join(uniq, ":")
}

// slugifyLabelPart mirrors WakeLaunchAgentLabel's id sanitization for log
// filenames, so the label and its log always correspond.
func slugifyLabelPart(id string) string {
	return labelUnsafe.ReplaceAllString(strings.TrimSpace(id), "-")
}

// escapeXML escapes the five XML predefined entities so a sirsi path or agent id
// containing &, <, >, ", or ' cannot break (or inject into) the plist text.
func escapeXML(s string) string {
	return strings.NewReplacer(
		"&", "&amp;",
		"<", "&lt;",
		">", "&gt;",
		`"`, "&quot;",
		"'", "&apos;",
	).Replace(s)
}

// wakePlistRequired are the markers every plist the CURRENT template writes
// carries and an older sirsi's did not (alphabetical keys, HOME-only
// EnvironmentVariables): a plist lacking one runs a loop that degrades to
// WATCH-ONLY because launchd's minimal PATH cannot resolve the lane's CLI.
var wakePlistRequired = []string{
	"<key>PATH</key>",
	"<key>ThrottleInterval</key>",
	"<key>StandardErrorPath</key>",
	"<key>KeepAlive</key>",
	"wake-loop",
}

// WakePlistMissingKeys reports which required markers the INSTALLED plist for
// agentID lacks. Read-only: it never rewrites, boots out or restarts anything,
// because InstallWakeLaunchAgent is idempotent by content and the armed-watcher
// guard refuses replacement behind a live loop, so a stale plist survives
// forever unless something says so. Nothing installed returns nil, nil.
func WakePlistMissingKeys(agentID string) ([]string, error) {
	path := filepath.Join(launchAgentsDir(), WakeLaunchAgentLabel(agentID)+".plist")
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var missing []string
	for _, k := range wakePlistRequired {
		if !strings.Contains(string(data), k) {
			missing = append(missing, k)
		}
	}
	return missing, nil
}

// WakeLaunchAgentInstalled reports whether the per-agent pull-loop LaunchAgent
// plist for agentID is present on disk. Exported so thread-scoped callers can show
// install status without re-deriving the label/dir convention.
func WakeLaunchAgentInstalled(agentID string) bool {
	return launchAgentInstalled(WakeLaunchAgentLabel(agentID))
}

// UninstallWakeLaunchAgent removes the per-agent pull-loop LaunchAgent installed by
// InstallWakeLaunchAgent — the clean-off path (A27: install AND clean uninstall).
// It is the exact inverse of Install: it best-effort boots out the running launchd
// job (so the resident wake-loop stops immediately) and then removes the plist.
// Idempotent: removed=false when there is nothing installed, so re-running is a
// no-op. The bootout is best-effort — an unloaded-but-present plist still gets its
// file removed, and a missing plist never errors.
func UninstallWakeLaunchAgent(cfg AgentConfig) (removed bool, path string, err error) {
	label := WakeLaunchAgentLabel(cfg.ID)
	path = filepath.Join(launchAgentsDir(), label+".plist")
	if _, statErr := os.Stat(path); statErr != nil {
		if os.IsNotExist(statErr) {
			return false, path, nil // nothing installed — clean no-op
		}
		return false, path, fmt.Errorf("stat wake LaunchAgent: %w", statErr)
	}
	// Best-effort: stop the resident loop before deleting its definition. Ignore
	// the error — the job may already be unloaded, and file removal is what makes
	// the uninstall durable across a relaunch. Guarded so tests that redirect
	// launchAgentsDirOverride to a temp dir don't touch the real launchd domain.
	if launchAgentsDirOverride == "" {
		target := fmt.Sprintf("gui/%d/%s", os.Getuid(), label)
		_ = runLaunchctl("bootout", target)
	}
	if rmErr := os.Remove(path); rmErr != nil {
		return false, path, fmt.Errorf("remove wake LaunchAgent plist: %w", rmErr)
	}
	return true, path, nil
}

// InstallWakeLaunchAgent writes (idempotently) the per-agent pull-loop LaunchAgent
// for a worker/headless agent. Returns changed=false when the plist already exists
// with identical content — re-running setup is a no-op (constraint 7 idempotency
// at the install layer; flock/pidfile keep the loop single-instance at runtime).
func InstallWakeLaunchAgent(cfg AgentConfig, sirsiBin string) (changed bool, path string, err error) {
	if strings.TrimSpace(sirsiBin) == "" {
		// Resolution order: the RUNNING binary first (always absolute, always
		// exists — and it is exactly the code the caller just exercised),
		// then PATH. A bare name in ProgramArguments[0] is unspawnable under
		// launchd (its PATH has no ~/.local/bin): the job "runs", dies
		// instantly, and KeepAlive respawns it forever — 15,189 silent
		// restarts per loop before anyone noticed (2026-07-07). PATH lookup
		// alone is also the ADR-023 D3 drift vector. Refuse loudly rather
		// than write an unspawnable plist.
		if self, serr := os.Executable(); serr == nil && strings.Contains(filepath.Base(self), "sirsi") {
			sirsiBin = self
		} else if p, lerr := exec.LookPath("sirsi"); lerr == nil {
			sirsiBin = p
		} else {
			return false, "", fmt.Errorf("cannot resolve an absolute sirsi binary for the LaunchAgent (launchd cannot spawn a bare name): %w", lerr)
		}
	}
	if !filepath.IsAbs(sirsiBin) {
		if abs, aerr := filepath.Abs(sirsiBin); aerr == nil {
			sirsiBin = abs
		}
	}
	// Persist the actual installed file, not a Homebrew/~/.local alias. The
	// no-follow runtime watcher deliberately refuses a symlink replacement;
	// retaining an alias here would therefore disable future upgrade adoption.
	// The plist would carry the host token with this URL (routerServiceEnvXML): refuse an
	// unpinned non-loopback endpoint. spool:// lanes are exempt.
	if strings.TrimSpace(os.Getenv("SIRSI_ROUTER_TOKEN")) != "" {
		if err = routerstore.CheckPinRequired(os.Getenv("SIRSI_ROUTER_URL")); err != nil {
			return false, "", fmt.Errorf("wake LaunchAgent install: %w", err)
		}
	}
	if _, serr := os.Lstat(sirsiBin); serr == nil {
		canonical, cerr := filepath.EvalSymlinks(sirsiBin)
		if cerr != nil {
			return false, "", fmt.Errorf("resolve installed wake executable: %w", cerr)
		}
		sirsiBin = canonical
	} else if !errors.Is(serr, os.ErrNotExist) {
		return false, "", fmt.Errorf("inspect installed wake executable: %w", serr)
	}
	label := WakeLaunchAgentLabel(cfg.ID)
	dir := launchAgentsDir()
	if err = os.MkdirAll(dir, 0o755); err != nil {
		return false, "", fmt.Errorf("create LaunchAgents dir: %w", err)
	}
	// launchd creates the log FILES but not their parent directory — a
	// missing ~/.sirsi/logs would turn StandardErrorPath into another
	// silent-death mode.
	if home, herr := os.UserHomeDir(); herr == nil {
		if err = os.MkdirAll(filepath.Join(home, ".sirsi", "logs"), 0o755); err != nil {
			return false, "", fmt.Errorf("create wake log dir: %w", err)
		}
	}
	path = filepath.Join(dir, label+".plist")
	content := wakeLaunchAgentPlist(label, cfg, sirsiBin)
	// The plist may carry a bearer token, so it is private (0600) whether it is
	// new, rewritten, or already current: os.WriteFile keeps an existing file's
	// mode (prior installs were 0644), so write a fresh private temp file and
	// rename it into place, and chmod the idempotent path too (SSA 2026-09-10).
	if existing, rerr := os.ReadFile(path); rerr == nil && string(existing) == content {
		if cerr := os.Chmod(path, 0o600); cerr != nil {
			return false, path, fmt.Errorf("secure plist: %w", cerr)
		}
		return false, path, nil
	}
	tmp, terr := os.CreateTemp(dir, "."+label+".*.plist")
	if terr != nil {
		return false, path, fmt.Errorf("write plist: %w", terr)
	}
	tmpName := tmp.Name()
	if _, err = tmp.Write([]byte(content)); err == nil {
		err = tmp.Chmod(0o600)
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmpName, path)
	}
	if err != nil {
		_ = os.Remove(tmpName)
		return false, path, fmt.Errorf("write plist: %w", err)
	}
	return true, path, nil
}
