//go:build unix

package router

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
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
				done <- serveInformer(ctx, root, registryOf(tc.cfgs...), func(ctx context.Context, _ string) (<-chan struct{}, error) {
					return testInformerEvents(ctx), nil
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
	releaseSub, err := acquireInformerSubscription("lane-a", runID)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseSub()

	for _, id := range []string{"failed-1", "failed-2"} {
		if err := beginInformerDelivery("lane-a", id); err != nil {
			t.Fatal(err)
		}
		if err := completeInformerDelivery("lane-a", id, time.Now(), os.ErrPermission, true); err != nil {
			t.Fatal(err)
		}
	}
	got := InformerFindings(optedIn)
	if len(got) != 1 || !strings.Contains(got[0], "UNREACHABLE") || !strings.Contains(got[0], "2 failure(s)") {
		t.Fatalf("findings after failed push = %v", got)
	}
	if g := InformerFindings(registryOf(informerCfg("lane-a", nil))); len(g) != 0 {
		t.Fatalf("lane not opted in must stay silent, got %v", g)
	}
	if err := beginInformerDelivery("lane-a", "success"); err != nil {
		t.Fatal(err)
	}
	if err := completeInformerDelivery("lane-a", "success", time.Now(), nil, true); err != nil {
		t.Fatal(err)
	}
	if g := InformerFindings(optedIn); len(g) != 0 {
		t.Fatalf("a successful push must clear the unreachable state, got %v", g)
	}
}

func TestInformerPendingOutcomeSurvivesFailedPublication(t *testing.T) {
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
	if err := markInformerServing("lane-a", runID); err != nil {
		t.Fatal(err)
	}
	release, err := acquireInformerSubscription("lane-a", runID)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	reg := registryOf(informerCfg("lane-a", &DeliveryConfig{Informer: true}))
	if err := beginInformerDelivery("lane-a", "old-success"); err != nil {
		t.Fatal(err)
	}
	if err := completeInformerDelivery("lane-a", "old-success", time.Now(), nil, true); err != nil {
		t.Fatal(err)
	}
	if err := beginInformerDelivery("lane-a", "failed-op"); err != nil {
		t.Fatal(err)
	}
	oldWriteHook := getInformerBeforeWriteFn()
	defer setInformerBeforeWriteFn(oldWriteHook)
	setInformerBeforeWriteFn(func() error { return errors.New("synthetic status write failure") })
	at := time.Now()
	if err := completeInformerDelivery("lane-a", "failed-op", at, os.ErrPermission, true); err == nil {
		t.Fatal("outcome publication unexpectedly succeeded")
	}
	got := strings.Join(InformerFindings(reg), "\n")
	if !strings.Contains(got, "delivery outcome UNKNOWN") || strings.Contains(got, "UNREACHABLE") {
		t.Fatalf("pending operation was presented as final: %s", got)
	}
	setInformerBeforeWriteFn(nil)
	if err := beginInformerDelivery("lane-a", "later-op"); err == nil {
		t.Fatal("later delivery overtook unresolved operation")
	}
	if err := completeInformerDelivery("lane-a", "failed-op", at, os.ErrPermission, true); err != nil {
		t.Fatal(err)
	}
	if err := completeInformerDelivery("lane-a", "failed-op", at, nil, true); err == nil {
		t.Fatal("conflicting retry overwrote the recorded outcome")
	}
	if err := completeInformerDelivery("lane-a", "failed-op", at, os.ErrPermission, true); err != nil {
		t.Fatal(err)
	}
	status := readInformerStatus(dir)["lane-a"]
	if status.Failures != 1 || status.PendingDelivery != "" || status.LastDeliveryID != "failed-op" {
		t.Fatalf("result was lost or counted twice: %+v", status)
	}
	got = strings.Join(InformerFindings(reg), "\n")
	if !strings.Contains(got, "UNREACHABLE") || strings.Contains(got, "delivery outcome UNKNOWN") {
		t.Fatalf("recovered result not reported: %s", got)
	}
}

func TestInformerInitializedStatusLossDoesNotPermitNewDelivery(t *testing.T) {
	dir := scratchHome(t)
	if err := ensureInformerStatusStore(); err != nil {
		t.Fatalf("first-use initialization: %v", err)
	}
	if err := beginInformerDelivery("lane-a", "unresolved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, informerStatusFile)); err != nil {
		t.Fatal(err)
	}
	if err := ensureInformerStatusStore(); err == nil {
		t.Fatal("missing initialized status was treated as first use")
	}
	if err := reconcileStagedInformerDelivery("lane-a"); err == nil {
		t.Fatal("missing initialized status was treated as reconciled")
	}
	if err := beginInformerDelivery("lane-a", "new"); err == nil {
		t.Fatal("new operation began after initialized status was lost")
	}
}

func TestInformerInitializationPreservesMalformedExistingStatus(t *testing.T) {
	for _, contents := range []string{"", "{"} {
		t.Run(fmt.Sprintf("bytes-%d", len(contents)), func(t *testing.T) {
			dir := scratchHome(t)
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, informerStatusFile)
			if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := ensureInformerStatusStore(); err == nil {
				t.Fatal("malformed existing file accepted")
			}
			if got, err := os.ReadFile(path); err != nil || string(got) != contents {
				t.Fatalf("existing status changed: %q, %v", got, err)
			}
			if _, err := os.Stat(filepath.Join(dir, informerStatusInitFile)); !os.IsNotExist(err) {
				t.Fatalf("initialization marker published for malformed file: %v", err)
			}
		})
	}
}

