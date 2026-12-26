// Package router — informer.go
//
// ADR-065 (Router-Owned Watcher/Informer), rs-37 part B PR 2: the node-side
// informer loop and its delivery marker. EXPERIMENTAL and INERT BY DEFAULT: a
// lane is served only when its registry row sets delivery.informer = true, and
// nothing installs, boots or schedules `sirsi router informer`.
//
// The informer owns NO dispatch policy. Every spawn goes through the shared
// layer in admission.go — dispatchGatesOpen (all gates, including the
// persistent hourly spawn ceiling that RunWakeLoop also reads and writes) and
// admitConsumer (per-agent flock) — so the informer and a wake loop on the
// same lane can never jointly exceed the ceiling or double-spawn.
package router

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/dispatch"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
	"github.com/SirsiMaster/sirsi-pantheon/internal/work"
)

// informerAttestFresh bounds how old a lane-pin attestation may be and still
// authorize a dispatch. Over a RemoteStore the attestation rides on each Wait
// response, and Wait long-polls for routerstore.NotifyPollInterval (15 s), so a
// healthy lane is re-attested at least that often (sooner when work wakes it).
// Two polls tolerates one slow or lost round trip without flapping; the extra
// 30 s covers the woke-backoff pause (cap 20 s) plus one round trip, keeping the
// window at 60 s: worst gap 20+15+10 = 45 s, 15 s of slack. A
// lane that stops hearing the service loses authority within this bound, and
// the service's own 60 s pin cache adds to how fast a retired pin is seen.
const informerAttestFresh = 2*routerstore.NotifyPollInterval + 30*time.Second

// laneAuth is one lane's dispatch authorization over a RemoteStore (ADR-065
// rs-37 B PR 4). The service's Wait attests (enforced, verdict) from the
// bearer it authenticated; the lane may dispatch only on a fresh enforced+match.
// Anything else — old service, enforcement off, unpinned, no machine id,
// mismatch, error, stale — holds NEW dispatch (never a running consumer). nil
// on a local store, where there is no remote authority to ask.
type laneAuth struct {
	agentID string
	kick    chan struct{} // pulsed when authority is gained, so a waiting backlog is not held to the backstop

	mu     sync.Mutex
	reason string    // "" = authorized as of okAt
	okAt   time.Time // receipt of the last enforced+match attestation
	logged string    // last reason reported, for one line per state change
	// reported: the first report has happened. Without it the first GOOD attestation
	// (r == "" == logged) looked like no change and was never logged. It must not feed
	// observe's `gained`, which keys on logged and so never kicks on a first success.
	reported bool
}

func newLaneAuth(agentID string) *laneAuth {
	return &laneAuth{agentID: agentID, kick: make(chan struct{}, 1), reason: "awaiting first attestation from the service"}
}

// attestReason maps one Wait outcome to why dispatch is held ("" = authorized).
func attestReason(att *routerstore.LanePinAttestation, err error) string {
	switch {
	case errors.Is(err, routerstore.ErrLanePinMismatch):
		return "service refused: lane is pinned to a different machine"
	case err != nil:
		return "no attestation: Wait failed" // fixed text, so a flapping error logs once
	case att == nil:
		return "service does not attest lane pins (older service)"
	case !att.Enforced:
		return "lane-pin enforcement is off on the service"
	case att.Verdict != string(routerstore.LanePinMatch):
		return "lane is not pinned to this machine (verdict " + att.Verdict + ")"
	}
	return ""
}

// observe records one Wait outcome (called from the ListenNotify goroutine).
func (a *laneAuth) observe(att *routerstore.LanePinAttestation, err error) {
	now := time.Now()
	r := attestReason(att, err)
	a.mu.Lock()
	gained := r == "" && a.logged != "" // was held (reported), now authorized again
	a.reason = r
	if r == "" {
		a.okAt = now
	}
	a.mu.Unlock()
	a.report(now)
	if gained {
		select {
		case a.kick <- struct{}{}:
		default:
		}
	}
}

// authorized reports whether a dispatch may start now; a stale attestation is a hold.
func (a *laneAuth) authorized(now time.Time) bool { return a.report(now) == "" }

