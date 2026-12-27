package main

// `sirsi maat reserve|status|who-is-on|heartbeat|extend|release|coverage|
// should-defer|conflict-check` — the Ma'at metal reservation scheduler
// (stacklab.wing.maat, MAAT-WING-001.G1). Enforced admission and de-confliction
// of shared machine + rail usage, so lanes cannot contaminate each other's
// measurement windows. Replaces the advisory rails.lock.
//
// The ledger lives in the shared router store (cross-host: an M1 reservation is
// visible on the M5 and vice-versa, and to any future Mac). Resources are
// free-form (a machine id, a rail name) — a new Mac participates with no code
// change.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/maat"
	"github.com/SirsiMaster/sirsi-pantheon/internal/maat/decision"
	"github.com/SirsiMaster/sirsi-pantheon/internal/maat/schedule"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
	"github.com/spf13/cobra"
)

// admissionRefusedExit mirrors maat-repro-lint's exit 97: a harness that calls
// `reserve` and is refused stops with this code instead of touching the cable.
const admissionRefusedExit = 97

// recordDecision appends the human-readable outcome to Ma'at's host-local
// decision ledger. The reservation ledger remains the scheduling authority;
// this is an explanatory projection for `sirsi maat decisions`.
func recordDecision(kind, requester, resource, assessed, affected, determination, why, evidence string) {
	_ = decision.Append("", decision.New(kind, requester, resource, assessed, affected, determination, why, evidence))
}

// maatLedger is a var (not a plain func) so tests can inject a Ledger backed
// by a StateStore that fails deterministically, same pattern as
// newMaatDecisionJournal below.
var maatLedgerFromStore = func(st routerstore.Store) (*schedule.Ledger, error) { return schedule.NewLedger(st), nil }

var maatLedger = func() (*schedule.Ledger, error) {
	if os.Getenv("SIRSI_MAAT_POD") != "" {
		if os.Getenv("SIRSI_ROUTER_URL") == "" {
			return nil, fmt.Errorf("maat: pod routing requires canonical remote router")
		}
		if _, set := os.LookupEnv("SIRSI_ROUTER_DB"); set {
			return nil, fmt.Errorf("maat: pod routing cannot select local database")
		}
	}
	st, err := routerstore.Resolve()
	if err != nil {
		return nil, fmt.Errorf("resolve router store: %w", err)
	}
	return maatLedgerFromStore(st)
}

var newMaatDecisionJournal = func() (maat.DecisionJournal, error) {
	return maat.NewDefaultDecisionJournal()
}

// recordReservationDecision gives every native reserve outcome the same
// explanatory shape that the dashboard, CLI, and future Ra projection read.
// The reservation store remains the scheduler authority; this is an append-only
// explanation of the decision, never a second reservation registry.
func recordReservationDecision(req schedule.Reservation, result schedule.ReserveResult) error {
	journal, err := newMaatDecisionJournal()
	if err != nil {
		return err
	}
	decision := maat.Decision{
		Kind:          "reservation grant",
		Requester:     req.Holder,
		Resource:      req.Resource,
		Assessed:      "no conflicting active reservation",
		Determination: "grant",
		Why:           "requested window is available",
	}
	switch {
	case result.Granted:
		if result.Reservation != nil {
			decision.Evidence = "reservation:" + result.Reservation.ID
		}
	case result.Queued:
		decision.Kind = "reservation queue"
		decision.Assessed = "conflicting active reservation"
		decision.Determination = "queue"
		decision.Why = "request queued behind current holder"
		if result.Conflict != nil {
			decision.Affected = result.Conflict.Holder
			decision.Evidence = "reservation:" + result.Conflict.ID
		}
		if result.Waiter != nil {
			decision.Assessed = "a lane queued behind this holder is waiting"
			decision.Why = "request queued behind the waiting lane (" + result.ReasonCode + ")"
			decision.Affected = result.Waiter.Holder
		}
	default:
		decision.Kind = "reservation refusal"
		decision.Assessed = "conflicting active reservation"
		decision.Determination = "refuse"
		decision.Why = "requested window overlaps a live foreign reservation"
		if result.Conflict != nil {
			decision.Affected = result.Conflict.Holder
			decision.Evidence = "reservation:" + result.Conflict.ID
		}
	}
	if err := journal.Append(decision); err != nil {
		return fmt.Errorf("append Ma'at reservation decision: %w", err)
	}
	return nil
}

