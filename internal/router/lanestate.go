package router

import (
	"os"
	"strings"
	"time"
)

// Last-consumer outcomes a wake loop publishes (LaneState.LastOutcome).
const (
	OutcomeProviderQuota = "provider_quota" // provider explicitly refused more paid work
	OutcomeUsageLimit    = "usage_limit"    // the account on this Mac is out of usage; temporary, retried hourly
	OutcomeOK            = "ok"             // the last consumer drained or reduced the inbox
	OutcomeNoProgress    = "no_progress"    // it ran and changed nothing
	OutcomeAuthRequired  = "auth_required"  // the consumer cannot log in
	OutcomeRelay         = "relay_unreach"  // the consumer cannot reach the router relay
	OutcomeStartFailed   = "start_failed"   // the consumer command would not start
	OutcomeExitedError   = "exited_error"   // it started and exited with an error
	OutcomeExitUnknown   = "exit_unknown"   // an adopted process exited without a recoverable result
	OutcomeNoneYet       = ""               // no consumer has run since this loop started
	HoldWindow           = "window"         // a Ma'at measurement window is open
	HoldLoad             = "load"           // host load is at or above the core count
	HoldAttended         = "attended"       // an attended session is live on this lane and owns its inbox
	HoldNoGrant          = "no_grant"       // the lead lane has not granted its worker the answering role; the lead answers
	HoldBackoff          = "backoff"        // waiting out a no-progress back-off
	HoldQuarantine       = "quarantine"     // fabric or lane dispatch quarantined
	HoldCeiling          = "ceiling"        // hourly spawn ceiling reached
)

// LaneState is a worker's self-reported readiness, published on every heartbeat.
type LaneState struct {
	ConsumerDeclared bool      `json:"consumer_declared"`
	LastOutcome      string    `json:"last_outcome,omitempty"`
	LastOutcomeAt    time.Time `json:"last_outcome_at,omitempty"`
	LastDetail       string    `json:"last_detail,omitempty"`
	Hold             string    `json:"hold,omitempty"`
	QuarantineScope  string    `json:"quarantine_scope,omitempty"` // lane, fabric, or both; absent on older workers
	HoldUntil        time.Time `json:"hold_until,omitempty"`       // zero = until the condition clears
	LastProgressAt   time.Time `json:"last_progress_at,omitempty"`
	// AdoptedExitObservedAt records an observation, independently of the
	// current quota verdict or subsequent consumer outcomes. It is not an exit result.
	AdoptedExitObservedAt time.Time `json:"adopted_exit_observed_at,omitempty"`
	PublishedAt           time.Time `json:"published_at,omitempty"`
	// AskedSince: a session of this lane has had a question card on screen since then.
	AskedSince time.Time `json:"asked_since,omitempty"`
}

// ClassifyConsumerFailure turns a failed consumer's tail output into one of the
// outcomes above. It is deliberately a short list of phrases the fabric has
// actually produced (2026-09-30/10-01), not a guess at every failure.
func ClassifyConsumerFailure(tail string) string {
	if k := KnownFailure(tail); k != "" {
		return k
	}
	return OutcomeExitedError
}

// KnownFailure returns the outcome for a recognized failure phrase in a
// consumer's tail output, or "" when nothing matches (so the caller can fall
// back to no_progress / exited_error from the process facts).
func KnownFailure(tail string) string {
	if providerQuotaFailure(tail) {
		return OutcomeProviderQuota
	}
	if _, ok := usageLimitLine(tail); ok {
		return OutcomeUsageLimit
	}
	t := strings.ToLower(tail)
	switch {
	case strings.Contains(t, "not logged in"), strings.Contains(t, "please run /login"),
		strings.Contains(t, "oauth access token is invalid"), strings.Contains(t, "failed to authenticate"):
		return OutcomeAuthRequired
	case strings.Contains(t, "requests in flight"), strings.Contains(t, "relay stalled"),
		strings.Contains(t, "spool:"):
		return OutcomeRelay
	}
	return ""
}

// Ping verdicts.
const (
	VerdictLive         = "LIVE"          // an attended session is consuming now
	VerdictWakeable     = "WAKEABLE"      // a worker loop with a working consumer; it will start one
	VerdictHeld         = "HELD"          // would work, but is gated right now
	VerdictAuthRequired = "AUTH_REQUIRED" // the consumer cannot log in
	VerdictUsageLimit   = "USAGE_LIMIT"   // the provider account is out of usage; the lane retries hourly by itself
	VerdictWatchOnly    = "WATCH_ONLY"    // a loop exists but declares no consumer
	VerdictUnstaffed    = "UNSTAFFED"     // no worker path at all
	VerdictUnreachable  = "UNREACHABLE"   // a worker existed but has stopped reporting
)

