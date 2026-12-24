package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/dispatch"
	"github.com/SirsiMaster/sirsi-pantheon/internal/ledger"
	"github.com/SirsiMaster/sirsi-pantheon/internal/router"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
	"github.com/SirsiMaster/sirsi-pantheon/internal/work"
	"github.com/spf13/cobra"
)

var (
	ledgerJSON                                                                                       bool
	ledgerStaleAfter                                                                                 time.Duration
	taskAddSubject, taskAddStatus, taskAddPhase, taskAddResponsible, taskAddBlockedBy                string
	taskUpdateSubject, taskUpdateStatus, taskUpdatePhase, taskUpdateResponsible, taskUpdateBlockedBy string
	taskUpdateCharter, taskUpdateOutline, taskUpdateTimeline, taskUpdateTestState, taskUpdateStage   string
	taskUpdateLinks                                                                                  []string
	taskUpdateAddTokens, taskUpdateAddSeconds                                                        int64
	taskLeaseWorker, taskLeaseThread, taskLeaseToken, taskLeaseResult, taskLeaseReason               string
	taskLeaseTTL                                                                                     time.Duration
	taskReclaimDryRun                                                                                bool
	taskRecheckOlderThan                                                                             time.Duration
)

var routerLedgerCmd = &cobra.Command{
	Use:   "ledger [agent]",
	Short: "Show open work, age, staleness, dependencies, and task registry",
	Args:  cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		scope := ""
		if len(args) == 1 {
			scope = args[0]
		}
		repoRoot, err := router.FindRepoRoot()
		if err != nil {
			return err
		}
		s, err := ledger.Build(repoRoot, scope, time.Now().UTC(), ledgerStaleAfter)
		if err != nil {
			return err
		}
		if ledgerJSON {
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			return enc.Encode(s)
		}
		renderLedger(s)
		return nil
	},
}

func renderLedger(s ledger.Snapshot) {
	if len(s.Agents) == 0 {
		fmt.Println("  Ledger clear — no open items or registered tasks.")
		return
	}
	for _, a := range s.Agents {
		stale := ""
		if a.Stale {
			stale = " STALE"
		}
		fmt.Printf("\n%s — items: %d open · oldest %s · blocked %d · unblocked/unpicked %d — tasks: %d open · %d blocked%s\n",
			a.AgentID, len(a.Items), ledger.FormatAge(a.OldestAgeSeconds), a.BlockedCount, a.UnblockedUnpicked,
			a.OpenTasks, a.BlockedTasks, stale)
		for _, it := range a.Items {
			flags := make([]string, 0, 3)
			if it.Stale {
				flags = append(flags, "stale")
			}
			if it.Picked {
				flags = append(flags, "picked")
			}
			if it.Blocked {
				flags = append(flags, "blocked by "+strings.Join(it.DependencyChain, " → "))
			}
			suffix := ""
			if len(flags) > 0 {
				suffix = " [" + strings.Join(flags, ", ") + "]"
			}
			kind := it.Type
			if kind == "" {
				kind = "item"
			}
			fmt.Printf("  • %s  age=%s  from=%s  type=%s%s\n    %s\n", it.ID, ledger.FormatAge(it.AgeSeconds), it.From, kind, suffix, it.Title)
		}
		if len(a.Tasks) > 0 {
			fmt.Println("  TASK REGISTRY")
			for _, t := range a.Tasks {
				meta := ""
				if t.Phase != "" {
					meta += " phase=" + t.Phase
				}
				if t.BlockedBy != "" {
					meta += " blocked_by=" + t.BlockedBy
				}
				fmt.Printf("    • %s  %s  responsible=%s%s  %s\n", t.TaskID, t.Status, t.ResponsibleParty, meta, t.Subject)
			}
		}
	}
}

var routerTaskCmd = &cobra.Command{Use: "task", Short: "Manage the durable per-agent task registry"}

var taskClaimHelp = fmt.Sprintf(`Claim a task with a fenced lease.

Each claim or renewal can last at most %s (default 10m). For longer work,
run sirsi router task renew with the same agent and task ID, passing the lease
token with --lease. Renew with time to spare before expiry; remote renewal
also requires the authorized lease-owning session. An expired lease may be
reclaimed if the task remains eligible; a stale token cannot complete it.`, routerstore.MaxLeaseTTL)

var routerTaskClaimCmd = &cobra.Command{
	Use: "claim <agent>", Args: cobra.ExactArgs(1), Short: "Atomically lease the next actionable task",
	Long: taskClaimHelp,
	RunE: func(cmd *cobra.Command, args []string) error {
		if strings.TrimSpace(taskLeaseWorker) == "" || strings.TrimSpace(taskLeaseThread) == "" {
			return fmt.Errorf("--worker and --thread are required")
		}
		f, err := openTaskFacade()
		if err != nil {
			return err
		}
		defer f.Close()
		lease, err := f.Store().ClaimNextTask(args[0], taskLeaseWorker, taskLeaseThread, taskLeaseTTL)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(lease)
	},
}