// journalWarn reports, on stderr, that the authoritative action committed but
// its local decision-journal projection failed, and returns the joined message
// ("" when there was no failure) for the additive journal_error JSON field.
func journalWarn(what string, errs ...error) string {
	msgs := make([]string, 0, len(errs))
	for _, e := range errs {
		if e != nil {
			msgs = append(msgs, e.Error())
		}
	}
	if len(msgs) == 0 {
		return ""
	}
	msg := strings.Join(msgs, "; ")
	fmt.Fprintf(os.Stderr, "warning: %s committed but the local decision journal write failed (the router outcome stands; do not retry): %s\n", what, msg)
	return msg
}

// emitJSONWithJournalError prints v, adding "journal_error" when non-empty.
func emitJSONWithJournalError(v any, journalErr string) error {
	if journalErr == "" {
		return emitJSON(v)
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	fields := map[string]json.RawMessage{}
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	fields["journal_error"], _ = json.Marshal(journalErr)
	return emitJSON(fields)
}

func emitJSON(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

var (
	resHolder, resWork, resRegime, resStart, resEstEnd, resRepro string
	resPriority, resLeaseTTL                                     int
	resCores                                                     int
	resQueue, maatJSON                                           bool
	resWait                                                      int
	resExempt                                                    []string
	maatOperationNonce                                           string
	covHorizon                                                   int
	conflictMachine                                              string
)

// macOS runs background jobs at priority 4 and their children inherit it, so a
// speed measured there is far too slow; open sessions run at 31 or more.
func quietBackgroundWarning(regime schedule.Regime, priority func() (int, bool)) string {
	if regime != schedule.RegimeQuiet {
		return ""
	}
	pri, ok := priority()
	if !ok || pri >= 20 {
		return ""
	}
	return fmt.Sprintf("warning: this process runs in the macOS background class (priority %d); speed measurements from here are too slow, run them from an open session", pri)
}

// ownPriority asks ps: the priority in the kinfo_proc sysctl does not match it.
func ownPriority() (int, bool) {
	if runtime.GOOS != "darwin" {
		return 0, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/bin/ps", "-o", "pri=", "-p", strconv.Itoa(os.Getpid())).Output()
	if err != nil {
		return 0, false
	}
	pri, err := strconv.Atoi(strings.TrimSpace(string(out)))
	return pri, err == nil
}

var maatReserveCmd = &cobra.Command{
	Use:   "reserve <resource> [<resource>...]",
	Short: "Reserve a machine or rail for a measurement window (enforced admission, never a lockout)",
	Long: `Reserve a resource (a machine id like m1/m5, or a rail like rail-a,
ci-runners@m5) for a time window. Ma'at never locks a lane out (owner
directive 2026-09-26): a live foreign reservation, or an unanswered cede
request addressed to you, grants a bounded FLOOR share instead of refusing —
only --queue waits for the full window. A harness calls this before touching
a cable; it is the rails.lock replacement.

Several resources reserve all-or-nothing in one write: every resource is
granted (each with its own full or floor share) or none is, and a refusal on
any one (for example a waiting lane that goes first) refuses the whole
request, naming the resource and the reason. --exempt-pid takes PID (all
resources) or resource=PID (one). Multi-resource does not combine with
--queue/--wait.`,
	Args: cobra.MinimumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if resCores < 0 || resCores > 64 {
			return fmt.Errorf("maat: --cores must be between 0 (unspecified) and 64")
		}
		pids, err := parseExemptPIDs(resExempt, args)
		if err != nil {
			return err
		}
		l, err := maatLedger()
		if err != nil {
			return err
		}
		if maatOperationNonce != "" && (resStart == "" || os.Getenv("SIRSI_MAAT_POD") == "") {
			return fmt.Errorf("maat: explicit retry requires pod routing and exact --start")
		}
		holder := resHolder
		if holder == "" {
			holder = os.Getenv("SIRSI_AGENT_ID")
		}
		start := resStart
		if start == "" {
			start = time.Now().Format(time.RFC3339)
		}
		req := schedule.Reservation{
			Resource: args[0], Holder: holder, Work: resWork,
			Regime: schedule.Regime(resRegime), Priority: resPriority,
			Repro: resRepro, Start: start, EstEnd: resEstEnd, LeaseTTLSec: resLeaseTTL,
			ExemptPID: pids[args[0]], Cores: resCores,
		}
		if w := quietBackgroundWarning(req.Regime, ownPriority); w != "" {
			fmt.Fprintln(cmd.ErrOrStderr(), w)
		}
		if len(args) > 1 {
			return reserveMulti(l, args, req, pids)
		}
		var res schedule.ReserveResult
		if resWait > 0 {
			if !resQueue || os.Getenv("SIRSI_MAAT_POD") != "" || maatOperationNonce != "" {
				return fmt.Errorf("maat: --wait needs --queue and does not combine with pod routing or --operation-nonce")
			}
			// SIGINT/SIGTERM cancel the wait, which releases the queued row.
			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			res, err = l.ReserveWait(ctx, req, time.Duration(resWait)*time.Second)
		} else {
			res, err = l.Reserve(req, resQueue)
		}
		if err != nil {
			// A timed-out wait prints its reason_code the same way, then exits non-zero.
			if maatJSON && res.ReasonCode == schedule.ReasonWaitTimeout {
				_ = emitJSON(waitTimeoutJSON(res, err))
			}
			// A waiter-first refusal under --json prints the structured reason on
			// stdout (no reservation) and STILL returns the error: same exit 1 and
			// stderr line an ordinary refusal has, so an old guard fails closed.
			var wf *schedule.WaiterFirstError
			if maatJSON && errors.As(err, &wf) {
				_ = emitJSON(struct {
					schedule.ReserveResult
					Error string `json:"error"`
				}{schedule.ReserveResult{ReasonCode: wf.ReasonCode, Waiter: &wf.Waiter}, err.Error()})
			}
			return err
		}
		// The router's grant is the authoritative outcome and is already
		// durable. A failure to project it into the host-local decision journal
		// must never turn the command into a refusal (the caller would retry
		// and orphan the real hold): warn, expose journal_error, exit 0.
		var journalErrs []error
		if res.Granted && res.Reservation.Share == schedule.ShareFloor {
			conflictHolder := ""
			if res.Conflict != nil {
				conflictHolder = res.Conflict.Holder
			}
			if err := logFloorGrant(l, req.Holder, req.Resource, res.Reservation, conflictHolder); err != nil {
				journalErrs = append(journalErrs, err)
			}
		}
		if err := recordReservationDecision(req, res); err != nil {
			journalErrs = append(journalErrs, err)
		}
		journalErr := journalWarn("reservation", journalErrs...)
		switch {
		case maatJSON:
			_ = emitJSONWithJournalError(res, journalErr)
		case res.Queued && res.Conflict == nil && res.Waiter != nil:
			fmt.Printf("𓆄 QUEUED on %s: %s has been waiting since %s and goes next (%s)\n", req.Resource, res.Waiter.Holder, res.Waiter.QueuedAt, res.ReasonCode)
		case res.Queued:
			fmt.Printf("𓆄 QUEUED behind %s on %s (held until %s)\n", res.Conflict.Holder, req.Resource, orNow(res.Conflict.EstEnd))
		case res.Reservation.Share == schedule.ShareFloor:
			printFloorGrant(res.Reservation)
		default:
			fmt.Printf("𓆄 reserved %s for %s until %s  (id %s)\n", req.Resource, req.Holder, orNow(req.EstEnd), res.Reservation.ID)
		}
		if !maatJSON && !res.Queued && res.Reservation != nil {
			printOtherReservations(cmd.OutOrStdout(), l, req.Holder, res.Reservation.ID)
		}
		return nil
	},
}

// waitTimeoutJSON is the timed-out wait's result. The caller holds nothing then, so
// the only reservation it carries is the blocking lane's: its "id" is renamed
// "holder_reservation_id" so a script that takes the first "id" finds none, rather
// than one it must not release. Every other key is unchanged.
func waitTimeoutJSON(res schedule.ReserveResult, err error) map[string]any {
	raw, _ := json.Marshal(res)
	out := map[string]any{}
	_ = json.Unmarshal(raw, &out)
	if c, ok := out["conflict"].(map[string]any); ok {
		c["holder_reservation_id"] = c["id"]
		delete(c, "id")
	}
	out["error"] = err.Error()
	return out
}

// printFloorGrant prints a bounded floor-share grant: a grant, not a
// refusal, so it exits 0 (owner directive 2026-09-26: never a lockout).
func printFloorGrant(r *schedule.Reservation) {
	fmt.Printf("𓆄 granted FLOOR: %d cores on %s (%s)  (id %s)\n", r.Cores, r.Resource, r.Reason, r.ID)
	if len(r.PendingCedes) > 0 {
		fmt.Println("    open cede requests — answer to get more than the floor:")
		for _, id := range r.PendingCedes {
			fmt.Printf("      sirsi maat cede grant|counter|decline %s --reason \"...\"\n", id)
		}
	}
}

// logFloorGrant appends the decision-ledger line for a floor-share grant via
// logCedeDecision and returns its append error. affected is the conflicting
// holder's name when the floor came from a live conflict, and/or the
// requesters of any open cede that also capped the grant.
func logFloorGrant(l *schedule.Ledger, holder, resource string, r *schedule.Reservation, conflictHolder string) error {
	affected := conflictHolder
	evidence := r.ID
	if len(r.PendingCedes) > 0 {
		cedes, _ := l.ListCedes(schedule.CedeFilter{Holder: holder, PendingOnly: true})
		requesters := make([]string, 0, len(cedes))
		for _, c := range cedes {
			requesters = append(requesters, c.Requester)
		}
		if affected != "" {
			affected += ","
		}
		affected += strings.Join(requesters, ",")
		evidence += "," + strings.Join(r.PendingCedes, ",")
	}
	assessed := fmt.Sprintf("reserve %s (floor %d cores)", resource, r.Cores)
	if err := logCedeDecision("reserve", "grant-floor", holder, resource, assessed, affected, r.Reason, evidence); err != nil {
		return cedeProjectionErr("grant-floor", r.ID, err)
	}
	return nil
}

func maatPendingCedes(l *schedule.Ledger, resource string, exact bool) ([]schedule.Cede, error) {
	if exact {
		return nil, nil
	}
	return l.ListCedes(schedule.CedeFilter{Resource: resource, PendingOnly: true})
}

var maatStatusID string

var maatStatusCmd = &cobra.Command{
	Use:   "status [resource]",
	Short: "List reservations (all, or for one resource)",
	Args:  cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		l, err := maatLedger()
		if err != nil {
			return err
		}
		resource := ""
		if len(args) == 1 {
			resource = args[0]
		}
		if maatStatusID != "" && resource != "" {
			return fmt.Errorf("maat: --id cannot be combined with a resource filter")
		}
		var rows []schedule.Reservation
		if cmd.Flags().Changed("id") {
			rows, err = l.ExactReservation(maatStatusID)
		} else {
			rows, err = l.Status(resource)
		}
		if err != nil {
			return err
		}
		if maatJSON {
			return emitJSON(rows)
		}
		if len(rows) == 0 {
			fmt.Println("𓆄 no reservations")
			return nil
		}
		fmt.Printf("𓆄 Ma'at reservations (%d)\n", len(rows))
		for _, r := range rows {
			fmt.Printf("  %-14s %-9s %-7s %-12s %s → %s  %s\n",
				r.Resource, r.Status, r.Regime, r.Holder, short(r.Start), short(r.EstEnd), r.Work)
		}
		if cedes, err := maatPendingCedes(l, resource, cmd.Flags().Changed("id")); err == nil && len(cedes) > 0 {
			fmt.Printf("𓆄 pending cede requests (%d) — never auto-granted\n", len(cedes))
			for _, c := range cedes {
				fmt.Printf("  %-8s %-14s %s→%s  %s (%d min)  %q\n", c.Status, c.Resource, c.Requester, c.Holder, c.Ask, c.Minutes, c.Reason)
			}
		}
		return nil
	},
}

// everyHolder lists the live holders of a held resource, quiet and full
// reservations first, then newest first. If the list cannot be read (an older
// router service), it answers with the primary holder and says so.
func everyHolder(l *schedule.Ledger, resource string, primary schedule.Reservation) ([]schedule.Reservation, string) {
	holders, err := l.LiveHolders(resource)
	note := ""
	if err != nil {
		note = fmt.Sprintf("only one holder shown, others may be live: %v", err)
	}
	if err != nil || len(holders) == 0 {
		return []schedule.Reservation{primary}, note
	}
	shared := func(r schedule.Reservation) int {
		if r.Share == schedule.ShareFloor && r.Regime != schedule.RegimeQuiet {
			return 1
		}
		return 0
	}
	started := func(r schedule.Reservation) time.Time {
		t, _ := time.Parse(time.RFC3339, r.Start)
		return t
	}
	slices.SortStableFunc(holders, func(a, b schedule.Reservation) int {
		return cmp.Or(cmp.Compare(shared(a), shared(b)), started(b).Compare(started(a)))
	})
	return holders, ""
}

var maatWhoCmd = &cobra.Command{
	Use:   "who-is-on <resource>",
	Short: "Show every current live holder of a resource",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		l, err := maatLedger()
		if err != nil {
			return err
		}
		who, err := l.WhoIsOn(args[0])
		if err != nil {
			return err
		}
		if who == nil {
			if maatJSON {
				return emitJSON(who)
			}
			fmt.Printf("𓆄 %s has no reservation\n", args[0])
			// A35: the ledger only knows who asked. Say what is actually running.
			if actors, aerr := schedule.LiveActivity(args[0]); aerr == nil && len(actors) > 0 {
				fmt.Printf("⚠ but %d live actor(s) on this host — not free:\n", len(actors))
				for i, a := range actors {
					if i == 5 {
						fmt.Printf("    … %d more\n", len(actors)-5)
						break
					}
					fmt.Printf("    %s: %s\n", a.Kind, a.Detail)
				}
			}
			return nil
		}
		holders, note := everyHolder(l, args[0], *who)
		if maatJSON {
			// The primary holder's fields stay at the top level: wrappers read them.
			return emitJSON(struct {
				schedule.Reservation
				Holders []schedule.Reservation `json:"holders"`
				Note    string                 `json:"holders_note,omitempty"`
			}{*who, holders, note})
		}
		for _, h := range holders {
			fmt.Printf("𓆄 %s: %s (%s, %s) until %s\n", args[0], h.Holder, h.Regime, h.Work, orNow(h.EstEnd))
		}
		if note != "" {
			fmt.Println("  ⚠ " + note)
		}
		return nil
	},
}

