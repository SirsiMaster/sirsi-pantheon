//go:build unix

package router

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func TestOpenDispatchLedgerDoesNotBlockOnFIFO(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fifo")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() {
		f, err := openDispatchLedger(path)
		if err == nil {
			err = f.Close()
		}
		result <- err
	}()
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("opening a FIFO blocked")
	}
}

func TestOpenDispatchLedgerRejectsSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, []byte("123\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	f, err := openDispatchLedger(link)
	if err == nil {
		_ = f.Close()
		t.Fatal("opened a symlink as a ledger")
	}
}

func admissionConsumer(t *testing.T, body string) *ResolvedConsumer {
	t.Helper()
	path := filepath.Join(t.TempDir(), "consumer.sh")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return &ResolvedConsumer{Argv: []string{path}, Env: os.Environ(), Cwd: t.TempDir()}
}

// twoAdmissions races two admitConsumer callers for one agent and returns how
// many of them actually spawned (adopted == false).
func twoAdmissions(t *testing.T, lockDisabled bool) (spawns int) {
	t.Helper()
	root := t.TempDir()
	rc := admissionConsumer(t, "sleep 30")

	oldGrace := consumerKillGrace
	oldIntentBypass := consumerIntentTestBypass.Swap(lockDisabled)
	consumerKillGrace = 200 * time.Millisecond
	oldHook := admitAfterAdoptMiss
	// Widen the check-then-spawn window so the unlocked race is deterministic.
	admitAfterAdoptMiss = func() { time.Sleep(150 * time.Millisecond) }
	oldLock := consumerAdmissionLock
	if lockDisabled {
		consumerAdmissionLock = func(string) (func(), error) { return func() {}, nil }
	}
	defer func() {
		consumerAdmissionLock, admitAfterAdoptMiss, consumerKillGrace = oldLock, oldHook, oldGrace
		consumerIntentTestBypass.Store(oldIntentBypass)
	}()

	type res struct {
		run     *consumerRun
		adopted bool
		err     error
	}
	out := make([]res, 2)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range out {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			r, a, e := admitConsumer(root, "race-agent", rc)
			out[i] = res{r, a, e}
		}(i)
	}
	close(start)
	wg.Wait()

	for _, r := range out {
		if r.err != nil {
			t.Fatalf("admitConsumer: %v", r.err)
		}
		if !r.adopted {
			spawns++
		}
		defer func(r res) {
			_ = terminateConsumer(r.run.pid)
			if r.run.done != nil {
				<-r.run.done
			}
		}(r)
	}
	return spawns
}

func TestAdmitConsumer_ConcurrentCallersSpawnExactlyOnce(t *testing.T) {
	if got := twoAdmissions(t, false); got != 1 {
		t.Fatalf("two concurrent admitConsumer callers spawned %d consumers, want exactly 1", got)
	}
}

// Negative control disables both cooperating admission fences.
func TestAdmitConsumer_NegativeControl_NoFencesSpawnsTwice(t *testing.T) {
	if got := twoAdmissions(t, true); got != 2 {
		t.Fatalf("without the lock or intent expected 2 spawns (the race), got %d", got)
	}
}

func TestAdmitConsumerRetainsIntentWhenMarkerPublicationFails(t *testing.T) {
	root := t.TempDir()
	rc := admissionConsumer(t, "exec sleep 30")
	oldHook := getConsumerMarkerBeforeRenameFn()
	defer setConsumerMarkerBeforeRenameFn(oldHook)
	setConsumerMarkerBeforeRenameFn(func() error { return errors.New("synthetic pre-rename failure") })
	run, adopted, err := admitConsumer(root, "rb-agent", rc)
	if run != nil {
		defer func() { _ = syscall.Kill(run.pid, syscall.SIGKILL); <-run.done }()
	}
	if err == nil || adopted || run == nil || run.markerFile != nil || !run.running() {
		t.Fatalf("started unpublished run not retained: run=%v adopted=%v err=%v", run, adopted, err)
	}
	if _, err := os.Stat(consumerIntentPath(root, "rb-agent")); err != nil {
		t.Fatalf("uncertain admission intent not retained: %v", err)
	}
	if other, _, err := admitConsumer(root, "rb-agent", rc); err == nil || other != nil {
		t.Fatalf("second admission was not fenced: run=%v err=%v", other, err)
	}
	if other, err := adoptRunningConsumer(root, "rb-agent"); err == nil || other != nil {
		t.Fatalf("startup adoption ignored unresolved intent: run=%v err=%v", other, err)
	}
}

