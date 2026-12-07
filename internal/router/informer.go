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

	// One process owns this user's status file and pidfile at a time.
	releaseLease, err := acquireInformerLease()
	if err != nil {
		return fmt.Errorf("informer: %w", err)
	}
	defer releaseLease()
	for {
		err := ensureInformerStatusStore()
		if err == nil {
			break
		}
		if !isInformerStatusLockContended(err) {
			return fmt.Errorf("informer: initialize status store: %w", err)
		}
		log.Printf("informer: status store busy; retrying initialization")
		timer := time.NewTimer(time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
	runID, err := beginInformerRun()
	if err != nil {
		return fmt.Errorf("informer: publish run identity: %w", err)
	}

	// Serving at least one lane: publish the pidfile (A32 load-bearing
	// recognition). The no-lane path above returned without writing anything.
	if cleanup, perr := writeInformerPidFile(); perr != nil {
		log.Printf("informer: pidfile not written (not load-bearing-protected): %v", perr)
	} else {
		defer cleanup()
	}

	var wg sync.WaitGroup
	for _, lane := range lanes {
		wg.Add(1)
		go func(l *informerLane) {
			defer wg.Done()
			for ctx.Err() == nil {
				if l.serveOnce(ctx, runID, subscribe) {
					return
				}
				timer := time.NewTimer(time.Second)
				select {
				case <-ctx.Done():
					timer.Stop()
					return
				case <-timer.C:
				}
			}
		}(lane)
	}
	wg.Wait()
	return nil
}

// serveOnce returns false only when setup failed and should be retried.
func (l *informerLane) serveOnce(ctx context.Context, runID string,
	subscribe func(context.Context, string) (<-chan struct{}, error)) bool {
	releaseLane, err := acquireInformerLane(l.agentID)
	if err != nil {
		log.Printf("informer %s: cannot acquire lane ownership: %v", l.agentID, err)
		return false
	}
	defer releaseLane()
	attemptID, err := newRouterOperationID()
	if err != nil {
		log.Printf("informer %s: cannot create subscription identity: %v", l.agentID, err)
		return false
	}
	laneCtx, cancelLane := context.WithCancel(ctx)
	events, err := subscribe(laneCtx, l.agentID)
	if err != nil {
		cancelLane()
		log.Printf("informer %s: subscribe: %v", l.agentID, err)
		return false
	}
	if events == nil {
		cancelLane()
		log.Printf("informer %s: subscription returned no events channel", l.agentID)
		return false
	}
	releaseSub, err := acquireInformerSubscription(l.agentID, attemptID)
	if err != nil {
		cancelLane()
		for range events {
		}
		log.Printf("informer %s: cannot acquire subscription lease: %v", l.agentID, err)
		return false
	}
	var closeSub sync.Once
	releaseOnce := func() { closeSub.Do(releaseSub) }
	defer releaseOnce()
	published := false
	publishServing := func() {
		if published {
			return
		}
		if err := markInformerServingAttempt(l.agentID, runID, attemptID, l.fruitless >= wakeLoopFruitlessQuarantine); err != nil {
			log.Printf("informer %s: cannot publish serving identity: %v", l.agentID, err)
			return
		}
		published = true
	}
	defer func() {
		if err := markInformerStopped(l.agentID, runID); err != nil {
			log.Printf("informer %s: cannot clear serving identity: %v", l.agentID, err)
		}
	}()
	served := l.serve(laneCtx, events, releaseOnce, publishServing)
	// Retain ownership until ListenNotify's FIFO reader has exited.
	cancelLane()
	for range events {
	}
	if l.pendingDelivery != nil && l.pendingDelivery.decided {
		l.flushDeliveryOutcome()
	}
	return served
}

// informerLane is one lane's private dispatch state: the in-flight consumer,
// its scoring, the no-progress backoff and the gate latches. Only the lane's
// own goroutine touches it.
type informerLane struct {
	routerRoot, agentID string
	consumer            *ResolvedConsumer

	run                 *consumerRun
	scored              bool
	fruitless           int
	next                time.Time
	latch               dispatchGateLatch
	quarantinePublished *bool
	pendingDelivery     *informerPendingDelivery
}

type informerPendingDelivery struct {
	id        string
	at        time.Time
	outcome   error
	attempted bool
	decided   bool
}

func (l *informerLane) flushDeliveryOutcome() bool {
	p := l.pendingDelivery
	if p == nil {
		return true
	}
	if !p.decided {
		return false
	}
	if err := completeInformerDelivery(l.agentID, p.id, p.at, p.outcome, p.attempted); err != nil {
		log.Printf("informer %s: delivery outcome remains unresolved: %v", l.agentID, err)
		return false
	}
	l.pendingDelivery = nil
	return true
}

func (l *informerLane) decideDeliveryOutcome(outcome error, attempted bool) {
	p := l.pendingDelivery
	p.at, p.attempted, p.decided = time.Now(), attempted, true
	if outcome != nil {
		message := outcome.Error()
		if len(message) > 4096 {
			message = message[:4096]
		}
		p.outcome = errors.New(message)
	}
	l.flushDeliveryOutcome()
}

func newInformerLane(routerRoot, agentID string, rc *ResolvedConsumer) *informerLane {
	return &informerLane{routerRoot: routerRoot, agentID: agentID, consumer: rc, scored: true}
}

func (l *informerLane) serve(ctx context.Context, events <-chan struct{}, releaseSubscription, publishServing func()) bool {
	// Do not dispatch when the subscription was already closed at startup.
	select {
	case <-ctx.Done():
		return true
	case _, ok := <-events:
		if !ok {
			releaseSubscription()
			return false
		}
	default:
	}
	publishServing()
	run, err := adoptRunningConsumer(l.routerRoot, l.agentID)
	if err != nil {
		log.Printf("informer %s: startup adoption unavailable: %v", l.agentID, err)
		return false
	}
	if run != nil {
		run.depthAtDispatch = -1 // a previous process dispatched it: unknown, scored as progress
		l.run, l.scored = run, false
		log.Printf("informer %s: adopted already-running consumer pid %d from durable marker", l.agentID, run.pid)
	}
	l.publishQuarantine(false)
	l.pass(time.Now())
	for {
		select {
		case <-ctx.Done():
			return true
		case _, ok := <-events:
			if !ok {
				// A dispatch may have raced with subscription closure. Keep the
				// lane and its consumer under the existing periodic backstop.
				log.Printf("informer %s: subscription closed; continuing on periodic backstop", l.agentID)
				releaseSubscription()
				publishServing = nil
				events = nil
				continue
			}
		case <-time.After(informerBackstop):
		}
		if publishServing != nil {
			publishServing()
		}
		l.pass(time.Now())
	}
}

func (l *informerLane) publishQuarantine(held bool) {
	if l.quarantinePublished != nil && *l.quarantinePublished == held {
		return
	}
	if err := recordInformerQuarantine(l.agentID, held); err != nil {
		log.Printf("informer %s: unable to publish quarantine state: %v", l.agentID, err)
		return
	}
	l.quarantinePublished = &held
}

// pass is one evaluation: observe the inbox, score a finished consumer, ask the
// shared gates, and only then admit. It is the informer's whole dispatch policy
// — everything decisive lives in admission.go.
func (l *informerLane) pass(now time.Time) {
	l.publishQuarantine(l.fruitless >= wakeLoopFruitlessQuarantine)
	deliveryResolved := true
	if l.pendingDelivery != nil && l.pendingDelivery.decided {
		deliveryResolved = l.flushDeliveryOutcome()
	} else if l.pendingDelivery != nil {
		if err := abandonUnstartedInformerDelivery(l.agentID, l.pendingDelivery.id); err != nil {
			log.Printf("informer %s: unstarted delivery reconciliation: %v", l.agentID, err)
			_ = reconcileStagedInformerDelivery(l.agentID)
			deliveryResolved = false
		} else {
			l.pendingDelivery = nil
		}
	} else if l.pendingDelivery == nil {
		if err := reconcileStagedInformerDelivery(l.agentID); err != nil {
			log.Printf("informer %s: delivery reconciliation: %v", l.agentID, err)
			deliveryResolved = false
		}
	}
	items, lerr := OpenItems(l.routerRoot, l.agentID)
	tload, terr := LaneTaskLoad(l.routerRoot, l.agentID)
	if terr != nil {
		tload = TaskLoad{}
	}
	_, depth, _ := wakeLoopInboxState(dispatchDepth(len(items), tload), lerr)

	quotaBlocked, qerr := providerQuotaBlocked(l.agentID)
	if qerr != nil {
		log.Printf("informer %s: provider quota state unreadable; dispatch held: %v", l.agentID, qerr)
		return
	}

	// Stall-kill: the wake loop's exact policy (shared applyConsumerStall). l.run
	// is only ever a consumer this lane spawned or adopted from its own marker.
	// The stall reason is not persisted: the informer owns no thread record.
	_ = informerStallFn("informer "+l.agentID, l.run, items, tload, lerr, depth, now, wakeLoopConsumerStall)
	if l.run != nil && !l.run.running() && !l.scored {
		l.scored = true
		tail := ""
		if l.run.tail != nil {
			tail = l.run.tail.String()
		}
		if lerr == nil {
			l.run.observe(items, tload)
		}
		blocked, perr := observeProviderQuotaExit(l.agentID, tail, l.run.err)
		if perr != nil {
			log.Printf("informer %s: persist provider quota hold failed; dispatch held: %v", l.agentID, perr)
			return
		}
		quotaBlocked = quotaBlocked || blocked
		if l.run.acted || madeProgress(l.run.depthAtDispatch, depth) {
			l.fruitless = 0
			l.publishQuarantine(false)
		} else {
			l.fruitless++
			wait := wakeLoopBackoff(l.fruitless, informerBackstop)
			l.next = now.Add(wait)
			log.Printf("informer %s: consumer made NO PROGRESS (depth %d -> %d); backing off %s (%d consecutive)",
				l.agentID, l.run.depthAtDispatch, depth, wait, l.fruitless)
		}
	}

	// Publish lane quarantine without impersonating a registered session.
	if l.fruitless >= wakeLoopFruitlessQuarantine {
		l.publishQuarantine(true)
	}
	if !deliveryResolved {
		return
	}
	if d := informerGateFn(dispatchGateInput{
		RouterRoot: l.routerRoot, AgentID: l.agentID, Depth: depth, InboxErr: lerr,
		QuotaBlocked: quotaBlocked, Consumer: l.consumer, Run: l.run, Scored: l.scored,
		Fruitless: l.fruitless, NextDispatchAllowed: l.next,
	}, &l.latch); !d.Open {
		return
	}

	if l.pendingDelivery == nil {
		id, err := newRouterOperationID()
		if err != nil {
			log.Printf("informer %s: cannot identify delivery operation: %v", l.agentID, err)
			return
		}
		l.pendingDelivery = &informerPendingDelivery{id: id}
	}
	if err := beginInformerDelivery(l.agentID, l.pendingDelivery.id); err != nil {
		log.Printf("informer %s: cannot record pending delivery: %v", l.agentID, err)
		if rerr := reconcileStagedInformerDelivery(l.agentID); rerr != nil {
			log.Printf("informer %s: delivery reconciliation: %v", l.agentID, rerr)
		}
		return
	}
	run, adopted, err := admitConsumer(l.routerRoot, l.agentID, l.consumer)
	if err != nil {
		if run != nil {
			l.trackOwnedConsumer(run, items, tload, depth)
			noteConsumerDispatched(l.agentID, now)
			markErr := markDeliveryAttempted(l.routerRoot, l.agentID)
			l.decideDeliveryOutcome(errors.Join(fmt.Errorf("admission: %w", err), markErr), true)
			log.Printf("informer %s: consumer started with uncertain admission: %v", l.agentID, err)
			return
		}
		l.next = now.Add(dispatchFailureBackoff)
		log.Printf("informer %s: admission failed (depth %d): %v", l.agentID, depth, err)
		l.decideDeliveryOutcome(fmt.Errorf("admission: %w", err), false)
		return
	}
	if adopted {
		l.run, l.scored = run, false
		l.decideDeliveryOutcome(nil, false)
		run.depthAtDispatch = -1
		log.Printf("informer %s: adopted live consumer pid %d (depth %d)", l.agentID, run.pid, depth)
		return
	}
	l.trackOwnedConsumer(run, items, tload, depth)
	noteConsumerDispatched(l.agentID, now)
	log.Printf("informer %s: dispatched consumer pid %d %v (depth %d)", l.agentID, run.pid, l.consumer.Argv, depth)
	l.decideDeliveryOutcome(markDeliveryAttempted(l.routerRoot, l.agentID), true)
}

func (l *informerLane) trackOwnedConsumer(run *consumerRun, items []work.Item, tload TaskLoad, depth int) {
	l.run, l.scored = run, false
	run.depthAtDispatch = depth
	run.observe(items, tload)
	watchOwnedConsumerMarker(l.routerRoot, l.agentID, run, "informer")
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