// Only a reservation's holder may heartbeat, extend or release it. An operator
// with close:any authority acts on another lane's reservation with --override
// and a --reason, which the service records in the audience log.
var (
	maatOverride       bool
	maatOverrideReason string
)

func init() {
	for _, c := range []*cobra.Command{maatHeartbeatCmd, maatExtendCmd, maatReleaseCmd} {
		c.Flags().BoolVar(&maatOverride, "override", false, "operator override of the holder-only rule (needs --reason and close:any authority)")
		c.Flags().StringVar(&maatOverrideReason, "reason", "", "why the override is needed (required with --override; audited)")
	}
}

// maatMutate runs one holder-only mutation, as an audited operator override when asked.
func maatMutate(l *schedule.Ledger, action, id, value string, plain func() (*schedule.Reservation, error)) (*schedule.Reservation, error) {
	if !maatOverride {
		return plain()
	}
	return l.Override(maatOverrideReason, action, id, value)
}

var maatHeartbeatCmd = &cobra.Command{
	Use: "heartbeat <id>", Short: "Refresh a reservation's lease so it does not expire", Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		l, err := maatLedger()
		if err != nil {
			return err
		}
		r, err := maatMutate(l, "heartbeat", args[0], "", func() (*schedule.Reservation, error) { return l.Heartbeat(args[0]) })
		if err != nil {
			return err
		}
		if maatJSON {
			return emitJSON(r)
		}
		fmt.Printf("𓆄 heartbeat %s (lease refreshed)\n", r.ID)
		return nil
	},
}

