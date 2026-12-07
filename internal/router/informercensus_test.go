//go:build unix

package router

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// scratchHome points the informer's injectable home (A16) and $HOME at a temp
// dir so no test touches the real ~/.sirsi, and returns ~/.sirsi.
func scratchHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	old := getInformerHomeFn()
	setInformerHomeFn(func() (string, error) { return home, nil })
	t.Cleanup(func() { setInformerHomeFn(old) })
	return filepath.Join(home, ".sirsi")
}

func fakeProcs(t *testing.T, procs ...CensusProc) {
	t.Helper()
	old := enumerateProcsFn
	enumerateProcsFn = func() ([]CensusProc, error) { return procs, nil }
	t.Cleanup(func() { enumerateProcsFn = old })
}

func TestInformerPidFile_OnlyWhileServing(t *testing.T) {
	tests := []struct {
		name      string
		cfgs      []AgentConfig
		wantServe bool
	}{
		{"zero lanes: nothing written", nil, false},
		{"lane not opted in: nothing written", []AgentConfig{informerCfg("a", nil)}, false},
		{"one opted-in lane: written while serving", []AgentConfig{informerCfg("b", &DeliveryConfig{Informer: true})}, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			root := informerEnv(t)
			dir := scratchHome(t)
			pidPath := filepath.Join(dir, informerPidFile)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() {
				done <- serveInformer(ctx, root, registryOf(tc.cfgs...), func(context.Context, string) (<-chan struct{}, error) {
					return make(chan struct{}), nil
				})
			}()
			if !tc.wantServe {
				if err := <-done; err != nil {
					t.Fatal(err)
				}
				if _, err := os.Stat(pidPath); !os.IsNotExist(err) {
					t.Fatalf("pidfile written without a served lane (stat err=%v)", err)
				}
				return
			}
			deadline := time.Now().Add(3 * time.Second)
			for time.Now().Before(deadline) {
				if _, err := os.Stat(pidPath); err == nil {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			b, err := os.ReadFile(pidPath)
			if err != nil || strings.TrimSpace(string(b)) != strconv.Itoa(os.Getpid()) {
				t.Fatalf("pidfile = %q err=%v, want this pid", b, err)
			}
			cancel()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(pidPath); !os.IsNotExist(err) {
				t.Fatalf("pidfile survived exit (stat err=%v)", err)
			}
		})
	}
}

// The exit cleanup must not delete a pidfile that now names someone else.
func TestInformerPidFile_CleanupKeepsForeignPid(t *testing.T) {
	dir := scratchHome(t)
	cleanup, err := writeInformerPidFile()
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, informerPidFile)
	if err := os.WriteFile(p, []byte("1"), 0o644); err != nil {
		t.Fatal(err)
	}
	cleanup()
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("cleanup removed a pidfile naming another process: %v", err)
	}
}

func TestCensusMatchesInformer(t *testing.T) {
	tests := []struct {
		cmd  string
		want bool
	}{
		{"/usr/local/bin/sirsi router informer", true},
		{"sirsi router informer", true},
		{"sirsi router wake-loop claude-home", false},
		{"sirsi router doctor", false},
		// Known limit: the matcher format is a plain substring, so a non-serving
		// `sirsi router informer --help` is indistinguishable from a serving one.
		{"sirsi router informer --help", true},
	}
	for _, tc := range tests {
		m, ok := matchCensus(tc.cmd)
		if ok != tc.want {
			t.Errorf("matchCensus(%q) = %v, want %v", tc.cmd, ok, tc.want)
		}
		if ok && (m.agentID != "router-informer" || m.surface != "worker") {
			t.Errorf("matchCensus(%q) = %+v", tc.cmd, m)
		}
	}
}

