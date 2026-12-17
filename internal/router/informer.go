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
	"sync"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/dispatch"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
	"github.com/SirsiMaster/sirsi-pantheon/internal/work"
)

// ErrInformerRemoteBackendUnsupported is RunInformer's refusal when its
// resolved store is a *routerstore.RemoteStore — this process is a client of a
// router service elsewhere, not the authoritative backend host. No
// authenticated per-host dispatch-authorization channel exists yet (ADR-065/067
// Decision-6), so running the subscribe/dispatch loop here would accept an
// unauthenticated cross-host push. Refuse before subscribing to any lane. A
// later PR in this series replaces the refusal.
var ErrInformerRemoteBackendUnsupported = errors.New(
	"router: informer: RemoteStore backend unsupported in Phase 1 — no authenticated per-host " +
		"dispatch-authorization channel exists yet (ADR-065/067 Decision-6); refusing rather than " +
		"running unauthorized cross-host dispatch")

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
	if _, remote := store.(*routerstore.RemoteStore); remote {
		log.Printf("informer: %v", ErrInformerRemoteBackendUnsupported)
		return ErrInformerRemoteBackendUnsupported
	}
	reg, err := LoadRegistry(routerRoot)
	if err != nil {
		return fmt.Errorf("router: informer: load registry: %w", err)
	}
	return serveInformer(ctx, routerRoot, reg, store.ListenNotify)
}

// serveInformer starts one lane goroutine per opted-in, dispatchable lane and
// blocks until they stop. With no opted-in lane it returns at once, having
// subscribed to nothing.
func serveInformer(ctx context.Context, routerRoot string, reg *Registry,
	subscribe func(ctx context.Context, agent string) (<-chan struct{}, error)) error {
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
		lanes = append(lanes, newInformerLane(routerRoot, id, rc))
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
			log.Printf("informer %s: subscribe: %v", l.agentID, err)
			continue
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

	run       *consumerRun
	scored    bool
	fruitless int
	next      time.Time
	latch     dispatchGateLatch
	// quarantinedAt is when this process first saw the gate quarantine the lane;
	// zero when not quarantined. In memory like fruitless, so a restart starts clean.
	quarantinedAt time.Time
}

func newInformerLane(routerRoot, agentID string, rc *ResolvedConsumer) *informerLane {
	return &informerLane{routerRoot: routerRoot, agentID: agentID, consumer: rc, scored: true}
}

func (l *informerLane) serve(ctx context.Context, events <-chan struct{}) {
	// fruitless is in memory, so this process starts unquarantined: a record left by
	// a previous process is stale and must not read as current. If the lane is still
	// wedged it is re-recorded after another run of no-progress dispatches.
	setInformerQuarantine(l.agentID, "")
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
				return
			}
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
	_ = informerStallFn("informer "+l.agentID, l.run, items, tload, queueErr, shown, now, wakeLoopConsumerStall)
	// An exit is scored only against a complete queue read (unknown is not "no
	// work"); an incomplete pass leaves it unscored for the next one.
	if l.run != nil && !l.run.running() && !l.scored && queueErr == nil {
		tail := ""
		if l.run.tail != nil {
			tail = l.run.tail.String()
		}
		l.run.observe(items, tload)
		blocked, perr := observeProviderQuotaExit(l.agentID, tail, l.run.err)
		if perr != nil {
			log.Printf("informer %s: persist provider quota hold failed; dispatch held: %v", l.agentID, perr)
			return
		}
		l.scored = true
		quotaBlocked = quotaBlocked || blocked
		// The informer publishes no lane state; the log line is its record.
		_, ulNext, usageLimited := usageLimitExit(l.agentID, tail, l.run.err)
		if l.run.acted || madeProgress(l.run.depthAtDispatch, depth) {
			l.fruitless = 0
			if usageLimited {
				l.next = ulNext
			}
		} else if usageLimited {
			l.next = ulNext // fruitless unchanged
		} else {
			l.fruitless++
			wait := wakeLoopBackoff(l.fruitless, informerBackstop)
			l.next = now.Add(wait)
			log.Printf("informer %s: consumer made NO PROGRESS (depth %d -> %d); backing off %s (%d consecutive)",
				l.agentID, l.run.depthAtDispatch, depth, wait, l.fruitless)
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
		Fruitless: l.fruitless, NextDispatchAllowed: l.next,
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

	run, adopted, err := admitConsumer(l.routerRoot, l.agentID, l.consumer)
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
	go func(r *consumerRun) {
		<-r.done
		clearConsumerPIDFile(l.routerRoot, l.agentID)
	}(run)
	noteConsumerDispatched(l.agentID, now)
	log.Printf("informer %s: dispatched consumer pid %d %v (depth %d)", l.agentID, run.pid, l.consumer.Argv, depth)
	recordInformerPush(l.agentID, markDeliveryAttempted(l.routerRoot, l.agentID))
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
