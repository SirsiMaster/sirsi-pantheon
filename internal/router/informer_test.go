//go:build unix

package router

import (
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// informerEnv is an all-gates-open scratch host with the legacy file store, so
// items written with writeItem are what OpenItems reads.
func informerEnv(t *testing.T) string {
	t.Helper()
	root := openGateEnv(t)
	t.Setenv("SIRSI_ROUTER_STORE_WAKE", "0")
	t.Setenv("SIRSI_ROUTER_DB", filepath.Join(root, "unused-store.db"))
	return root
}

// loggingConsumer appends its pid to a log then sleeps, so a spawn is countable.
func loggingConsumer(t *testing.T) (*ResolvedConsumer, string) {
	t.Helper()
	logPath := filepath.Join(t.TempDir(), "spawns.log")
	rc := admissionConsumer(t, "echo $$ >> "+logPath+"\nexec sleep 30")
	t.Cleanup(func() {
		for _, pid := range spawnPIDs(logPath) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	return rc, logPath
}

func spawnPIDs(logPath string) (pids []int) {
	b, _ := os.ReadFile(logPath)
	for _, l := range strings.Fields(string(b)) {
		if p, err := strconv.Atoi(l); err == nil {
			pids = append(pids, p)
		}
	}
	return pids
}

// spawnCount waits for at least `min` spawns (up to 3s), then settles so a
// slower extra spawn is still counted, and returns the final count.
func spawnCount(logPath string, min int) int {
	deadline := time.Now().Add(3 * time.Second)
	for len(spawnPIDs(logPath)) < min && time.Now().Before(deadline) {
		time.Sleep(25 * time.Millisecond)
	}
	time.Sleep(600 * time.Millisecond)
	return len(spawnPIDs(logPath))
}

func registryOf(agents ...AgentConfig) *Registry {
	r := &Registry{Agents: map[string]AgentConfig{}}
	for _, a := range agents {
		r.Agents[a.ID] = a
	}
	return r
}

func informerCfg(id string, d *DeliveryConfig) AgentConfig {
	return AgentConfig{
		ID: id, Type: "codex", Delivery: d,
		Consumer: ConsumerConfig{Command: []string{"/bin/sh", "-c", "exit 0 # {{agent}}"}},
	}
}

func testInformerEvents(ctx context.Context) <-chan struct{} {
	ch := make(chan struct{})
	go func() { <-ctx.Done(); close(ch) }()
	return ch
}

func TestServeInformer_OnlyOptedInLanesAreServed(t *testing.T) {
	tests := []struct {
		name     string
		cfgs     []AgentConfig
		wantSubs int
	}{
		{"empty registry", nil, 0},
		{"no delivery block", []AgentConfig{informerCfg("a", nil)}, 0},
		{"delivery without informer", []AgentConfig{informerCfg("a", &DeliveryConfig{})}, 0},
		{"informer explicitly false", []AgentConfig{informerCfg("a", &DeliveryConfig{Informer: false})}, 0},
		{"one opted in of two", []AgentConfig{informerCfg("a", nil), informerCfg("b", &DeliveryConfig{Informer: true})}, 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			root := informerEnv(t)
			// Open items on every lane: opt-in, not work, decides who is served.
			for _, c := range tc.cfgs {
				writeItem(t, root, "20261207-000001-"+c.ID, "owner", c.ID, "open", "open", time.Now().UTC(), time.Time{})
			}
			var mu sync.Mutex
			var subbed []string
			subscribe := func(ctx context.Context, agent string) (<-chan struct{}, error) {
				mu.Lock()
				subbed = append(subbed, agent)
				mu.Unlock()
				return testInformerEvents(ctx), nil
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- serveInformer(ctx, root, registryOf(tc.cfgs...), subscribe) }()
			if tc.wantSubs == 0 {
				select {
				case err := <-done:
					if err != nil {
						t.Fatalf("serveInformer: %v", err)
					}
				case <-time.After(2 * time.Second):
					t.Fatal("serveInformer with no opted-in lane must return immediately")
				}
			} else {
				time.Sleep(200 * time.Millisecond)
				cancel()
				if err := <-done; err != nil {
					t.Fatalf("serveInformer: %v", err)
				}
			}
			mu.Lock()
			defer mu.Unlock()
			if len(subbed) != tc.wantSubs {
				t.Fatalf("subscriptions = %v, want %d", subbed, tc.wantSubs)
			}
			if tc.wantSubs == 1 && subbed[0] != "b" {
				t.Fatalf("served %v, want only the opted-in lane b", subbed)
			}
		})
	}
}

// A lane that is not opted in is never spawned for, whatever its inbox holds:
// drive the real RunInformer-side selection with a consumer that logs spawns.
func TestServeInformer_NotOptedInLaneNeverSpawns(t *testing.T) {
	root := informerEnv(t)
	rc, logPath := loggingConsumer(t)
	writeItem(t, root, "20261207-000002-x", "owner", "idle-lane", "open", "open", time.Now().UTC(), time.Time{})
	cfg := AgentConfig{ID: "idle-lane", Type: "codex", Consumer: ConsumerConfig{Command: []string{rc.Argv[0], "idle-lane"}}}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = serveInformer(ctx, root, registryOf(cfg), func(context.Context, string) (<-chan struct{}, error) {
		t.Error("subscribed for a lane that is not opted in")
		return make(chan struct{}), nil
	})
	if n := spawnCount(logPath, 1); n != 0 {
		t.Fatalf("%d spawns for a lane that is not opted in", n)
	}
}

// NC6: the wake loop's admission and the informer racing on one lane yield
// exactly ONE spawn; with both the lock and intent disabled, TWO.
func TestInformer_NC6_RacingWakeAdmissionSpawnsOnce(t *testing.T) {
	for _, tc := range []struct {
		name         string
		lockDisabled bool
		want         int
	}{
		{"flock held", false, 1},
		{"negative control: both admission fences disabled", true, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := informerEnv(t)
			rc, logPath := loggingConsumer(t)
			writeItem(t, root, "20261207-000003-r", "owner", "race-agent", "open", "open", time.Now().UTC(), time.Time{})

			oldGrace, oldHook, oldLock := consumerKillGrace, admitAfterAdoptMiss, consumerAdmissionLock
			oldIntentBypass := consumerIntentTestBypass.Swap(tc.lockDisabled)
			consumerKillGrace = 200 * time.Millisecond
			admitAfterAdoptMiss = func() { time.Sleep(150 * time.Millisecond) }
			if tc.lockDisabled {
				consumerAdmissionLock = func(string) (func(), error) { return func() {}, nil }
			}
			defer func() {
				consumerAdmissionLock, admitAfterAdoptMiss, consumerKillGrace = oldLock, oldHook, oldGrace
				consumerIntentTestBypass.Store(oldIntentBypass)
			}()

			lane := newInformerLane(root, "race-agent", rc)
			start := make(chan struct{})
			var wg sync.WaitGroup
			wg.Add(2)
			go func() { defer wg.Done(); <-start; lane.pass(time.Now()) }()
			go func() { // RunWakeLoop's own admission call
				defer wg.Done()
				<-start
				if _, _, err := admitConsumer(root, "race-agent", rc); err != nil {
					t.Errorf("wake admitConsumer: %v", err)
				}
			}()
			close(start)
			wg.Wait()
			if got := spawnCount(logPath, tc.want); got != tc.want {
				t.Fatalf("informer + wake admission racing spawned %d consumers, want %d", got, tc.want)
			}
		})
	}
}

// The persistent hourly ceiling is shared with the wake loop: once reached the
// informer does not spawn. Negative control: bypassing dispatchGatesOpen through
// the seam makes the very same state spawn, proving the test sees the gate.
func TestInformer_SpawnCeilingHonoured(t *testing.T) {
	for _, tc := range []struct {
		name   string
		bypass bool
		want   int
	}{
		{"gate in place", false, 0},
		{"negative control: gate bypassed", true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := informerEnv(t)
			rc, logPath := loggingConsumer(t)
			writeItem(t, root, "20261207-000004-c", "owner", "cap-agent", "open", "open", time.Now().UTC(), time.Time{})
			for i := 0; i < wakeLoopMaxSpawnsPerHour; i++ {
				if err := recordDispatch("cap-agent", time.Now()); err != nil {
					t.Fatal(err)
				}
			}
			if tc.bypass {
				old := informerGateFn
				informerGateFn = func(dispatchGateInput, *dispatchGateLatch) dispatchDecision { return dispatchDecision{Open: true} }
				defer func() { informerGateFn = old }()
			}
			lane := newInformerLane(root, "cap-agent", rc)
			lane.pass(time.Now())
			if got := spawnCount(logPath, tc.want); got != tc.want {
				t.Fatalf("spawns at the ceiling = %d, want %d", got, tc.want)
			}
		})
	}
}