func TestInformerFindings(t *testing.T) {
	me := os.Getpid()
	informerProc := CensusProc{PID: me, Command: "/bin/sirsi router informer"}
	optedIn := registryOf(informerCfg("lane-a", &DeliveryConfig{Informer: true}))
	notOptedIn := registryOf(informerCfg("lane-a", nil))
	tests := []struct {
		name    string
		reg     *Registry
		pidfile string // "" = absent
		procs   []CensusProc
		want    string // substring of the single expected finding; "" = none
	}{
		{"nil registry", nil, "", nil, ""},
		{"no lane opted in, no informer: silent", notOptedIn, "", nil, ""},
		{"opted in, no pidfile", optedIn, "", nil, "no live informer process"},
		{"opted in, pidfile but pid not running", optedIn, "2147480000", []CensusProc{informerProc}, "not a running informer"},
		{"opted in, pid reused by another program", optedIn, strconv.Itoa(me), []CensusProc{{PID: me, Command: "/bin/vim"}}, "not a running informer"},
		{"opted in, garbage pidfile", optedIn, "abc", nil, "unreadable"},
		{"opted in, informer alive without status", optedIn, strconv.Itoa(me), []CensusProc{informerProc}, "lane status UNKNOWN"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := scratchHome(t)
			fakeProcs(t, tc.procs...)
			if tc.pidfile != "" {
				_ = os.MkdirAll(dir, 0o755)
				if err := os.WriteFile(filepath.Join(dir, informerPidFile), []byte(tc.pidfile), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			got := InformerFindings(tc.reg)
			if tc.want == "" {
				if len(got) != 0 {
					t.Fatalf("want silence, got %v", got)
				}
				return
			}
			if len(got) != 1 || !strings.Contains(got[0], tc.want) {
				t.Fatalf("findings = %v, want one containing %q", got, tc.want)
			}
		})
	}
}

// NC4: a failed push shows the lane as UNREACHABLE; a later success clears it;
// a lane that is not opted in never shows, whatever the status file says.
func TestInformerFindings_FailedPushIsUnreachable(t *testing.T) {
	dir := scratchHome(t)
	_ = os.MkdirAll(dir, 0o755)
	me := os.Getpid()
	if err := os.WriteFile(filepath.Join(dir, informerPidFile), []byte(strconv.Itoa(me)), 0o644); err != nil {
		t.Fatal(err)
	}
	fakeProcs(t, CensusProc{PID: me, Command: "sirsi router informer"})
	optedIn := registryOf(informerCfg("lane-a", &DeliveryConfig{Informer: true}))
	runID, err := beginInformerRun()
	if err != nil {
		t.Fatal(err)
	}
	if err := markInformerServing("lane-a", runID); err != nil {
		t.Fatal(err)
	}
	releaseSub, err := acquireInformerSubscription("lane-a")
	if err != nil {
		t.Fatal(err)
	}
	defer releaseSub()

	recordInformerPush("lane-a", os.ErrPermission)
	recordInformerPush("lane-a", os.ErrPermission)
	got := InformerFindings(optedIn)
	if len(got) != 1 || !strings.Contains(got[0], "UNREACHABLE") || !strings.Contains(got[0], "2 failure(s)") {
		t.Fatalf("findings after failed push = %v", got)
	}
	if g := InformerFindings(registryOf(informerCfg("lane-a", nil))); len(g) != 0 {
		t.Fatalf("lane not opted in must stay silent, got %v", g)
	}
	recordInformerPush("lane-a", nil)
	if g := InformerFindings(optedIn); len(g) != 0 {
		t.Fatalf("a successful push must clear the unreachable state, got %v", g)
	}
}

// markDeliveryAttempted surfaces its failure (NC4) instead of swallowing it.
func TestMarkDeliveryAttempted_ReturnsFailure(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	root := informerEnv(t)
	writeItem(t, root, "20261207-000009-a", "owner", "nc4-agent", "x", "open", time.Now().UTC(), time.Time{})
	if err := markDeliveryAttempted(root, "nc4-agent"); err != nil {
		t.Fatalf("healthy mark returned %v", err)
	}
	writeItem(t, root, "20261207-000009-b", "owner", "nc4-agent", "y", "open", time.Now().UTC(), time.Time{})
	itemFile := filepath.Join(root, "items", "20261207-000009-b.md")
	if err := os.Chmod(itemFile, 0o444); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(itemFile, 0o644) })
	if err := markDeliveryAttempted(root, "nc4-agent"); err == nil {
		t.Fatal("a failed marker write must be returned, got nil")
	}
}