func TestAdmitConsumerDoesNotStartWhenIntentSyncFails(t *testing.T) {
	root := t.TempDir()
	rc, logPath := loggingConsumer(t)
	oldSync := getConsumerIntentSyncFn()
	defer setConsumerIntentSyncFn(oldSync)
	setConsumerIntentSyncFn(func(string) error { return errors.New("synthetic intent sync failure") })
	if run, _, err := admitConsumer(root, "lane", rc); err == nil || run != nil {
		t.Fatalf("intent sync failure permitted start: run=%v err=%v", run, err)
	}
	if n := spawnCount(logPath, 0); n != 0 {
		t.Fatalf("started %d consumers after intent sync failure", n)
	}
}

func TestAdmitConsumerTracksRunWhenIntentRemovalSyncFails(t *testing.T) {
	root := t.TempDir()
	rc := admissionConsumer(t, "exec sleep 30")
	oldSync := getConsumerIntentSyncFn()
	defer setConsumerIntentSyncFn(oldSync)
	var calls atomic.Int32
	setConsumerIntentSyncFn(func(dir string) error {
		if calls.Add(1) == 2 {
			return errors.New("synthetic intent removal sync failure")
		}
		return syncInformerDirectory(dir)
	})
	run, adopted, err := admitConsumer(root, "lane", rc)
	if run != nil {
		defer func() {
			_ = syscall.Kill(run.pid, syscall.SIGKILL)
			<-run.done
			_ = clearOwnedConsumerMarker(root, "lane", run)
		}()
	}
	if err == nil || adopted || run == nil || run.markerFile == nil || !run.running() {
		t.Fatalf("started run not retained: run=%v adopted=%v err=%v", run, adopted, err)
	}
	other, wasAdopted, err := admitConsumer(root, "lane", rc)
	if err != nil || !wasAdopted || other == nil || other.pid != run.pid {
		t.Fatalf("durably published marker did not prevent duplicate: adopted=%v err=%v", wasAdopted, err)
	}
}

func TestAdmitConsumerDoesNotReplayIntentAfterWriterExit(t *testing.T) {
	if root := os.Getenv("SIRSI_TEST_CONSUMER_INTENT_ROOT"); root != "" {
		unlock, err := lockConsumerAdmission(consumerAdmissionLockPath(root, "lane"))
		if err != nil {
			t.Fatal(err)
		}
		defer unlock()
		if _, err := beginConsumerIntent(root, "lane"); err != nil {
			t.Fatal(err)
		}
		os.Exit(0) // emulate abrupt owner loss after the durable fence
	}
	root := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestAdmitConsumerDoesNotReplayIntentAfterWriterExit$")
	cmd.Env = append(os.Environ(), "SIRSI_TEST_CONSUMER_INTENT_ROOT="+root)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("fixture owner: %v: %s", err, output)
	}
	rc, logPath := loggingConsumer(t)
	if run, _, err := admitConsumer(root, "lane", rc); err == nil || run != nil {
		t.Fatalf("previous intent permitted a new start: run=%v err=%v", run, err)
	}
	if n := spawnCount(logPath, 0); n != 0 {
		t.Fatalf("started %d consumers after unknown prior intent", n)
	}
	if _, err := os.Stat(consumerIntentPath(root, "lane")); err != nil {
		t.Fatalf("previous intent missing: %v", err)
	}
}

func TestAdmitConsumerCrashAfterStartPreservesIntent(t *testing.T) {
	if root := os.Getenv("SIRSI_TEST_STARTED_INTENT_ROOT"); root != "" {
		setConsumerMarkerBeforeRenameFn(func() error {
			deadline := time.Now().Add(5 * time.Second)
			for time.Now().Before(deadline) {
				if _, err := os.Stat(filepath.Join(root, "fixture.pid")); err == nil {
					fmt.Println("consumer-started-before-marker")
					select {}
				}
				time.Sleep(10 * time.Millisecond)
			}
			return errors.New("fixture child did not start")
		})
		rc := &ResolvedConsumer{Argv: []string{filepath.Join(root, "fixture.sh")}, Env: os.Environ(), Cwd: root}
		_, _, _ = admitConsumer(root, "lane", rc)
		t.Fatal("fixture did not pause before marker publication")
	}
	root := t.TempDir()
	script := "#!/bin/sh\necho $$ > " + filepath.Join(root, "fixture.pid") + "\nexec sleep 5\n"
	if err := os.WriteFile(filepath.Join(root, "fixture.sh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	owner := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestAdmitConsumerCrashAfterStartPreservesIntent$")
	owner.Env = append(os.Environ(), "SIRSI_TEST_STARTED_INTENT_ROOT="+root)
	stdout, err := owner.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := owner.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if owner.ProcessState == nil {
			_ = owner.Process.Kill()
			_ = owner.Wait()
		}
	})
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil || strings.TrimSpace(line) != "consumer-started-before-marker" {
		t.Fatalf("owner readiness %q: %v", line, err)
	}
	if err := owner.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = owner.Wait()
	pids, err := os.ReadFile(filepath.Join(root, "fixture.pid"))
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(pids)))
	if err != nil || syscall.Kill(pid, 0) != nil {
		t.Fatalf("fixture consumer not alive after owner loss: pid=%q err=%v", pids, err)
	}
	if _, err := os.Stat(consumerIntentPath(root, "lane")); err != nil {
		t.Fatalf("durable intent missing: %v", err)
	}
	rc := admissionConsumer(t, "exit 0")
	if run, _, err := admitConsumer(root, "lane", rc); err == nil || run != nil {
		t.Fatalf("duplicate admission after owner loss: run=%v err=%v", run, err)
	}
}