var maatExtendCmd = &cobra.Command{
	Use: "extend <id> --est-end <rfc3339>", Short: "Push a reservation's end out", Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if resEstEnd == "" {
			return fmt.Errorf("--est-end is required")
		}
		l, err := maatLedger()
		if err != nil {
			return err
		}
		r, err := maatMutate(l, "extend", args[0], resEstEnd, func() (*schedule.Reservation, error) { return l.Extend(args[0], resEstEnd) })
		if err != nil {
			return err
		}
		var journalErr string
		if r.Share == schedule.ShareFloor && len(r.PendingCedes) > 0 {
			if err := logFloorGrant(l, r.Holder, r.Resource, r, ""); err != nil {
				journalErr = journalWarn("extend", err)
			}
		}
		if maatJSON {
			return emitJSONWithJournalError(r, journalErr)
		}
		if r.Share == schedule.ShareFloor {
			fmt.Printf("𓆄 extended %s until %s — kept at FLOOR (%d cores): %s\n", r.ID, r.EstEnd, r.Cores, r.Reason)
		} else {
			fmt.Printf("𓆄 extended %s until %s\n", r.ID, r.EstEnd)
		}
		return nil
	},
}

// maatReleaseExitCode is the guarded run's exit status, recorded on release so a
// `maat:<reservation-id>` completion receipt can be verified by the router.
var maatReleaseExitCode int

