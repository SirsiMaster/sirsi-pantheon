package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/router"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
	"github.com/spf13/cobra"
)

var routerDoctorFix bool

// routerDBOnCutoverHostWarning reports when SIRSI_ROUTER_DB is set in THIS
// process's own environment on a host already cut over to the router service
// (~/.sirsi/router-service.env exists). routerstore.Resolve's own split-brain
// refusal (ADR-062 §1: a cut-over host with no SIRSI_ROUTER_URL must error,
// never fall back to a local file) is deliberately SKIPPED whenever
// SIRSI_ROUTER_DB is set — internal/routerstore/resolve.go's cutOverMarker
// treats that as "a deliberate local store (tests, sandboxes)", by design.
// That design choice has no way to tell a test process from a real shell
// where the var was left set by accident: 2026-09-15, a stray
// SIRSI_ROUTER_DB in an interactive M5 shell silently wrote a router item to
// a private local file instead of the shared service — the item existed,
// but no other host, including the sender's own later reads, could ever see
// it (SHA item 20260915-204553, "router split-brain"). This is a read-only
// diagnostic; it changes no behavior and never touches the resolve/refusal
// logic itself.
func routerDBOnCutoverHostWarning() string {
	db := strings.TrimSpace(os.Getenv("SIRSI_ROUTER_DB"))
	if db == "" {
		return ""
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	marker := filepath.Join(home, ".sirsi", "router-service.env")
	if _, err := os.Stat(marker); err != nil {
		return "" // this host isn't cut over — SIRSI_ROUTER_DB is the normal, intended path here
	}
	return fmt.Sprintf("SIRSI_ROUTER_DB=%q is set in this shell's environment on a host cut over to the "+
		"router service (%s exists). Every router call from THIS process writes to that private file, "+
		"never the shared service — invisible to every other host. Legitimate only in a test/sandbox "+
		"process; if this is an interactive shell, unset SIRSI_ROUTER_DB.", db, marker)
}

// routerLocalLedgerWarning catches the other half of the split-brain failure:
// even after the resolver stops using ~/.sirsi/router.db, an old binary or
// shell can recreate that path. A regular file there is never a harmless
// cache on a service-backed host; it is a second writable ledger waiting for
// a stale process to use it. This check is observational and never removes or
// changes the path.
func routerLocalLedgerWarning() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	marker := filepath.Join(home, ".sirsi", "router-service.env")
	if _, err := os.Stat(marker); err != nil {
		return ""
	}
	db := filepath.Join(home, ".sirsi", "router.db")
	info, err := os.Lstat(db)
	if err != nil {
		return ""
	}
	if info.IsDir() {
		return ""
	}
	return fmt.Sprintf("retired local router path %s exists as %s on a host cut over to the router service (%s exists); stale binaries must not be allowed to use or recreate it", db, info.Mode().Type(), marker)
}

// relayJobEnvFn returns launchctl's description of a job, and whether the job is
// loaded. Overridable in tests (A16).
var relayJobEnvFn = func(target string) (string, bool) {
	out, err := exec.Command("launchctl", "print", target).Output()
	return string(out), err == nil
}

// routerRelayPinWarning flags a loaded relay running without the TLS pin. The
// relay holds the host token, so it is the process that must enforce the pin, and
// a manual re-migration of its plist can drop it silently. launchctl's output also
// carries that token: only the pin key's presence is read, and the output is never
// printed or logged.
func routerRelayPinWarning() string {
	for _, target := range []string{
		"system/" + router.RelayLaunchAgentLabel,
		fmt.Sprintf("gui/%d/%s", os.Getuid(), router.RelayLaunchAgentLabel),
	} {
		if env, loaded := relayJobEnvFn(target); loaded && !strings.Contains(env, routerstore.EnvSPKIPin) {
			return fmt.Sprintf("relay %s is running without %s, so it holds the host token and does not pin the router service's TLS key", target, routerstore.EnvSPKIPin)
		}
	}
	return ""
}

var relayBackgroundSpawnRE = regexp.MustCompile(`(?mi)^\s*spawn type = background\b`)

