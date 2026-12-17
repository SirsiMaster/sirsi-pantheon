//go:build unix

package guard

import (
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// PID-reuse safety (SHA HAPI175-PID-IDENTITY): consent and every signal are bound
// to the process incarnation (start token), never the bare PID. Registry tests
// drive the startTokenFn seam; signal tests use a throwaway `sleep` child of the
// test process (never any other process).

// fakeTokens swaps startTokenFn for a map-driven fake (A21: via the accessors).
type fakeTokens struct {
	mu sync.Mutex
	m  map[int]string
}

func (f *fakeTokens) set(pid int, tok string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if tok == "" {
		delete(f.m, pid)
		return
	}
	f.m[pid] = tok
}

func withFakeTokens(t *testing.T) *fakeTokens {
	t.Helper()
	f := &fakeTokens{m: map[int]string{}}
	old := getStartTokenFn()
	setStartTokenFn(func(pid int) (string, bool) {
		f.mu.Lock()
		defer f.mu.Unlock()
		v, ok := f.m[pid]
		return v, ok
	})
	t.Cleanup(func() { setStartTokenFn(old) })
	return f
}

func TestRegisterRefusedWithoutStartToken(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	withFakeTokens(t) // no tokens readable
	if err := HapiRegisterGoverned(os.Getpid(), "broker"); err == nil {
		t.Fatal("registration without a readable start token must be refused")
	}
	if b, err := os.ReadFile(hapiGovernedPath()); err == nil && strings.TrimSpace(string(b)) != "" {
		t.Fatalf("refused registration must record nothing, file has %q", b)
	}
	if got := hapiGovernedPIDs(); len(got) != 0 {
		t.Fatalf("nothing may be governed, got %v", got)
	}
}

func TestLegacyLineNeverConsentsAndIsPruned(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	tok := withFakeTokens(t)
	self, parent := os.Getpid(), os.Getppid()
	tok.set(self, "A")
	tok.set(parent, "P")
	if err := os.MkdirAll(strings.TrimSuffix(hapiGovernedPath(), "/hapi-governed"), 0o755); err != nil {
		t.Fatal(err)
	}
	legacy := strconv.Itoa(parent) + " legacy-broker\n" // live pid, no start=
	if err := os.WriteFile(hapiGovernedPath(), []byte(legacy), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := hapiGovernedPIDs(); len(got) != 0 {
		t.Fatalf("legacy line (no start=) must never consent, got %v", got)
	}
	// The next write prunes it from disk.
	if err := HapiRegisterGoverned(self, "broker"); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(hapiGovernedPath())
	if strings.Contains(string(b), "legacy-broker") {
		t.Fatalf("legacy line must be pruned on next write, file: %q", b)
	}
	if got := hapiGovernedPIDs(); len(got) != 1 || got[self].Start != "A" {
		t.Fatalf("want only the registered incarnation, got %v", got)
	}
}

func TestReusedPIDExcludedFromGovernedSet(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	tok := withFakeTokens(t)
	self := os.Getpid()
	tok.set(self, "A")
	if err := HapiRegisterGoverned(self, "broker"); err != nil {
		t.Fatal(err)
	}
	if _, ok := hapiGovernedPIDs()[self]; !ok {
		t.Fatal("matching token must be governed")
	}
	tok.set(self, "B") // same PID, different incarnation
	if got := hapiGovernedPIDs(); len(got) != 0 {
		t.Fatalf("reused PID (token changed) must not be governed, got %v", got)
	}
}

func TestProcessStartTokenRealOS(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("start token implemented on darwin/linux only")
	}
	a, ok := processStartToken(os.Getpid())
	if !ok || a == "" {
		t.Fatalf("own process must have a token, got %q ok=%v", a, ok)
	}
	if b, _ := processStartToken(os.Getpid()); b != a {
		t.Fatalf("token must be stable across calls: %q vs %q", a, b)
	}
	if tok, ok := processStartToken(bogusPID); ok {
		t.Fatalf("nonexistent pid must have no token, got %q", tok)
	}
}

// sleeper starts a throwaway child, returns it with its real token.
func sleeper(t *testing.T) (*exec.Cmd, string) {
	t.Helper()
	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Skipf("cannot spawn sleep: %v", err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _, _ = cmd.Process.Wait() })
	tok, ok := processStartToken(cmd.Process.Pid)
	if !ok {
		t.Skip("no start token on this platform")
	}
	return cmd, tok
}

func stopped(pid int) bool {
	out, _ := exec.Command("ps", "-o", "state=", "-p", strconv.Itoa(pid)).Output()
	return strings.HasPrefix(strings.TrimSpace(string(out)), "T")
}

func alive(cmd *exec.Cmd) bool { return cmd.Process.Signal(syscall.Signal(0)) == nil }

