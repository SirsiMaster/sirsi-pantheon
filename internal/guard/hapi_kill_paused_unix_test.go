//go:build darwin || linux

package guard

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"testing"
	"time"
)

// TestHelperCatchesSIGTERM is not a test: it is the child of the test below,
// a program that handles SIGTERM itself, as a model server does.
func TestHelperCatchesSIGTERM(t *testing.T) {
	if os.Getenv("HAPI_HELPER_CHILD") != "1" {
		return
	}
	term := make(chan os.Signal, 1)
	signal.Notify(term, syscall.SIGTERM)
	fmt.Println("ready")
	select {
	case <-term:
		os.Exit(7)
	case <-time.After(time.Minute):
		os.Exit(1)
	}
}

// Real signals, on this test's own child only: paused and then killed in one
// emergency pass, it must run its handler and exit rather than stay stopped.
func TestEmergencyKillEndsAPausedChild(t *testing.T) {
	child := exec.Command(os.Args[0], "-test.run=^TestHelperCatchesSIGTERM$")
	child.Env = append(os.Environ(), "HAPI_HELPER_CHILD=1")
	out, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Skipf("no child process: %v", err)
	}
	t.Cleanup(func() { _ = child.Process.Kill() })
	if line, err := bufio.NewReader(out).ReadString('\n'); line != "ready\n" {
		t.Fatalf("child not ready: %q %v", line, err)
	}
	exited := make(chan struct{})
	go func() { _ = child.Wait(); close(exited) }()

	pid := child.Process.Pid
	start, ok := processStartToken(pid)
	if !ok {
		t.Fatal("cannot read the child's start token")
	}
	oldGoverned, oldSample := getGovernedFn(), hapiSampleFn
	t.Cleanup(func() { setGovernedFn(oldGoverned); setHapiSampleFn(oldSample) })
	setGovernedFn(func() map[int]hapiGoverned { return map[int]hapiGoverned{pid: {Name: "helper", Start: start}} })
	setHapiSampleFn(func() (MemSample, error) {
		return sampleAt(2, MemProc{PID: pid, Name: "helper", RSS: 40 * gb}), nil
	})

	g := DefaultMemGovernor()
	g.Govern = true
	res, err := g.GovernOnce()
	if err != nil || len(res.Suspended) != 1 {
		t.Fatalf("the child must be paused first: %+v err=%v", res, err)
	}
	select {
	case <-exited:
		if code := child.ProcessState.ExitCode(); code != 7 {
			t.Fatalf("child ended without running its handler: %v", child.ProcessState)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("child is still paused after the emergency kill (holding=%v)", g.Holding())
	}
	if g.Holding() {
		t.Fatal("a killed and continued child must be forgotten")
	}
}