// routerRelayGuardWarning flags a system relay whose live spawn type is background (launchd throttles
// it) or that has no guard daemon behind it. Read-only; the launchctl output carries the host token and
// is only matched, never printed.
func routerRelayGuardWarning() string {
	env, loaded := relayJobEnvFn("system/" + router.RelayLaunchAgentLabel)
	if !loaded {
		return ""
	}
	if relayBackgroundSpawnRE.MatchString(env) {
		return "relay system/" + router.RelayLaunchAgentLabel + " runs with spawn type background, so launchd throttles it; its plist must be ProcessType Standard"
	}
	if _, guarded := relayJobEnvFn("system/" + router.RelayGuardLabel); !guarded {
		return "no relay guard: " + router.RelayGuardLabel + " is not loaded, so a relay that is booted out stays down; run `sudo /usr/local/libexec/sirsi-pantheon/sirsi router relay guard install`"
	}
	return ""
}

// machineIDProbe is the one served read the doctor makes (routerstore.RemoteStore implements it).
type machineIDProbe interface {
	TokenMachineIDAdopted(ctx context.Context) (*bool, error)
}

// routerMachineIDWarning flags a live host token that has adopted no machine id (a rotation mints a fresh token
// with none; lane-pin enforcement treats "no-machine-id" as allowed, so it would protect nothing). Empty when
// adopted, when the service does not say (old service) or cannot be asked (unreachable): the doctor never fails on it.
func routerMachineIDWarning(ctx context.Context, p machineIDProbe) string {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	adopted, err := p.TokenMachineIDAdopted(ctx)
	if err != nil || adopted == nil || *adopted {
		return ""
	}
	return "this Mac's router token has no adopted machine id, so lane-pin checks treat every lane as allowed; run `sirsi thread adopt` on this Mac (after the old token is revoked: docs/runbooks/router-service-tokens-and-rollback.md)"
}

// partitionWakeDrift classifies wake.mechanism ChangedFields by statting the
// LaunchAgent plist on disk. Three outcomes:
//
//   - real:        plist present OR not a simple upstream=launchagent/live=none pair — reconcile.
//   - aspirational: upstream="launchagent", live="none", plist absent — live is honest; main is stale.
//   - broken:      live="launchagent", plist absent — the registry claims a wake that cannot work.
//   - other:       any ChangedField whose path is not wake.mechanism — passed through unmodified.
func partitionWakeDrift(fields []router.ChangedField) (real, aspirational, broken, other []router.ChangedField) {
	for _, c := range fields {
		if c.Path != "wake.mechanism" {
			other = append(other, c)
			continue
		}
		exists := wakeAgentPlistExists("ai.sirsi.router.wake." + c.AgentID)
		switch {
		case c.Upstream == "launchagent" && c.Live == "none" && !exists:
			aspirational = append(aspirational, c)
		case c.Live == "launchagent" && !exists:
			broken = append(broken, c)
		default:
			real = append(real, c)
		}
	}
	return
}

// partitionLostWake classifies wake.launch_agent_label LostFields: when the
// upstream label names a plist that is absent on disk, the live registry
// accurately has no label and the loss is not actionable (aspirational). All
// other LostFields (including ones with other paths) are real.
func partitionLostWake(fields []router.LostField) (real, aspirational []router.LostField) {
	for _, f := range fields {
		if f.Path == "wake.launch_agent_label" && f.Upstream != "" && !wakeAgentPlistExists(f.Upstream) {
			aspirational = append(aspirational, f)
		} else {
			real = append(real, f)
		}
	}
	return
}

// launchAgentsDir is the directory scanned for wake LaunchAgent plists.
// Empty string means use ~/Library/LaunchAgents. Overridable in tests (A16).
var launchAgentsDir = ""

// wakeAgentPlistExists reports whether the LaunchAgent plist for the given
// full label (e.g. "ai.sirsi.router.wake.claude-home") exists on disk.
// Returns false on any stat error — absent = honest "none".
func wakeAgentPlistExists(label string) bool {
	dir := launchAgentsDir
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return false
		}
		dir = filepath.Join(home, "Library", "LaunchAgents")
	}
	_, err := os.Stat(filepath.Join(dir, label+".plist"))
	return err == nil
}

