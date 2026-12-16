package main

// Ra charter M0, T1-T3 instruments (docs/ROUTER_M0_BASELINE.md): `router probe
// floor|echo|run`. Every latency is measured on THIS process's clock, as a round
// trip; nothing subtracts timestamps from two hosts. The probe rides the same
// facade verbs as send / wait / respond / close, so it measures the real path.
//
// Pure helpers (summarize, parseProbeTitle, checkBurst, scoreRun) are separate
// from the I/O loops so they can be table-tested.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/signal"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/dispatch"
	"github.com/SirsiMaster/sirsi-pantheon/internal/router"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
	"github.com/SirsiMaster/sirsi-pantheon/internal/work"
	"github.com/spf13/cobra"
)

// probeMaxBurst keeps a burst under the router's 50-unacked warn line.
const probeMaxBurst = 40

const (
	probeTitlePrefix = "probe:"
	probeReplyPrefix = "probe-reply:"
)

// ---- pure logic -----------------------------------------------------------

func checkBurst(count int) error {
	if count > probeMaxBurst {
		return fmt.Errorf("--burst count %d refused: cap is %d (the router warns at 50 unacked items)", count, probeMaxBurst)
	}
	return nil
}

// parseProbeTitle splits "probe:<run>:<seq>" or "probe-reply:<run>:<seq>".
func parseProbeTitle(title string) (reply bool, run string, seq int, ok bool) {
	rest := ""
	switch {
	case strings.HasPrefix(title, probeReplyPrefix):
		reply, rest = true, strings.TrimPrefix(title, probeReplyPrefix)
	case strings.HasPrefix(title, probeTitlePrefix):
		rest = strings.TrimPrefix(title, probeTitlePrefix)
	default:
		return false, "", 0, false
	}
	i := strings.LastIndex(rest, ":")
	if i <= 0 {
		return false, "", 0, false
	}
	n, err := strconv.Atoi(rest[i+1:])
	if err != nil || n < 1 {
		return false, "", 0, false
	}
	return reply, rest[:i], n, true
}

type latStats struct {
	N     int     `json:"n"`
	P50ms float64 `json:"p50_ms"`
	P95ms float64 `json:"p95_ms"`
	Maxms float64 `json:"max_ms"`
}

// probeStats reports nearest-rank percentiles (the shared pct) in milliseconds.
func probeStats(d []time.Duration) latStats {
	ms := make([]float64, len(d))
	for i, v := range d {
		ms[i] = float64(v) / float64(time.Millisecond)
	}
	sort.Float64s(ms)
	s := latStats{N: len(ms), P50ms: pct(ms, 50), P95ms: pct(ms, 95)}
	if len(ms) > 0 {
		s.Maxms = ms[len(ms)-1]
	}
	return s
}

type probeReport struct {
	RunID      string  `json:"run_id"`
	Mode       string  `json:"mode"`
	Sent       int     `json:"sent"`
	Received   int     `json:"received"`
	Loss       int     `json:"loss"`
	Duplicates int     `json:"duplicates"`
	SendErrors int     `json:"send_errors"`
	Leftover   int     `json:"leftover_open"`
	SendRate   float64 `json:"send_rate_per_s,omitempty"`
	DrainMs    float64 `json:"burst_drain_ms,omitempty"`
	Error      string  `json:"error,omitempty"`
	latStats
}

// scoreRun: loss = sent items with no reply seen in time; duplicates = replies
// beyond the first per seq (replyCounts counts every reply item observed).
func scoreRun(sent int, rtts map[int]time.Duration, replyCounts map[int]int) (stats latStats, loss, dups int) {
	d := make([]time.Duration, 0, len(rtts))
	for _, v := range rtts {
		d = append(d, v)
	}
	for _, c := range replyCounts {
		if c > 1 {
			dups += c - 1
		}
	}
	return probeStats(d), sent - len(rtts), dups
}

func (r probeReport) failed() bool {
	return r.Loss > 0 || r.Duplicates > 0 || r.SendErrors > 0 || r.Leftover > 0 || r.Error != ""
}

