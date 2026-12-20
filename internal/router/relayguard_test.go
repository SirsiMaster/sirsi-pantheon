package router

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// secret stands for the host token inside the relay plist. It must never reach a log, the status
// file or any launchctl argument.
const guardTestSecret = "SECRET-TOKEN-XYZ"

// fakeLaunchd is the whole of launchd for these tests: nothing here touches the real one.
type fakeLaunchd struct {
	mu                 sync.Mutex
	calls              [][]string
	loaded             bool
	pid                int
	leavingOnBootout   int  // prints that still succeed (no pid) after bootout
	leaving            int  // remaining "still leaving" prints
	bootstrapFail      int  // fail the next N bootstraps
	dropAfterBootstrap bool // bootstrap returns 0 but the job is gone on the next print
	nextPID            int
}

func (f *fakeLaunchd) run(args ...string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, append([]string(nil), args...))
	switch args[0] {
	case "print":
		if f.loaded {
			out := "system/ai.sirsi.router.relay = {\n\tstate = running\n\tenvironment = {\n\t\tSIRSI_ROUTER_TOKEN => " + guardTestSecret + "\n\t}\n"
			if f.pid > 0 {
				out += fmt.Sprintf("\tpid = %d\n", f.pid)
			}
			return []byte(out + "}\n"), nil
		}
		if f.leaving > 0 {
			f.leaving--
			return []byte("system/ai.sirsi.router.relay = {\n\tstate = waiting\n}\n"), nil
		}
		return nil, errors.New("exit status 113")
	case "bootstrap":
		if f.bootstrapFail > 0 {
			f.bootstrapFail--
			return nil, errors.New("exit status 5")
		}
		if f.leaving > 0 {
			return nil, errors.New("exit status 5")
		}
		f.nextPID++
		f.loaded, f.pid = true, 1000+f.nextPID
		if f.dropAfterBootstrap {
			f.dropAfterBootstrap = false
			f.loaded, f.pid = false, 0
		}
		return nil, nil
	case "bootout":
		f.loaded, f.pid = false, 0
		f.leaving = f.leavingOnBootout
		return nil, nil
	case "kickstart":
		f.nextPID++
		f.pid = 2000 + f.nextPID
		return nil, nil
	}
	return nil, nil
}

func (f *fakeLaunchd) count(verb string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if c[0] == verb {
			n++
		}
	}
	return n
}

func (f *fakeLaunchd) lastCall(verb string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := len(f.calls) - 1; i >= 0; i-- {
		if f.calls[i][0] == verb {
			return f.calls[i]
		}
	}
	return nil
}

type guardFixture struct {
	t     *testing.T
	dir   string
	paths guardPaths
	fake  *fakeLaunchd
	g     *relayGuard
	now   time.Time
}

func guardPlist(label string, args []string) []byte {
	b, _ := json.Marshal(map[string]any{"Label": label, "ProgramArguments": args, "SIRSI_ROUTER_TOKEN": guardTestSecret})
	return b
}