func TestAdmitConsumerKeepsLiveRunWhenPublishedMarkerSyncFails(t *testing.T) {
	root := t.TempDir()
	rc := admissionConsumer(t, "exec sleep 30")
	oldSync := getConsumerMarkerSyncFn()
	setConsumerMarkerSyncFn(func(string) error { return errors.New("synthetic directory sync failure") })
	defer setConsumerMarkerSyncFn(oldSync)
	run, adopted, err := admitConsumer(root, "lane", rc)
	if run != nil {
		defer func() {
			_ = syscall.Kill(run.pid, syscall.SIGKILL)
			<-run.done
			_ = clearOwnedConsumerMarker(root, "lane", run)
		}()
	}
	if err == nil || adopted || run == nil || run.markerFile == nil || !run.running() {
		t.Fatalf("published-but-uncertain run not retained: run=%v adopted=%v err=%v", run, adopted, err)
	}
	if _, err := os.Stat(consumerPIDFilePath(root, "lane")); err != nil {
		t.Fatalf("published marker missing: %v", err)
	}
	other, wasAdopted, err := admitConsumer(root, "lane", rc)
	if err == nil || wasAdopted || other != nil || !strings.Contains(err.Error(), "intent remains unresolved") {
		t.Fatalf("subsequent admission was not fenced: adopted=%v err=%v", wasAdopted, err)
	}
}

func TestWriteConsumerPIDFile_ReturnsError(t *testing.T) {
	root := t.TempDir()
	if err := writeConsumerPIDFile(root, "ok", 4242, "t"); err != nil {
		t.Fatalf("unexpected: %v", err)
	}
	if err := os.Mkdir(consumerPIDFilePath(root, "bad"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeConsumerPIDFile(root, "bad", 4242, "t"); err == nil {
		t.Fatal("expected an error when the marker path is unwritable")
	}
}

func TestConsumerMarkerPublicationHonorsUmask(t *testing.T) {
	if root := os.Getenv("SIRSI_TEST_MARKER_UMASK_ROOT"); root != "" {
		syscall.Umask(0o077)
		f, _, err := publishConsumerPIDFile(root, "lane", 4242, "")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = f.Close() }()
		info, err := f.Stat()
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("marker mode=%v err=%v", info, err)
		}
		return
	}
	root := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestConsumerMarkerPublicationHonorsUmask$")
	cmd.Env = append(os.Environ(), "SIRSI_TEST_MARKER_UMASK_ROOT="+root)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("fixture writer: %v: %s", err, output)
	}
}