// A real pass with open gates records the dispatch in the shared ledger, so the
// wake loop sees the informer's spawns against the same ceiling.
func TestInformer_SpawnIsRecordedInSharedCeilingLedger(t *testing.T) {
	root := informerEnv(t)
	rc, logPath := loggingConsumer(t)
	writeItem(t, root, "20261207-000005-l", "owner", "ledger-agent", "open", "open", time.Now().UTC(), time.Time{})
	newInformerLane(root, "ledger-agent", rc).pass(time.Now())
	if got := spawnCount(logPath, 1); got != 1 {
		t.Fatalf("spawns = %d, want 1", got)
	}
	if n := recentDispatchCount("ledger-agent", time.Now(), time.Hour); n != 1 {
		t.Fatalf("shared dispatch ledger holds %d, want 1", n)
	}
}

func TestInformerKeepsConsumerWhenMarkerDurabilityIsUncertain(t *testing.T) {
	root := informerEnv(t)
	dir := scratchHome(t)
	rc, logPath := loggingConsumer(t)
	writeItem(t, root, "20261207-000119-uncertain", "owner", "uncertain-agent", "open", "open", time.Now().UTC(), time.Time{})
	oldSync := getConsumerMarkerSyncFn()
	defer setConsumerMarkerSyncFn(oldSync)
	setConsumerMarkerSyncFn(func(string) error { return errors.New("synthetic directory sync failure") })
	lane := newInformerLane(root, "uncertain-agent", rc)
	lane.pass(time.Now())
	if lane.run == nil || lane.run.done == nil || !lane.run.running() {
		t.Fatal("started consumer was not retained")
	}
	if got := spawnCount(logPath, 1); got != 1 {
		t.Fatalf("spawns=%d, want one", got)
	}
	status := readInformerStatus(dir)["uncertain-agent"]
	if status.OK || !strings.Contains(status.LastErr, "durability is uncertain") {
		t.Fatalf("uncertain result not recorded: %+v", status)
	}
	lane.pass(time.Now())
	if got := spawnCount(logPath, 0); got != 1 {
		t.Fatalf("started %d consumers after uncertain publication", got)
	}
}