var routerTaskClaimIDCmd = &cobra.Command{
	Use: "claim-id <agent> <task-id>", Args: cobra.ExactArgs(2), Short: "Atomically lease one exact actionable task",
	Long: taskClaimHelp,
	RunE: func(cmd *cobra.Command, args []string) error {
		if strings.TrimSpace(taskLeaseWorker) == "" || strings.TrimSpace(taskLeaseThread) == "" {
			return fmt.Errorf("--worker and --thread are required")
		}
		f, err := openTaskFacade()
		if err != nil {
			return err
		}
		defer f.Close()
		lease, err := f.Store().ClaimTask(args[0], args[1], taskLeaseWorker, taskLeaseThread, taskLeaseTTL)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(lease)
	},
}

var routerTaskRenewCmd = &cobra.Command{
	Use: "renew <agent> <task-id>", Args: cobra.ExactArgs(2), Short: "Renew a fenced task lease",
	RunE: func(cmd *cobra.Command, args []string) error {
		f, err := openTaskFacade()
		if err != nil {
			return err
		}
		defer f.Close()
		if err := f.Store().RenewTaskLease(args[0], args[1], taskLeaseToken, taskLeaseTTL); err != nil {
			return err
		}
		renewInboxNotice(cmd.OutOrStdout(), args[0], f.Inbox)
		return nil
	},
}

// renewInboxNotice tells a waiting worker that its inbox has open items: renew
// is the one call it keeps making. Best effort, after the renew has succeeded:
// an empty or unreadable inbox prints nothing.
func renewInboxNotice(w io.Writer, agent string, inbox func(string) ([]work.Item, error)) {
	items, err := inbox(agent)
	if err != nil || len(items) == 0 {
		return
	}
	n := slices.MaxFunc(items, func(a, b work.Item) int { return strings.Compare(a.Opened, b.Opened) })
	if JsonOutput {
		_ = json.NewEncoder(w).Encode(map[string]any{"inbox": map[string]any{
			"open": len(items), "newest": map[string]string{"id": n.ID, "from": n.From, "title": n.Title},
		}})
		return
	}
	fmt.Fprintf(w, "Inbox: %d open. Newest: %s from %s: %s. Read it now: sirsi router pull %s\n",
		len(items), n.ID, n.From, strings.Join(strings.Fields(n.Title), " "), agent)
}

var routerTaskCompleteCmd = &cobra.Command{
	Use: "complete <agent> <task-id>", Args: cobra.ExactArgs(2), Short: "Complete a fenced task with evidence",
	RunE: func(cmd *cobra.Command, args []string) error {
		f, err := openTaskFacade()
		if err != nil {
			return err
		}
		defer f.Close()
		receipt, err := resolveReceipt(taskLeaseResult)
		if err != nil {
			return err
		}
		return f.Store().CompleteTaskLease(args[0], args[1], taskLeaseToken, receipt)
	},
}

var taskWithdrawSupersededBy string

var routerTaskWithdrawCmd = &cobra.Command{
	Use:   "withdraw <agent> <task-id>",
	Args:  cobra.ExactArgs(2),
	Short: "Retire your own task in favor of the task that carries its work (never counts as done)",
	RunE: func(cmd *cobra.Command, args []string) error {
		f, err := openTaskFacade()
		if err != nil {
			return err
		}
		defer f.Close()
		// The router service replaces this actor with the authenticated session.
		if cmd.Flags().Changed("lease") {
			return f.Store().WithdrawTaskLease(args[0], args[1], taskLeaseToken, taskWithdrawSupersededBy, args[0]+"@local", taskLeaseReason)
		}
		return f.Store().WithdrawTask(args[0], args[1], taskWithdrawSupersededBy, args[0]+"@local", taskLeaseReason)
	},
}

var routerTaskCancelCmd = &cobra.Command{
	Use:   "cancel <agent> <task-id> --reason <text>",
	Args:  cobra.ExactArgs(2),
	Short: "End your own task that will not be done, with no successor (terminal canceled; never counts as done)",
	RunE: func(cmd *cobra.Command, args []string) error {
		if strings.TrimSpace(taskLeaseReason) == "" {
			return fmt.Errorf("--reason is required")
		}
		f, err := openTaskFacade()
		if err != nil {
			return err
		}
		defer f.Close()
		// The router service replaces this actor with the authenticated session.
		if cmd.Flags().Changed("lease") {
			return f.Store().LaneCancelTaskLease(args[0], args[1], taskLeaseToken, args[0]+"@local", taskLeaseReason)
		}
		return f.Store().LaneCancelTask(args[0], args[1], args[0]+"@local", taskLeaseReason)
	},
}