// report returns the effective hold reason and logs / records it once per change.
func (a *laneAuth) report(now time.Time) string {
	a.mu.Lock()
	r := a.reason
	if r == "" && now.Sub(a.okAt) > informerAttestFresh {
		r = "attestation stale: no enforced+match answer within " + informerAttestFresh.String()
	}
	changed := r != a.logged || !a.reported
	a.logged, a.reported = r, true
	a.mu.Unlock()
	if changed {
		if r == "" {
			log.Printf("informer %s: lane-pin attested (enforced, match): new dispatch allowed", a.agentID)
		} else {
			log.Printf("informer %s: new dispatch HELD: %s", a.agentID, r)
		}
		setInformerDispatchHeld(a.agentID, r)
	}
	return r
}

// informerBackstop re-evaluates a lane when no store event arrives, so a
// finished consumer, an expired backoff or a cleared hold is noticed without
// waiting for the next inbound item. A var only so tests can shorten it.
var informerBackstop = DefaultWakeLoopInterval

// informerGateFn is the gate entry point. It is a var ONLY as a test seam (the
// negative control that proves the ceiling test is sensitive to the gate);
// TestInformerReachesSpawnsOnlyThroughSharedAdmission pins its initial value to
// dispatchGatesOpen.
var informerGateFn = dispatchGatesOpen

// informerStallFn is the stall-kill entry point: a var ONLY as a test seam (the
// negative control); TestStallPolicyIsShared pins it to applyConsumerStall.
var informerStallFn = applyConsumerStall

// informerTaskLoadFn reads the lane's ledger load; a var ONLY as a test seam so a
// ledger-only read failure can be exercised with a readable inbox.
var informerTaskLoadFn = LaneTaskLoad

// informerOptedIn reports whether cfg explicitly selects the informer.
// DeliveryStrategyFor derives HOW from type/session-mode and has no "informer"
// value, so selection is the explicit delivery.informer flag.
func informerOptedIn(cfg AgentConfig) bool {
	return cfg.Delivery != nil && cfg.Delivery.Informer
}

// RunInformer serves every opted-in lane in the foreground until ctx ends.
// The event source is the store's existing subscription (ListenNotify); no
// new router verb or endpoint is involved.
func RunInformer(ctx context.Context, routerRoot string) error {
	store, err := routerstore.Resolve()
	if err != nil {
		return fmt.Errorf("router: informer: resolve store: %w", err)
	}
	defer func() { _ = store.Close() }()
	reg, err := LoadRegistry(routerRoot)
	if err != nil {
		return fmt.Errorf("router: informer: load registry: %w", err)
	}
	rs, remote := store.(*routerstore.RemoteStore)
	if !remote {
		return serveInformer(ctx, routerRoot, reg, store.ListenNotify, nil)
	}
	subscribe, authFor := remoteInformerWiring(rs)
	return serveInformer(ctx, routerRoot, reg, subscribe, authFor)
}

// remoteInformerWiring is the service-client side of RunInformer: a client
// (direct or through the relay spool) dispatches for a lane only while the
// service attests, on its Wait answers, that the lane is pinned to this machine
// with enforcement on (laneAuth). serveInformer builds each lane's laneAuth
// (authFor) before it subscribes, on one goroutine, so the map needs no lock.
func remoteInformerWiring(rs *routerstore.RemoteStore) (
	subscribe func(context.Context, string) (<-chan struct{}, error), authFor func(string) *laneAuth) {
	auths := map[string]*laneAuth{}
	authFor = func(id string) *laneAuth { a := newLaneAuth(id); auths[id] = a; return a }
	subscribe = func(ctx context.Context, agent string) (<-chan struct{}, error) {
		return rs.ListenNotifyAttested(ctx, agent, auths[agent].observe)
	}
	return subscribe, authFor
}

