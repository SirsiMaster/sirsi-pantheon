package router

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// onceFixture is the guard fixture with a second fake launchd job for the resident guard daemon,
// and a clock that the guard's own sleeps advance.
func onceFixture(t *testing.T) (*guardFixture, *fakeLaunchd) {
	fx := newGuardFixture(t)
	guard := &fakeLaunchd{loaded: true, pid: 900}
	fx.g.run = func(args ...string) ([]byte, error) {
		if strings.Contains(strings.Join(args, " "), RelayGuardLabel) {
			return guard.run(args...)
		}
		return fx.fake.run(args...)
	}
	fx.g.sleep = func(d time.Duration) { fx.now = fx.now.Add(d) }
	fx.g.paths.GuardPlist = filepath.Join(filepath.Dir(fx.paths.Plist), RelayGuardLabel+".plist")
	if err := os.WriteFile(fx.g.paths.GuardPlist, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	return fx, guard
}

func decodeOnce(t *testing.T, r guardOnceResult) map[string]string {
	t.Helper()
	m := map[string]string{}
	if err := json.Unmarshal([]byte(r.line()), &m); err != nil {
		t.Fatalf("not one plain JSON object: %v", err)
	}
	for _, k := range []string{"state", "action", "reason"} {
		if _, ok := m[k]; !ok {
			t.Fatalf("missing %q in %s", k, r.line())
		}
	}
	if strings.Contains(r.line(), guardTestSecret) || strings.Contains(r.line(), "\n") {
		t.Fatalf("unsafe output %q", r.line())
	}
	return m
}

func TestGuardOnceHealthyDoesNothing(t *testing.T) {
	fx, guard := onceFixture(t)
	r := fx.g.once()
	if r.Code != GuardOnceHealthy {
		t.Fatalf("code %d %s", r.Code, r.line())
	}
	if m := decodeOnce(t, r); m["state"] != "healthy" || m["action"] != "none" {
		t.Fatalf("%v", m)
	}
	// The caller could not reach the Mac, but the relay is loaded with a pid and the spool is quiet:
	// the stall rule decides, so nothing is restarted.
	for _, v := range []string{"kickstart", "bootstrap", "bootout"} {
		if fx.fake.count(v)+guard.count(v) != 0 {
			t.Fatalf("a healthy relay was touched: %s", v)
		}
	}
}

func TestGuardOnceRepairsAnUnloadedRelayAndReloadsTheGuard(t *testing.T) {
	fx, guard := onceFixture(t)
	fx.fake.loaded, fx.fake.pid = false, 0
	guard.loaded, guard.pid = false, 0
	r := fx.g.once()
	if r.Code != GuardOnceRepaired {
		t.Fatalf("code %d %s", r.Code, r.line())
	}
	if m := decodeOnce(t, r); !strings.Contains(m["action"], "bootstrap") || !strings.Contains(m["action"], "guard-reload") {
		t.Fatalf("%v", m)
	}
	if !fx.fake.loaded || fx.fake.pid == 0 || !guard.loaded {
		t.Fatal("relay and guard must both be loaded afterwards")
	}
	fx.mustNotContainSecret()
}

func TestGuardOnceHeldByTheHoldFile(t *testing.T) {
	fx, _ := onceFixture(t)
	fx.fake.loaded, fx.fake.pid = false, 0
	if err := writeGuardHold(fx.paths.StateDir, fx.now, 10*time.Minute); err != nil {
		t.Fatal(err)
	}
	r := fx.g.once()
	if r.Code != GuardOnceHeld || fx.fake.count("bootstrap") != 0 {
		t.Fatalf("code %d bootstraps %d", r.Code, fx.fake.count("bootstrap"))
	}
	decodeOnce(t, r)
}

func TestGuardOnceTriedAndFailed(t *testing.T) {
	fx, _ := onceFixture(t)
	fx.fake.loaded, fx.fake.pid = false, 0
	fx.fake.bootstrapFail = 1 << 20
	r := fx.g.once()
	if r.Code != GuardOnceFailed {
		t.Fatalf("code %d %s", r.Code, r.line())
	}
	if fx.fake.count("bootstrap") == 0 {
		t.Fatal("it never tried")
	}
	decodeOnce(t, r)
}

func TestGuardOnceCannotActOnUnsafeFiles(t *testing.T) {
	t.Run("writable binary", func(t *testing.T) {
		fx, _ := onceFixture(t)
		_ = os.Chmod(fx.paths.RelayBin, 0o777)
		if r := fx.g.once(); r.Code != GuardOnceCannot {
			t.Fatalf("code %d %s", r.Code, r.line())
		}
	})
	t.Run("plist invalid with no copy", func(t *testing.T) {
		fx, _ := onceFixture(t)
		fx.fake.loaded, fx.fake.pid = false, 0
		fx.writePlist([]byte("garbage"), 0o600)
		if r := fx.g.once(); r.Code != GuardOnceCannot || fx.fake.count("bootstrap") != 0 {
			t.Fatalf("code %d", r.Code)
		}
	})
	t.Run("guard daemon not loaded and its plist unsafe", func(t *testing.T) {
		fx, guard := onceFixture(t)
		guard.loaded = false
		_ = os.Chmod(fx.g.paths.GuardPlist, 0o666)
		if r := fx.g.once(); r.Code != GuardOnceCannot || guard.count("bootstrap") != 0 {
			t.Fatalf("code %d", r.Code)
		}
	})
}

func TestGuardOnceViaSudo(t *testing.T) {
	fx := newGuardFixture(t)
	self := fx.paths.SelfBin
	uid := uint32(os.Getuid())
	var got []string
	ok := func(code int, out string) guardSudoRun {
		return func(argv []string) (int, []byte, error) { got = argv; return code, []byte(out), nil }
	}
	line := `{"state":"repaired","action":"bootstrap","reason":"x"}`
	if code, out := onceViaSudo(uid, self, ok(10, line+"\n")); code != 10 || out != line {
		t.Fatalf("%d %q", code, out)
	}
	want := []string{"/usr/bin/sudo", "-n", self, "router", "relay", "guard", "--once"}
	if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("argv %v, want exactly %v", got, want)
	}
	for _, code := range []int{0, 11, 12, 13} {
		if c, _ := onceViaSudo(uid, self, ok(code, line)); c != code {
			t.Fatalf("exit code %d not passed through (got %d)", code, c)
		}
	}
	// sudo refusing prints nothing on stdout and exits 1.
	if code, out := onceViaSudo(uid, self, ok(1, "")); code != GuardOnceCannot || !strings.Contains(out, "sudo") {
		t.Fatalf("%d %q", code, out)
	}
	// A child that does not speak the contract is not trusted.
	if code, _ := onceViaSudo(uid, self, ok(0, "hello")); code != GuardOnceCannot {
		t.Fatalf("%d", code)
	}
	// An unsafe own binary is never handed to sudo.
	_ = os.Chmod(self, 0o777)
	called := false
	if code, _ := onceViaSudo(uid, self, func([]string) (int, []byte, error) { called = true; return 0, nil, nil }); code != GuardOnceCannot || called {
		t.Fatalf("code %d, sudo called=%v", code, called)
	}
}