// govFixture installs a governor over a real sleep child using the REAL
// suspend/resume/kill primitives; `recorded` is the token consent was bound to.
func govFixture(t *testing.T, pid int, recorded string) {
	t.Helper()
	og := getGovernedFn()
	prevAuth, prevLevel := lastPressureAuth.Load(), lastPressureLevel.Load()
	lastPressureAuth.Store(false)
	lastPressureLevel.Store(int32(PressureUnknown))
	setGovernedFn(func() map[int]hapiGoverned { return map[int]hapiGoverned{pid: {Name: "sleep", Start: recorded}} })
	t.Cleanup(func() {
		setGovernedFn(og)
		lastPressureLevel.Store(prevLevel)
		lastPressureAuth.Store(prevAuth)
	})
}

func govPass(t *testing.T, g *MemGovernor, pct float64, pid int) GovernResult {
	t.Helper()
	og := hapiSampleFn
	setHapiSampleFn(func() (MemSample, error) {
		return sampleAt(pct, MemProc{PID: pid, Name: "sleep", RSS: 20 * gb}), nil
	})
	defer setHapiSampleFn(og)
	res, err := g.GovernOnce()
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestSuspendResumeBoundToIncarnation(t *testing.T) {
	for _, reuseWhileStopped := range []bool{false, true} {
		name := "same incarnation resumes"
		if reuseWhileStopped {
			name = "reused pid is never resumed"
		}
		t.Run(name, func(t *testing.T) {
			cmd, tok := sleeper(t)
			pid := cmd.Process.Pid
			govFixture(t, pid, tok)
			g := DefaultMemGovernor()
			g.Govern = true

			govPass(t, g, 7, pid) // critical → real SIGSTOP on our child
			time.Sleep(150 * time.Millisecond)
			if !stopped(pid) {
				t.Fatal("setup: child should be stopped")
			}
			if got := g.suspended[pid].Start; got != tok {
				t.Fatalf("suspended map must remember the token, got %q want %q", got, tok)
			}

			if reuseWhileStopped {
				old := getStartTokenFn()
				setStartTokenFn(func(p int) (string, bool) {
					if p == pid {
						return "reused-incarnation", true
					}
					return old(p)
				})
				defer setStartTokenFn(old)
			}
			govPass(t, g, 40, pid) // recovery → resume attempt
			time.Sleep(150 * time.Millisecond)

			if len(g.suspended) != 0 {
				t.Fatalf("entry must be dropped either way, got %v", g.suspended)
			}
			if reuseWhileStopped && !stopped(pid) {
				t.Fatal("SIGCONT was delivered to a reused PID")
			}
			if !reuseWhileStopped && stopped(pid) {
				t.Fatal("happy path must resume the process")
			}
		})
	}
}

func TestSuspendRefusedWhenRecordedTokenDiffers(t *testing.T) {
	cmd, _ := sleeper(t)
	pid := cmd.Process.Pid
	govFixture(t, pid, "stale-incarnation") // consent was for a different process
	g := DefaultMemGovernor()
	g.Govern = true
	res := govPass(t, g, 7, pid)
	time.Sleep(150 * time.Millisecond)
	if stopped(pid) || len(res.Suspended) != 0 || len(g.suspended) != 0 {
		t.Fatalf("must not suspend a stranger: stopped=%v res=%v suspended=%v", stopped(pid), res.Suspended, g.suspended)
	}
}

func TestKillBoundToIncarnation(t *testing.T) {
	for _, reuse := range []bool{false, true} {
		name := "same incarnation is terminated"
		if reuse {
			name = "reused pid is never signaled"
		}
		t.Run(name, func(t *testing.T) {
			cmd, tok := sleeper(t)
			pid := cmd.Process.Pid
			govFixture(t, pid, tok)
			if reuse {
				old := getStartTokenFn()
				setStartTokenFn(func(p int) (string, bool) {
					if p == pid {
						return "reused-incarnation", true
					}
					return old(p)
				})
				defer setStartTokenFn(old)
			}
			g := DefaultMemGovernor()
			g.Govern = true
			res := govPass(t, g, 2, pid) // emergency
			time.Sleep(200 * time.Millisecond)
			if reuse {
				if !alive(cmd) || len(res.Actions) != 0 {
					t.Fatalf("reused PID must be left alone: alive=%v actions=%v", alive(cmd), res.Actions)
				}
				return
			}
			if len(res.Actions) == 0 {
				t.Fatalf("happy path must kill governed process, actions=%v", res.Actions)
			}
		})
	}
}

func TestResumeKillPrimitivesRefuseReusedPID(t *testing.T) {
	cmd, tok := sleeper(t)
	pid := cmd.Process.Pid
	if err := hapiResume(pid, tok+"-other"); err == nil {
		t.Fatal("resume with a non-matching token must refuse")
	}
	if err := hapiKill(pid, "sleep", ""); err == nil {
		t.Fatal("kill with no recorded token must refuse")
	}
	if !alive(cmd) {
		t.Fatal("refused kill must not signal")
	}
}