// serveInformer starts one lane goroutine per opted-in, dispatchable lane and
// blocks until they stop. With no opted-in lane it returns at once, having
// subscribed to nothing. authFor, when non-nil, gives each lane its remote
// dispatch authorization; nil (a local store) leaves dispatch ungated.
func serveInformer(ctx context.Context, routerRoot string, reg *Registry,
	subscribe func(ctx context.Context, agent string) (<-chan struct{}, error),
	authFor func(agent string) *laneAuth) error {
	ids := make([]string, 0, len(reg.Agents))
	for id := range reg.Agents {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	var lanes []*informerLane
	for _, id := range ids {
		cfg := reg.Agents[id]
		if !informerOptedIn(cfg) {
			continue
		}
		rc, why := ResolveConsumer(cfg, routerRoot)
		if rc == nil || rc.Resident {
			log.Printf("informer %s: opted in but has no dispatchable consumer, not serving: %s", id, why)
			continue
		}
		strategy, serr := DeliveryStrategyFor(cfg)
		if serr != nil {
			log.Printf("informer %s: %v", id, serr)
			continue
		}
		if strategy == StrategySessionMessage {
			log.Printf("informer %s: interactive lane (%s) is never blind-spawned, not serving", id, strategy)
			continue
		}
		l := newInformerLane(routerRoot, id, rc)
		if authFor != nil {
			l.auth = authFor(id)
		}
		lanes = append(lanes, l)
	}
	if len(lanes) == 0 {
		log.Printf("informer: no lane has delivery.informer=true — nothing to serve; exiting (experimental, default off)")
		return nil
	}

	// Serving at least one lane: publish the pidfile (A32 load-bearing
	// recognition). The no-lane path above returned without writing anything.
	if cleanup, perr := writeInformerPidFile(); perr != nil {
		log.Printf("informer: pidfile not written (not load-bearing-protected): %v", perr)
	} else {
		defer cleanup()
	}

	var wg sync.WaitGroup
	for _, l := range lanes {
		events, err := subscribe(ctx, l.agentID)
		if err != nil {
			// Still serve the lane: with a nil channel it runs on the periodic
			// backstop (and, on a remote store, its authority stays unattested, which
			// holds dispatch) rather than being silently unserved.
			log.Printf("informer %s: subscribe: %v; serving on the %s backstop only", l.agentID, err, informerBackstop)
			events = nil
		}
		wg.Add(1)
		go func(l *informerLane) {
			defer wg.Done()
			l.serve(ctx, events)
		}(l)
	}
	wg.Wait()
	return nil
}

// informerLane is one lane's private dispatch state: the in-flight consumer,
// its scoring, the no-progress backoff and the gate latches. Only the lane's
// own goroutine touches it.
type informerLane struct {
	routerRoot, agentID string
	consumer            *ResolvedConsumer
	auth                *laneAuth // nil on a local store; see laneAuth

	run       *consumerRun
	scored    bool
	fruitless int
	uncertain int
	next      time.Time
	latch     dispatchGateLatch
	// quarantinedAt is when this process first saw the gate quarantine the lane;
	// zero when not quarantined. In memory like fruitless, so a restart starts clean.
	quarantinedAt time.Time
	// threadHeld is the reason dispatch is held for want of a wake-loop thread; ""
	// when not held. Kept so a hold logs once per change, not once per pass.
	threadHeld string
}

func newInformerLane(routerRoot, agentID string, rc *ResolvedConsumer) *informerLane {
	return &informerLane{routerRoot: routerRoot, agentID: agentID, consumer: rc, scored: true}
}

func (l *informerLane) serve(ctx context.Context, events <-chan struct{}) {
	// fruitless is in memory, so this process starts unquarantined: a record left by
	// a previous process is stale and must not read as current. If the lane is still
	// wedged it is re-recorded after another run of no-progress dispatches.
	setInformerQuarantine(l.agentID, "")
	var authKick <-chan struct{}           // a nil channel never fires: a local lane has no authority to gain
	setInformerDispatchHeld(l.agentID, "") // a record from a previous process is stale
	if l.auth != nil {
		authKick = l.auth.kick
	}
	if run := adoptRunningConsumer(l.routerRoot, l.agentID); run != nil {
		run.depthAtDispatch = -1 // a previous process dispatched it: unknown, scored as progress
		l.run, l.scored = run, false
		log.Printf("informer %s: adopted already-running consumer pid %d from durable marker", l.agentID, run.pid)
	}
	l.pass(time.Now())
	for {
		select {
		case <-ctx.Done():
			return
		case _, ok := <-events:
			if !ok {
				// The subscription ended while ctx is live. Do not end the lane (it would
				// look healthy and never dispatch again): stay on the periodic backstop.
				// A nil channel never fires, so the select does not spin on the closed one.
				log.Printf("informer %s: event channel closed; serving on the %s backstop only", l.agentID, informerBackstop)
				events = nil
			}
		case <-authKick:
		case <-time.After(informerBackstop):
		}
		l.pass(time.Now())
	}
}

// pass is one evaluation: observe the inbox, score a finished consumer, ask the
// shared gates, and only then admit. It is the informer's whole dispatch policy
// — everything decisive lives in admission.go.
func (l *informerLane) pass(now time.Time) {
	items, lerr := OpenItems(l.routerRoot, l.agentID)
	tload, terr := informerTaskLoadFn(l.routerRoot, l.agentID)
	// A dispatch, a score and a stall all require a complete queue read, exactly as
	// in RunWakeLoop: inbox AND ledger task errors combine into one queueErr.
	var queueErr error
	if lerr != nil {
		queueErr = fmt.Errorf("inbox read failed: %w", lerr)
	}
	if terr != nil {
		tload = TaskLoad{}
		queueErr = errors.Join(queueErr, fmt.Errorf("ledger task read failed: %w", terr))
	}
	_, shown, _ := wakeLoopInboxState(shownDepth(len(items), tload), queueErr)
	_, depth, _ := wakeLoopInboxState(dispatchDepth(len(items), dispatchLoad(tload, l.consumer)), queueErr)
	noteIncompleteQueueRead(l.run, queueErr)

	quotaBlocked, qerr := providerQuotaBlocked(l.agentID)
	if qerr != nil {
		log.Printf("informer %s: provider quota state unreadable; dispatch held: %v", l.agentID, qerr)
		return
	}

	// Stall-kill: the wake loop's exact policy (shared applyConsumerStall). l.run
	// is only ever a consumer this lane spawned or adopted from its own marker.
	// The stall reason is not persisted: the informer owns no thread record.
	_ = informerStallFn("informer "+l.agentID, l.run, items, tload, queueErr, shown, now, wakeLoopConsumerStall,
		func(since time.Time) (time.Time, error) { return laneLeaseRenewal(l.routerRoot, l.agentID, since) })
	// An exit is scored only against a complete queue read (unknown is not "no
	// work"); an incomplete pass leaves it unscored for the next one.
	if l.run != nil && !l.run.running() && !l.scored && queueErr == nil {
		tail := ""
		if l.run.tail != nil {
			tail = l.run.tail.String()
		}
		l.run.observe(items, tload)
		var blocked bool
		var perr error
		var ulNext time.Time
		var usageLimited bool
		if l.run.done != nil && !l.run.outputIncomplete {
			blocked, perr = observeProviderQuotaExit(l.agentID, tail, l.run.err)
			_, ulNext, usageLimited = usageLimitExitAt(l.agentID, tail, l.run.err, l.run.exitedAt)
		}
		if perr != nil {
			log.Printf("informer %s: persist provider quota hold failed; dispatch held: %v", l.agentID, perr)
			return
		}
		l.scored = true
		quotaBlocked = quotaBlocked || blocked
		// The informer publishes no lane state; the log line is its record.
		unknownOutput := l.run.outputIncomplete
		if l.run.done == nil {
			if l.run.acted {
				l.fruitless, l.uncertain = 0, 0
			}
			l.next = now.Add(incompleteOutputBackoff(&l.uncertain, l.fruitless, informerBackstop))
		} else if l.run.acted || madeProgress(l.run.depthAtDispatch, depth) {
			l.fruitless = 0
			l.uncertain = 0
			if usageLimited {
				l.next = ulNext
			} else if unknownOutput {
				l.next = now.Add(incompleteOutputBackoff(&l.uncertain, l.fruitless, informerBackstop))
			}
		} else if usageLimited {
			l.uncertain = 0
			l.next = ulNext // fruitless unchanged
		} else if unknownOutput {
			// The incomplete tail could contain the final refusal diagnostic.
			// Do not turn that uncertainty into a no-progress quarantine.
			l.next = now.Add(incompleteOutputBackoff(&l.uncertain, l.fruitless, informerBackstop))
		} else {
			l.uncertain = 0
			l.fruitless++
			wait := wakeLoopBackoff(l.fruitless, informerBackstop)
			l.next = now.Add(wait)
			log.Printf("informer %s: consumer made NO PROGRESS (depth %d -> %d); backing off %s (%d consecutive)",
				l.agentID, l.run.depthAtDispatch, depth, wait, l.fruitless)
		}
		if unknownOutput {
			log.Printf("informer %s: consumer output incomplete; provider cause unknown", l.agentID)
		}
		if l.run.done == nil {
			log.Printf("informer %s: adopted consumer exited; exit status and output unavailable", l.agentID)
		}
	}

	// ThreadID is empty: the informer owns no thread record and publishes to none
	// (an attended session's or a wake loop's is not ours; a heartbeat would also
	// refresh last_seen_at of a dead one). A quarantine is therefore logged (the
	// gate's once-per-episode "QUARANTINED" line) and recorded in the informer's
	// OWN status file (rs-37 part C), read by `router doctor`. The gate's own
	// verdict (d.Gate) says whether the lane is quarantined; no threshold here.
	d := informerGateFn(dispatchGateInput{
		RouterRoot: l.routerRoot, AgentID: l.agentID, Depth: depth, InboxErr: queueErr,
		QuotaBlocked: quotaBlocked, Consumer: l.consumer, Run: l.run, Scored: l.scored,
		Fruitless: l.fruitless, NextDispatchAllowed: l.next, LogPrefix: "informer " + l.agentID,
	}, &l.latch)
	switch {
	case !d.Open && d.Gate == gateFruitlessQuarantine:
		if l.quarantinedAt.IsZero() {
			l.quarantinedAt = now
			setInformerQuarantine(l.agentID, now.UTC().Format(time.RFC3339))
		}
	case !l.quarantinedAt.IsZero(): // the gate no longer quarantines: recovered
		l.quarantinedAt = time.Time{}
		setInformerQuarantine(l.agentID, "")
	}
	if !d.Open {
		return
	}
	// Remote authorization gates DISPATCH itself, on every path that reaches here
	// (event, start-up and backstop alike). It stops only NEW spawns: a running
	// consumer is never touched, and the stall policy above is unchanged.
	if l.auth != nil && !l.auth.authorized(now) {
		return
	}

	// Bind a fresh copy of the consumer to the lane's live wake-loop thread. The
	// lookup is a store round trip, so it runs only here, once a dispatch is
	// otherwise certain, never on a quiet pass.
	rc, ok := l.consumerWithThread()
	if !ok {
		return
	}
	// The lookup can be slow: authorization is re-read just before the spawn so a
	// stale answer cannot let a dispatch through.
	if l.auth != nil && !l.auth.authorized(time.Now()) {
		return
	}

	run, adopted, err := admitConsumer(l.routerRoot, l.agentID, rc)
	if errors.Is(err, errSlotsBusy) {
		log.Printf("informer %s: dispatch held: %v; will retry", l.agentID, err)
		return
	}
	if err != nil {
		l.next = now.Add(dispatchFailureBackoff)
		log.Printf("informer %s: admission failed (depth %d): %v", l.agentID, depth, err)
		recordInformerPush(l.agentID, fmt.Errorf("admission: %w", err))
		return
	}
	l.run, l.scored = run, false
	if adopted {
		run.depthAtDispatch = -1
		log.Printf("informer %s: adopted live consumer pid %d (depth %d)", l.agentID, run.pid, depth)
		return
	}
	run.depthAtDispatch = depth
	run.observe(items, tload)
	releaseMarkerOnExit(l.routerRoot, l.agentID, run)
	noteConsumerDispatched(l.agentID, "informer "+l.agentID, now)
	log.Printf("informer %s: dispatched consumer pid %d %v (depth %d)", l.agentID, run.pid, rc.Argv, depth)
	recordInformerPush(l.agentID, markDeliveryAttempted(l.routerRoot, l.agentID))
}

// informerThreadFn resolves the thread a dispatched worker runs under. A var ONLY
// as a test seam; production is liveWakeThreadOnThisHost.
var informerThreadFn = liveWakeThreadOnThisHost

// liveWakeThreadOnThisHost returns the id of agentID's newest live wake-loop
// thread on THIS host, or "" when there is none. It reads through the store the
// informer already uses (a RemoteStore through the relay included) and writes
// nothing: it never registers, adopts or heartbeats a thread.
//
// ponytail: the informer borrows the wake loop's thread, so it cannot serve a lane
// whose wake loop is retired; it would have to register a thread of its own first
// (and then own its heartbeat and reaping).
func liveWakeThreadOnThisHost(routerRoot, agentID string) (string, error) {
	reg, err := LoadLiveThreadRegistry(routerRoot)
	if err != nil {
		return "", err
	}
	return newestLiveWakeThread(reg.Threads, agentID, MachineID()), nil
}

// newestLiveWakeThread picks, among threads, the newest record that a wake loop of
// agentID registered on this machine and whose process is alive by OS truth
// (isLiveWatcher: non-terminal, not parked, PID alive for its recorded start). The
// machine match is strict: an empty id on either side is no match, because the
// list may be fabric-wide and a PID is only meaningful in its own host's table.
func newestLiveWakeThread(threads map[string]*Thread, agentID, machine string) string {
	var best *Thread
	for _, t := range threads {
		if t == nil || t.AgentID != agentID || t.Surface != surfaceWorker || t.WakeMechanism != WakeLaunchAgent ||
			machine == "" || t.MachineID != machine || !isLiveWatcher(t) {
			continue
		}
		if best == nil || t.StartedAt.After(best.StartedAt) {
			best = t
		}
	}
	if best == nil {
		return ""
	}
	return best.ThreadID
}

// consumerWithThread returns a fresh copy of the lane's consumer bound to the
// resolved thread; l.consumer stays the unbound template (bindConsumerThread
// rewrites Argv in place, which would freeze the first id for good, and a wake
// loop restart mints a new one). With no thread it returns false and holds, one
// log line and one status record per change, retried on the normal backstop.
//
// A consumer whose argv carries no {{thread}} placeholder is not held: nothing in
// its prompt needs the id, so it keeps the pre-binding behavior of running without
// one, and still gets SIRSI_THREAD_ID whenever a thread exists.
func (l *informerLane) consumerWithThread() (*ResolvedConsumer, bool) {
	id, err := informerThreadFn(l.routerRoot, l.agentID)
	why := ""
	switch {
	case err != nil:
		why = "wake-loop thread lookup failed" // fixed text, so a flapping error logs once
	case id == "":
		why = "no live wake-loop thread on this host"
	}
	rc := *l.consumer
	if why == "" {
		rc.Argv = append([]string(nil), l.consumer.Argv...)
		bindConsumerThread(&rc, id) // Env is rebuilt by setEnv, never shared with the template
		if l.threadHeld != "" {
			log.Printf("informer %s: wake-loop thread %s found: new dispatch resumes", l.agentID, id)
			l.threadHeld = ""
			setInformerDispatchHeld(l.agentID, "")
		}
		return &rc, true
	}
	if !consumerNeedsThread(l.consumer) {
		return &rc, true
	}
	if why != l.threadHeld {
		detail := ""
		if err != nil {
			detail = ": " + err.Error()
		}
		log.Printf("informer %s: new dispatch HELD: %s%s (a worker without a thread id cannot claim tasks)", l.agentID, why, detail)
		l.threadHeld = why
	}
	setInformerDispatchHeld(l.agentID, why) // writes only on a change; re-asserted if another hold cleared it
	return nil, false
}

// consumerNeedsThread reports whether the consumer's argv asks for the thread id.
func consumerNeedsThread(rc *ResolvedConsumer) bool {
	for _, a := range rc.Argv {
		if strings.Contains(a, consumerThreadPlaceholder) {
			return true
		}
	}
	return false
}

// markDeliveryAttempted records the informer's push as a DELIVERY-ATTEMPT only
// (ADR-065 Decision 2 correction): wake_status=wake-attempted, adapter
// "informer", via the same SetWake WakePass uses. It marks only items that have
// no wake status yet, so it never overwrites another adapter's record, and it
// never writes acked_at or read_at — `router acknowledge` is their only writer.
// A marking failure is logged and returned (never retried or fatal: the dispatch
// already happened); the caller publishes it so the doctor shows the lane as
// unreachable rather than delivered.
func markDeliveryAttempted(routerRoot, agentID string) error {
	items, err := OpenItems(routerRoot, agentID)
	if err != nil {
		log.Printf("informer %s: delivery-attempt mark: inbox read failed: %v", agentID, err)
		return fmt.Errorf("mark: inbox read: %w", err)
	}
	var todo []work.Item
	for _, it := range items {
		if it.WakeStatus == "" {
			todo = append(todo, it)
		}
	}
	if len(todo) == 0 {
		return nil
	}
	f, ferr := dispatch.OpenRoot(routerRoot)
	if ferr != nil {
		log.Printf("informer %s: delivery-attempt mark: open store: %v", agentID, ferr)
		return fmt.Errorf("mark: open store: %w", ferr)
	}
	defer func() { _ = f.Close() }()
	ann := work.WakeAnnotation{Status: WakeStatusAttempted, AttemptedAt: time.Now().UTC().Format(time.RFC3339), Adapter: "informer"}
	var errs []error
	for _, it := range todo {
		if werr := f.SetWake(it.ID, ann); werr != nil {
			log.Printf("informer %s: delivery-attempt mark failed for %s: %v", agentID, it.ID, werr)
			errs = append(errs, fmt.Errorf("mark %s: %w", it.ID, werr))
		}
	}
	return errors.Join(errs...)
}