func TestInformerQuarantineReportingAndCorruptState(t *testing.T) {
	dir := scratchHome(t)
	me := os.Getpid()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, informerPidFile), []byte(strconv.Itoa(me)), 0o644); err != nil {
		t.Fatal(err)
	}
	fakeProcs(t, CensusProc{PID: me, Command: "/bin/sirsi router informer"})
	reg := registryOf(informerCfg("lane-a", &DeliveryConfig{Informer: true}))
	runID, err := beginInformerRun()
	if err != nil {
		t.Fatal(err)
	}
	if err := markInformerServing("lane-a", runID); err != nil {
		t.Fatal(err)
	}
	releaseSub, err := acquireInformerSubscription("lane-a")
	if err != nil {
		t.Fatal(err)
	}
	defer releaseSub()
	if err := recordInformerQuarantine("lane-a", true); err != nil {
		t.Fatal(err)
	}
	got := InformerFindings(reg)
	if len(got) != 1 || !strings.Contains(got[0], "QUARANTINED") {
		t.Fatalf("missing quarantine finding: %v", got)
	}
	if err := recordInformerQuarantine("lane-a", false); err != nil {
		t.Fatal(err)
	}
	if got := InformerFindings(reg); len(got) != 0 {
		t.Fatalf("stale finding: %v", got)
	}
	path := filepath.Join(dir, informerStatusFile)
	bad := []byte("{bad json")
	if err := os.WriteFile(path, bad, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := recordInformerQuarantine("lane-a", true); err == nil {
		t.Fatal("corrupt status accepted")
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(bad) {
		t.Fatalf("corrupt status overwritten: %s", after)
	}
	recordInformerPush("lane-a", nil)
	afterPush, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(afterPush) != string(bad) {
		t.Fatalf("delivery update overwrote corrupt status: %s", afterPush)
	}
	// Once an operator restores a valid file, the next attempt records the hold.
	if err := os.WriteFile(path, []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := recordInformerQuarantine("lane-a", true); err != nil {
		t.Fatal(err)
	}
	if !readInformerStatus(dir)["lane-a"].Quarantined {
		t.Fatal("retry did not publish quarantine")
	}
}

func TestInformerQuarantineClearRetriesAfterWriteFailure(t *testing.T) {
	dir := scratchHome(t)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, informerStatusFile)
	if err := os.WriteFile(path, []byte("broken"), 0o644); err != nil {
		t.Fatal(err)
	}
	lane := newInformerLane(t.TempDir(), "lane-a", nil)
	lane.publishQuarantine(false)
	if lane.quarantinePublished != nil {
		t.Fatal("failed write marked successful")
	}
	if err := os.WriteFile(path, []byte(`{"lane-a":{"quarantined":true}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	lane.publishQuarantine(false)
	if lane.quarantinePublished == nil || *lane.quarantinePublished {
		t.Fatal("clear was not recorded")
	}
	if readInformerStatus(dir)["lane-a"].Quarantined {
		t.Fatal("stale quarantine was not cleared")
	}
}

func TestInformerLeaseExcludesSecondOwnerAndRecovers(t *testing.T) {
	scratchHome(t)
	release, err := acquireInformerLease()
	if err != nil {
		t.Fatal(err)
	}
	if other, err := acquireInformerLease(); err == nil {
		other()
		release()
		t.Fatal("second informer acquired active lease")
	}
	release()
	next, err := acquireInformerLease()
	if err != nil {
		t.Fatal(err)
	}
	next()
}

func TestInformerQuarantineIsHistoricalWhenInformerStopped(t *testing.T) {
	scratchHome(t)
	fakeProcs(t)
	if err := recordInformerQuarantine("lane-a", true); err != nil {
		t.Fatal(err)
	}
	reg := registryOf(informerCfg("lane-a", &DeliveryConfig{Informer: true}))
	found := strings.Join(InformerFindings(reg), "\n")
	if !strings.Contains(found, "last recorded QUARANTINED") || !strings.Contains(found, "current state unknown") {
		t.Fatalf("misleading finding: %s", found)
	}
}

// The child is an isolated test process; killing it proves the kernel releases its lock.
func TestInformerLeaseCrossProcessCrashRecovery(t *testing.T) {
	if os.Getenv("SIRSI_TEST_INFORMER_LEASE_CHILD") == "1" {
		release, err := acquireInformerLease()
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		fmt.Println("lease-ready")
		_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
		return
	}
	scratchHome(t)
	cmd := exec.Command(os.Args[0], "-test.run=^TestInformerLeaseCrossProcessCrashRecovery$")
	cmd.Env = append(os.Environ(), "SIRSI_TEST_INFORMER_LEASE_CHILD=1")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = stdin.Close()
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil || strings.TrimSpace(line) != "lease-ready" {
		t.Fatalf("child readiness %q: %v", line, err)
	}
	if other, err := acquireInformerLease(); err == nil {
		other()
		t.Fatal("second process acquired active lease")
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	next, err := acquireInformerLease()
	if err != nil {
		t.Fatalf("lease unavailable after owner death: %v", err)
	}
	next()
}

func TestInformerDoesNotSubscribeWithoutLease(t *testing.T) {
	root := informerEnv(t)
	scratchHome(t)
	release, err := acquireInformerLease()
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	reg := registryOf(informerCfg("lane-a", &DeliveryConfig{Informer: true}))
	called := false
	err = serveInformer(context.Background(), root, reg, func(context.Context, string) (<-chan struct{}, error) { called = true; return make(chan struct{}), nil })
	if err == nil || !strings.Contains(err.Error(), "informer lease unavailable") || called {
		t.Fatalf("lease failure must stop before subscribing: err=%v subscribed=%v", err, called)
	}
}

func TestInformerFindingsMalformedStatusIsUnknown(t *testing.T) {
	dir := scratchHome(t)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, informerStatusFile), []byte("broken"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, informerPidFile), []byte(strconv.Itoa(os.Getpid())), 0o644); err != nil {
		t.Fatal(err)
	}
	fakeProcs(t, CensusProc{PID: os.Getpid(), Command: "sirsi router informer"})
	got := strings.Join(InformerFindings(registryOf(informerCfg("lane-a", &DeliveryConfig{Informer: true}))), "\n")
	if !strings.Contains(got, "lane status UNKNOWN") {
		t.Fatalf("malformed status appears healthy: %s", got)
	}
}

func TestInformerRestartFailedSubscriptionDoesNotReviveOldHold(t *testing.T) {
	root := informerEnv(t)
	scratchHome(t)
	oldRun, err := beginInformerRun()
	if err != nil {
		t.Fatal(err)
	}
	if err := markInformerServing("lane-a", oldRun); err != nil {
		t.Fatal(err)
	}
	if err := recordInformerQuarantine("lane-a", true); err != nil {
		t.Fatal(err)
	}
	reg := registryOf(informerCfg("lane-a", &DeliveryConfig{Informer: true}), informerCfg("lane-b", &DeliveryConfig{Informer: true}))
	fakeProcs(t, CensusProc{PID: os.Getpid(), Command: "sirsi router informer"})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	seen := make(chan string, 2)
	done := make(chan error, 1)
	go func() {
		done <- serveInformer(ctx, root, reg, func(_ context.Context, id string) (<-chan struct{}, error) {
			seen <- id
			if id == "lane-a" {
				return nil, fmt.Errorf("synthetic subscription failure")
			}
			return make(chan struct{}), nil
		})
	}()
	for i := 0; i < 2; i++ {
		select {
		case <-seen:
		case <-time.After(3 * time.Second):
			t.Fatal("subscription not attempted")
		}
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		findings := strings.Join(InformerFindings(reg), "\n")
		if strings.Contains(findings, "lane lane-a informer state UNKNOWN") && !strings.Contains(findings, "lane lane-a QUARANTINED via informer") {
			cancel()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("failed subscription showed old quarantine as current")
}

func TestInformerStoppedClearsOnlyMatchingRun(t *testing.T) {
	dir := scratchHome(t)
	runID, err := beginInformerRun()
	if err != nil {
		t.Fatal(err)
	}
	if err := markInformerServing("lane-a", runID); err != nil {
		t.Fatal(err)
	}
	if err := markInformerStopped("lane-a", "older-run"); err != nil {
		t.Fatal(err)
	}
	if readInformerStatus(dir)["lane-a"].OwnerRun != runID {
		t.Fatal("old run cleared current serving identity")
	}
	if err := markInformerStopped("lane-a", runID); err != nil {
		t.Fatal(err)
	}
	if readInformerStatus(dir)["lane-a"].OwnerRun != "" {
		t.Fatal("stopped lane still appears served")
	}
}

func TestInformerClosedSubscriptionWriteFailureIsUnknown(t *testing.T) {
	dir := scratchHome(t)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, informerPidFile), []byte(strconv.Itoa(os.Getpid())), 0o644); err != nil {
		t.Fatal(err)
	}
	fakeProcs(t, CensusProc{PID: os.Getpid(), Command: "sirsi router informer"})
	runID, err := beginInformerRun()
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"lane-a", "lane-b"} {
		if err := markInformerServing(id, runID); err != nil {
			t.Fatal(err)
		}
	}
	releaseA, err := acquireInformerSubscription("lane-a")
	if err != nil {
		t.Fatal(err)
	}
	releaseB, err := acquireInformerSubscription("lane-b")
	if err != nil {
		releaseA()
		t.Fatal(err)
	}
	defer releaseB()
	releaseA()
	if err := os.Mkdir(filepath.Join(dir, informerStatusFile+".tmp"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := markInformerStopped("lane-a", runID); err == nil {
		t.Fatal("fixture did not force status write failure")
	}
	got := strings.Join(InformerFindings(registryOf(informerCfg("lane-a", &DeliveryConfig{Informer: true}), informerCfg("lane-b", &DeliveryConfig{Informer: true}))), "\n")
	if !strings.Contains(got, "lane lane-a informer state UNKNOWN") {
		t.Fatalf("closed lane appears current: %s", got)
	}
	if strings.Contains(got, "lane lane-b informer state UNKNOWN") {
		t.Fatalf("live lane incorrectly unknown: %s", got)
	}
}

func TestInformerSubscriptionCrossProcessCrashRecovery(t *testing.T) {
	if os.Getenv("SIRSI_TEST_SUBSCRIPTION_CHILD") == "1" {
		release, err := acquireInformerSubscription("lane-a")
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		fmt.Println("subscription-ready")
		_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
		return
	}
	dir := scratchHome(t)
	cmd := exec.Command(os.Args[0], "-test.run=^TestInformerSubscriptionCrossProcessCrashRecovery$")
	cmd.Env = append(os.Environ(), "SIRSI_TEST_SUBSCRIPTION_CHILD=1")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = stdin.Close()
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil || strings.TrimSpace(line) != "subscription-ready" {
		t.Fatalf("child readiness %q: %v", line, err)
	}
	active, err := informerSubscriptionActive(dir, "lane-a")
	if err != nil || !active {
		t.Fatalf("live subscription active=%v err=%v", active, err)
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	active, err = informerSubscriptionActive(dir, "lane-a")
	if err != nil || active {
		t.Fatalf("dead subscription active=%v err=%v", active, err)
	}
}