// resolveReceipt is a convenience only: "maat:<run-dir>" naming a local
// ~/.sirsi/evidence/maat-runs/<run-dir> becomes "maat:<its reservation id>".
// Proof never comes from this file — the router checks the reservation in its
// own Ma'at ledger. Everything else passes through unchanged.
func resolveReceipt(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	runDir, ok := strings.CutPrefix(raw, "maat:")
	if !ok || runDir == "" || strings.ContainsAny(runDir, `/\`) || runDir == "." || runDir == ".." {
		return raw, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return raw, nil
	}
	b, err := os.ReadFile(filepath.Join(home, ".sirsi", "evidence", "maat-runs", runDir, "terminal.json"))
	if err != nil {
		return raw, nil // not a run dir: treat it as a reservation id
	}
	var term struct {
		Admission string `json:"admission"`
	}
	if json.Unmarshal(b, &term) != nil || term.Admission == "" {
		return "", fmt.Errorf("maat receipt: run %s recorded no reservation", runDir)
	}
	return "maat:" + term.Admission, nil
}

// receiptRecheckAge is how stale a verification must be before the supervisor re-checks it.
const receiptRecheckAge = 24 * time.Hour

var routerTaskRecheckReceiptsCmd = &cobra.Command{
	Use:   "recheck-receipts",
	Args:  cobra.NoArgs,
	Short: "Re-verify done tasks' PR/CI/tag/router receipts; reopen any now proven false",
	RunE: func(cmd *cobra.Command, args []string) error {
		f, err := openTaskFacade()
		if err != nil {
			return err
		}
		defer f.Close()
		found, err := f.Store().RecheckTaskReceipts(taskRecheckOlderThan)
		if err != nil {
			return err
		}
		if ledgerJSON {
			return json.NewEncoder(os.Stdout).Encode(found)
		}
		for _, r := range found {
			if r.TaskID == "" && r.Remaining > 0 { // trailing summary: the service's time budget stopped this call early
				fmt.Printf("%s; run again to continue\n", r.Error)
				continue
			}
			state := "still valid"
			switch {
			case r.Reopened:
				state = "REOPENED: " + r.Error
			case r.Error != "":
				state = "unverifiable (left done): " + r.Error
			}
			fmt.Printf("%s/%s  %s  %s\n", r.Agent, r.TaskID, r.Receipt, state)
		}
		return nil
	},
}

var routerTaskReleaseCmd = &cobra.Command{
	Use: "release <agent> <task-id>", Args: cobra.ExactArgs(2), Short: "Release a fenced task after a recoverable failure",
	RunE: func(cmd *cobra.Command, args []string) error {
		f, err := openTaskFacade()
		if err != nil {
			return err
		}
		defer f.Close()
		return routerstore.SettleTaskAttempt(f.Store(), args[0], args[1], taskLeaseToken, routerstore.TaskAttemptOutcome{Disposition: taskReleaseDisposition, EvidenceRef: taskReleaseEvidence, Dependency: taskReleaseDependency, FailureReason: taskLeaseReason})
	},
}

var routerTaskReclaimExpiredCmd = &cobra.Command{
	Use: "reclaim-expired", Args: cobra.NoArgs, Short: "Clear expired lease ownership fabric-wide so orphaned tasks become claimable again",
	Long: `The per-agent reclaim ClaimTask already applies (clearing an expired lease
before selecting the next task) only fires as a side effect of THAT agent
calling claim again. A queue nobody is actively driving — a session that
claimed a task and never returned — never gets that chance, so the task
sits lease-held and unclaimable indefinitely even though its lease expired
hours or days ago.

reclaim-expired runs the same reconciliation across every agent's queue.
Non-destructive: it only clears lease ownership (lease_token, lease_expires,
claimed_by, thread_id). Status is left untouched, except the same
attempts-exhausted case ClaimTask already applies (flip to blocked rather
than reclaimed forever). --dry-run reports what would change without
writing.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		f, err := openTaskFacade()
		if err != nil {
			return err
		}
		defer f.Close()
		found, err := f.Store().ReclaimExpiredTaskLeases(taskReclaimDryRun)
		if err != nil {
			return err
		}
		if ledgerJSON {
			return json.NewEncoder(os.Stdout).Encode(found)
		}
		if len(found) == 0 {
			fmt.Println("No expired task leases found.")
			return nil
		}
		verb := "Reclaimed"
		if taskReclaimDryRun {
			verb = "Would reclaim"
		}
		for _, r := range found {
			state := "in-progress"
			if r.Blocked {
				state = "blocked (attempts exhausted)"
			}
			fmt.Printf("%s: %s/%s (attempts=%d) -> %s\n", verb, r.Agent, r.TaskID, r.AttemptsUsed, state)
		}
		return nil
	},
}