// PingResult is what a sender is told about a recipient before sending.
type PingResult struct {
	Agent   string `json:"agent"`
	Verdict string `json:"verdict"`
	Detail  string `json:"detail"`
	// Workable is true when sending will lead to the item being worked without
	// anyone doing anything else (LIVE, WAKEABLE, or a HELD that will clear).
	Workable bool   `json:"workable"`
	Thread   string `json:"thread,omitempty"`
	// ReportedAt and ReportSummary project the worker's OWN published lane state
	// (never a heartbeat): when it last published and what its last consumer run
	// ended with. Empty means the worker has published none, which is unknown,
	// not healthy.
	ReportedAt    string `json:"reported_at,omitempty"`
	ReportSummary string `json:"report_summary,omitempty"`
	// WorkerQuarantineScope describes the selected worker's own report, not job admission.
	WorkerQuarantineScope string `json:"worker_quarantine_scope,omitempty"`
	// Waiting is the lane state text while a session waits on a question card.
	Waiting string `json:"waiting,omitempty"`
}

// idleSession describes a registered interactive session whose heartbeat is stale. Say only what
// the registry shows: a stale heartbeat proves neither that the session is gone nor that it will
// read the inbox, so name the gap and leave consumption unknown.
func idleSession(now time.Time, t *Thread) string {
	return "attended " + t.Surface + " session " + t.ThreadID + " on " + hostOrUnknown(t.Host) + ": last heartbeat " +
		ago(now, t.LastSeenAt) + "; the session may still be open and may read the inbox when it next runs"
}

// attendedSurface reports whether a thread surface is an interactive session
// (it IS the consumer) rather than a headless worker loop.
func attendedSurface(surface string) bool {
	switch surface {
	case "claude", "codex", "gemini", "qwen":
		return true
	}
	return false
}