func newGuardFixture(t *testing.T) *guardFixture {
	t.Helper()
	dir := t.TempDir()
	p := guardPaths{
		Plist:    filepath.Join(dir, "LaunchDaemons", RelayLaunchAgentLabel+".plist"),
		StateDir: filepath.Join(dir, "state"),
		Spool:    filepath.Join(dir, "spool"),
		Log:      filepath.Join(dir, "var", "relay-guard.log"),
		Status:   filepath.Join(dir, "var", "relay-guard-status.json"),
		RelayBin: filepath.Join(dir, "libexec", "sirsi"),
		SelfBin:  filepath.Join(dir, "libexec", "sirsi-self"),
	}
	p.LockFile = filepath.Join(filepath.Dir(p.Plist), "."+filepath.Base(p.Plist)+".lifecycle-lock")
	for _, d := range []string{filepath.Dir(p.Plist), p.Spool, filepath.Dir(p.Log), filepath.Dir(p.RelayBin)} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(p.StateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, b := range []string{p.RelayBin, p.SelfBin} {
		if err := os.WriteFile(b, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	fx := &guardFixture{t: t, dir: dir, paths: p, fake: &fakeLaunchd{loaded: true, pid: 500}, now: time.Now().Truncate(time.Second)}
	fx.writePlist(guardPlist(RelayLaunchAgentLabel, []string{p.RelayBin, "router", "relay", "serve", "--spool", p.Spool}), 0o600)
	// Test bytes are JSON, so the production plutil conversion is the identity here.
	fx.g = newRelayGuard(p, uint32(os.Getuid()), fx.fake.run, func(b []byte) ([]byte, error) { return b, nil }, func() time.Time { return fx.now })
	return fx
}

func (fx *guardFixture) writePlist(b []byte, mode os.FileMode) {
	fx.t.Helper()
	_ = os.Remove(fx.paths.Plist)
	if err := os.WriteFile(fx.paths.Plist, b, mode); err != nil {
		fx.t.Fatal(err)
	}
	if err := os.Chmod(fx.paths.Plist, mode); err != nil {
		fx.t.Fatal(err)
	}
}

func (fx *guardFixture) writeLKG(b []byte) {
	fx.t.Helper()
	if err := os.WriteFile(filepath.Join(fx.paths.StateDir, guardLKGName), b, 0o600); err != nil {
		fx.t.Fatal(err)
	}
}

func (fx *guardFixture) readFile(p string) string {
	b, _ := os.ReadFile(p)
	return string(b)
}

// tick advances the fake clock 5 s and runs one guard check, n times.
func (fx *guardFixture) tick(n int) {
	for i := 0; i < n; i++ {
		fx.now = fx.now.Add(5 * time.Second)
		fx.g.Step()
	}
}

// laneDirs creates a lane's directories with every relay-activity directory stamped at at.
func (fx *guardFixture) laneDirs(lane string, at time.Time) {
	fx.t.Helper()
	for _, d := range []string{"req", "inflight", "outbox", "res"} {
		p := filepath.Join(fx.paths.Spool, lane, d)
		if err := os.MkdirAll(p, 0o700); err != nil {
			fx.t.Fatal(err)
		}
		if d != "req" {
			_ = os.Chtimes(p, at, at)
		}
	}
}

// req writes a request file whose mtime is age before the fake now, then restores the lane's
// activity directories to quiet (older than the request).
func (fx *guardFixture) req(lane, id string, age time.Duration) string {
	fx.t.Helper()
	fx.laneDirs(lane, fx.now.Add(-age-time.Hour))
	p := filepath.Join(fx.paths.Spool, lane, "req", id+".json")
	if err := os.WriteFile(p, []byte("{}"), 0o600); err != nil {
		fx.t.Fatal(err)
	}
	at := fx.now.Add(-age)
	if err := os.Chtimes(p, at, at); err != nil {
		fx.t.Fatal(err)
	}
	return p
}

func (fx *guardFixture) mustNotContainSecret() {
	fx.t.Helper()
	for _, name := range []string{fx.paths.Log, fx.paths.Status} {
		if strings.Contains(fx.readFile(name), guardTestSecret) {
			fx.t.Fatalf("%s leaked the token", name)
		}
	}
	fx.fake.mu.Lock()
	defer fx.fake.mu.Unlock()
	for _, c := range fx.fake.calls {
		if strings.Contains(strings.Join(c, " "), guardTestSecret) {
			fx.t.Fatalf("launchctl argv carries the token: %v", c)
		}
	}
}

func TestGuardUnloadedToLoaded(t *testing.T) {
	fx := newGuardFixture(t)
	fx.fake.loaded, fx.fake.pid = false, 0
	fx.tick(1)
	if fx.fake.count("bootstrap") != 0 {
		t.Fatal("one failed check must not bootstrap: needs two consecutive")
	}
	fx.tick(1)
	if fx.fake.count("bootstrap") != 1 {
		t.Fatalf("two consecutive unloaded checks must bootstrap once, got %d", fx.fake.count("bootstrap"))
	}
	want := []string{"bootstrap", "system", fx.paths.Plist}
	if got := fx.fake.lastCall("bootstrap"); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("bootstrap argv %v, want %v", got, want)
	}
	fx.tick(1) // a later check sees the pid
	var st guardStatus
	if err := json.Unmarshal([]byte(fx.readFile(fx.paths.Status)), &st); err != nil {
		t.Fatal(err)
	}
	if st.State != "healthy" || st.PID == 0 || st.Counts.Bootstraps != 1 {
		t.Fatalf("status after recovery: %+v", st)
	}
	fx.mustNotContainSecret()
}

func TestGuardAsyncBootoutRace(t *testing.T) {
	fx := newGuardFixture(t)
	// bootout is asynchronous: print still succeeds (no pid) for a while and a bootstrap then fails.
	fx.fake.leavingOnBootout = 3
	_, _ = fx.fake.run("bootout", "system/"+RelayLaunchAgentLabel)
	_, _ = fx.fake.run("bootstrap", "system", fx.paths.Plist) // the failed 26-minute-outage bootstrap
	if fx.fake.loaded {
		t.Fatal("fixture: the racing bootstrap must fail")
	}
	fx.tick(20)
	if !fx.fake.loaded || fx.fake.pid == 0 {
		t.Fatalf("guard did not bring the relay back: loaded=%v pid=%d", fx.fake.loaded, fx.fake.pid)
	}
	if fx.fake.count("kickstart") != 0 {
		t.Fatal("a job that is merely leaving must not be kickstarted")
	}
}

func TestGuardBootstrapSuccessNeedsLaterPID(t *testing.T) {
	fx := newGuardFixture(t)
	fx.fake.loaded, fx.fake.pid = false, 0
	fx.fake.dropAfterBootstrap = true // bootstrap returns 0, then the leaving job takes the new one with it
	fx.tick(2)
	if fx.fake.count("bootstrap") != 1 {
		t.Fatal("setup: expected the first bootstrap")
	}
	fx.tick(1) // job is gone again: must retry without waiting for two fresh checks
	if fx.fake.count("bootstrap") != 2 {
		t.Fatalf("bootstrap exit 0 is not success until a pid is seen; bootstraps=%d", fx.fake.count("bootstrap"))
	}
	fx.tick(2)
	var st guardStatus
	_ = json.Unmarshal([]byte(fx.readFile(fx.paths.Status)), &st)
	if st.State != "healthy" {
		t.Fatalf("state %q, want healthy", st.State)
	}
}

func TestGuardBootstrapFailsRepeatedlyThenRecovers(t *testing.T) {
	fx := newGuardFixture(t)
	fx.fake.loaded, fx.fake.pid = false, 0
	fx.fake.bootstrapFail = 40
	var times []time.Time
	prev := 0
	for i := 0; i < 80 && fx.fake.bootstrapFail > 0; i++ {
		fx.tick(1)
		if n := fx.fake.count("bootstrap"); n != prev {
			prev = n
			times = append(times, fx.now)
		}
	}
	if len(times) < 6 {
		t.Fatalf("guard gave up: only %d attempts", len(times))
	}
	for i := 1; i < len(times); i++ {
		gap := times[i].Sub(times[i-1])
		if gap > 35*time.Second {
			t.Fatalf("backoff exceeded the cap: %v between attempts %d and %d", gap, i-1, i)
		}
		if i >= 2 && gap < 5*time.Second {
			t.Fatalf("no backoff: %v", gap)
		}
	}
	if fx.fake.count("enable") == 0 {
		t.Fatal("a failing bootstrap should try `enable` once (a persistently disabled label cannot bootstrap)")
	}
	fx.fake.bootstrapFail = 0
	fx.tick(14)
	if !fx.fake.loaded || fx.fake.pid == 0 {
		t.Fatal("guard did not recover once bootstrap started working")
	}
}

func TestGuardInvalidPlistRestoresLastKnownGood(t *testing.T) {
	fx := newGuardFixture(t)
	good := guardPlist(RelayLaunchAgentLabel, []string{fx.paths.RelayBin, "router", "relay", "serve", "--spool", fx.paths.Spool})
	fx.writeLKG(good)
	for name, bad := range map[string][]byte{
		"garbage":       []byte("not json"),
		"wrong label":   guardPlist("ai.sirsi.other", []string{fx.paths.RelayBin, "router", "relay", "serve", "--spool", fx.paths.Spool}),
		"wrong program": guardPlist(RelayLaunchAgentLabel, []string{"/tmp/evil", "router", "relay", "serve", "--spool", fx.paths.Spool}),
	} {
		t.Run(name, func(t *testing.T) {
			fx.fake.loaded, fx.fake.pid, fx.fake.calls = false, 0, nil
			fx.writePlist(bad, 0o600)
			fx.tick(2)
			if got := fx.readFile(fx.paths.Plist); got != string(good) {
				t.Fatalf("plist not restored from last-known-good")
			}
			if st, _ := os.Lstat(fx.paths.Plist); st.Mode().Perm() != 0o600 {
				t.Fatalf("restored mode %o", st.Mode().Perm())
			}
			if fx.fake.count("bootstrap") != 1 {
				t.Fatal("restored plist must be bootstrapped")
			}
			if !strings.Contains(fx.readFile(fx.paths.Log), "RESTORED") {
				t.Fatal("restore must be recorded loudly in the log")
			}
			fx.mustNotContainSecret()
		})
	}
	t.Run("missing", func(t *testing.T) {
		fx.fake.loaded, fx.fake.pid, fx.fake.calls = false, 0, nil
		_ = os.Remove(fx.paths.Plist)
		fx.tick(2)
		if fx.readFile(fx.paths.Plist) != string(good) || fx.fake.count("bootstrap") != 1 {
			t.Fatal("missing plist not restored and bootstrapped")
		}
	})
}

func TestGuardInvalidPlistWithoutLKGRefuses(t *testing.T) {
	fx := newGuardFixture(t)
	fx.fake.loaded, fx.fake.pid = false, 0
	fx.writePlist([]byte("garbage"), 0o600)
	fx.tick(10)
	if fx.fake.count("bootstrap") != 0 {
		t.Fatal("must never bootstrap a plist that failed verification")
	}
	var st guardStatus
	_ = json.Unmarshal([]byte(fx.readFile(fx.paths.Status)), &st)
	if st.State != "refused" {
		t.Fatalf("state %q, want refused", st.State)
	}
}

func TestGuardValidButDifferentPlistIsNotRestored(t *testing.T) {
	fx := newGuardFixture(t)
	old := guardPlist(RelayLaunchAgentLabel, []string{fx.paths.RelayBin, "router", "relay", "serve", "--spool", fx.paths.Spool})
	fx.writeLKG(append([]byte(nil), old...))
	rotated := bytes.Replace(old, []byte(guardTestSecret), []byte("ROTATED-NEW-TOKEN"), 1)
	fx.writePlist(rotated, 0o600)
	fx.fake.loaded, fx.fake.pid = false, 0
	fx.tick(2)
	if fx.readFile(fx.paths.Plist) != string(rotated) {
		t.Fatal("a valid plist that merely differs from the copy must never be overwritten")
	}
	if fx.fake.count("bootstrap") != 1 {
		t.Fatal("the current plist must be bootstrapped")
	}
}

func TestGuardBootstrapFailingOverAMinuteRestores(t *testing.T) {
	fx := newGuardFixture(t)
	good := guardPlist(RelayLaunchAgentLabel, []string{fx.paths.RelayBin, "router", "relay", "serve", "--spool", fx.paths.Spool})
	fx.writeLKG(good)
	cur := bytes.Replace(good, []byte(guardTestSecret), []byte("NEWER"), 1)
	fx.writePlist(cur, 0o600)
	fx.fake.loaded, fx.fake.pid = false, 0
	fx.fake.bootstrapFail = 1000
	fx.tick(2 + 8) // < 60 s of failure
	if fx.readFile(fx.paths.Plist) != string(cur) {
		t.Fatal("restored before bootstrap had failed for a minute")
	}
	fx.tick(10) // > 60 s
	if fx.readFile(fx.paths.Plist) != string(good) {
		t.Fatal("bootstrap failing for over a minute must restore the last-known-good")
	}
	if _, err := os.Stat(filepath.Join(fx.paths.StateDir, guardRejectedName)); err != nil {
		t.Fatalf("the replaced plist should be kept in the root-only directory: %v", err)
	}
}

func TestGuardRefreshesLastKnownGoodAfterTenHealthyMinutes(t *testing.T) {
	fx := newGuardFixture(t)
	fx.tick(9 * 12) // 9 minutes
	if _, err := os.Stat(filepath.Join(fx.paths.StateDir, guardLKGName)); err == nil {
		t.Fatal("copy made before 10 healthy minutes")
	}
	fx.tick(2 * 12)
	lkg := filepath.Join(fx.paths.StateDir, guardLKGName)
	st, err := os.Lstat(lkg)
	if err != nil {
		t.Fatalf("no copy after 11 healthy minutes: %v", err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("copy mode %o", st.Mode().Perm())
	}
	if fx.readFile(lkg) != fx.readFile(fx.paths.Plist) {
		t.Fatal("copy differs from the plist")
	}
	// A relay restart resets the clock: the new plist is not copied until it too ran 10 minutes.
	rotated := bytes.Replace([]byte(fx.readFile(fx.paths.Plist)), []byte(guardTestSecret), []byte("ROTATED"), 1)
	fx.writePlist(rotated, 0o600)
	fx.tick(5 * 12)
	if fx.readFile(lkg) == string(rotated) {
		t.Fatal("a plist that has not run healthy for 10 minutes became the last-known-good")
	}
	fx.tick(7 * 12)
	if fx.readFile(lkg) != string(rotated) {
		t.Fatal("rotated plist never replaced the stale copy after 10+ healthy minutes")
	}
	fx.mustNotContainSecret()
}

func TestGuardStateDirMustBePrivate(t *testing.T) {
	fx := newGuardFixture(t)
	if err := os.Chmod(fx.paths.StateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	fx.tick(11 * 12)
	if _, err := os.Stat(filepath.Join(fx.paths.StateDir, guardLKGName)); err == nil {
		t.Fatal("copy written into a directory that is not 0700")
	}
}

func TestGuardNoActionWhenRelayIsPlausiblyWorking(t *testing.T) {
	cases := map[string]func(fx *guardFixture){
		"idle Mac": func(fx *guardFixture) { fx.laneDirs("alice", fx.now.Add(-2*time.Hour)) },
		// A slow cloud is covered by TestStallSlowCloudWithForwardsHangingButClaimsContinuingNeverRestarts
		// and TestStallCapFullAndHungNeverRestartsBeforeTheForwardTimeoutPasses: a static in-flight file
		// with waiting requests and no activity for 150 s is now, by design, a frozen relay.
		"no internet: held in the outbox, relay alive": func(fx *guardFixture) {
			fx.laneDirs("alice", fx.now.Add(-2*time.Hour))
			_ = os.WriteFile(filepath.Join(fx.paths.Spool, "alice", "outbox", "1-1-aa.json"), []byte("{}"), 0o600)
		},
		"request timestamp in the future": func(fx *guardFixture) {
			fx.req("alice", "1-1-aa", -10*time.Minute)
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			fx := newGuardFixture(t)
			setup(fx)
			fx.tick(40)
			if n := fx.fake.count("kickstart") + fx.fake.count("bootstrap") + fx.fake.count("bootout"); n != 0 {
				t.Fatalf("relay plausibly working but guard acted %d times: %v", n, fx.fake.calls)
			}
		})
	}
}

func TestGuardYoungRequestIsLeftAlone(t *testing.T) {
	fx := newGuardFixture(t)
	fx.req("alice", "1-1-aa", 0)
	fx.tick(7) // 35 s old at the end: under the 45 s of added-up unclaimed time
	if fx.fake.count("kickstart") != 0 {
		t.Fatal("a request younger than 45 s is a normal in-progress call")
	}
}

func TestGuardLoadedWithoutPIDKickstartsAfterAMinute(t *testing.T) {
	fx := newGuardFixture(t)
	fx.fake.pid = 0
	fx.tick(10) // 50 s
	if fx.fake.count("kickstart") != 0 {
		t.Fatal("launchd throttles a respawn for 10 s: do not act inside a minute")
	}
	fx.tick(4)
	if fx.fake.count("kickstart") != 1 {
		t.Fatalf("loaded with no pid for over a minute: want one kickstart, got %d", fx.fake.count("kickstart"))
	}
}

func TestGuardHoldHonouredThenExpires(t *testing.T) {
	fx := newGuardFixture(t)
	fx.fake.loaded, fx.fake.pid = false, 0
	if err := writeGuardHold(fx.paths.StateDir, fx.now, 10*time.Minute); err != nil {
		t.Fatal(err)
	}
	// the hold file's mtime is real "now", which is the fixture's base clock
	fx.tick(100) // 8m20s
	if fx.fake.count("bootstrap") != 0 {
		t.Fatal("guard acted during a hold")
	}
	fx.tick(30)
	if fx.fake.count("bootstrap") == 0 {
		t.Fatal("guard did not resume after the hold expired")
	}
}

func TestGuardForgottenHoldIsCappedAtThirtyMinutes(t *testing.T) {
	fx := newGuardFixture(t)
	fx.fake.loaded, fx.fake.pid = false, 0
	hold := filepath.Join(fx.paths.StateDir, guardHoldName)
	if err := os.WriteFile(hold, []byte(fx.now.Add(24*time.Hour).UTC().Format(time.RFC3339)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(hold, fx.now, fx.now)
	fx.tick(12 * 25) // 25 minutes
	if fx.fake.count("bootstrap") != 0 {
		t.Fatal("hold not honored inside 30 minutes")
	}
	fx.tick(12 * 8) // 33 minutes
	if fx.fake.count("bootstrap") == 0 {
		t.Fatal("a forgotten 24 h hold disabled the guard past 30 minutes")
	}
}

func TestGuardRefusesUntrustedHold(t *testing.T) {
	for name, mut := range map[string]func(fx *guardFixture, hold string){
		"symlink": func(fx *guardFixture, hold string) {
			real := filepath.Join(fx.dir, "elsewhere")
			_ = os.WriteFile(real, []byte(fx.now.Add(time.Hour).UTC().Format(time.RFC3339)), 0o600)
			_ = os.Remove(hold)
			_ = os.Symlink(real, hold)
		},
		"group writable": func(fx *guardFixture, hold string) { _ = os.Chmod(hold, 0o660) },
		"garbage":        func(fx *guardFixture, hold string) { _ = os.WriteFile(hold, []byte("forever"), 0o600) },
	} {
		t.Run(name, func(t *testing.T) {
			fx := newGuardFixture(t)
			fx.fake.loaded, fx.fake.pid = false, 0
			hold := filepath.Join(fx.paths.StateDir, guardHoldName)
			if err := os.WriteFile(hold, []byte(fx.now.Add(time.Hour).UTC().Format(time.RFC3339)), 0o600); err != nil {
				t.Fatal(err)
			}
			_ = os.Chtimes(hold, fx.now, fx.now)
			mut(fx, hold)
			fx.tick(3)
			if fx.fake.count("bootstrap") == 0 {
				t.Fatal("an untrusted hold file disabled the guard")
			}
		})
	}
	t.Run("wrong owner", func(t *testing.T) {
		fx := newGuardFixture(t)
		if err := writeGuardHold(fx.paths.StateDir, fx.now, 10*time.Minute); err != nil {
			t.Fatal(err)
		}
		if held, _ := fx.g.holdActive(fx.now); !held {
			t.Fatal("setup: a valid hold must be honored")
		}
		fx.g.rootUID++ // the file is now owned by someone who is not root
		if held, _ := fx.g.holdActive(fx.now); held {
			t.Fatal("hold owned by a non-root uid was honored")
		}
	})
}

func TestGuardRefusesUntrustedPlist(t *testing.T) {
	for name, mut := range map[string]func(fx *guardFixture){
		"symlink": func(fx *guardFixture) {
			real := filepath.Join(fx.dir, "real.plist")
			b, _ := os.ReadFile(fx.paths.Plist)
			_ = os.WriteFile(real, b, 0o600)
			_ = os.Remove(fx.paths.Plist)
			_ = os.Symlink(real, fx.paths.Plist)
		},
		"mode 0644": func(fx *guardFixture) { _ = os.Chmod(fx.paths.Plist, 0o644) },
		"mode 0666": func(fx *guardFixture) { _ = os.Chmod(fx.paths.Plist, 0o666) },
	} {
		t.Run(name, func(t *testing.T) {
			fx := newGuardFixture(t)
			fx.fake.loaded, fx.fake.pid = false, 0
			mut(fx)
			fx.tick(6)
			if fx.fake.count("bootstrap") != 0 {
				t.Fatal("bootstrapped a plist that failed the identity checks")
			}
		})
	}
	t.Run("wrong owner", func(t *testing.T) {
		fx := newGuardFixture(t)
		fx.fake.loaded, fx.fake.pid = false, 0
		fx.g.rootUID = uint32(os.Getuid()) + 1
		ok, _ := fx.g.plistValid()
		if ok {
			t.Fatal("plist not owned by root accepted")
		}
	})
}

func TestGuardRefusesWritableBinary(t *testing.T) {
	for _, which := range []string{"relay", "self"} {
		t.Run(which, func(t *testing.T) {
			fx := newGuardFixture(t)
			fx.fake.loaded, fx.fake.pid = false, 0
			bin := fx.paths.RelayBin
			if which == "self" {
				bin = fx.paths.SelfBin
			}
			if err := os.Chmod(bin, 0o777); err != nil {
				t.Fatal(err)
			}
			fx.tick(6)
			if fx.fake.count("bootstrap") != 0 {
				t.Fatal("acted while a binary was writable by others")
			}
			var st guardStatus
			_ = json.Unmarshal([]byte(fx.readFile(fx.paths.Status)), &st)
			if st.State != "refused" {
				t.Fatalf("state %q, want refused", st.State)
			}
		})
	}
}

func TestGuardSkipsWhileRelayLifecycleLockIsHeld(t *testing.T) {
	fx := newGuardFixture(t)
	fx.fake.loaded, fx.fake.pid = false, 0
	f, err := os.OpenFile(fx.paths.LockFile, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	fx.tick(10)
	if fx.fake.count("bootstrap") != 0 {
		t.Fatal("guard fought the installer's relay maintenance")
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	fx.tick(3)
	if fx.fake.count("bootstrap") == 0 {
		t.Fatal("guard never resumed after maintenance released the lock")
	}
}

func TestGuardExitsWhenItsOwnBinaryIsReplaced(t *testing.T) {
	fx := newGuardFixture(t)
	fx.now = fx.now.Add(5 * time.Second)
	if fx.g.Step() {
		t.Fatal("exited with an unchanged binary")
	}
	repl := fx.paths.SelfBin + ".new"
	_ = os.WriteFile(repl, []byte("new"), 0o755)
	if err := os.Rename(repl, fx.paths.SelfBin); err != nil {
		t.Fatal(err)
	}
	fx.now = fx.now.Add(5 * time.Second)
	if !fx.g.Step() {
		t.Fatal("an updated binary must make the guard exit so launchd starts the new one")
	}
}

func TestGuardLogsStateChangesNotPolls(t *testing.T) {
	fx := newGuardFixture(t)
	fx.tick(200)
	lines := strings.Count(fx.readFile(fx.paths.Log), "\n")
	if lines > 3 {
		t.Fatalf("steady state wrote %d log lines", lines)
	}
	fx.fake.loaded, fx.fake.pid = false, 0
	fx.tick(4)
	if strings.Count(fx.readFile(fx.paths.Log), "\n") <= lines {
		t.Fatal("a state change was not logged")
	}
}

func TestGuardLogIsSizeCapped(t *testing.T) {
	fx := newGuardFixture(t)
	big := bytes.Repeat([]byte("x"), guardLogCap+10)
	if err := os.WriteFile(fx.paths.Log, big, 0o644); err != nil {
		t.Fatal(err)
	}
	fx.g.event("test", "after the cap")
	st, _ := os.Stat(fx.paths.Log)
	if st.Size() > guardLogCap {
		t.Fatalf("log grew past the cap: %d", st.Size())
	}
	if _, err := os.Stat(fx.paths.Log + ".1"); err != nil {
		t.Fatal("rotated copy missing")
	}
}

func TestGuardStatusIsWorldReadableAndSecretFree(t *testing.T) {
	fx := newGuardFixture(t)
	fx.tick(2)
	st, err := os.Stat(fx.paths.Status)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o644 {
		t.Fatalf("status mode %o, want 0644", st.Mode().Perm())
	}
	fx.mustNotContainSecret()
}

func TestGuardLogRefusesSymlink(t *testing.T) {
	fx := newGuardFixture(t)
	target := filepath.Join(fx.dir, "victim")
	_ = os.WriteFile(target, []byte("keep"), 0o600)
	_ = os.Symlink(target, fx.paths.Log)
	fx.g.event("test", "must not follow")
	if fx.readFile(target) != "keep" {
		t.Fatal("log write followed a symlink")
	}
}

func TestPlutilConversionIsDarwinOnlyAndStdinOnly(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("plutil")
	}
	xml := RelayLaunchAgentPlist("/usr/local/libexec/sirsi-pantheon/sirsi", "/var/sirsipantheon/relay", "https://example.invalid", guardTestSecret)
	out, err := plutilToJSON([]byte(xml))
	if err != nil {
		t.Fatal(err)
	}
	var info guardPlistInfo
	if err := json.Unmarshal(out, &info); err != nil {
		t.Fatal(err)
	}
	if info.Label != RelayLaunchAgentLabel || len(info.ProgramArguments) != 6 || info.ProcessType != "Standard" {
		t.Fatalf("parsed %+v", info)
	}
}

func TestRelayPlistTemplateStaysStandard(t *testing.T) {
	if !strings.Contains(RelayLaunchAgentPlist("/b", "/s", "https://example.invalid", "t"), "<key>ProcessType</key>\n  <string>Standard</string>") {
		t.Fatal("the relay plist must stay ProcessType Standard")
	}
}

func TestInstallRelayGuardWritesPlistAndLoads(t *testing.T) {
	fx := newGuardFixture(t)
	gl := &fakeGuardLoad{fake: &fakeLaunchd{}}
	inst := guardInstaller{
		paths: fx.paths, rootUID: uint32(os.Getuid()), run: gl.run, sleep: func(time.Duration) {},
		plistDir: filepath.Join(fx.dir, "daemons"), selfExe: fx.paths.RelayBin,
	}
	if err := os.MkdirAll(inst.plistDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := inst.install(); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(inst.plistDir, RelayGuardLabel+".plist"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{RelayGuardLabel, "<key>KeepAlive</key>", "<key>RunAtLoad</key>", "<string>Standard</string>", "<string>guard</string>", fx.paths.RelayBin} {
		if !strings.Contains(string(b), want) {
			t.Fatalf("guard plist lacks %q:\n%s", want, b)
		}
	}
	if strings.Contains(string(b), "Background") || strings.Contains(string(b), "TOKEN") {
		t.Fatal("guard plist must not be Background or carry a token")
	}
	if !gl.fake.loaded || gl.fake.pid == 0 {
		t.Fatal("guard daemon not loaded with a pid")
	}
	// An update replaces the running guard: bootout, wait for it to leave, bootstrap.
	gl.fake.leavingOnBootout = 3
	if err := inst.install(); err != nil {
		t.Fatal(err)
	}
	if gl.fake.count("bootout") != 1 || gl.fake.count("bootstrap") != 2 {
		t.Fatalf("update must bootout then bootstrap: %v", gl.fake.calls)
	}
	if got := gl.fake.lastCall("bootstrap"); got[1] != "system" || !strings.HasSuffix(got[2], RelayGuardLabel+".plist") {
		t.Fatalf("bootstrap argv %v", got)
	}
	// Installing the guard never touches the relay itself.
	for _, c := range gl.fake.calls {
		if strings.Contains(strings.Join(c, " "), RelayLaunchAgentLabel+" ") || strings.HasSuffix(strings.Join(c, " "), "system/"+RelayLaunchAgentLabel) {
			t.Fatalf("installer touched the relay: %v", c)
		}
	}
}

func TestInstallRelayGuardRefusesUntrustedBinary(t *testing.T) {
	fx := newGuardFixture(t)
	_ = os.Chmod(fx.paths.RelayBin, 0o777)
	inst := guardInstaller{paths: fx.paths, rootUID: uint32(os.Getuid()), run: (&fakeGuardLoad{fake: &fakeLaunchd{}}).run, sleep: func(time.Duration) {},
		plistDir: filepath.Join(fx.dir, "daemons"), selfExe: fx.paths.RelayBin}
	if err := inst.install(); err == nil {
		t.Fatal("installed a daemon that runs a world-writable binary as root")
	}
	inst.selfExe = "/tmp/elsewhere/sirsi"
	_ = os.Chmod(fx.paths.RelayBin, 0o755)
	if err := inst.install(); err == nil {
		t.Fatal("installed from a binary that is not the system libexec copy")
	}
}

func TestInstallRelayGuardNeedsRoot(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("running as root")
	}
	if err := InstallRelayGuard(); err == nil || !strings.Contains(err.Error(), "root") {
		t.Fatalf("want a root requirement, got %v", err)
	}
}

func TestWriteGuardHoldCapsAtThirtyMinutes(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	if err := writeGuardHold(dir, now, 3*time.Hour); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, guardHoldName))
	exp, err := time.Parse(time.RFC3339, strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	if exp.Sub(now) > 30*time.Minute+time.Second {
		t.Fatalf("hold longer than 30 minutes: %v", exp.Sub(now))
	}
	st, _ := os.Stat(filepath.Join(dir, guardHoldName))
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("hold mode %o", st.Mode().Perm())
	}
}

// fakeGuardLoad lets the installer test drive the same fake launchd for the guard's own label.
type fakeGuardLoad struct{ fake *fakeLaunchd }

func (f *fakeGuardLoad) run(args ...string) ([]byte, error) { return f.fake.run(args...) }