func TestInformerReportsAdmissionFailureWithoutClaimingDeliveryAttempt(t *testing.T) {
	root := informerEnv(t)
	dir := scratchHome(t)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, informerPidFile), []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
		t.Fatal(err)
	}
	fakeProcs(t, CensusProc{PID: os.Getpid(), Command: "sirsi router informer"})
	runID, err := beginInformerRun()
	if err != nil {
		t.Fatal(err)
	}
	if err := markInformerServing("uncertain-agent", runID); err != nil {
		t.Fatal(err)
	}
	release, err := acquireInformerSubscription("uncertain-agent", runID)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if err := os.WriteFile(consumerPIDFilePath(root, "uncertain-agent"), []byte("invalid\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rc, logPath := loggingConsumer(t)
	writeItem(t, root, "20261207-000120-no-admit", "owner", "uncertain-agent", "open", "open", time.Now().UTC(), time.Time{})
	oldGate := informerGateFn
	informerGateFn = func(dispatchGateInput, *dispatchGateLatch) dispatchDecision { return dispatchDecision{Open: true} }
	defer func() { informerGateFn = oldGate }()
	newInformerLane(root, "uncertain-agent", rc).pass(time.Now())
	status := readInformerStatus(dir)["uncertain-agent"]
	if status.LastDeliveryAttempted || status.LastDeliveryError == "" || status.Failures != 0 {
		t.Fatalf("admission failure misclassified: %+v", status)
	}
	if n := spawnCount(logPath, 0); n != 0 {
		t.Fatalf("started %d consumers with invalid marker", n)
	}
	got := strings.Join(InformerFindings(registryOf(informerCfg("uncertain-agent", &DeliveryConfig{Informer: true}))), "\n")
	if !strings.Contains(got, "admission failed before delivery") {
		t.Fatalf("admission failure not reported: %s", got)
	}
}

func TestInformerDoesNotDispatchWithoutPendingOutcomeFence(t *testing.T) {
	root := informerEnv(t)
	oldGate := informerGateFn
	informerGateFn = func(dispatchGateInput, *dispatchGateLatch) dispatchDecision { return dispatchDecision{Open: true} }
	defer func() { informerGateFn = oldGate }()
	dir := scratchHome(t)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	oldWriteHook := getInformerBeforeWriteFn()
	defer setInformerBeforeWriteFn(oldWriteHook)
	setInformerBeforeWriteFn(func() error { return errors.New("synthetic status write failure") })
	rc, logPath := loggingConsumer(t)
	writeItem(t, root, "20261207-000116-fence", "owner", "fenced-agent", "open", "open", time.Now().UTC(), time.Time{})
	lane := newInformerLane(root, "fenced-agent", rc)
	lane.pass(time.Now())
	if got := spawnCount(logPath, 0); got != 0 {
		t.Fatalf("started %d consumers without a durable pending record", got)
	}
	if lane.pendingDelivery == nil || lane.pendingDelivery.decided {
		t.Fatal("failed preflight did not retain its operation identity")
	}
}

func TestInformerReconcilesStagedOutcomeWhenNoDispatchIsEligible(t *testing.T) {
	root := informerEnv(t)
	dir := scratchHome(t)
	if err := beginInformerDelivery("lane-a", "staged"); err != nil {
		t.Fatal(err)
	}
	if _, err := stageInformerDelivery("lane-a", "staged", time.Now(), os.ErrPermission, true); err != nil {
		t.Fatal(err)
	}
	// No inbox item or consumer exists: recovery must not require a new dispatch.
	lane := newInformerLane(root, "lane-a", nil)
	lane.pass(time.Now())
	status := readInformerStatus(dir)["lane-a"]
	if status.PendingDelivery != "" || status.Failures != 1 || status.LastDeliveryID != "staged" {
		t.Fatalf("staged outcome not recovered: %+v", status)
	}
}

func TestInformerRetriesAmbiguousFenceBeforeDispatch(t *testing.T) {
	root := informerEnv(t)
	dir := scratchHome(t)
	oldGate := informerGateFn
	informerGateFn = func(dispatchGateInput, *dispatchGateLatch) dispatchDecision { return dispatchDecision{Open: true} }
	defer func() { informerGateFn = oldGate }()
	oldHook := getInformerAfterRenameFn()
	defer setInformerAfterRenameFn(oldHook)
	rc, logPath := loggingConsumer(t)
	writeItem(t, root, "20261207-000117-ambiguous", "owner", "lane-a", "open", "open", time.Now().UTC(), time.Time{})
	lane := newInformerLane(root, "lane-a", rc)
	setInformerAfterRenameFn(func() error { return errors.New("synthetic directory sync failure") })
	lane.pass(time.Now())
	if lane.pendingDelivery == nil || lane.pendingDelivery.decided || spawnCount(logPath, 0) != 0 {
		t.Fatal("ambiguous fence allowed admission or lost its operation")
	}
	id := lane.pendingDelivery.id
	if got := readInformerStatus(dir)["lane-a"].PendingDelivery; got != id {
		t.Fatalf("visible fence=%q, want %q", got, id)
	}
	setInformerAfterRenameFn(nil)
	informerGateFn = func(dispatchGateInput, *dispatchGateLatch) dispatchDecision { return dispatchDecision{Open: false} }
	lane.pass(time.Now())
	if lane.pendingDelivery != nil || readInformerStatus(dir)["lane-a"].PendingDelivery != "" || spawnCount(logPath, 0) != 0 {
		t.Fatal("known-unstarted fence was not retired while the gate was closed")
	}
	informerGateFn = func(dispatchGateInput, *dispatchGateLatch) dispatchDecision { return dispatchDecision{Open: true} }
	lane.pass(time.Now())
	if n := spawnCount(logPath, 1); n != 1 {
		t.Fatalf("same-process fence retry started %d consumers, want one", n)
	}
	if got := readInformerStatus(dir)["lane-a"]; got.PendingDelivery != "" || got.LastDeliveryID == "" || got.LastDeliveryID == id {
		t.Fatalf("unstarted operation was not retired before the new delivery: %+v", got)
	}
}

func TestInformerDoesNotReplayUnstagedOperationAfterWriterExit(t *testing.T) {
	if os.Getenv("SIRSI_TEST_UNSTAGED_DELIVERY_CHILD") == "1" {
		if err := beginInformerDelivery("lane-a", "prior-op"); err != nil {
			t.Fatal(err)
		}
		return
	}
	root := informerEnv(t)
	dir := scratchHome(t)
	cmd := exec.Command(os.Args[0], "-test.run=^TestInformerDoesNotReplayUnstagedOperationAfterWriterExit$")
	cmd.Env = append(os.Environ(), "SIRSI_TEST_UNSTAGED_DELIVERY_CHILD=1")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("fixture writer: %v: %s", err, output)
	}
	oldGate := informerGateFn
	informerGateFn = func(dispatchGateInput, *dispatchGateLatch) dispatchDecision { return dispatchDecision{Open: true} }
	defer func() { informerGateFn = oldGate }()
	rc, logPath := loggingConsumer(t)
	writeItem(t, root, "20261207-000118-prior", "owner", "lane-a", "open", "open", time.Now().UTC(), time.Time{})
	lane := newInformerLane(root, "lane-a", rc)
	lane.pass(time.Now())
	if got := readInformerStatus(dir)["lane-a"].PendingDelivery; got != "prior-op" || spawnCount(logPath, 0) != 0 {
		t.Fatalf("prior unknown operation was cleared or replayed: pending=%q", got)
	}
}