// ---- bus (the facade verbs the probe uses) ---------------------------------

type probeBus interface {
	Send(from, to, title, body string) (string, error)
	Inbox(agent string) ([]work.Item, error)
	Wait(ctx context.Context, agent string, d time.Duration) ([]work.Item, error)
	Close(actor, id, result string) error
	Get(id string) (work.Item, error)
}

type facadeBus struct{ f *dispatch.Facade }

func (b facadeBus) Send(from, to, title, body string) (string, error) {
	res, err := b.f.Send(from, to, title, "decision", body)
	return res.ID, err
}
func (b facadeBus) Inbox(a string) ([]work.Item, error) { return b.f.Inbox(a) }
func (b facadeBus) Wait(ctx context.Context, a string, d time.Duration) ([]work.Item, error) {
	return b.f.Wait(ctx, a, d)
}
func (b facadeBus) Close(actor, id, res string) error { return b.f.CloseItem(actor, id, res) }
func (b facadeBus) Get(id string) (work.Item, error)  { return b.f.Get(id) }

// ---- echo (far side) -------------------------------------------------------

type echoOpts struct {
	Agent string
	Max   int           // 0 = unlimited
	Idle  time.Duration // 0 = no idle limit
}

// echoItem answers one probe item exactly as `router respond` does: notify the
// sender first (a failure leaves the request open), then close the original.
// Returns false for anything that is not a probe request; those are never touched.
func echoItem(bus probeBus, agent string, it work.Item) (bool, error) {
	reply, run, seq, ok := parseProbeTitle(it.Title)
	if !ok || reply || it.From == "" {
		return false, nil
	}
	if _, err := bus.Send(agent, it.From, fmt.Sprintf("%s%s:%d", probeReplyPrefix, run, seq), it.Instructions); err != nil {
		return true, err
	}
	return true, bus.Close(agent, it.ID, "probe echoed")
}

func runEcho(ctx context.Context, bus probeBus, o echoOpts) (handled int, err error) {
	last := time.Now()
	for ctx.Err() == nil {
		if o.Max > 0 && handled >= o.Max {
			return handled, nil
		}
		if o.Idle > 0 && time.Since(last) > o.Idle {
			return handled, nil
		}
		items, ierr := bus.Inbox(o.Agent)
		if ierr != nil {
			return handled, ierr
		}
		did := false
		for _, it := range items {
			if o.Max > 0 && handled >= o.Max {
				break
			}
			ok, eerr := echoItem(bus, o.Agent, it)
			if eerr != nil {
				fmt.Fprintf(os.Stderr, "echo %s: %v\n", it.ID, eerr)
				continue
			}
			if ok {
				handled++
				did = true
				last = time.Now()
			}
		}
		if did {
			continue
		}
		slice := 2 * time.Second
		if o.Idle > 0 && o.Idle-time.Since(last) < slice {
			slice = o.Idle - time.Since(last)
		}
		if slice <= 0 {
			continue
		}
		t0 := time.Now()
		if _, werr := bus.Wait(ctx, o.Agent, slice); werr != nil && ctx.Err() == nil {
			return handled, werr
		}
		// A level-triggered wait returns at once while unrelated items sit open; don't spin.
		// ponytail: ceiling = Wait is level-triggered, so it returns at once while any
		// non-probe item sits open in the lane; this sleep caps the spin at ~20 polls/s.
		// Upgrade path: an edge-triggered wait (new-item only) and drop the sleep.
		if time.Since(t0) < 10*time.Millisecond {
			time.Sleep(50 * time.Millisecond)
		}
	}
	return handled, ctx.Err()
}

// ---- run (near side) -------------------------------------------------------

type runOpts struct {
	From, To string
	Count    int
	Burst    bool
	Timeout  time.Duration // sequential: per-item; burst: no-progress
	Poll     time.Duration
	Settle   time.Duration // final wait to catch late duplicates
}

func newRunID() string { return strconv.FormatInt(time.Now().UnixNano()/1e6, 36) }