var routerTaskResetAttemptsCmd = &cobra.Command{
	Use: "reset-attempts <agent> <task-id>", Args: cobra.ExactArgs(2),
	Short: "Zero a task's retry-attempt count after fixing what exhausted it",
	Long: `A task at the retry ceiling (attempts>=3) is otherwise recoverable only by a
hand UPDATE against router.db — the same operator-path gap breaker-no-operator-path
found for tripped circuit breakers, fixed the same way here. Mirrors
'sirsi router breaker-reset': a deliberate operator action, taken after the cause
is fixed, never automatic.

Clears attempts and any stale lease remnants so the row returns to claimable.
If exhaustion itself left the row 'blocked' (no dependency, just attempts>=3),
this also restores it to 'pending' — that flip was exhaustion's side effect,
so undoing exhaustion undoes it too. A row genuinely blocked on a dependency
(blocked-by set) is left blocked; this verb only undoes what exhaustion did.

  sirsi router task reset-attempts codex-home some-task-id`,
	RunE: func(cmd *cobra.Command, args []string) error {
		f, err := openTaskFacade()
		if err != nil {
			return err
		}
		defer f.Close()
		if err := f.Store().ResetTaskAttempts(args[0], args[1]); err != nil {
			return fmt.Errorf("reset-attempts %s/%s: %w", args[0], args[1], err)
		}
		fmt.Printf("  Reset attempts for %s/%s — task is claimable again\n", args[0], args[1])
		return nil
	},
}

var routerTaskWhyCmd = newTaskWhyCommand(openTaskFacade)

// Per-command read resolver/flag state lets tests exercise the actual command
// without a live service or mutable package-wide caller/session injection.
func newTaskWhyCommand(open func() (*dispatch.Facade, error)) *cobra.Command {
	var jsonOutput bool
	cmd := &cobra.Command{
		Use: "why <agent> <task-id>", Args: cobra.ExactArgs(2),
		Short: "Read-only task-row diagnosis; caller/session eligibility is not evaluated",
		Long: `Reports the fields the task list omits — claimed_by, thread, lease expiry, attempts
against the ceiling, failure reason, and the blocked_by dependency's own state —
and names task-row conditions only. It does not evaluate whether a particular
caller/session may claim. Claimable/dispatchable are row predicates, not permission
or a guarantee of a successful claim. Existing service authorization still applies.
Never changes anything and never prints the lease token. Older services without
scope metadata are reported as unknown-scope, not caller-aware.

  sirsi router task why codex-finalwishes FW-RELEASE-ACCEPTANCE-WIRING-20261002`,
		RunE: func(cmd *cobra.Command, args []string) error {
			f, err := open()
			if err != nil {
				return err
			}
			defer f.Close()
			e, err := f.Store().TaskEligibility(args[0], args[1])
			if err != nil {
				return err
			}
			if jsonOutput {
				enc := json.NewEncoder(cmd.OutOrStdout())
				enc.SetIndent("", "  ")
				return enc.Encode(e)
			}
			return renderTaskEligibility(cmd.OutOrStdout(), e)
		},
	}
	cmd.Flags().BoolVar(&jsonOutput, "json", false, "Emit JSON")
	return cmd
}

func renderTaskEligibility(out io.Writer, e routerstore.TaskEligibility) error {
	scope := "unknown-scope"
	if e.Scope == routerstore.TaskEligibilityScopeRow && e.CallerEvaluation == routerstore.TaskEligibilityCallerNotEvaluated {
		scope = "task-row"
		if _, err := fmt.Fprintln(out, "Scope: task-row only; caller/session eligibility is NOT EVALUATED. Row flags are not claim authorization."); err != nil {
			return err
		}
	} else {
		if _, err := fmt.Fprintf(out, "WARNING: diagnostic scope is unknown or unsupported (scope=%q, caller_evaluation=%q); caller/session eligibility is NOT CONFIRMED. Reported flags and reasons are not claim authorization.\n", e.Scope, e.CallerEvaluation); err != nil {
			return err
		}
	}
	verdict := "NOT claimable"
	if e.Claimable {
		verdict = "claimable"
	}
	if _, err := fmt.Fprintf(out, "%s/%s — %s %s (status %s, attempts %d/%d)\n", e.Agent, e.TaskID, scope, verdict, e.Status, e.Attempts, e.MaxAttempts); err != nil {
		return err
	}
	for _, reason := range e.Reasons {
		if _, err := fmt.Fprintf(out, "  • %s\n", reason); err != nil {
			return err
		}
	}
	if e.Claimable {
		_, err := fmt.Fprintln(out, "  Claiming also needs this process's session bound to the same agent and --thread (SIRSI_AGENT_ID / SIRSI_THREAD_ID or a registered session marker); a refusal names which one differs.")
		return err
	}
	return nil
}

var routerTaskAddCmd = &cobra.Command{
	Use: "add <agent> <task-id>", Args: cobra.ExactArgs(2), Short: "Add a task",
	RunE: func(cmd *cobra.Command, args []string) error {
		if strings.TrimSpace(taskAddSubject) == "" {
			return fmt.Errorf("--subject is required")
		}
		if taskAddStatus == "in-progress" || taskAddStatus == "done" {
			return fmt.Errorf("new executable tasks must start pending or blocked; use task claim and task complete for fenced execution")
		}
		f, err := openTaskFacade()
		if err != nil {
			return err
		}
		defer f.Close()
		err = f.AddTask(routerstore.Task{Agent: args[0], TaskID: args[1], Subject: taskAddSubject, Status: taskAddStatus, Phase: taskAddPhase, ResponsibleParty: taskAddResponsible, BlockedBy: taskAddBlockedBy})
		if err == nil {
			fmt.Printf("  Added task %s/%s\n", args[0], args[1])
		}
		return err
	},
}