// NC5: the marker is written only for items with no wake status, and nothing
// the informer writes ever carries acked_at or read_at.
func TestMarkDeliveryAttempted_NC5(t *testing.T) {
	root := informerEnv(t)
	now := time.Now().UTC()
	writeItem(t, root, "20261207-000006-a", "owner", "nc5-agent", "fresh a", "open", now, time.Time{})
	writeItem(t, root, "20261207-000006-b", "owner", "nc5-agent", "fresh b", "open", now, time.Time{})
	prior := "---\nfrom: \"owner\"\nto: \"nc5-agent\"\ntitle: \"already attempted\"\nstatus: open\nopened: " + now.Format(time.RFC3339) +
		"\nwake_status: \"wake-attempted\"\nwake_attempted_at: \"2026-01-01T00:00:00Z\"\nwake_adapter: \"cli-spawn\"\n---\n\n## Instructions\n\nx\n"
	if err := os.WriteFile(filepath.Join(root, "items", "20261207-000006-c.md"), []byte(prior), 0o644); err != nil {
		t.Fatal(err)
	}

	markDeliveryAttempted(root, "nc5-agent")

	items, err := OpenItems(root, "nc5-agent")
	if err != nil || len(items) != 3 {
		t.Fatalf("OpenItems: %d items, err=%v", len(items), err)
	}
	for _, it := range items {
		if it.AckedAt != "" {
			t.Errorf("%s: acked_at=%q written by the informer", it.ID, it.AckedAt)
		}
		switch {
		case strings.HasSuffix(it.ID, "-c"):
			if it.WakeAdapter != "cli-spawn" || it.WakeAttemptedAt != "2026-01-01T00:00:00Z" {
				t.Errorf("%s: existing wake status overwritten: adapter=%q at=%q", it.ID, it.WakeAdapter, it.WakeAttemptedAt)
			}
		default:
			if it.WakeStatus != WakeStatusAttempted || it.WakeAdapter != "informer" || it.WakeAttemptedAt == "" {
				t.Errorf("%s: marker missing: status=%q adapter=%q at=%q", it.ID, it.WakeStatus, it.WakeAdapter, it.WakeAttemptedAt)
			}
		}
	}
	files, _ := filepath.Glob(filepath.Join(root, "items", "*.md"))
	for _, f := range files {
		b, _ := os.ReadFile(f)
		if s := string(b); strings.Contains(s, "acked_at") || strings.Contains(s, "read_at") {
			t.Errorf("%s carries acked_at/read_at after the informer marked it", filepath.Base(f))
		}
	}
}