// runProbe sends probe items, matches replies on this process's clock, and ALWAYS
// closes every probe item and reply it created before returning.
func runProbe(ctx context.Context, bus probeBus, o runOpts) (rep probeReport) {
	rep.RunID, rep.Mode = newRunID(), "sequential"
	if o.Burst {
		rep.Mode = "burst"
		if err := checkBurst(o.Count); err != nil {
			rep.Error = err.Error()
			return rep
		}
	}
	var created []string
	rtts := map[int]time.Duration{}
	counts := map[int]int{}
	seenReplies := map[string]work.Item{}
	pendingClose := map[string]bool{}
	waiting := map[int]time.Time{}
	var observationDeadline time.Time

	defer func() {
		rep.latStats, rep.Loss, rep.Duplicates = scoreRun(rep.Sent, rtts, counts)
		rep.Received = len(rtts)
	}()
	observe := func(it work.Item, now time.Time) (bool, error) {
		if prior, seen := seenReplies[it.ID]; seen && (prior.Title != it.Title || prior.From != it.From || prior.To != it.To) {
			return false, fmt.Errorf("probe reply item has conflicting metadata")
		}
		reply, run, seq, ok := parseProbeTitle(it.Title)
		if !ok || !reply || run != rep.RunID {
			return false, nil
		}
		if it.ID == "" {
			return false, fmt.Errorf("probe reply has no item ID")
		}
		if _, seen := seenReplies[it.ID]; seen {
			return false, nil
		}
		seenReplies[it.ID] = it
		counts[seq]++
		if t0, waitingNow := waiting[seq]; waitingNow && !observationDeadline.IsZero() && !now.After(observationDeadline) && (o.Burst || now.Sub(t0) <= o.Timeout) {
			rtts[seq] = now.Sub(t0)
			delete(waiting, seq)
			return true, nil
		}
		return false, nil
	}
	defer func() {
		var cleanupErr error
		rep.Leftover, cleanupErr = probeCleanup(bus, o, rep.RunID, created, pendingClose, func(it work.Item) error {
			_, err := observe(it, time.Now())
			return err
		})
		if cleanupErr != nil {
			if rep.Error == "" {
				rep.Error = cleanupErr.Error()
			} else {
				rep.Error = errors.Join(errors.New(rep.Error), cleanupErr).Error()
			}
		}
	}()

	// drain reads the sender's inbox once, closes this run's replies, and records
	// the round trip of every awaited seq. Returns true on progress.
	drain := func() (time.Time, error) {
		items, err := bus.Inbox(o.From)
		now := time.Now()
		if err != nil {
			return time.Time{}, err
		}
		var progress time.Time
		for _, it := range items {
			observed, observeErr := observe(it, now)
			if observeErr != nil {
				return time.Time{}, observeErr
			}
			if observed {
				progress = now
			}
			reply, run, _, ok := parseProbeTitle(it.Title)
			if !ok || !reply || run != rep.RunID {
				continue
			}
			if err := bus.Close(o.From, it.ID, "probe reply seen"); err != nil {
				pendingClose[it.ID] = true
			} else {
				delete(pendingClose, it.ID)
			}
		}
		return progress, nil
	}
	send := func(seq int) bool {
		t0 := time.Now()
		id, err := bus.Send(o.From, o.To, fmt.Sprintf("%s%s:%d", probeTitlePrefix, rep.RunID, seq),
			fmt.Sprintf("probe run=%s seq=%d", rep.RunID, seq))
		if id != "" {
			created = append(created, id)
		}
		if err != nil {
			rep.SendErrors++
			rep.Error = fmt.Sprintf("send seq %d: %v", seq, err)
			return false
		}
		rep.Sent++
		waiting[seq] = t0
		return true
	}
	// await polls until cond is false or no progress for Timeout.
	await := func(stillWaiting func() bool) error {
		lastProgress := time.Now()
		observationDeadline = lastProgress.Add(o.Timeout)
		for stillWaiting() && time.Since(lastProgress) < o.Timeout {
			if err := ctx.Err(); err != nil {
				return err
			}
			p, err := drain()
			if err != nil {
				return err
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if !p.IsZero() {
				lastProgress = p
				observationDeadline = lastProgress.Add(o.Timeout)
			} else {
				time.Sleep(o.Poll)
			}
		}
		return nil
	}

	var runErr error
	if o.Burst {
		start := time.Now()
		for seq := 1; seq <= o.Count && ctx.Err() == nil; seq++ {
			if !send(seq) {
				break
			}
		}
		if d := time.Since(start); d > 0 {
			rep.SendRate = float64(rep.Sent) / d.Seconds()
		}
		if err := ctx.Err(); err != nil {
			runErr = err
		} else {
			runErr = await(func() bool { return len(waiting) > 0 })
		}
		rep.DrainMs = float64(time.Since(start)) / float64(time.Millisecond)
		// Freeze timed delivery when the burst deadline ends. Later replies
		// still count for duplicate detection and cleanup, not as timely RTTs.
		clear(waiting)
	} else {
		for seq := 1; seq <= o.Count && runErr == nil; seq++ {
			if err := ctx.Err(); err != nil {
				runErr = err
				break
			}
			if !send(seq) {
				break
			}
			// Timeout is per item here: a lost seq stays in waiting and is lost.
			// Late replies are still counted (never rtt'd) by later drains.
			t0 := waiting[seq]
			runErr = await(func() bool { _, w := waiting[seq]; return w && time.Since(t0) < o.Timeout })
			delete(waiting, seq) // if still waiting it is lost: a late reply is counted but never timed
		}
	}
	if runErr != nil {
		rep.Error = runErr.Error()
	}
	settle := time.NewTimer(o.Settle)
	select {
	case <-ctx.Done():
		if rep.Error == "" {
			rep.Error = ctx.Err().Error()
		}
	case <-settle.C:
	}
	settle.Stop()
	if _, err := drain(); err != nil && rep.Error == "" {
		rep.Error = err.Error()
	}
	if err := ctx.Err(); err != nil && rep.Error == "" {
		rep.Error = err.Error()
	}
	return rep
}

// probeCleanup closes every probe item this run created and every reply still
// addressed to the sender, then returns how many are still open. Requests are
// closed as their recipient (o.To): the router lets only the recipient close an
// item (Facade.CloseItem), and `router close --ack` goes through the same call.
func probeCleanup(bus probeBus, o runOpts, runID string, created []string, pendingClose map[string]bool, observe func(work.Item) error) (int, error) {
	unresolved := map[string]bool{}
	var cleanupErr error
	for _, id := range created {
		it, err := bus.Get(id)
		if err != nil {
			unresolved[id] = true
			cleanupErr = errors.Join(cleanupErr, fmt.Errorf("probe cleanup could not read a request: %w", err))
			continue
		}
		if it.Status == "closed" {
			continue
		}
		if it.Status != "open" {
			unresolved[id] = true
			cleanupErr = errors.Join(cleanupErr, fmt.Errorf("probe request has nonterminal status %q", it.Status))
			continue
		}
		if err := bus.Close(o.To, id, "probe cleanup"); err != nil {
			readback, readErr := bus.Get(id)
			if readErr != nil || readback.Status != "closed" {
				unresolved[id] = true
				cleanupErr = errors.Join(cleanupErr, fmt.Errorf("probe request close could not be confirmed"))
			}
		}
	}
	if items, err := bus.Inbox(o.From); err == nil {
		for _, it := range items {
			if err := observe(it); err != nil {
				cleanupErr = errors.Join(cleanupErr, err)
				if it.ID != "" {
					unresolved[it.ID] = true
				}
				continue
			}
			if reply, run, _, ok := parseProbeTitle(it.Title); ok && reply && run == runID {
				if err := bus.Close(o.From, it.ID, "probe cleanup"); err != nil {
					pendingClose[it.ID] = true
				} else {
					delete(pendingClose, it.ID)
				}
			}
		}
	} else {
		cleanupErr = errors.Join(cleanupErr, fmt.Errorf("probe cleanup could not read reply inbox: %w", err))
	}
	for id := range pendingClose {
		it, err := bus.Get(id)
		if err != nil || it.Status != "closed" {
			unresolved[id] = true
			cleanupErr = errors.Join(cleanupErr, fmt.Errorf("probe reply close could not be confirmed"))
		}
	}
	return len(unresolved), cleanupErr
}

// ---- floor (T1) ------------------------------------------------------------

type floorReport struct {
	Carrier  string  `json:"carrier"`
	Read     string  `json:"read"`
	Errors   int     `json:"errors"`
	WarmupMs float64 `json:"warmup_ms"`
	latStats
}

// carrierName names the transport without ever touching a token: scheme+host for
// HTTP(S), the directory for a spool relay.
func carrierName(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "unset (cut-over marker or SIRSI_ROUTER_DB)"
	}
	if d := routerstore.SpoolDir(raw); d != "" {
		return "spool://" + d
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "unparsed"
	}
	return u.Scheme + "://" + u.Host
}