var routerTaskUpdateCmd = &cobra.Command{
	Use: "update <agent> <task-id>", Args: cobra.ExactArgs(2), Short: "Update a task",
	RunE: func(cmd *cobra.Command, args []string) error {
		f, err := openTaskFacade()
		if err != nil {
			return err
		}
		defer f.Close()
		u := routerstore.TaskUpdate{Subject: taskUpdateSubject, Status: taskUpdateStatus, Phase: taskUpdatePhase, ResponsibleParty: taskUpdateResponsible}
		u.BlockedBySet = cmd.Flags().Changed("blocked-by")
		u.BlockedBy = taskUpdateBlockedBy
		u.CharterSet = cmd.Flags().Changed("charter")
		u.Charter = taskUpdateCharter
		u.OutlineSet = cmd.Flags().Changed("outline")
		if u.OutlineSet {
			u.Outline, err = readTaskFile(taskUpdateOutline)
			if err != nil {
				return err
			}
		}
		u.TimelineSet = cmd.Flags().Changed("timeline")
		if u.TimelineSet {
			body, readErr := readTaskFile(taskUpdateTimeline)
			if readErr != nil {
				return readErr
			}
			if err = json.Unmarshal([]byte(body), &u.Timeline); err != nil {
				return fmt.Errorf("--timeline: %w", err)
			}
		}
		for _, raw := range taskUpdateLinks {
			parts := strings.SplitN(raw, ":", 3)
			if len(parts) != 3 {
				return fmt.Errorf("--link must be kind:label:url")
			}
			u.Links = append(u.Links, routerstore.TaskLink{Kind: parts[0], Label: parts[1], URL: parts[2]})
		}
		u.TestState, u.Stage = taskUpdateTestState, taskUpdateStage
		u.AddTokens, u.AddSeconds = taskUpdateAddTokens, taskUpdateAddSeconds
		t, err := f.UpdateTask(args[0], args[1], u)
		if err == nil {
			fmt.Printf("  Updated task %s/%s → %s\n", t.Agent, t.TaskID, t.Status)
			if u.BlockedBySet && strings.TrimSpace(u.BlockedBy) == "" && u.Status == "" && t.Status == "pending" {
				fmt.Println("  (blocked_by cleared: a row that was blocked is now pending; pass --status to choose otherwise)")
			}
		}
		return err
	},
}

func readTaskFile(value string) (string, error) {
	if !strings.HasPrefix(value, "@") || len(value) == 1 {
		return "", fmt.Errorf("value must use @file syntax")
	}
	body, err := readBodyFile(strings.TrimPrefix(value, "@"))
	if err != nil {
		return "", err
	}
	return string(body), nil
}

var taskListOpen, taskListClaimable bool

// claimableTextCap is the most rows --claimable prints as text; --json is complete.
const claimableTextCap = 50

// filterTasks applies --open (non-terminal rows) or, with claimable, the rows the
// lane itself could lease now (TaskEligibility.Dispatchable) computed from the
// listed rows plus one dispatchable count: see routerstore.DispatchableTasks.
// tasks must be the full list. eligible is only a rare per-row fallback.
func filterTasks(tasks []routerstore.Task, claimable bool, agent string, count func() (int, error), eligible func(id string) (bool, error)) ([]routerstore.Task, error) {
	if claimable {
		return routerstore.DispatchableTasks(tasks, agent, count, eligible)
	}
	out := []routerstore.Task{}
	for _, t := range tasks {
		if !routerstore.IsTerminalTaskStatus(t.Status) {
			out = append(out, t)
		}
	}
	return out, nil
}

// writeTaskLines is the short form used when a filter is active: id, status,
// blocked_by (or "claimable" under --claimable, "-" if none), subject cut to 120.
func writeTaskLines(out io.Writer, tasks []routerstore.Task, claimable bool) {
	more := 0
	if claimable && len(tasks) > claimableTextCap {
		more, tasks = len(tasks)-claimableTextCap, tasks[:claimableTextCap]
	}
	defer func() {
		if more > 0 {
			fmt.Fprintf(out, "… %d more claimable rows not shown; --json lists all\n", more)
		}
	}()
	for _, t := range tasks {
		third := t.BlockedBy
		if claimable {
			third = "claimable"
		} else if third == "" {
			third = "-"
		}
		subj := []rune(strings.Join(strings.Fields(t.Subject), " "))
		if len(subj) > 120 {
			subj = append(subj[:119], '…')
		}
		fmt.Fprintf(out, "%s\t%s\t%s\t%s\n", t.TaskID, t.Status, third, string(subj))
	}
}