func TestRunInformer_RemoteStoreBackendRefused(t *testing.T) {
	root := t.TempDir()
	t.Setenv("SIRSI_ROUTER_URL", "http://127.0.0.1:0") // never dialed
	t.Setenv("SIRSI_ROUTER_TOKEN", "test-token")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := RunInformer(ctx, root); !errors.Is(err, ErrInformerRemoteBackendUnsupported) {
		t.Fatalf("RunInformer on a RemoteStore: err=%v, want ErrInformerRemoteBackendUnsupported", err)
	}
}

// Positive control for the refusal: a local backend with no opted-in lane
// returns nil at once.
func TestRunInformer_LocalBackendNoLanesReturnsNil(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("SIRSI_ROUTER_DB", filepath.Join(root, "local.db"))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := RunInformer(ctx, root); err != nil {
		t.Fatalf("RunInformer, local backend, empty registry: %v", err)
	}
}

// Gate coverage: the informer reaches a spawn only via dispatchGatesOpen (through
// the pinned seam) + admitConsumer, and contains no gate or spawn primitive of
// its own.
func TestInformerReachesSpawnsOnlyThroughSharedAdmission(t *testing.T) {
	f := parseRouterFile(t, "informer.go")

	// The seam must be initialized to the real gate function.
	pinned := false
	for _, d := range f.Decls {
		gd, ok := d.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, s := range gd.Specs {
			if vs, ok := s.(*ast.ValueSpec); ok && len(vs.Names) == 1 && vs.Names[0].Name == "informerGateFn" &&
				len(vs.Values) == 1 {
				if id, ok := vs.Values[0].(*ast.Ident); ok && id.Name == "dispatchGatesOpen" {
					pinned = true
				}
			}
		}
	}
	if !pinned {
		t.Error("informerGateFn is not initialized to dispatchGatesOpen")
	}

	forbidden := append([]string{"dispatchConsumer", "recordDispatch", "writeConsumerPIDFile", "dispatchGatesOpen"}, expectedGateCalls...)
	calls := callNames(f)
	for _, c := range calls {
		for _, bad := range forbidden {
			if c == bad {
				t.Errorf("informer.go calls %s directly; spawns and gates belong to admission.go", c)
			}
		}
	}
	var pass *ast.FuncDecl
	for _, d := range f.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Recv != nil && fd.Name.Name == "pass" {
			pass = fd
		}
	}
	if pass == nil {
		t.Fatal("informerLane.pass not found")
	}
	got := map[string]bool{}
	var order []string
	for _, c := range callNames(pass) {
		got[c] = true
		order = append(order, c)
	}
	for _, need := range []string{"informerGateFn", "admitConsumer", "noteConsumerDispatched"} {
		if !got[need] {
			t.Errorf("informerLane.pass does not call %s", need)
		}
	}
	idx := func(n string) int {
		for i, c := range order {
			if c == n {
				return i
			}
		}
		return -1
	}
	if idx("informerGateFn") < 0 || idx("informerGateFn") > idx("admitConsumer") {
		t.Errorf("gate must be evaluated before admission; call order %v", order)
	}
}