func init() {
	maatReleaseCmd.Flags().IntVar(&maatReleaseExitCode, "exit-code", 0, "Record the guarded run's exit status on the reservation")
}

var maatReleaseCmd = &cobra.Command{
	Use: "release <id>", Short: "End a reservation, freeing the resource now", Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		l, err := maatLedger()
		if err != nil {
			return err
		}
		var r *schedule.Reservation
		if cmd.Flags().Changed("exit-code") {
			r, err = maatMutate(l, "release", args[0], fmt.Sprintf("exit=%d", maatReleaseExitCode), func() (*schedule.Reservation, error) { return l.ReleaseExit(args[0], maatReleaseExitCode) })
		} else {
			r, err = maatMutate(l, "release", args[0], "", func() (*schedule.Reservation, error) { return l.Release(args[0]) })
		}
		if err != nil {
			return err
		}
		recordDecision("reservation release", r.Holder, r.Resource, fmt.Sprintf("held %s → %s", r.Start, orNow(r.EstEnd)), r.Resource, "released", r.Work, r.ID)
		if maatJSON {
			return emitJSON(r)
		}
		fmt.Printf("𓆄 released %s (%s is free)\n", r.ID, r.Resource)
		return nil
	},
}

var maatCoverageCmd = &cobra.Command{
	Use: "coverage <resource>", Short: "Usage plan / coverage read-model for a resource (dashboard data)", Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		l, err := maatLedger()
		if err != nil {
			return err
		}
		cov, err := l.Coverage(args[0], covHorizon)
		if err != nil {
			return err
		}
		if maatJSON {
			return emitJSON(cov)
		}
		fmt.Printf("𓆄 %s — next %dh: %d%% reserved (%d min), %d conflicts/24h\n",
			cov.Resource, cov.HorizonHours, cov.UtilizationPct, cov.ReservedMinutes, cov.ConflictsCaught)
		if cov.Current != nil {
			fmt.Printf("  now: %s (%s) until %s\n", cov.Current.Holder, cov.Current.Regime, orNow(cov.Current.EstEnd))
		} else {
			fmt.Println("  now: free")
		}
		for _, u := range cov.Upcoming {
			fmt.Printf("  next: %s %s → %s (%s)\n", u.Holder, short(u.Start), short(u.EstEnd), u.Work)
		}
		return nil
	},
}