func TestGuardOnceSharesTheResidentLock(t *testing.T) {
	fx, _ := onceFixture(t)
	fx.fake.loaded, fx.fake.pid = false, 0
	f, err := os.OpenFile(fx.paths.StateDir+"/"+guardLockName, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	// Someone else (the resident guard, mid-step) holds the lock: the resident step defers to it,
	// and --once waits its bound then reports it could not act, rather than racing.
	fx.tick(4)
	if fx.fake.count("bootstrap") != 0 {
		t.Fatal("a step ran while the lock was held")
	}
	if r := fx.g.once(); r.Code != GuardOnceCannot || fx.fake.count("bootstrap") != 0 {
		t.Fatalf("code %d", r.Code)
	}
}

func TestGuardOnceAndResidentRaceBootstrapOnce(t *testing.T) {
	fx := newGuardFixture(t)
	fx.fake.loaded, fx.fake.pid = false, 0
	real := func() time.Time { return time.Now() }
	id := func(b []byte) ([]byte, error) { return b, nil }
	once := newRelayGuard(fx.paths, uint32(os.Getuid()), fx.fake.run, id, real)
	once.sleep, once.onceTick, once.onceStable, once.onceDeadline = time.Sleep, 2*time.Millisecond, 30*time.Millisecond, 5*time.Second
	once.paths.GuardPlist = fx.paths.Plist + ".guard"
	_ = os.WriteFile(once.paths.GuardPlist, []byte("{}"), 0o644)
	resident := newRelayGuard(fx.paths, uint32(os.Getuid()), fx.fake.run, id, real)
	var res guardOnceResult
	var wg sync.WaitGroup
	done := make(chan struct{})
	wg.Add(2)
	go func() {
		defer wg.Done()
		defer close(done)
		res = once.once()
	}()
	go func() {
		defer wg.Done()
		for {
			select {
			case <-done:
				return
			default:
				resident.Step()
				time.Sleep(time.Millisecond)
			}
		}
	}()
	wg.Wait()
	if n := fx.fake.count("bootstrap"); n != 1 {
		t.Fatalf("resident guard and --once both acted: %d bootstraps", n)
	}
	if res.Code != GuardOnceRepaired && res.Code != GuardOnceHealthy {
		t.Fatalf("code %d %s", res.Code, res.line())
	}
}
