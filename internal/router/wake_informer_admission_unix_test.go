//go:build unix

package router

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestActualWakeAndInformerShareAdmission(t *testing.T) {
	for _, tc := range []struct {
		name        string
		disableLock bool
		want        int
	}{{"shared admission fences", false, 1}, {"negative control without lock or intent", true, 2}} {
		t.Run(tc.name, func(t *testing.T) {
			SetLoadAvgFn(func() (float64, bool) { return 0.1, true })
			defer SetLoadAvgFn(nil)
			hermeticDispatchDir(t)
			rc, logPath := loggingConsumer(t)
			cfg := AgentConfig{ID: "shared-agent", Type: "worker", Delivery: &DeliveryConfig{Informer: true}, Consumer: ConsumerConfig{Command: []string{rc.Argv[0], consumerAgentPlaceholder}}}
			root := wakeTestRoot(t, cfg)
			dir := scratchHome(t)
			t.Setenv("SIRSI_ROUTER_STORE_WAKE", "0")
			t.Setenv("SIRSI_ROUTER_DB", filepath.Join(root, "unused-store.db"))
			sendItem(t, root, "shared-agent", "fixture work")
			oldHook, oldLock, oldGate := admitAfterAdoptMiss, consumerAdmissionLock, informerGateFn
			oldIntentBypass := consumerIntentTestBypass.Swap(tc.disableLock)
			entered := make(chan struct{}, 2)
			release := make(chan struct{})
			admitAfterAdoptMiss = func() { entered <- struct{}{}; <-release }
			if tc.disableLock {
				consumerAdmissionLock = func(string) (func(), error) { return func() {}, nil }
			}
			informerGateFn = func(dispatchGateInput, *dispatchGateLatch) dispatchDecision { return dispatchDecision{Open: true} }
			defer func() {
				admitAfterAdoptMiss, consumerAdmissionLock, informerGateFn = oldHook, oldLock, oldGate
				consumerIntentTestBypass.Store(oldIntentBypass)
			}()
			ctx, cancel := context.WithCancel(context.Background())
			doneWake := make(chan error, 1)
			go func() { doneWake <- RunWakeLoop(ctx, root, "shared-agent", 40*time.Millisecond) }()
			select {
			case <-entered:
			case <-time.After(8 * time.Second):
				close(release)
				cancel()
				<-doneWake
				t.Fatal("wake loop did not enter admission")
			}
			lane := newInformerLane(root, "shared-agent", rc)
			doneInformer := make(chan struct{})
			go func() { lane.pass(time.Now()); close(doneInformer) }()
			deadline := time.Now().Add(5 * time.Second)
			for readInformerStatus(dir)["shared-agent"].PendingDelivery == "" && time.Now().Before(deadline) {
				time.Sleep(10 * time.Millisecond)
			}
			if readInformerStatus(dir)["shared-agent"].PendingDelivery == "" {
				close(release)
				cancel()
				<-doneWake
				<-doneInformer
				t.Fatal("informer did not reach the admission fence")
			}
			if tc.disableLock {
				select {
				case <-entered:
				case <-time.After(5 * time.Second):
					close(release)
					cancel()
					<-doneWake
					<-doneInformer
					t.Fatal("negative control did not reach concurrent admission")
				}
			}
			close(release)
			<-doneInformer
			if got := spawnCount(logPath, tc.want); got != tc.want {
				cancel()
				<-doneWake
				t.Fatalf("actual wake + informer spawned %d, want %d", got, tc.want)
			}
			if got := recentDispatchCount("shared-agent", time.Now(), time.Hour); got != tc.want {
				cancel()
				<-doneWake
				t.Fatalf("dispatch ledger counted %d, want %d", got, tc.want)
			}
			if !tc.disableLock && (lane.run == nil || lane.run.done != nil) {
				cancel()
				<-doneWake
				t.Fatal("informer did not adopt the wake loop's live consumer")
			}
			cancel()
			if err := <-doneWake; err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestWakeLoopKeepsConsumerWhenMarkerDurabilityIsUncertain(t *testing.T) {
	SetLoadAvgFn(func() (float64, bool) { return 0.1, true })
	defer SetLoadAvgFn(nil)
	hermeticDispatchDir(t)
	rc, logPath := loggingConsumer(t)
	cfg := AgentConfig{ID: "uncertain-agent", Type: "worker", Consumer: ConsumerConfig{Command: []string{rc.Argv[0], consumerAgentPlaceholder}}}
	root := wakeTestRoot(t, cfg)
	t.Setenv("SIRSI_ROUTER_STORE_WAKE", "0")
	t.Setenv("SIRSI_ROUTER_DB", filepath.Join(root, "unused-store.db"))
	sendItem(t, root, "uncertain-agent", "fixture work")
	oldSync := getConsumerMarkerSyncFn()
	defer setConsumerMarkerSyncFn(oldSync)
	setConsumerMarkerSyncFn(func(string) error { return errors.New("synthetic directory sync failure") })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- RunWakeLoop(ctx, root, "uncertain-agent", 40*time.Millisecond) }()
	if got := spawnCount(logPath, 1); got != 1 {
		cancel()
		<-done
		t.Fatalf("spawns=%d, want one", got)
	}
	if _, err := os.Stat(consumerPIDFilePath(root, "uncertain-agent")); err != nil {
		cancel()
		<-done
		t.Fatalf("published marker missing: %v", err)
	}
	time.Sleep(200 * time.Millisecond)
	if got := spawnCount(logPath, 0); got != 1 {
		cancel()
		<-done
		t.Fatalf("spawns after sync failure=%d, want one", got)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestWakeAndInformerFenceStartedConsumerAfterMarkerFailure(t *testing.T) {
	SetLoadAvgFn(func() (float64, bool) { return 0.1, true })
	defer SetLoadAvgFn(nil)
	hermeticDispatchDir(t)
	rc, logPath := loggingConsumer(t)
	cfg := AgentConfig{ID: "failed-marker-agent", Type: "worker", Delivery: &DeliveryConfig{Informer: true}, Consumer: ConsumerConfig{Command: []string{rc.Argv[0], consumerAgentPlaceholder}}}
	root := wakeTestRoot(t, cfg)
	dir := scratchHome(t)
	t.Setenv("SIRSI_ROUTER_STORE_WAKE", "0")
	t.Setenv("SIRSI_ROUTER_DB", filepath.Join(root, "unused-store.db"))
	sendItem(t, root, "failed-marker-agent", "fixture work")
	oldHook := getConsumerMarkerBeforeRenameFn()
	defer setConsumerMarkerBeforeRenameFn(oldHook)
	entered, release := make(chan struct{}), make(chan struct{})
	setConsumerMarkerBeforeRenameFn(func() error { close(entered); <-release; return errors.New("synthetic marker failure") })
	oldGate := informerGateFn
	informerGateFn = func(dispatchGateInput, *dispatchGateLatch) dispatchDecision { return dispatchDecision{Open: true} }
	defer func() { informerGateFn = oldGate }()
	ctx, cancel := context.WithCancel(context.Background())
	doneWake := make(chan error, 1)
	go func() { doneWake <- RunWakeLoop(ctx, root, "failed-marker-agent", 40*time.Millisecond) }()
	select {
	case <-entered:
	case <-time.After(8 * time.Second):
		close(release)
		cancel()
		<-doneWake
		t.Fatal("wake loop did not reach marker publication")
	}
	lane := newInformerLane(root, "failed-marker-agent", rc)
	doneInformer := make(chan struct{})
	go func() { lane.pass(time.Now()); close(doneInformer) }()
	deadline := time.Now().Add(5 * time.Second)
	for readInformerStatus(dir)["failed-marker-agent"].PendingDelivery == "" && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if readInformerStatus(dir)["failed-marker-agent"].PendingDelivery == "" {
		close(release)
		cancel()
		<-doneWake
		<-doneInformer
		t.Fatal("informer did not reach admission")
	}
	close(release)
	<-doneInformer
	if got := spawnCount(logPath, 1); got != 1 {
		cancel()
		<-doneWake
		t.Fatalf("consumers started=%d, want 1", got)
	}
	if _, err := os.Stat(consumerIntentPath(root, "failed-marker-agent")); err != nil {
		cancel()
		<-doneWake
		t.Fatalf("uncertain intent missing: %v", err)
	}
	if got := recentDispatchCount("failed-marker-agent", time.Now(), time.Hour); got != 1 {
		cancel()
		<-doneWake
		t.Fatalf("spawn ledger count=%d, want 1", got)
	}
	if lane.run != nil {
		cancel()
		<-doneWake
		t.Fatal("informer started or adopted over unresolved intent")
	}
	status := readInformerStatus(dir)["failed-marker-agent"]
	if status.LastDeliveryAttempted || !strings.Contains(status.LastDeliveryError, "intent remains unresolved") {
		cancel()
		<-doneWake
		t.Fatalf("informer admission outcome incorrect: %+v", status)
	}
	cancel()
	if err := <-doneWake; err != nil {
		t.Fatal(err)
	}
}