var maatShouldDeferCmd = &cobra.Command{
	Use: "should-defer <machine>", Short: "Exit 97 if a runner must defer (a quiet/loaded reservation covers the machine); exit 0 if clear", Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		l, err := maatLedger()
		if err != nil {
			return err
		}
		defer1, cur, err := l.ShouldDefer(args[0])
		if err != nil {
			return err
		}
		if maatJSON {
			_ = emitJSON(map[string]any{"defer": defer1, "current": cur})
		} else if defer1 {
			if cur == nil {
				fmt.Printf("𓆄 DEFER — %s: local memory pressure is elevated\n", args[0])
			} else {
				also := ""
				if schedule.UnderPressure() {
					also = "; local memory pressure is elevated"
				}
				fmt.Printf("𓆄 DEFER — %s reserved by %s (%s) until %s%s\n", args[0], cur.Holder, cur.Regime, orNow(cur.EstEnd), also)
			}
		} else {
			fmt.Printf("𓆄 clear — %s\n", args[0])
		}
		if defer1 {
			os.Exit(admissionRefusedExit) // same convention: a deferring runner stops
		}
		return nil
	},
}

var maatConflictCheckCmd = &cobra.Command{
	Use: "conflict-check <resource>", Short: "Detect foreign load during a reserved window; invalidate the block and notify the intruder",
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		l, err := maatLedger()
		if err != nil {
			return err
		}
		machine := conflictMachine
		if machine == "" {
			machine = args[0]
		}
		// The requester is the caller, not the optional reservation holder.
		// With no caller supplied, identify the command producer, not a human.
		requester := strings.TrimSpace(os.Getenv("SIRSI_AGENT_ID"))
		if requester == "" {
			requester = "sirsi maat conflict-check"
		}
		rep, err := l.CheckConflicts(args[0], machine)
		if err != nil {
			// A checker failure (e.g. the ledger/router store was unreachable) is
			// not evidence of foreign load — it is the absence of evidence either
			// way. Record it under its own "unverified" determination, distinct
			// from "clean"/"conflict", so a caller reading the decision log (or
			// this error text) never mistakes "the check couldn't run" for "the
			// check found foreign load."
			recordDecision("conflict-check", requester, args[0], fmt.Sprintf("live activity on %s", machine), "", "unverified", err.Error(), "")
			return fmt.Errorf("conflict-check unverified — checker unavailable, not evidence of foreign load: %w", err)
		}
		if !rep.Clean && rep.Reservation != "" {
			if _, err := l.Invalidate(rep.Reservation, rep.Summary); err != nil {
				return err
			}
			notifyIntruders(rep)
		}
		determination := "clean"
		if !rep.Clean {
			determination = "conflict"
		}
		recordDecision("conflict-check", requester, rep.Resource, fmt.Sprintf("live activity on %s", machine), rep.Holder, determination, rep.Summary, rep.Reservation)
		if maatJSON {
			_ = emitJSON(rep)
		} else if rep.Clean {
			fmt.Printf("𓆄 policy clean — %s\n", rep.Summary)
			for _, s := range rep.Shared {
				fmt.Printf("    %s\n", s)
			}
			printFloorHolders(rep)
		} else {
			fmt.Printf("𓆄 CONFLICT — %s\n  measurement in %s INVALIDATED; %s keeps the hold\n", rep.Summary, rep.Reservation, rep.Holder)
			printFloorHolders(rep)
		}
		if !rep.Clean {
			os.Exit(admissionRefusedExit)
		}
		return nil
	},
}