// PingLane computes the honest availability of agentID from the thread registry
// and its declared config. It reads state only: no model call, no process
// spawn, no network. A static "launch job installed + heartbeat fresh" is NOT
// enough for WAKEABLE — the loop must also declare a working consumer.
func PingLane(reg *ThreadRegistry, cfg AgentConfig, agentID string, now time.Time) PingResult {
	res := PingResult{Agent: agentID, Waiting: waitingLabel(reg, agentID, now)}
	var worker, attended, stale, idle *Thread
	for _, t := range reg.SortedThreads() {
		watches := t.AgentID == agentID
		for _, w := range t.Watches {
			if w == agentID {
				watches = true
			}
		}
		if !watches || t.Status.IsTerminal() || t.Status.IsParked() {
			continue
		}
		if now.Sub(t.LastSeenAt) > DefaultThreadStaleAfter {
			if stale == nil || t.LastSeenAt.After(stale.LastSeenAt) {
				stale = t
			}
			// A registered interactive session with a stale heartbeat: not fresh enough to be
			// deferred to, but visible. Wording below reports the gap, not absence or presence.
			if attendedSurface(t.Surface) && (idle == nil || t.LastSeenAt.After(idle.LastSeenAt)) {
				idle = t
			}
			continue
		}
		if attendedSurface(t.Surface) {
			attended = t
		} else if worker == nil || betterWorker(t, worker) {
			worker = t
		}
	}
	if worker != nil && worker.Lane != nil && worker.Lane.Hold == HoldQuarantine {
		res.WorkerQuarantineScope = worker.Lane.QuarantineScope
		if res.WorkerQuarantineScope != "lane" && res.WorkerQuarantineScope != "fabric" && res.WorkerQuarantineScope != "both" {
			res.WorkerQuarantineScope = "unknown"
		}
	}
	switch {
	case attended != nil:
		res.Verdict, res.Workable, res.Thread = VerdictLive, true, attended.ThreadID
		res.Detail = "an attended " + attended.Surface + " session is consuming this inbox"
	case worker != nil:
		res.Thread = worker.ThreadID
		l := worker.Lane
		if l != nil && !l.PublishedAt.IsZero() {
			res.ReportedAt = l.PublishedAt.UTC().Format(time.RFC3339)
			res.ReportSummary = l.LastOutcome
			if d := strings.TrimSpace(l.LastDetail); d != "" {
				res.ReportSummary = strings.TrimSpace(res.ReportSummary + ": " + trimDetail(d))
			}
			if !l.AdoptedExitObservedAt.IsZero() && l.LastOutcome != OutcomeExitUnknown {
				res.ReportSummary += "; adopted consumer exit status and output unavailable"
			}
		}
		switch {
		case l != nil && l.LastOutcome == OutcomeProviderQuota:
			res.Verdict = "PROVIDER_QUOTA"
			res.Detail = "provider quota blocked; explicit availability evidence required before retry"
		// A declared-attended lane publishes no consumer ON PURPOSE (its loop never
		// stands in for the session), so its truth is the attended hold below, not
		// "no working consumer" — that misread sent SSA's reviews chasing a broken
		// consumer that was never the problem.
		case (!worker.ConsumerCapable || (l != nil && !l.ConsumerDeclared)) && (l == nil || l.Hold != HoldAttended):
			res.Verdict = VerdictWatchOnly
			res.Detail = "a wake loop is running but declares no working consumer, so it will watch the inbox and never work it"
			if idle != nil {
				res.Detail += "; " + idleSession(now, idle)
			}
		case l != nil && l.LastOutcome == OutcomeUsageLimit:
			res.Verdict = VerdictUsageLimit
			res.Detail = l.LastDetail
		case l != nil && l.LastOutcome == OutcomeAuthRequired:
			res.Verdict = VerdictAuthRequired
			res.Detail = "the consumer cannot log in: " + trimDetail(l.LastDetail)
		case l != nil && l.Hold != "":
			res.Verdict, res.Workable = VerdictHeld, l.Hold != HoldQuarantine
			res.Detail = "held: " + l.Hold
			if !l.HoldUntil.IsZero() {
				res.Detail += " until " + l.HoldUntil.Local().Format("15:04:05")
			}
			switch l.Hold {
			case HoldNoGrant, HoldAttended:
				// Both holds defer to a lead/attended session, and none is fresh in this view, so
				// the worker has no visible reader. The view may be scoped; absence is not proven.
				res.Workable = false
				if idle != nil {
					res.Detail += " (no fresh attended session visible in this view; " + idleSession(now, idle) + ")"
				} else {
					res.Detail += " (no registered session visible in this view for the worker to defer to — needs-owner until a session `sirsi thread register`s and is seen)"
				}
			case HoldQuarantine:
				res.Detail += " (no fresh attended session visible in this view)"
			}
			if l.LastOutcome == OutcomeExitUnknown {
				res.Detail += "; adopted consumer exit status and output unavailable"
			}
		case l != nil && l.LastOutcome == OutcomeRelay:
			res.Verdict = VerdictHeld
			res.Detail = "the consumer cannot reach the router relay: " + trimDetail(l.LastDetail)
		default:
			res.Verdict, res.Workable = VerdictWakeable, true
			res.Detail = "a worker loop with a working consumer will start a session"
			switch {
			case l == nil:
				res.Detail += " (this loop predates lane-state publishing: readiness declared, not proven)"
			case l.LastOutcome == OutcomeOK:
				res.Detail += " (last run made progress " + ago(now, l.LastProgressAt) + ")"
			case l.LastOutcome == OutcomeExitUnknown:
				res.Detail += " (adopted consumer exit status and output unavailable)"
			case l.LastOutcome == OutcomeNoneYet && l.AdoptedExitObservedAt.IsZero():
				res.Detail += " (no consumer run since this loop started: not yet proven)"
			}
		}
		if l != nil && !l.AdoptedExitObservedAt.IsZero() && !strings.Contains(res.Detail, "adopted consumer exit status and output unavailable") {
			res.Detail += "; adopted consumer exit status and output unavailable"
		}
	case stale != nil:
		res.Verdict, res.Thread = VerdictUnreachable, stale.ThreadID
		res.Detail = "its worker last reported " + ago(now, stale.LastSeenAt) + " on " + hostOrUnknown(stale.Host)
		if idle != nil {
			res.Detail = idleSession(now, idle)
		}
	default:
		res.Verdict = VerdictUnstaffed
		mech := ExplicitWakeMechanism(cfg)
		switch mech {
		case "", WakeNone:
			res.Detail = "no worker path: wake mechanism is none and no registered session is visible in this view"
		default:
			res.Detail = "wake mechanism " + mech + " is declared but no worker is reporting"
		}
	}
	if res.WorkerQuarantineScope != "" {
		description := map[string]string{
			"lane": "background loop", "fabric": "fabric dispatch",
			"both": "fabric dispatch and background loop", "unknown": "scope unknown",
		}[res.WorkerQuarantineScope]
		res.Detail += "; selected worker on " + hostOrUnknown(worker.Host) + " reports quarantine scope: " + res.WorkerQuarantineScope + " (" + description + ")"
	}
	return res
}