var routerTaskListCmd = &cobra.Command{
	Use: "list [agent]", Args: cobra.MaximumNArgs(1), Short: "List tasks",
	Long: `List tasks. Without flags every row is printed (unchanged).

  --open       only non-terminal rows (not done/canceled/withdrawn)
  --claimable  only rows the lane itself could lease now (needs <agent>)

With either flag each task is one line: id, status, blocked_by ("-" if none;
"claimable" under --claimable), subject cut to 120 characters. As text,
--claimable prints at most 50 rows, then one line saying how many more there
are; --json always lists all of them.

For one task's full record, use: sirsi router task show <agent> <task-id>`,
	RunE: func(cmd *cobra.Command, args []string) error {
		defer warnUndelivered(cmd)
		agent := ""
		if len(args) == 1 {
			agent = args[0]
		}
		if taskListClaimable && agent == "" {
			return fmt.Errorf("--claimable needs an <agent>")
		}
		f, err := openTaskFacade()
		if err != nil {
			return err
		}
		defer f.Close()
		tasks, err := f.Store().ListTasks(agent)
		if err != nil {
			return err
		}
		filtered := taskListOpen || taskListClaimable
		if filtered {
			tasks, err = filterTasks(tasks, taskListClaimable, agent, func() (int, error) {
				st, rerr := f.Store().RunnableFor(agent)
				return st.DispatchableLedgerTasks, rerr
			}, func(id string) (bool, error) {
				e, eerr := f.Store().TaskEligibility(agent, id)
				return e.Dispatchable, eerr
			})
			if err != nil {
				return err
			}
		}
		if ledgerJSON {
			return json.NewEncoder(os.Stdout).Encode(tasks)
		}
		if filtered {
			writeTaskLines(os.Stdout, tasks, taskListClaimable)
			return nil
		}
		for _, t := range tasks {
			fmt.Printf("%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", t.Agent, t.TaskID, t.Subject, t.Status, t.Phase, t.ResponsibleParty, t.BlockedBy, t.Created, t.Updated)
		}
		return nil
	},
}

// newTaskShowCommand prints one row of the same read `task list <agent>` makes,
// so it reveals nothing list does not.
func newTaskShowCommand() *cobra.Command {
	var jsonOutput bool
	cmd := &cobra.Command{
		Use: "show <agent> <task-id>", Args: cobra.ExactArgs(2), Short: "Print one task's full record (read-only)",
		RunE: func(cmd *cobra.Command, args []string) error {
			f, err := openTaskFacade()
			if err != nil {
				return err
			}
			defer f.Close()
			tasks, err := f.Store().ListTasks(args[0])
			if err != nil {
				return err
			}
			i := slices.IndexFunc(tasks, func(t routerstore.Task) bool { return t.TaskID == args[1] })
			if i < 0 {
				return fmt.Errorf("no task %q on the task list of %q", args[1], args[0])
			}
			if jsonOutput {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(tasks[i])
			}
			writeTaskRecord(cmd.OutOrStdout(), tasks[i])
			return nil
		},
	}
	cmd.Flags().BoolVar(&jsonOutput, "json", false, "Emit JSON")
	return cmd
}

func writeTaskRecord(out io.Writer, t routerstore.Task) {
	fmt.Fprintf(out, "id: %s\nagent: %s\nstatus: %s\nphase: %s\nresponsible_party: %s\nblocked_by: %s\nupdated: %s\n",
		t.TaskID, t.Agent, t.Status, orDash(t.Phase), orDash(t.ResponsibleParty), orDash(t.BlockedBy), orDash(t.Updated))
	for _, l := range t.Links {
		fmt.Fprintf(out, "link: %s %s %s\n", l.Kind, l.URL, l.Label)
	}
	fmt.Fprintf(out, "subject: %s\n", t.Subject)
	if t.Charter != nil && *t.Charter != "" {
		fmt.Fprintf(out, "charter: %s\n", *t.Charter)
	}
	if t.Outline != nil && *t.Outline != "" {
		fmt.Fprintf(out, "outline: %s\n", *t.Outline)
	}
}

var routerDependCmd = &cobra.Command{
	Use: "depend <item-id> <blocked-by-item-id|->", Args: cobra.ExactArgs(2),
	Short: "Set or clear an item's dependency edge",
	RunE: func(cmd *cobra.Command, args []string) error {
		dep := args[1]
		if dep == "-" {
			dep = ""
		}
		f, err := openTaskFacade()
		if err != nil {
			return err
		}
		defer f.Close()
		if err := f.SetBlockedBy(args[0], dep); err != nil {
			return err
		}
		fmt.Printf("  Updated dependency for %s\n", args[0])
		return nil
	},
}

func openTaskFacade() (*dispatch.Facade, error) {
	repoRoot, err := router.FindRepoRoot()
	if err != nil {
		return nil, err
	}
	return dispatch.Open(repoRoot)
}