// printFloorHolders shows the lanes holding a live floor share at sample time
// (co-presence only, not attribution) so the measuring lane knows whom to ask.
func printFloorHolders(rep schedule.ConflictReport) {
	if len(rep.FloorHolders) == 0 {
		return
	}
	fmt.Println("  floor holders live at sample time (co-present, not attributed):")
	for _, f := range rep.FloorHolders {
		fmt.Printf("    %s  work=%s  reservation=%s  cores=%d\n", f.Holder, f.Work, f.Reservation, f.Cores)
	}
}

// notifyIntruders sends a router item to any intruder that could be attributed
// to an agent id. Unattributed intruders are named in the report only.
func notifyIntruders(rep schedule.ConflictReport) {
	st, err := routerstore.Resolve()
	if err != nil {
		return
	}
	seen := map[string]bool{}
	for _, a := range rep.Intruders {
		if a.Owner == "" || seen[a.Owner] {
			continue
		}
		seen[a.Owner] = true
		body := fmt.Sprintf("Your %s (%s) ran on %s during %s's reserved measurement window (reservation %s). That block is now INVALID. Reserve the resource with `sirsi maat reserve` before running, or check `sirsi maat who-is-on %s`.",
			a.Kind, a.Detail, rep.Resource, rep.Holder, rep.Reservation, rep.Resource)
		_, _ = st.Send("maat", a.Owner, "Ma'at: your run contaminated a reserved window on "+rep.Resource, "decision", body)
	}
}