// `sirsi router doctor` — the router's self-check (router hardening PR #3). It
// aggregates the contract violations the honest-liveness work (#79/#80) and
// stranded-inbox surface (#85) expose into ONE report:
//   - live threads that claim live but whose watcher loop is dead (armed:false)
//   - inboxes with open items but no armed watcher (stranded work)
//   - stale records whose heartbeat aged out
//
// Report-only by default; --fix runs the SAFE, non-destructive repair (reap
// OS-dead records via ADR-022 OS-truth — never PIDAlive/suspended/terminal).
// Anything that needs operator consent is surfaced, not auto-done.
var routerDoctorCmd = &cobra.Command{
	Use:   "doctor",
	Short: "Self-check the router fabric (unarmed threads, stranded inboxes, stale records)",
	RunE: func(cmd *cobra.Command, args []string) error {
		repoRoot, err := router.FindRepoRoot()
		if err != nil {
			return fmt.Errorf("locate repo root: %w", err)
		}
		routerRoot := filepath.Join(repoRoot, ".agents", "idea-router")
		reg, _ := router.LoadRegistry(routerRoot) // best-effort; wake readiness is advisory in report mode
		ns, err := router.CollectNodeStatus(repoRoot, nil)
		if err != nil {
			return fmt.Errorf("collect node-status: %w", err)
		}

		// Loop-dead is a PER-AGENT verdict, not per-session (router item
		// 20260714-210359): an agent needs ONE armed watcher; redundant live
		// sessions of the same agent (CCD duplicate records) are not each
		// obligated to run /loop. Only threads of agents with open items and
		// ZERO armed watchers are worth an alarm.
		loopDead := map[string]bool{}
		var unarmed []router.ThreadSummary
		for _, t := range ns.LiveThreads {
			if t.Armed {
				continue
			}
			verdict, seen := loopDead[t.AgentID]
			if !seen {
				verdict = router.AgentLoopDead(routerRoot, t.AgentID, ns.PendingByAgent)
				// Credit a loaded per-agent launchd wake job as armed — for an
				// app-hosted session (CLI respawned each turn, no durable process)
				// the wake LaunchAgent is the ONLY durable consumer available, and
				// it is one of the two remedies the doctor itself recommends.
				// Ignoring it causes false loop-dead alarms and misroutes peers.
				if verdict && router.DefaultLaunchctlChecker("list", "ai.sirsi.router.wake."+t.AgentID) == nil {
					verdict = false
				}
				loopDead[t.AgentID] = verdict
			}
			if verdict {
				unarmed = append(unarmed, t)
			}
		}

		fmt.Printf("𓂀 Router Doctor — %d agents registered · %d live · %d stale\n",
			ns.AgentCount, ns.LiveThreadCount, len(ns.StaleThreads))
		fmt.Printf("   Dispatch authority: %s\n\n", cutoverModeLine())

		issues := 0
		if w := routerDBOnCutoverHostWarning(); w != "" {
			issues++
			fmt.Printf("⚠ split-brain risk: %s\n\n", w)
		}
		if w := routerLocalLedgerWarning(); w != "" {
			issues++
			fmt.Printf("⚠ split-brain risk: %s\n\n", w)
		}
		if w := routerRelayPinWarning(); w != "" {
			issues++
			fmt.Printf("⚠ %s\n\n", w)
		}
		if w := routerRelayGuardWarning(); w != "" {
			issues++
			fmt.Printf("⚠ %s\n\n", w)
		}
		if store, serr := routerstore.Resolve(); serr == nil {
			if rs, ok := store.(*routerstore.RemoteStore); ok {
				if w := routerMachineIDWarning(context.Background(), rs); w != "" {
					issues++
					fmt.Printf("⚠ %s\n\n", w)
				}
			}
			// consumption != resolution: one body closing many items is a candidate,
			// not a verdict (a real document may answer neighbors it never names).
			if recent, lerr := store.ListSince(context.Background(), time.Now().UTC().Add(-24*time.Hour).Format(time.RFC3339)); lerr == nil {
				if blankets := router.SharedBlanketCloses(recent, 3); len(blankets) > 0 {
					// Informational, NOT counted as an issue: a measured run flagged
					// mostly deliberate bulk cleanups, so this is a candidate list.
					fmt.Printf("ℹ %d result body(ies) closed more than 3 items each in 24h (largest first; many are deliberate cleanups) — check items a body never names:\n", len(blankets))
					for i, b := range blankets {
						if i == 5 {
							break
						}
						fmt.Printf("    %d items, %d not named by their result: %.60q\n", len(b.Items), len(b.Unaddressed), b.Prefix)
					}
					fmt.Println()
				}
			}
			_ = store.Close()
		}
		threadReg, threadErr := router.LoadLiveThreadRegistry(routerRoot) // StaleActiveSupervisors reads active rows only
		if threadErr != nil {
			issues++
			fmt.Printf("⚠ supervision truth UNKNOWN — cannot read thread registry: %v\n\n", threadErr)
		} else if staleSupervisors := router.StaleActiveSupervisors(threadReg, time.Now().UTC(), router.DefaultThreadStaleAfter); len(staleSupervisors) > 0 {
			issues++
			fmt.Printf("⚠ %d active supervisory registration(s) missed their own heartbeat contract — not healthy:\n", len(staleSupervisors))
			for _, thread := range staleSupervisors {
				fmt.Printf("    %s  agent=%s  surface=%s  wake=%s  last_seen=%s\n",
					thread.ThreadID, thread.AgentID, thread.Surface, thread.WakeMechanism, thread.LastSeenAt.Format(time.RFC3339))
			}
			fmt.Println("    → restore that exact loop or demit the obsolete registration; a live shared host PID is not heartbeat proof.")
			fmt.Println()
		}
		if len(unarmed) > 0 {
			issues++
			fmt.Printf("⚠ %d live thread(s) of loop-dead agent(s) — open items, zero armed watchers:\n", len(unarmed))
			for _, t := range unarmed {
				fmt.Printf("    %s  agent=%s  reason=%s\n", t.ThreadID, t.AgentID, t.ArmedReason)
			}
			fmt.Println("    → that agent must arm ONE watcher (/loop, or `sirsi router wake-install <agent>`) — its inbox has no consumer.")
			fmt.Println()
		}
		if len(ns.StrandedInbox) > 0 {
			issues++
			fmt.Printf("⚠ %d agent(s) with a stranded inbox (open items, no armed watcher):\n", len(ns.StrandedInbox))
			for _, s := range ns.StrandedInbox {
				readiness := "no wake mechanism configured — would mark wake-unavailable"
				if reg != nil {
					if cfg, lookErr := reg.Lookup(s.AgentID); lookErr == nil {
						if h := router.ProbeWakeReadiness(*cfg); h.Ready {
							readiness = fmt.Sprintf("would wake via %s", h.Adapter)
						} else if h.ConsumerDelivered {
							readiness = h.Detail + " — inbox is stranded, so check its wake loop"
						} else {
							readiness = "wake-unavailable: " + h.Detail
						}
					}
				}
				fmt.Printf("    %s: %d item(s) waiting — %s\n", s.AgentID, s.OpenItems, readiness)
			}
			fmt.Println("    → `sirsi router doctor --fix` runs the wake-or-declare-unavailable pass (never blind-spawns interactive agents).")
			fmt.Println()
		}
		if reg != nil {
			var stalePlists []string
			for id := range reg.Agents {
				if missing, perr := router.WakePlistMissingKeys(id); perr == nil && len(missing) > 0 {
					stalePlists = append(stalePlists, fmt.Sprintf("%s (missing %s)", id, strings.Join(missing, ", ")))
				}
			}
			if len(stalePlists) > 0 {
				sort.Strings(stalePlists)
				issues++
				fmt.Printf("⚠ %d wake LaunchAgent plist(s) predate the current template — their loops can sit WATCH-ONLY:\n", len(stalePlists))
				for _, s := range stalePlists {
					fmt.Printf("    %s\n", s)
				}
				fmt.Println("    → report only: regenerating restarts a live lane, so do it per lane (`sirsi router wake-install <agent> --force`), never fabric-wide.")
				fmt.Println()
			}
		}
		if len(ns.StaleThreads) > 0 {
			issues++
			fmt.Printf("⚠ %d stale thread record(s) — heartbeat aged out (OS-dead ones are reapable).\n", len(ns.StaleThreads))
			fmt.Println("    → park them reversibly with `sirsi thread quarantine --stale --dry-run`, then without --dry-run.")
			fmt.Println()
		}
		if len(ns.QuarantinedThreads) > 0 {
			// Informational: parked records are not an issue and not counted above.
			fmt.Printf("🔒 %d quarantined thread record(s) — parked, excluded from live/stale; a heartbeat releases one (`sirsi thread list --quarantined`).\n\n", len(ns.QuarantinedThreads))
		}

		// LEDGER ROT — the thread checks above cover only one of A36's three
		// work sources. A lane whose watcher is armed and whose inbox is empty
		// still reads healthy while its task ledger rots, so the doctor checks
		// the ledger too. Report-only by design: --fix never rewrites a status,
		// because a body that says DONE is a signal, not a verdict.
		issues += checkLedgerRot()

		// Read-only (ADR-065 NC3/NC4): silent unless a lane opted into the informer.
		if fs := router.InformerFindings(reg); len(fs) > 0 {
			issues++
			fmt.Printf("⚠ %d informer finding(s):\n", len(fs))
			for _, f := range fs {
				fmt.Printf("    %s\n", f)
			}
			fmt.Println("    → report-only: start `sirsi router informer` deliberately, or clear delivery.informer on the lane; the doctor never starts or kills it.")
			fmt.Println()
		}

		if w := fleetCheckWarning(repoRoot); w != "" {
			issues++
			fmt.Printf("warning: this host's fleet-check:\n%s\n\n", w)
		}
		reportNameGrammar(reg)

		// Compare the actual runtime source (origin pin when active), not the
		// shared checkout's unexecuted edits. Report-only: never overwrite either.
		//
		// Wake-mechanism drift is plist-gated (A35 scope-the-check):
		//   upstream=launchagent, live=none, plist ABSENT → live is honest;
		//     main is aspirational. NOT actionable drift.
		//   upstream=launchagent, live=none, plist PRESENT → real drift; reconcile.
		//   live=launchagent, plist ABSENT → broken claim; the wake attempt will fail.
		if drift := router.CheckRegistryDrift(repoRoot); !drift.Checked {
			// IO7a: unknown is NOT clean, and must not be rendered as clean.
			issues++
			fmt.Printf("⚠ registry drift UNKNOWN — could not compare the live registry against origin/main: %s\n", drift.Unknown)
			fmt.Println("    → `git fetch origin main` and re-run; an unchecked registry is not a clean one.")
			fmt.Println()
		} else {
			wakeReal, wakeAspirational, wakeBroken, otherChanged := partitionWakeDrift(drift.ChangedFields)
			lostReal, lostAspirational := partitionLostWake(drift.LostFields)

			hasDrift := len(drift.MissingAgents) > 0 || len(lostReal) > 0 || len(wakeReal) > 0 || len(otherChanged) > 0
			if hasDrift {
				issues++
				fmt.Printf("⚠ registry DRIFT — %s is the live registry and it is missing what origin/main has:\n", drift.SourcePath)
				for _, a := range drift.MissingAgents {
					fmt.Printf("    agent %s: merged but ABSENT live — the router cannot address it\n", a)
				}
				for _, f := range lostReal {
					fmt.Printf("    %s: lost %s (origin/main has %q)\n", f.AgentID, f.Path, f.Upstream)
				}
				for _, c := range append(wakeReal, otherChanged...) {
					fmt.Printf("    %s: %s differs — live %q, origin/main %q\n", c.AgentID, c.Path, c.Live, c.Upstream)
				}
				if drift.Pinned {
					fmt.Println("    → refresh the origin-pinned runtime registry with `sirsi router registry sync`; do not hand-copy the file.")
				} else {
					fmt.Println("    → a merged registry change is NOT a deployed one. Reconcile the branch or pin with `sirsi router registry sync`; do not hand-copy the file.")
				}
				fmt.Println()
			}
			if len(wakeBroken) > 0 {
				issues++
				fmt.Printf("⚠ %d agent(s) claim wake=launchagent but the plist is absent — this wake attempt will fail:\n", len(wakeBroken))
				for _, c := range wakeBroken {
					fmt.Printf("    %s: live %q — ~/Library/LaunchAgents/ai.sirsi.router.wake.%s.plist not found\n", c.AgentID, c.Live, c.AgentID)
				}
				fmt.Println("    → run `sirsi router wake-install <agent>` or set wake.mechanism to none.")
				fmt.Println()
			}
			if len(wakeAspirational) > 0 || len(lostAspirational) > 0 {
				// origin/main claims launchagent but the plist is not installed;
				// the live registry accurately says none. Not actionable drift —
				// main is aspirational. Informational only (not counted as an issue).
				seen := map[string]bool{}
				for _, c := range wakeAspirational {
					seen[c.AgentID] = true
				}
				for _, f := range lostAspirational {
					seen[f.AgentID] = true
				}
				ids := make([]string, 0, len(seen))
				for id := range seen {
					ids = append(ids, id)
				}
				sort.Strings(ids)
				fmt.Printf("ℹ %d agent(s): origin/main claims launchagent wake but no plist is installed — live registry is accurate (main is aspirational):\n", len(ids))
				for _, id := range ids {
					fmt.Printf("    %s\n", id)
				}
				fmt.Println("    → install the plist (`sirsi router wake-install <agent>`) or update origin/main to reflect none.")
				fmt.Println()
			}
			if !hasDrift && len(wakeBroken) == 0 && len(drift.AheadAgents) > 0 {
				// Not an issue: unpushed registrations are normal. Visible anyway,
				// because "live-only" is exactly what someone needs to know when an
				// agent works here and nowhere else.
				fmt.Printf("ℹ registry is ahead of origin/main (not drift): %s\n\n", strings.Join(drift.AheadAgents, ", "))
			}
		}

		if issues == 0 {
			fmt.Println("✅ Router healthy — every live thread armed, no stranded inboxes, no stale records.")
			return nil
		}

		if !routerDoctorFix {
			fmt.Printf("Found %d issue group(s). Re-run `sirsi router doctor --fix` to reap OS-dead records (safe, non-destructive); stranded/unarmed agents need an operator to bring them up.\n", issues)
			return nil
		}

		reaped, rerr := router.ReapDeadThreads(repoRoot)
		if rerr != nil {
			return fmt.Errorf("reap dead threads: %w", rerr)
		}
		fmt.Printf("✔ Reaped %d OS-dead thread record(s) (ADR-022 OS-truth — live/suspended/terminal untouched).\n", len(reaped))

		// Wake-or-declare-unavailable pass (PR#2). Runs from the DOCTOR tick, never
		// from `router send`. Wakes agents with a ready, explicit, non-blind-spawn
		// adapter; records wake-unavailable on every other stranded item so nothing
		// is silently stranded. Interactive claude-* are never blind-spawned.
		wp, werr := router.WakePass(routerRoot, time.Now().UTC())
		if werr != nil {
			return fmt.Errorf("wake pass: %w", werr)
		}
		// These are ITEM counts, and the label must say so: "62 already-armed"
		// read as 62 armed AGENTS, overstating fleet health — "armed" here means
		// only that the item's recipient had a heartbeat-fresh watcher when the
		// pass ran (claude-home, router item 20260730-052314).
		fmt.Printf("✔ Wake pass: %d item(s) wake-attempted · %d item(s) on heartbeat-armed agents · %d item(s) wake-unavailable (recorded on the items).\n",
			len(wp.Attempted), len(wp.Armed), len(wp.Unavailable))
		for _, u := range wp.Unavailable {
			fmt.Printf("    ✗ %s → %s: %s\n", u.ItemID, u.AgentID, u.Detail)
		}
		fmt.Println("  Interactive agents are never blind-spawned — re-arm their /loop or route via the claude-home conduit.")
		return nil
	},
}