func TestAdmissionPreservesUncertainConsumerMarker(t *testing.T) {
	for _, kind := range []string{"malformed", "unreadable", "bad-start", "extra-line", "dangling-link"} {
		t.Run(kind, func(t *testing.T) {
			root := t.TempDir()
			path := consumerPIDFilePath(root, "lane")
			if kind == "malformed" {
				if err := os.WriteFile(path, []byte("not-a-pid\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			} else if kind == "unreadable" {
				if err := os.Mkdir(path, 0o700); err != nil {
					t.Fatal(err)
				}
			} else if kind == "dangling-link" {
				if err := os.Symlink(filepath.Join(root, "missing"), path); err != nil {
					t.Fatal(err)
				}
			} else {
				data := fmt.Sprintf("%d\ngarbage\n", os.Getpid())
				if kind == "extra-line" {
					data = fmt.Sprintf("%d\n%s\nextra\n", os.Getpid(), time.Now().Format(time.ANSIC))
				}
				if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			rc, logPath := loggingConsumer(t)
			if _, _, err := admitConsumer(root, "lane", rc); err == nil {
				t.Fatal("uncertain marker allowed admission")
			}
			if _, err := os.Lstat(path); err != nil {
				t.Fatalf("uncertain marker was removed: %v", err)
			}
			if n := spawnCount(logPath, 0); n != 0 {
				t.Fatalf("started %d consumers with uncertain marker", n)
			}
		})
	}
}

func TestParseConsumerMarkerLegacyShapes(t *testing.T) {
	for _, contents := range []string{"4242\n", "4242\n\n", "4242\nTue Nov 17 21:19:09 2026\n"} {
		pid, _, err := parseConsumerMarker([]byte(contents))
		if err != nil || pid != 4242 {
			t.Fatalf("legacy marker %q: pid=%d err=%v", contents, pid, err)
		}
	}
}

func TestAdoptionDoesNotReadOrDeleteMarkerWithoutLock(t *testing.T) {
	root := t.TempDir()
	path := consumerPIDFilePath(root, "lane")
	if err := os.WriteFile(path, []byte("not-a-pid\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := consumerAdmissionLock
	consumerAdmissionLock = func(string) (func(), error) { return nil, errors.New("synthetic lock failure") }
	defer func() { consumerAdmissionLock = old }()
	if _, err := adoptRunningConsumer(root, "lane"); err == nil {
		t.Fatal("adoption ignored lock failure")
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "not-a-pid\n" {
		t.Fatalf("marker changed: %q, %v", got, err)
	}
}

func TestConsumerCleanupDoesNotRemoveSuccessorMarker(t *testing.T) {
	root := t.TempDir()
	unlock, err := lockConsumerAdmission(consumerAdmissionLockPath(root, "lane"))
	if err != nil {
		t.Fatal(err)
	}
	unlock()
	oldFile, oldBytes, err := publishConsumerPIDFile(root, "lane", 4242, "old")
	if err != nil {
		t.Fatal(err)
	}
	old := &consumerRun{markerFile: oldFile, markerBytes: oldBytes}
	// Identical contents cannot distinguish generations; the retained inode can.
	newFile, newBytes, err := publishConsumerPIDFile(root, "lane", 4242, "old")
	if err != nil {
		_ = oldFile.Close()
		t.Fatal(err)
	}
	newRun := &consumerRun{markerFile: newFile, markerBytes: newBytes}
	if err := clearOwnedConsumerMarker(root, "lane", old); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(consumerPIDFilePath(root, "lane"))
	if err != nil || string(got) != newBytes {
		t.Fatalf("successor marker changed: %q, %v", got, err)
	}
	if err := clearOwnedConsumerMarker(root, "lane", newRun); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(consumerPIDFilePath(root, "lane")); !os.IsNotExist(err) {
		t.Fatalf("owned marker survived cleanup: %v", err)
	}
}

func TestConsumerCleanupPreservesInPlaceChangedMarker(t *testing.T) {
	root := t.TempDir()
	unlock, err := lockConsumerAdmission(consumerAdmissionLockPath(root, "lane"))
	if err != nil {
		t.Fatal(err)
	}
	unlock()
	f, original, err := publishConsumerPIDFile(root, "lane", 4242, "old")
	if err != nil {
		t.Fatal(err)
	}
	run := &consumerRun{markerFile: f, markerBytes: original}
	if err := os.WriteFile(consumerPIDFilePath(root, "lane"), []byte("changed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := clearOwnedConsumerMarker(root, "lane", run); err == nil {
		t.Fatal("in-place marker change was not detected")
	}
	if got, err := os.ReadFile(consumerPIDFilePath(root, "lane")); err != nil || string(got) != "changed\n" {
		t.Fatalf("changed marker lost: %q, %v", got, err)
	}
}

func TestConsumerCleanupDoesNotCreateMissingAdmissionLock(t *testing.T) {
	root := t.TempDir()
	f, contents, err := publishConsumerPIDFile(root, "lane", 4242, "old")
	if err != nil {
		t.Fatal(err)
	}
	if err := clearOwnedConsumerMarker(root, "lane", &consumerRun{markerFile: f, markerBytes: contents}); err == nil {
		t.Fatal("cleanup succeeded without its original admission lock")
	}
	if _, err := os.Stat(consumerAdmissionLockPath(root, "lane")); !os.IsNotExist(err) {
		t.Fatalf("cleanup recreated missing lock: %v", err)
	}
}