func init() {
	routerLedgerCmd.Flags().BoolVar(&ledgerJSON, "json", false, "Emit JSON")
	routerLedgerCmd.Flags().DurationVar(&ledgerStaleAfter, "stale-after", ledger.DefaultStaleAfter, "Heartbeat age that marks open work stale")
	routerTaskAddCmd.Flags().StringVar(&taskAddSubject, "subject", "", "Task subject (required)")
	routerTaskAddCmd.Flags().StringVar(&taskAddStatus, "status", "pending", "pending|in-progress|blocked|done")
	routerTaskAddCmd.Flags().StringVar(&taskAddPhase, "phase", "", "Plain-English phase group for Ledger Board (e.g. Infrastructure)")
	routerTaskAddCmd.Flags().StringVar(&taskAddResponsible, "responsible-party", "self", "self|codex|owner|agent id")
	routerTaskAddCmd.Flags().StringVar(&taskAddBlockedBy, "blocked-by", "", "Same-agent task id this waits on, or a short reason for an external block; either way the task is not runnable until cleared (--blocked-by \"\" needs no lease)")
	routerTaskUpdateCmd.Flags().StringVar(&taskUpdateSubject, "subject", "", "Replacement subject")
	routerTaskUpdateCmd.Flags().StringVar(&taskUpdateStatus, "status", "", "pending|in-progress|blocked|done")
	routerTaskUpdateCmd.Flags().StringVar(&taskUpdatePhase, "phase", "", "Plain-English phase group for Ledger Board")
	routerTaskUpdateCmd.Flags().StringVar(&taskUpdateResponsible, "responsible-party", "", "self|codex|owner|agent id")
	routerTaskUpdateCmd.Flags().StringVar(&taskUpdateBlockedBy, "blocked-by", "", "Same-agent task id this waits on, or a short reason for an external block; either way the task is not runnable until cleared. Empty clears it and needs no lease; when the row's status is blocked and no --status is given, it also moves the row to pending (an explicit --status wins; a row at its attempt limit stays unclaimable until reset)")
	routerTaskUpdateCmd.Flags().StringVar(&taskUpdateCharter, "charter", "", "Task charter")
	routerTaskUpdateCmd.Flags().StringVar(&taskUpdateOutline, "outline", "", "Formal outline as @file")
	routerTaskUpdateCmd.Flags().StringVar(&taskUpdateTimeline, "timeline", "", "Timeline JSON array as @file")
	routerTaskUpdateCmd.Flags().StringArrayVar(&taskUpdateLinks, "link", nil, "Append kind:label:url (repeatable)")
	routerTaskUpdateCmd.Flags().StringVar(&taskUpdateTestState, "test-state", "", "untested|tested|passed|failed")
	routerTaskUpdateCmd.Flags().StringVar(&taskUpdateStage, "stage", "", "spec|build|review|verify|shipped")
	routerTaskUpdateCmd.Flags().Int64Var(&taskUpdateAddTokens, "add-tokens", 0, "Add output tokens to the task cost center")
	routerTaskUpdateCmd.Flags().Int64Var(&taskUpdateAddSeconds, "add-seconds", 0, "Add active-work seconds to the task cost center")
	routerTaskListCmd.Flags().BoolVar(&ledgerJSON, "json", false, "Emit JSON")
	routerTaskListCmd.Flags().BoolVar(&taskListOpen, "open", false, "Only non-terminal tasks, one short line each")
	routerTaskListCmd.Flags().BoolVar(&taskListClaimable, "claimable", false, "Only tasks the lane itself could lease now (needs <agent>)")
	routerTaskClaimCmd.Flags().StringVar(&taskLeaseWorker, "worker", "", "Concrete worker identity (required)")
	routerTaskClaimCmd.Flags().StringVar(&taskLeaseThread, "thread", "", "Durable thread/task identity (required)")
	routerTaskClaimCmd.Flags().DurationVar(&taskLeaseTTL, "ttl", 10*time.Minute, "Lease duration")
	routerTaskClaimIDCmd.Flags().StringVar(&taskLeaseWorker, "worker", "", "Concrete worker identity (required)")
	routerTaskClaimIDCmd.Flags().StringVar(&taskLeaseThread, "thread", "", "Durable thread/task identity (required)")
	routerTaskClaimIDCmd.Flags().DurationVar(&taskLeaseTTL, "ttl", 10*time.Minute, "Lease duration")
	for _, c := range []*cobra.Command{routerTaskRenewCmd, routerTaskCompleteCmd, routerTaskReleaseCmd} {
		c.Flags().StringVar(&taskLeaseToken, "lease", "", "Fenced task lease token (required)")
	}
	routerTaskRenewCmd.Flags().DurationVar(&taskLeaseTTL, "ttl", 10*time.Minute, "Lease duration")
	routerTaskCompleteCmd.Flags().StringVar(&taskLeaseResult, "receipt", "", "Completion receipt the router verifies: pr:owner/repo#N | ci:owner/repo#RUN@SHA | tag:owner/repo@TAG | maat:RESERVATION-ID | router:ITEM-ID (a delivered `router respond` answer from you, for read-only reviews). One pr: receipt covers more tasks only if the PR description had, before the merge, a line like \"Task <id>: what was delivered\" for each (required)")
	routerTaskCompleteCmd.Flags().StringVar(&taskLeaseResult, "result-ref", "", "Deprecated alias of --receipt; free text is refused")
	_ = routerTaskCompleteCmd.Flags().MarkDeprecated("result-ref", "use --receipt; only a verifiable receipt completes a task")
	routerTaskRecheckReceiptsCmd.Flags().DurationVar(&taskRecheckOlderThan, "older-than", 24*time.Hour, "Re-verify receipts last checked longer ago than this")
	routerTaskRecheckReceiptsCmd.Flags().BoolVar(&ledgerJSON, "json", false, "Emit JSON")
	routerTaskReleaseCmd.Flags().StringVar(&taskLeaseReason, "reason", "", "Recoverable failure reason; only for a failure release (refused with clean/external-wait: put the explanation in --evidence)")
	routerTaskReclaimExpiredCmd.Flags().BoolVar(&taskReclaimDryRun, "dry-run", false, "Report what would be reclaimed without writing")
	routerTaskReclaimExpiredCmd.Flags().BoolVar(&ledgerJSON, "json", false, "Emit JSON")
	routerTaskWithdrawCmd.Flags().StringVar(&taskWithdrawSupersededBy, "superseded-by", "", "<agent>/<task-id> of the task that carries this work (required)")
	routerTaskWithdrawCmd.Flags().StringVar(&taskLeaseReason, "reason", "", "Why this task is withdrawn (required)")
	routerTaskWithdrawCmd.Flags().StringVar(&taskLeaseToken, "lease", "", "Live fenced task lease token")
	routerTaskCmd.AddCommand(routerTaskWithdrawCmd)
	routerTaskCancelCmd.Flags().StringVar(&taskLeaseReason, "reason", "", "Why this task is canceled (required)")
	routerTaskCancelCmd.Flags().StringVar(&taskLeaseToken, "lease", "", "Live fenced task lease token")
	routerTaskCmd.AddCommand(routerTaskCancelCmd)
	routerTaskCmd.AddCommand(routerTaskAddCmd, routerTaskUpdateCmd, routerTaskListCmd, routerTaskClaimCmd, routerTaskClaimIDCmd, routerTaskRenewCmd, routerTaskCompleteCmd, routerTaskReleaseCmd, routerTaskReclaimExpiredCmd, routerTaskRecheckReceiptsCmd, routerTaskResetAttemptsCmd, routerTaskWhyCmd, newTaskShowCommand())
	routerCmd.AddCommand(routerLedgerCmd, routerTaskCmd, routerDependCmd)
}