// runFloor times n sequential LedgerSchemaVersion reads: the cheapest argument-free
// authenticated read. One untimed warm-up absorbs session mint / connection setup.
func runFloor(read func() (int, error), n int) floorReport {
	rep := floorReport{Carrier: carrierName(os.Getenv("SIRSI_ROUTER_URL")), Read: "LedgerSchemaVersion"}
	w0 := time.Now()
	_, _ = read()
	rep.WarmupMs = float64(time.Since(w0)) / float64(time.Millisecond)
	var ok []time.Duration
	for i := 0; i < n; i++ {
		t0 := time.Now()
		_, err := read()
		d := time.Since(t0)
		if err != nil {
			rep.Errors++
			continue
		}
		ok = append(ok, d)
	}
	rep.latStats = probeStats(ok)
	return rep
}

// ---- cobra ------------------------------------------------------------------

func openProbeBus() (probeBus, func(), error) {
	repoRoot, err := router.FindRepoRoot()
	if err != nil {
		return nil, nil, fmt.Errorf("no .agents/idea-router/ found: %w", err)
	}
	f, err := dispatch.Open(repoRoot)
	if err != nil {
		return nil, nil, err
	}
	return facadeBus{f}, func() { _ = f.Close() }, nil
}

func notifyContext(parent context.Context) (context.Context, context.CancelFunc) {
	if parent == nil {
		parent = context.Background()
	}
	return signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM)
}

func emitProbeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func newRouterProbeCmd(open func() (probeBus, func(), error), resolve func() (routerstore.Store, error)) *cobra.Command {
	var asJSON bool
	var count, max int
	var agent, from, to string
	var idle, timeout, poll, settle time.Duration
	var burst bool

	root := &cobra.Command{
		Use:   "probe",
		Short: "M0 measurement probes: carrier floor (T1), cross-host round trip (T2), burst (T3)",
		Long: `Measurement instruments for docs/ROUTER_M0_BASELINE.md. All latencies are
round trips on this process's clock. 'floor' times authenticated reads; 'echo'
(far host) answers items titled "probe:..." on the non-model lane ra-probe;
'run' (near host) sends probes and times the replies. Never run these at a
router you are not allowed to write test items to.`,
	}

	floor := &cobra.Command{
		Use:   "floor",
		Short: "T1: time N sequential authenticated no-op reads in-process",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			st, err := resolve()
			if err != nil {
				return err
			}
			defer st.Close()
			rep := runFloor(st.LedgerSchemaVersion, count)
			if asJSON {
				err = emitProbeJSON(cmd.OutOrStdout(), rep)
			} else {
				fmt.Fprintf(cmd.OutOrStdout(), "carrier=%s read=%s n=%d errors=%d p50=%.1fms p95=%.1fms max=%.1fms (warm-up %.1fms, untimed)\n",
					rep.Carrier, rep.Read, rep.N, rep.Errors, rep.P50ms, rep.P95ms, rep.Maxms, rep.WarmupMs)
			}
			if err == nil && rep.Errors > 0 {
				err = fmt.Errorf("floor: %d of %d reads failed", rep.Errors, count)
			}
			return err
		},
	}
	floor.Flags().IntVar(&count, "count", 50, "number of timed reads")
	floor.Flags().BoolVar(&asJSON, "json", false, "machine-readable output")

	echo := &cobra.Command{
		Use:   "echo",
		Short: "T2/T3 far side: answer probe: items on the probe lane and close them",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			bus, closeFn, err := open()
			if err != nil {
				return err
			}
			defer closeFn()
			ctx, stop := notifyContext(cmd.Context())
			defer stop()
			n, err := runEcho(ctx, bus, echoOpts{Agent: agent, Max: max, Idle: idle})
			fmt.Fprintf(cmd.OutOrStdout(), "echoed %d probe items\n", n)
			if errors.Is(err, context.Canceled) {
				return nil
			}
			return err
		},
	}
	echo.Flags().StringVar(&agent, "agent", "ra-probe", "probe lane to serve")
	echo.Flags().IntVar(&max, "max", 0, "exit after this many items (0 = no limit)")
	echo.Flags().DurationVar(&idle, "idle-timeout", time.Minute, "exit after this long with no probe item (0 = never)")

	run := &cobra.Command{
		Use:   "run",
		Short: "T2/T3 near side: send probes, time the echoed replies, clean up",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if count < 1 {
				return fmt.Errorf("--count must be at least 1")
			}
			if burst {
				if err := checkBurst(count); err != nil {
					return err
				}
			}
			bus, closeFn, err := open()
			if err != nil {
				return err
			}
			defer closeFn()
			ctx, stop := notifyContext(cmd.Context())
			defer stop()
			rep := runProbe(ctx, bus, runOpts{From: from, To: to, Count: count, Burst: burst, Timeout: timeout, Poll: poll, Settle: settle})
			if asJSON {
				_ = emitProbeJSON(cmd.OutOrStdout(), rep)
			} else {
				fmt.Fprintf(cmd.OutOrStdout(), "run=%s mode=%s sent=%d received=%d loss=%d dup=%d send_errors=%d leftover_open=%d p50=%.1fms p95=%.1fms max=%.1fms",
					rep.RunID, rep.Mode, rep.Sent, rep.Received, rep.Loss, rep.Duplicates, rep.SendErrors, rep.Leftover, rep.P50ms, rep.P95ms, rep.Maxms)
				if rep.Mode == "burst" {
					fmt.Fprintf(cmd.OutOrStdout(), " send_rate=%.1f/s drain=%.0fms", rep.SendRate, rep.DrainMs)
				}
				fmt.Fprintln(cmd.OutOrStdout())
				if rep.Error != "" {
					fmt.Fprintf(cmd.OutOrStdout(), "error: %s\n", rep.Error)
				}
			}
			if rep.failed() {
				return fmt.Errorf("probe failed: loss=%d duplicates=%d send_errors=%d leftover=%d", rep.Loss, rep.Duplicates, rep.SendErrors, rep.Leftover)
			}
			return nil
		},
	}
	run.Flags().StringVar(&from, "from", "ra-probe-src", "sender (and reply recipient) agent id")
	run.Flags().StringVar(&to, "to", "ra-probe", "probe lane running echo")
	run.Flags().IntVar(&count, "count", 50, "probe items (burst: max 40)")
	run.Flags().BoolVar(&burst, "burst", false, "send all items back to back, then collect replies")
	run.Flags().DurationVar(&timeout, "timeout", 10*time.Second, "per-item reply timeout (burst: no-progress timeout)")
	run.Flags().DurationVar(&poll, "poll", 50*time.Millisecond, "reply poll interval (the measurement resolution)")
	run.Flags().DurationVar(&settle, "settle", 500*time.Millisecond, "final wait to catch late duplicate replies")
	run.Flags().BoolVar(&asJSON, "json", false, "machine-readable output")

	root.AddCommand(floor, echo, run)
	return root
}

func init() {
	routerCmd.AddCommand(newRouterProbeCmd(openProbeBus, routerstore.Resolve))
}