func TestInformerDoesNotDispatchOnAlreadyClosedSubscription(t *testing.T) {
	root := informerEnv(t)
	scratchHome(t)
	rc, logPath := loggingConsumer(t)
	cfg := informerCfg("closed-lane", &DeliveryConfig{Informer: true})
	cfg.Consumer.Command = []string{"/bin/sh", "-c", rc.Argv[0] + " # {{agent}}"}
	writeItem(t, root, "20261207-000100-closed", "owner", "closed-lane", "open", "open", time.Now().UTC(), time.Time{})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	called := false
	err := serveInformer(ctx, root, registryOf(cfg), func(context.Context, string) (<-chan struct{}, error) {
		called = true
		ch := make(chan struct{})
		close(ch)
		return ch, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !called {
		t.Fatal("fixture never subscribed")
	}
	if n := spawnCount(logPath, 0); n != 0 {
		t.Fatalf("dispatched %d consumer(s) after subscription closed", n)
	}
}

func TestInformerKeepsLaneAfterSubscriptionClosesDuringDispatch(t *testing.T) {
	root := informerEnv(t)
	dir := scratchHome(t)
	oldBackstop := informerBackstop
	informerBackstop = 20 * time.Millisecond
	defer func() { informerBackstop = oldBackstop }()
	rc, logPath := loggingConsumer(t)
	cfg := informerCfg("racing-lane", &DeliveryConfig{Informer: true})
	cfg.Consumer.Command = []string{"/bin/sh", "-c", rc.Argv[0] + " # {{agent}}"}
	writeItem(t, root, "20261207-000101-race", "owner", "racing-lane", "open", "open", time.Now().UTC(), time.Time{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	events := make(chan struct{})
	oldGate := informerGateFn
	var once sync.Once
	informerGateFn = func(in dispatchGateInput, latch *dispatchGateLatch) dispatchDecision {
		once.Do(func() { close(events) })
		return oldGate(in, latch)
	}
	defer func() { informerGateFn = oldGate }()
	done := make(chan error, 1)
	go func() {
		done <- serveInformer(ctx, root, registryOf(cfg), func(context.Context, string) (<-chan struct{}, error) { return events, nil })
	}()
	if n := spawnCount(logPath, 1); n != 1 {
		cancel()
		<-done
		t.Fatalf("want one fixture consumer; got %d", n)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		statusBytes, err := os.ReadFile(filepath.Join(dir, informerStatusFile))
		if err != nil {
			cancel()
			<-done
			t.Fatal(err)
		}
		var statuses map[string]LanePushStatus
		if err := json.Unmarshal(statusBytes, &statuses); err != nil {
			cancel()
			<-done
			t.Fatal(err)
		}
		active, err := informerSubscriptionActive(dir, "racing-lane", statuses["racing-lane"].OwnerAttempt)
		if err != nil {
			cancel()
			<-done
			t.Fatal(err)
		}
		if !active {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			<-done
			t.Fatal("subscription witness remained active after closure")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if release, err := acquireInformerLane("racing-lane"); err == nil {
		release()
		cancel()
		<-done
		t.Fatal("second owner acquired lane while fallback was active")
	}
	select {
	case err := <-done:
		t.Fatalf("lane exited while its consumer was running: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	release, err := acquireInformerLane("racing-lane")
	if err != nil {
		t.Fatalf("lane ownership not released on exit: %v", err)
	}
	release()
}