var taskYieldDisposition, taskYieldEvidence, taskYieldDependency string
var routerTaskYieldCmd = &cobra.Command{
	Use: "yield <agent> <task-id>", Args: cobra.ExactArgs(2), Short: "Yield a live task with a partial outcome",
	Long: "Yield a live task with a partial outcome. Refunded yields are bounded: after the configured limit, a yield retains its attempt and can block the task at the retry ceiling. A successful yield does not mean the task is claimable; use router task why to inspect its state.",
	RunE: func(cmd *cobra.Command, args []string) error {
		f, err := openTaskFacade()
		if err != nil {
			return err
		}
		defer f.Close()
		return routerstore.SettleTaskAttempt(f.Store(), args[0], args[1], taskLeaseToken, routerstore.TaskAttemptOutcome{Disposition: taskYieldDisposition, EvidenceRef: taskYieldEvidence, Dependency: taskYieldDependency})
	},
}

func init() {
	routerTaskYieldCmd.Flags().StringVar(&taskLeaseToken, "lease", "", "Live fenced lease capability")
	routerTaskYieldCmd.Flags().StringVar(&taskYieldDisposition, "disposition", "", "Explicit clean or external-wait")
	routerTaskYieldCmd.Flags().StringVar(&taskYieldEvidence, "evidence", "", "Correlated partial outcome reference; not task completion")
	routerTaskYieldCmd.Flags().StringVar(&taskYieldDependency, "dependency", "", "Required external-wait blocker; never replaces an existing different dependency")
	routerTaskCmd.AddCommand(routerTaskYieldCmd)
}

var taskReleaseDisposition, taskReleaseEvidence, taskReleaseDependency string

func init() {
	routerTaskReleaseCmd.Flags().StringVar(&taskReleaseDisposition, "disposition", "failure", "Explicit failure (legacy default), clean or external-wait")
	routerTaskReleaseCmd.Flags().StringVar(&taskReleaseEvidence, "evidence", "", "Required for clean/external-wait: partial-result reference, non-empty, at most 4096 bytes; not accepted with failure")
	routerTaskReleaseCmd.Flags().StringVar(&taskReleaseDependency, "dependency", "", "Required for external-wait, refused with clean; at most 4096 bytes")
}