func orNow(s string) string {
	if s == "" {
		return "open"
	}
	return short(s)
}

func short(rfc string) string {
	t, err := time.Parse(time.RFC3339, rfc)
	if err != nil {
		return rfc
	}
	return t.Local().Format("15:04")
}

func init() {
	for _, c := range []*cobra.Command{maatReserveCmd, maatHeartbeatCmd, maatExtendCmd, maatReleaseCmd} {
		c.Flags().StringVar(&maatOperationNonce, "operation-nonce", "", "Stable 32-hex operation identity: reuse only for exact retry; new heartbeat needs a new nonce")
	}

	maatReserveCmd.Flags().StringVar(&resHolder, "holder", "", "holder agent id (default $SIRSI_AGENT_ID)")
	maatReserveCmd.Flags().StringVar(&resWork, "work", "", "work label (series/arm)")
	maatReserveCmd.Flags().StringVar(&resRegime, "regime", "build", "build shares the machine (default); quiet measurement or loaded/model work must be explicit")
	maatReserveCmd.Flags().IntVar(&resCores, "cores", 0, "Finite CPU request (1–64); omission remains unspecified, not a CPU-only sharing claim")
	maatReserveCmd.Flags().StringVar(&resStart, "start", "", "start RFC3339 (default now)")
	maatReserveCmd.Flags().StringVar(&resEstEnd, "est-end", "", "estimated end RFC3339")
	maatReserveCmd.Flags().StringVar(&resRepro, "repro", "", "repro path")
	maatReserveCmd.Flags().IntVar(&resPriority, "priority", 0, "priority (higher wins the queue)")
	maatReserveCmd.Flags().IntVar(&resLeaseTTL, "lease-ttl", 120, "lease TTL seconds (expires without heartbeat)")
	maatReserveCmd.Flags().BoolVar(&resQueue, "queue", false, "queue behind the holder instead of refusing")
	maatReserveCmd.Flags().IntVar(&resWait, "wait", 0, "with --queue: stay attached up to N seconds, keep the queued row alive, and return the grant when the resource frees (exit 1, reason_code wait-timeout, on timeout; SIGINT/SIGTERM cancel the queued row)")
	maatReserveCmd.Flags().StringArrayVar(&resExempt, "exempt-pid", nil, "PID of this reservation's own guarded-run process tree (e.g. the run-guard script); conflict-check never treats its ancestors or descendants as intruders. With several resources: PID (all) or resource=PID (repeatable)")
	maatReserveCmd.Flags().BoolVar(&maatJSON, "json", false, "JSON output")

	maatExtendCmd.Flags().StringVar(&resEstEnd, "est-end", "", "new estimated end RFC3339")
	maatCoverageCmd.Flags().IntVar(&covHorizon, "horizon", 24, "horizon hours")
	maatConflictCheckCmd.Flags().StringVar(&conflictMachine, "machine", "", "machine to probe (default: the resource)")

	for _, c := range []*cobra.Command{maatStatusCmd, maatDecisionsCmd, maatWhoCmd, maatHeartbeatCmd, maatReleaseCmd, maatCoverageCmd, maatShouldDeferCmd, maatConflictCheckCmd, maatExtendCmd} {
		c.Flags().BoolVar(&maatJSON, "json", false, "JSON output")
	}

	maatStatusCmd.Flags().StringVar(&maatStatusID, "id", "", "Exact reservation ID; bounded read-only response, no history-dump fallback (requires compatible server)")

	maatCmd.AddCommand(maatReserveCmd, maatStatusCmd, maatDecisionsCmd, maatWhoCmd, maatHeartbeatCmd, maatExtendCmd,
		maatReleaseCmd, maatCoverageCmd, maatShouldDeferCmd, maatConflictCheckCmd)
}