func trimDetail(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 120 {
		s = s[:120] + "…"
	}
	if s == "" {
		return "(no detail)"
	}
	return s
}

func hostOrUnknown(h string) string {
	if h == "" {
		return "an unknown host"
	}
	return h
}

func ago(now, t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	d := now.Sub(t).Round(time.Second)
	if d < 0 {
		d = 0
	}
	return d.String() + " ago"
}

// currentHold reports, without logging or side effects, what (if anything) is
// holding this lane's dispatch right now. Order mirrors the dispatch gate.
func currentHold(routerRoot, agentID string, fruitless int, nextDispatchAllowed time.Time) (string, time.Time) {
	hold, until, _ := currentHoldWithScope(routerRoot, agentID, fruitless, nextDispatchAllowed)
	return hold, until
}

func currentHoldWithScope(routerRoot, agentID string, fruitless int, nextDispatchAllowed time.Time) (string, time.Time, string) {
	return currentHoldWith(routerRoot, agentID, fruitless, nextDispatchAllowed, func(root, agent string) bool {
		return getAttendedLiveFn()(root, agent)
	})
}

// attendedHoldTTL bounds how stale the attended probe behind the PUBLISHED hold label may be. The label
// is display: ClassifyLane reads a fresh attended thread first and reports the lane LIVE whatever hold the
// worker publishes, and the dispatch decision (attendedSessionOwnsInbox) never goes through this cache.
// The probe lists every live thread (~745 KB over the relay), and the loop published it every minute.
const attendedHoldTTL = 5 * time.Minute

// cachedAttendedLive memoizes the attended probe for one loop (one agent) for attendedHoldTTL.
func cachedAttendedLive(ttl time.Duration) func(routerRoot, agentID string) bool {
	return cachedAttendedLiveWith(ttl, func(root, agent string) bool { return getAttendedLiveFn()(root, agent) })
}

func cachedAttendedLiveWith(ttl time.Duration, probe func(string, string) bool) func(string, string) bool {
	var (
		at   time.Time
		key  string
		last bool
	)
	return func(routerRoot, agentID string) bool {
		if k := routerRoot + "\x00" + agentID; k == key && !at.IsZero() && time.Since(at) < ttl {
			return last
		}
		last = probe(routerRoot, agentID)
		key, at = routerRoot+"\x00"+agentID, time.Now()
		return last
	}
}

func currentHoldWith(routerRoot, agentID string, fruitless int, nextDispatchAllowed time.Time, attendedLive func(routerRoot, agentID string) bool) (string, time.Time, string) {
	lane := fruitless >= wakeLoopFruitlessQuarantine || IsLaneQuarantined(agentID)
	home, err := os.UserHomeDir()
	fabric := err == nil && IsFabricQuarantined(home)
	if lane || fabric {
		scope := "lane"
		if fabric {
			scope = "fabric"
			if lane {
				scope = "both"
			}
		}
		return HoldQuarantine, time.Time{}, scope
	}
	// A declared attended lane is a standing hold, reported ahead of transient window/load holds.
	if declaredAttendedLane(routerRoot, agentID) {
		return HoldAttended, time.Time{}, ""
	}
	if !getLaneGrantFn()(routerRoot, agentID) {
		return HoldNoGrant, time.Time{}, ""
	}
	if _, open := railsLockHolder(); open {
		return HoldWindow, time.Time{}, ""
	}
	if hold, _, _ := shouldDeferDispatch(); hold {
		return HoldLoad, time.Time{}, ""
	}
	if attendedLive(routerRoot, agentID) {
		return HoldAttended, time.Time{}, ""
	}
	if consumerSlotsFull(routerRoot, agentID) {
		return HoldSlots, time.Time{}, ""
	}
	if time.Now().Before(nextDispatchAllowed) {
		return HoldBackoff, nextDispatchAllowed, ""
	}
	if over, _ := spawnCeilingReached(agentID, "wake-loop "+agentID, time.Now()); over {
		return HoldCeiling, time.Time{}, ""
	}
	return "", time.Time{}, ""
}

// betterWorker orders two fresh worker threads for the same lane: one that can
// actually consume beats one that only watches, then the most recent heartbeat.
// Without this a lane with a working loop on one host and an old watch-only loop
// on another flips between WAKEABLE and WATCH_ONLY depending on who beat last.
func betterWorker(a, b *Thread) bool {
	if a.ConsumerCapable != b.ConsumerCapable {
		return a.ConsumerCapable
	}
	return a.LastSeenAt.After(b.LastSeenAt)
}