func TestInformerInitializationIgnoresInterruptedTemporaryFile(t *testing.T) {
	dir := scratchHome(t)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	orphan := filepath.Join(dir, ".informer-status-init-interrupted")
	if err := os.WriteFile(orphan, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ensureInformerStatusStore(); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(dir, informerStatusFile)); err != nil || string(got) != "{}" {
		t.Fatalf("initialized status=%q err=%v", got, err)
	}
	if got, err := os.ReadFile(orphan); err != nil || string(got) != "{" {
		t.Fatalf("unowned temporary file changed: %q err=%v", got, err)
	}
}

func TestInformerTemporaryPathSymlinksDoNotTruncateTarget(t *testing.T) {
	dir := scratchHome(t)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	victim := filepath.Join(t.TempDir(), "preserve")
	if err := os.WriteFile(victim, []byte("preserve"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{informerStatusInitFile + ".tmp", informerStatusFile + ".tmp"} {
		if err := os.Symlink(victim, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := ensureInformerStatusStore(); err != nil {
		t.Fatal(err)
	}
	if err := beginInformerDelivery("lane-a", "operation"); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(victim); err != nil || string(got) != "preserve" {
		t.Fatalf("symlink target changed: %q, %v", got, err)
	}
}

func TestInformerRejectsStatusFileSymlink(t *testing.T) {
	dir := scratchHome(t)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	victim := filepath.Join(t.TempDir(), "preserve")
	if err := os.WriteFile(victim, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, filepath.Join(dir, informerStatusFile)); err != nil {
		t.Fatal(err)
	}
	if err := ensureInformerStatusStore(); err == nil {
		t.Fatal("status symlink accepted")
	}
	if got, err := os.ReadFile(victim); err != nil || string(got) != "{}" {
		t.Fatalf("target changed: %q, %v", got, err)
	}
}

func TestInformerRejectsStatusFIFOWithoutBlocking(t *testing.T) {
	if os.Getenv("SIRSI_TEST_STATUS_FIFO_CHILD") == "1" {
		if err := ensureInformerStatusStore(); err == nil {
			t.Fatal("FIFO accepted as status file")
		}
		return
	}
	dir := scratchHome(t)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(dir, informerStatusFile), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestInformerRejectsStatusFIFOWithoutBlocking$")
	cmd.Env = append(os.Environ(), "SIRSI_TEST_STATUS_FIFO_CHILD=1")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("FIFO check: %v, %s", err, output)
	}
}

func TestInformerReadsReadOnlyLegacyStatusAndKeepsUpdatesPrivate(t *testing.T) {
	dir := scratchHome(t)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, informerStatusFile)
	if err := os.WriteFile(path, []byte("{}"), 0o400); err != nil {
		t.Fatal(err)
	}
	if err := ensureInformerStatusStore(); err != nil {
		t.Fatalf("legacy status migration: %v", err)
	}
	if _, err := readInformerStatusFile(path); err != nil {
		t.Fatalf("read-only status: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, informerPidFile), []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
		t.Fatal(err)
	}
	fakeProcs(t, CensusProc{PID: os.Getpid(), Command: "sirsi router informer"})
	got := strings.Join(InformerFindings(registryOf(informerCfg("lane-a", &DeliveryConfig{Informer: true}))), "\n")
	if strings.Contains(got, "cannot read status") {
		t.Fatalf("doctor could not inspect read-only status: %s", got)
	}
	if err := beginInformerDelivery("lane-a", "operation"); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0o077 != 0 {
		t.Fatalf("status exposed to other users: %o", info.Mode().Perm())
	}
}

func TestInformerStagedOutcomeRecoveredAfterWriterExit(t *testing.T) {
	if os.Getenv("SIRSI_TEST_STAGED_DELIVERY_CHILD") == "1" {
		at := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
		if _, err := stageInformerDelivery("lane-a", "interrupted", at, os.ErrPermission, true); err != nil {
			t.Fatal(err)
		}
		return // exit without clearing the pending record
	}
	dir := scratchHome(t)
	if err := beginInformerDelivery("lane-a", "interrupted"); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestInformerStagedOutcomeRecoveredAfterWriterExit$")
	cmd.Env = append(os.Environ(), "SIRSI_TEST_STAGED_DELIVERY_CHILD=1")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("fixture writer: %v: %s", err, output)
	}
	before := readInformerStatus(dir)["lane-a"]
	if before.PendingDelivery != "interrupted" || before.LastDeliveryID != "interrupted" || before.Failures != 1 {
		t.Fatalf("staged result not preserved: %+v", before)
	}
	if err := beginInformerDelivery("lane-a", "next"); err == nil {
		t.Fatal("new operation overtook staged outcome")
	}
	if err := reconcileStagedInformerDelivery("lane-a"); err != nil {
		t.Fatal(err)
	}
	after := readInformerStatus(dir)["lane-a"]
	if after.PendingDelivery != "" || after.Failures != 1 || after.LastErr != os.ErrPermission.Error() {
		t.Fatalf("staged result not recovered exactly once: %+v", after)
	}
	if err := beginInformerDelivery("lane-a", "next"); err != nil {
		t.Fatalf("new operation did not proceed after reconciliation: %v", err)
	}
}

func TestInformerRecoversOutcomeAfterAmbiguousStageSync(t *testing.T) {
	dir := scratchHome(t)
	if err := beginInformerDelivery("lane-a", "ambiguous"); err != nil {
		t.Fatal(err)
	}
	oldHook := getInformerAfterRenameFn()
	defer setInformerAfterRenameFn(oldHook)
	setInformerAfterRenameFn(func() error { return errors.New("synthetic directory sync failure") })
	at := time.Now()
	if err := completeInformerDelivery("lane-a", "ambiguous", at, os.ErrPermission, true); err == nil {
		t.Fatal("fixture did not fail after the staged rename")
	}
	staged := readInformerStatus(dir)["lane-a"]
	if staged.PendingDelivery != "ambiguous" || staged.LastDeliveryID != "ambiguous" || staged.Failures != 1 {
		t.Fatalf("ambiguous stage did not retain its fence and result: %+v", staged)
	}
	setInformerAfterRenameFn(nil)
	if err := reconcileStagedInformerDelivery("lane-a"); err != nil {
		t.Fatal(err)
	}
	result := readInformerStatus(dir)["lane-a"]
	if result.PendingDelivery != "" || result.Failures != 1 || result.LastDeliveryError != os.ErrPermission.Error() {
		t.Fatalf("ambiguous result was not recovered exactly once: %+v", result)
	}
}

func TestInformerDoesNotClearCorruptedStagedOutcome(t *testing.T) {
	scratchHome(t)
	if err := beginInformerDelivery("lane-a", "operation"); err != nil {
		t.Fatal(err)
	}
	if _, err := stageInformerDelivery("lane-a", "operation", time.Now(), os.ErrPermission, true); err != nil {
		t.Fatal(err)
	}
	if err := updateInformerLaneStatus("lane-a", func(s *LanePushStatus) { s.LastDeliveryError = "corrupted" }); err != nil {
		t.Fatal(err)
	}
	if err := reconcileStagedInformerDelivery("lane-a"); err == nil {
		t.Fatal("corrupted staged outcome was cleared")
	}
}

func TestInformerDoesNotClearAlteredAdoptionProjection(t *testing.T) {
	scratchHome(t)
	if err := beginInformerDelivery("lane-a", "adopted"); err != nil {
		t.Fatal(err)
	}
	if _, err := stageInformerDelivery("lane-a", "adopted", time.Now(), nil, false); err != nil {
		t.Fatal(err)
	}
	if err := updateInformerLaneStatus("lane-a", func(s *LanePushStatus) { s.At = "unexpected" }); err != nil {
		t.Fatal(err)
	}
	if err := reconcileStagedInformerDelivery("lane-a"); err == nil {
		t.Fatal("altered adoption projection was cleared")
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
	releaseSub, err := acquireInformerSubscription("lane-a", runID)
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
	_ = beginInformerDelivery("lane-a", "test-delivery")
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

func TestInformerStatusWriterLockAcrossProcesses(t *testing.T) {
	if os.Getenv("SIRSI_TEST_STATUS_LOCK_CHILD") == "1" {
		dir, err := informerSirsiDir()
		if err != nil {
			t.Fatal(err)
		}
		unlock, err := acquireInformerStatusLock(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer unlock()
		fmt.Println("status-lock-ready")
		_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
		return
	}
	dir := scratchHome(t)
	if err := ensureInformerStatusStore(); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestInformerStatusWriterLockAcrossProcesses$")
	cmd.Env = append(os.Environ(), "SIRSI_TEST_STATUS_LOCK_CHILD=1")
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
	if err != nil || strings.TrimSpace(line) != "status-lock-ready" {
		t.Fatalf("child readiness %q: %v", line, err)
	}
	if err := beginInformerDelivery("lane-a", "operation"); err == nil {
		t.Fatal("second writer changed status while lock was held")
	}
	if got := readInformerStatus(dir)["lane-a"].PendingDelivery; got != "" {
		t.Fatalf("contending writer changed status: %q", got)
	}
	if _, err := stdin.Write([]byte("release\n")); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	if err := beginInformerDelivery("lane-a", "operation"); err != nil {
		t.Fatalf("writer could not retry after lock release: %v", err)
	}
}

func TestInformerStatusLockReleasedOnOwnerCrashWithChildAlive(t *testing.T) {
	if os.Getenv("SIRSI_TEST_STATUS_OWNER_CHILD") == "1" {
		dir, err := informerSirsiDir()
		if err != nil {
			t.Fatal(err)
		}
		unlock, err := acquireInformerStatusLock(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer unlock()
		child := exec.Command("/bin/sleep", "5")
		if err := child.Start(); err != nil {
			t.Fatal(err)
		}
		fmt.Printf("status-owner-ready %d\n", child.Process.Pid)
		_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
		_ = child.Wait()
		return
	}
	dir := scratchHome(t)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	owner := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestInformerStatusLockReleasedOnOwnerCrashWithChildAlive$")
	owner.Env = append(os.Environ(), "SIRSI_TEST_STATUS_OWNER_CHILD=1")
	stdout, err := owner.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdin, err := owner.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := owner.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = stdin.Close()
		if owner.ProcessState == nil {
			_ = owner.Process.Kill()
			_ = owner.Wait()
		}
	})
	line, err := bufio.NewReader(stdout).ReadString('\n')
	var childPID int
	if err != nil {
		t.Fatalf("owner readiness %q: %v", line, err)
	}
	if n, scanErr := fmt.Sscanf(line, "status-owner-ready %d", &childPID); scanErr != nil || n != 1 {
		t.Fatalf("invalid owner readiness %q: %v", line, scanErr)
	}
	if err := owner.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = owner.Wait()
	unlock, err := acquireInformerStatusLock(dir)
	if err != nil {
		t.Fatalf("owner crash left status lock held by child: %v", err)
	}
	unlock()
	if err := syscall.Kill(childPID, 0); err != nil {
		t.Fatalf("fixture child did not remain alive across lock reacquisition: %v", err)
	}
}

func TestInformerStatusLockCrashFixtureDetectsInheritedDescriptor(t *testing.T) {
	if os.Getenv("SIRSI_TEST_INHERITABLE_STATUS_LOCK_CHILD") == "1" {
		dir, err := informerSirsiDir()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		fd, err := syscall.Open(filepath.Join(dir, "router-informer-status.lock"), syscall.O_CREAT|syscall.O_RDWR, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		defer syscall.Close(fd)
		if err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			t.Fatal(err)
		}
		child := exec.Command("/bin/sleep", "3")
		if err := child.Start(); err != nil {
			t.Fatal(err)
		}
		fmt.Printf("inheritable-owner-ready %d\n", child.Process.Pid)
		_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
		_ = child.Wait()
		return
	}
	dir := scratchHome(t)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	owner := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestInformerStatusLockCrashFixtureDetectsInheritedDescriptor$")
	owner.Env = append(os.Environ(), "SIRSI_TEST_INHERITABLE_STATUS_LOCK_CHILD=1")
	stdout, err := owner.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdin, err := owner.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := owner.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = stdin.Close()
		if owner.ProcessState == nil {
			_ = owner.Process.Kill()
			_ = owner.Wait()
		}
	})
	line, err := bufio.NewReader(stdout).ReadString('\n')
	var childPID int
	if err != nil {
		t.Fatalf("owner readiness %q: %v", line, err)
	}
	if n, scanErr := fmt.Sscanf(line, "inheritable-owner-ready %d", &childPID); scanErr != nil || n != 1 {
		t.Fatalf("invalid readiness %q: %v", line, scanErr)
	}
	if err := owner.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = owner.Wait()
	if err := syscall.Kill(childPID, 0); err != nil {
		t.Fatalf("fixture child already exited: %v", err)
	}
	unlock, err := acquireInformerStatusLock(dir)
	if err == nil {
		unlock()
		t.Fatal("negative control failed to retain inherited lock")
	}
	if !isInformerStatusLockContended(err) {
		t.Fatalf("unexpected lock error: %v", err)
	}
}

func TestInformerStartupRetriesContendedStatusLock(t *testing.T) {
	root := informerEnv(t)
	dir := scratchHome(t)
	unlock, err := acquireInformerStatusLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started := make(chan struct{}, 1)
	done := make(chan error, 1)
	go func() {
		done <- serveInformer(ctx, root, registryOf(informerCfg("lane-a", &DeliveryConfig{Informer: true})), func(ctx context.Context, _ string) (<-chan struct{}, error) {
			started <- struct{}{}
			return testInformerEvents(ctx), nil
		})
	}()
	select {
	case <-started:
		unlock()
		t.Fatal("informer started while status lock was held")
	case err := <-done:
		unlock()
		t.Fatalf("informer stopped instead of retrying contention: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	unlock()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("informer stopped before lock retry succeeded: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("informer did not retry the status lock")
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestInformerStartupCancellationWhileStatusLockContended(t *testing.T) {
	root := informerEnv(t)
	dir := scratchHome(t)
	unlock, err := acquireInformerStatusLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- serveInformer(ctx, root, registryOf(informerCfg("lane-a", &DeliveryConfig{Informer: true})), func(context.Context, string) (<-chan struct{}, error) {
			return nil, errors.New("subscription must not start while status lock is held")
		})
	}()
	deadline := time.Now().Add(3 * time.Second)
	for {
		release, err := acquireInformerLease()
		if err != nil {
			break
		}
		release()
		if time.Now().After(deadline) {
			cancel()
			t.Fatal("informer did not enter startup")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("startup cancellation error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("informer did not cancel while status lock was held")
	}
}

func TestInformerStartupRejectsInvalidStatusMarker(t *testing.T) {
	root := informerEnv(t)
	dir := scratchHome(t)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, informerStatusInitFile), []byte("invalid"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := serveInformer(context.Background(), root, registryOf(informerCfg("lane-a", &DeliveryConfig{Informer: true})), func(context.Context, string) (<-chan struct{}, error) {
		return nil, errors.New("subscription must not start for invalid status")
	})
	if err == nil || !strings.Contains(err.Error(), "invalid informer status initialization marker") {
		t.Fatalf("invalid marker did not fail startup: %v", err)
	}
}

func TestInformerOnlyRetriesActualStatusLockContention(t *testing.T) {
	if isInformerStatusLockContended(syscall.EAGAIN) {
		t.Fatal("unrelated EAGAIN was treated as status lock contention")
	}
	if !isInformerStatusLockContended(fmt.Errorf("wrapped: %w", errInformerStatusLockBusy)) {
		t.Fatal("wrapped status lock contention was not recognized")
	}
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
		done <- serveInformer(ctx, root, reg, func(ctx context.Context, id string) (<-chan struct{}, error) {
			select {
			case seen <- id:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			if id == "lane-a" {
				return nil, fmt.Errorf("synthetic subscription failure")
			}
			return testInformerEvents(ctx), nil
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
	releaseA, err := acquireInformerSubscription("lane-a", runID)
	if err != nil {
		t.Fatal(err)
	}
	releaseB, err := acquireInformerSubscription("lane-b", runID)
	if err != nil {
		releaseA()
		t.Fatal(err)
	}
	defer releaseB()
	releaseA()
	oldWriteHook := getInformerBeforeWriteFn()
	defer setInformerBeforeWriteFn(oldWriteHook)
	setInformerBeforeWriteFn(func() error { return errors.New("synthetic status write failure") })
	if err := markInformerStopped("lane-a", runID); err == nil {
		t.Fatal("fixture did not force status write failure")
	}
	// A new attempt must not revive a stale status whose clearing failed.
	releaseNext, err := acquireInformerSubscription("lane-a", "next-attempt")
	if err != nil {
		t.Fatal(err)
	}
	defer releaseNext()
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
		release, err := acquireInformerSubscription("lane-a", "test-run")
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
	active, err := informerSubscriptionActive(dir, "lane-a", "test-run")
	if err != nil || !active {
		t.Fatalf("live subscription active=%v err=%v", active, err)
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	active, err = informerSubscriptionActive(dir, "lane-a", "test-run")
	if err != nil || active {
		t.Fatalf("dead subscription active=%v err=%v", active, err)
	}
}

func TestInformerSubscriptionDiagnosticReadersDoNotAppearActive(t *testing.T) {
	dir := scratchHome(t)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(informerSubscriptionPath(dir, "lane-a", "test-run"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	defer syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	active, err := informerSubscriptionActive(dir, "lane-a", "test-run")
	if err != nil || active {
		t.Fatalf("another diagnostic reader reported as active: active=%v err=%v", active, err)
	}
}

func TestInformerSubscriptionWitnessIsScopedToRun(t *testing.T) {
	dir := scratchHome(t)
	release, err := acquireInformerSubscription("lane-a", "old-run")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	active, err := informerSubscriptionActive(dir, "lane-a", "new-run")
	if err != nil || active {
		t.Fatalf("old run attributed to new run: active=%v err=%v", active, err)
	}
	active, err = informerSubscriptionActive(dir, "lane-a", "old-run")
	if err != nil || !active {
		t.Fatalf("old run witness missing: active=%v err=%v", active, err)
	}
}

func TestInformerDiagnosticReaderDoesNotBlockLaneOwner(t *testing.T) {
	dir := scratchHome(t)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(informerSubscriptionPath(dir, "lane-a", "old-run"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	defer syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	releaseLane, err := acquireInformerLane("lane-a")
	if err != nil {
		t.Fatalf("diagnostic reader blocked lane ownership: %v", err)
	}
	defer releaseLane()
	releaseSub, err := acquireInformerSubscription("lane-a", "new-run")
	if err != nil {
		t.Fatalf("old diagnostic reader blocked new run witness: %v", err)
	}
	releaseSub()
}

func TestInformerDoesNotSubscribeWhenLaneLeaseUnavailable(t *testing.T) {
	root := informerEnv(t)
	scratchHome(t)
	release, err := acquireInformerLane("lane-a")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	called := make(chan struct{}, 1)
	done := make(chan error, 1)
	go func() {
		done <- serveInformer(ctx, root, registryOf(informerCfg("lane-a", &DeliveryConfig{Informer: true})), func(ctx context.Context, _ string) (<-chan struct{}, error) {
			called <- struct{}{}
			return testInformerEvents(ctx), nil
		})
	}()
	select {
	case <-called:
		release()
		t.Fatal("subscription started without lane lease")
	case <-time.After(200 * time.Millisecond):
	}
	release()
	select {
	case <-called:
	case <-time.After(3 * time.Second):
		t.Fatal("lane did not retry after ownership became available")
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestInformerHandoffWaitsForSubscriptionReaderExit(t *testing.T) {
	root := informerEnv(t)
	scratchHome(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ready := make(chan struct{})
	readerStopping := make(chan struct{})
	allowExit := make(chan struct{}, 1)
	defer func() {
		select {
		case allowExit <- struct{}{}:
		default:
		}
	}()
	done := make(chan error, 1)
	go func() {
		done <- serveInformer(ctx, root, registryOf(informerCfg("lane-a", &DeliveryConfig{Informer: true})), func(ctx context.Context, _ string) (<-chan struct{}, error) {
			events := make(chan struct{})
			go func() {
				close(ready)
				<-ctx.Done()
				close(readerStopping)
				<-allowExit
				close(events)
			}()
			return events, nil
		})
	}()
	select {
	case <-ready:
	case <-time.After(3 * time.Second):
		t.Fatal("reader did not start")
	}
	cancel()
	select {
	case <-readerStopping:
	case <-time.After(3 * time.Second):
		t.Fatal("reader did not receive cancellation")
	}
	if release, err := acquireInformerLane("lane-a"); err == nil {
		release()
		t.Fatal("lane released before reader exited")
	}
	allowExit <- struct{}{}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("informer did not exit after reader stopped")
	}
	release, err := acquireInformerLane("lane-a")
	if err != nil {
		t.Fatalf("lane not released after reader exit: %v", err)
	}
	release()
}

func TestInformerRetriesSubscriptionClosedAtStartup(t *testing.T) {
	root := informerEnv(t)
	scratchHome(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	attempts := make(chan int, 2)
	done := make(chan error, 1)
	go func() {
		count := 0
		done <- serveInformer(ctx, root, registryOf(informerCfg("lane-a", &DeliveryConfig{Informer: true})), func(ctx context.Context, _ string) (<-chan struct{}, error) {
			count++
			attempts <- count
			if count == 1 {
				ch := make(chan struct{})
				close(ch)
				return ch, nil
			}
			return testInformerEvents(ctx), nil
		})
	}()
	for want := 1; want <= 2; want++ {
		select {
		case got := <-attempts:
			if got != want {
				t.Fatalf("attempt=%d, want %d", got, want)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("subscription attempt %d did not happen", want)
		}
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestInformerServingRetryPreservesQuarantine(t *testing.T) {
	root := informerEnv(t)
	dir := scratchHome(t)
	oldStart := getPIDStartFn()
	defer setPIDStartFn(oldStart)
	var startAvailable atomic.Bool
	setPIDStartFn(func(int) string {
		if startAvailable.Load() {
			return "fixture-start"
		}
		return ""
	})
	fakeProcs(t, CensusProc{PID: os.Getpid(), Command: "sirsi router informer"})
	runID, err := beginInformerRun()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, informerPidFile), []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
		t.Fatal(err)
	}
	oldBackstop := informerBackstop
	informerBackstop = 20 * time.Millisecond
	defer func() { informerBackstop = oldBackstop }()
	lane := newInformerLane(root, "lane-a", nil)
	lane.fruitless = wakeLoopFruitlessQuarantine
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan bool, 1)
	go func() {
		done <- lane.serveOnce(ctx, runID, func(ctx context.Context, _ string) (<-chan struct{}, error) {
			return testInformerEvents(ctx), nil
		})
	}()
	defer func() { cancel(); <-done }()
	deadline := time.Now().Add(3 * time.Second)
	for {
		data, err := os.ReadFile(filepath.Join(dir, informerStatusFile))
		var status map[string]LanePushStatus
		if err == nil && json.Unmarshal(data, &status) == nil && status["lane-a"].Quarantined {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("lane did not record quarantine while identity publication failed")
		}
		time.Sleep(10 * time.Millisecond)
	}
	startAvailable.Store(true)
	reg := registryOf(informerCfg("lane-a", &DeliveryConfig{Informer: true}))
	for {
		got := strings.Join(InformerFindings(reg), "\n")
		if strings.Contains(got, "lane lane-a QUARANTINED via informer") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("serving retry did not preserve quarantine: %s", got)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
