package router

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// churn is a set of live clients against a relay that is not claiming anything. Each client writes a
// request, withdraws it after `withdraw` (the real client does at 30 s) and writes the next one `gap`
// later. This is the frozen-relay-with-live-clients case: no file ever gets older than `withdraw`.
type churn struct {
	fx       *guardFixture
	withdraw time.Duration
	gap      time.Duration
	clients  []*churnClient
	seq      int
}

type churnClient struct {
	lane      string
	path      string
	born      time.Time
	idleUntil time.Time
}

func newChurn(fx *guardFixture, lanes []string, withdraw, gap time.Duration) *churn {
	c := &churn{fx: fx, withdraw: withdraw, gap: gap}
	for i, lane := range lanes {
		fx.laneDirs(lane, fx.now.Add(-2*time.Hour)) // the activity directories stay quiet
		cl := &churnClient{lane: lane}
		c.clients = append(c.clients, cl)
		c.write(cl, fx.now.Add(-time.Duration(i)*10*time.Second)) // staggered
	}
	return c
}

func (c *churn) write(cl *churnClient, at time.Time) {
	c.seq++
	cl.path = filepath.Join(c.fx.paths.Spool, cl.lane, "req", strings.Repeat("0", 3)+"-"+time.Duration(c.seq).String()+".json")
	if err := os.WriteFile(cl.path, []byte("{}"), 0o600); err != nil {
		c.fx.t.Fatal(err)
	}
	_ = os.Chtimes(cl.path, at, at)
	cl.born = at
}

func (c *churn) advance() {
	now := c.fx.now
	for _, cl := range c.clients {
		if cl.path != "" && now.Sub(cl.born) >= c.withdraw {
			_ = os.Remove(cl.path)
			cl.path, cl.idleUntil = "", now.Add(c.gap)
		}
		if cl.path == "" && !now.Before(cl.idleUntil) {
			c.write(cl, now)
		}
	}
}

// runFor advances the fake clock in 5 s polls, lets the clients act, runs one guard step, and returns
// the elapsed times (from the start of this run) at which the relay was kickstarted.
func (fx *guardFixture) runFor(c *churn, d time.Duration) []time.Duration {
	start := fx.now
	var kicks []time.Duration
	for fx.now.Sub(start) < d {
		fx.now = fx.now.Add(5 * time.Second)
		if c != nil {
			c.advance()
		}
		prev := fx.fake.count("kickstart")
		fx.g.Step()
		if fx.fake.count("kickstart") > prev {
			kicks = append(kicks, fx.now.Sub(start))
		}
	}
	return kicks
}

func TestStallFrozenRelayWithLiveBusyClients(t *testing.T) {
	fx := newGuardFixture(t)
	c := newChurn(fx, []string{"a", "b", "c"}, 30*time.Second, 0)
	kicks := fx.runFor(c, 90*time.Second)
	if len(kicks) != 1 {
		t.Fatalf("a frozen relay with clients that withdraw at 30 s and retry must be restarted once; kicks=%v", kicks)
	}
	if kicks[0] < 40*time.Second || kicks[0] > 70*time.Second {
		t.Fatalf("restart at %v, want about 45-60 s", kicks[0])
	}
}

func TestStallFrozenRelayWithSparseClients(t *testing.T) {
	fx := newGuardFixture(t)
	c := newChurn(fx, []string{"a"}, 30*time.Second, 10*time.Second) // one request per 40 s
	kicks := fx.runFor(c, 150*time.Second)
	if len(kicks) != 1 || kicks[0] < 45*time.Second || kicks[0] > 100*time.Second {
		t.Fatalf("sparse clients: want one restart between 45 s and 100 s, got %v", kicks)
	}
}

func TestStallGuardStarvedThenGraceThenAct(t *testing.T) {
	fx := newGuardFixture(t)
	c := newChurn(fx, []string{"a", "b", "c"}, 30*time.Second, 0)
	if kicks := fx.runFor(c, 10*time.Second); len(kicks) != 0 {
		t.Fatalf("too early: %v", kicks)
	}
	fx.now = fx.now.Add(100 * time.Second) // the guard itself was starved: no polls for 100 s
	c.advance()
	if kicks := fx.runFor(c, 55*time.Second); len(kicks) != 0 {
		t.Fatalf("a late guard added up time it never observed, or ignored the 60 s grace: %v", kicks)
	}
	if kicks := fx.runFor(c, 120*time.Second); len(kicks) != 1 {
		t.Fatalf("the relay really is frozen: one restart after the grace; got %v", kicks)
	}
}

func TestStallWakeFromSleepWithOldFiles(t *testing.T) {
	t.Run("relay claims the old files after the wake", func(t *testing.T) {
		fx := newGuardFixture(t)
		old := fx.req("x", "1-1-aa", 3*time.Hour)
		fx.tick(2)
		fx.now = fx.now.Add(8 * time.Hour) // the Mac slept
		fx.tick(2)
		_ = os.Remove(old) // the healthy relay wakes and claims it
		res := filepath.Join(fx.paths.Spool, "x", "res")
		_ = os.Chtimes(res, fx.now, fx.now)
		if kicks := fx.runFor(nil, 300*time.Second); len(kicks) != 0 {
			t.Fatalf("restarted a relay that was merely asleep: %v", kicks)
		}
	})
	t.Run("old files still unclaimed: wait out the grace first", func(t *testing.T) {
		fx := newGuardFixture(t)
		fx.req("x", "1-1-aa", 3*time.Hour)
		fx.tick(2)
		fx.now = fx.now.Add(8 * time.Hour)
		kicks := fx.runFor(nil, 200*time.Second)
		if len(kicks) != 1 || kicks[0] < 100*time.Second {
			t.Fatalf("after a wake: no restart inside 60 s grace + 45 s window; got %v", kicks)
		}
	})
}

func TestStallRestartsThatDoNotHelpStopAfterTwo(t *testing.T) {
	fx := newGuardFixture(t)
	c := newChurn(fx, []string{"a", "b", "c"}, 30*time.Second, 0)
	kicks := fx.runFor(c, 25*time.Minute)
	if len(kicks) != 2 {
		t.Fatalf("want exactly 2 restarts with no activity in between, got %v", kicks)
	}
	if kicks[1]-kicks[0] < 5*time.Minute {
		t.Fatalf("5-minute limit broken: %v", kicks)
	}
	if !strings.Contains(fx.g.reason, "did not help") {
		t.Fatalf("status must say the restarts did not help; state=%q reason=%q", fx.g.state, fx.g.reason)
	}
	// Activity (the relay claimed or answered something) ends the give-up.
	now := fx.now
	_ = os.Chtimes(filepath.Join(fx.paths.Spool, "a", "res"), now, now)
	// The window restarts from zero: a still-frozen relay earns a restart again, but not before a
	// fresh 45 s has been added up.
	if more := fx.runFor(c, 3*time.Minute); len(more) != 1 || more[0] < 40*time.Second {
		t.Fatalf("after activity a new stall may earn a restart, from zero: %v", more)
	}
}

func TestStallHealthyRelayUnderConstantTrafficIsNeverRestarted(t *testing.T) {
	fx := newGuardFixture(t)
	fx.laneDirs("a", fx.now.Add(-time.Hour))
	for i := 0; i < 60; i++ { // five simulated minutes
		fx.now = fx.now.Add(5 * time.Second)
		var made []string
		for j := 0; j < 4; j++ {
			p := filepath.Join(fx.paths.Spool, "a", "req", time.Duration(i*10+j).String()+".json")
			_ = os.WriteFile(p, []byte("{}"), 0o600)
			at := fx.now.Add(-150 * time.Millisecond)
			_ = os.Chtimes(p, at, at)
			made = append(made, p)
		}
		fx.g.Step() // a request is never caught older than the relay's ~150 ms claim time
		for _, p := range made {
			_ = os.Remove(p) // the relay claims it and answers
		}
		_ = os.Chtimes(filepath.Join(fx.paths.Spool, "a", "res"), fx.now, fx.now)
		_ = os.Chtimes(filepath.Join(fx.paths.Spool, "a", "inflight"), fx.now, fx.now)
	}
	if n := fx.fake.count("kickstart"); n != 0 {
		t.Fatalf("a healthy relay was restarted %d times", n)
	}
}

func TestGuardPlistSpoolSpellings(t *testing.T) {
	fx := newGuardFixture(t)
	fx.g.paths.Spool = "/var/sirsipantheon/relay"
	mk := func(spool string) []byte {
		return guardPlist(RelayLaunchAgentLabel, []string{fx.paths.RelayBin, "router", "relay", "serve", "--spool", spool})
	}
	for spool, want := range map[string]bool{
		"/var/sirsipantheon/relay":                 true,  // M1 and M5
		"/private/var/sirsipantheon/relay":         true,  // Studio: same folder, /var is a symlink to /private/var
		"/tmp/sirsipantheon/relay":                 false, // any other path
		"/private/private/var/sirsipantheon/relay": false,
		"/var/sirsipantheon/relay/":                false,
		"/private/var/sirsipantheon/other":         false,
	} {
		if ok, why := fx.g.validPlistBytes(mk(spool)); ok != want {
			t.Errorf("--spool %s: valid=%v (%s), want %v", spool, ok, why, want)
		}
	}
}

func TestGuardPlistProcessTypeMayBeAbsent(t *testing.T) {
	fx := newGuardFixture(t) // the fixture plist has no ProcessType key, like the Studio's
	if ok, why := fx.g.plistValid(); !ok {
		t.Fatalf("a plist without ProcessType must be valid: %s", why)
	}
}

func TestGuardDefaultLogAndStatusAreInARootOwnedFolder(t *testing.T) {
	p := defaultGuardPaths()
	if p.Log != "/var/log/sirsi-relay-guard/relay-guard.log" || p.Status != "/var/log/sirsi-relay-guard/status.json" {
		t.Fatalf("log %s, status %s: root must not write into /var/sirsipantheon (owned by _sirsipantheon)", p.Log, p.Status)
	}
}

func TestGuardWritesNothingIntoAFolderAnotherAccountControls(t *testing.T) {
	t.Run("group/world writable", func(t *testing.T) {
		fx := newGuardFixture(t)
		_ = os.Chmod(filepath.Dir(fx.paths.Log), 0o777)
		fx.g.event("test", "must not be written")
		fx.tick(2)
		for _, p := range []string{fx.paths.Log, fx.paths.Status} {
			if _, err := os.Stat(p); err == nil {
				t.Fatalf("wrote %s into a world-writable folder", p)
			}
		}
	})
	t.Run("not owned by root", func(t *testing.T) {
		fx := newGuardFixture(t)
		fx.g.rootUID++
		fx.g.event("test", "must not be written")
		fx.g.flushStatus(fx.now)
		for _, p := range []string{fx.paths.Log, fx.paths.Status} {
			if _, err := os.Stat(p); err == nil {
				t.Fatalf("wrote %s into a folder root does not own", p)
			}
		}
	})
}

func TestInstallRelayGuardCreatesTheLogFolderAndPointsStderrThere(t *testing.T) {
	fx := newGuardFixture(t)
	fx.paths.Log = filepath.Join(fx.dir, "varlog", "sirsi-relay-guard", "relay-guard.log")
	fx.paths.Status = filepath.Join(filepath.Dir(fx.paths.Log), "status.json")
	inst := guardInstaller{paths: fx.paths, rootUID: uint32(os.Getuid()), run: (&fakeGuardLoad{fake: &fakeLaunchd{}}).run, sleep: func(time.Duration) {},
		plistDir: filepath.Join(fx.dir, "daemons"), selfExe: fx.paths.RelayBin}
	if err := os.MkdirAll(inst.plistDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(filepath.Dir(fx.paths.Log)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := inst.install(); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(filepath.Dir(fx.paths.Log))
	if err != nil || !st.IsDir() || st.Mode().Perm() != 0o755 {
		t.Fatalf("log folder: %v %v", st, err)
	}
	b, _ := os.ReadFile(filepath.Join(inst.plistDir, RelayGuardLabel+".plist"))
	if !strings.Contains(string(b), filepath.Join(filepath.Dir(fx.paths.Log), "guard.err")) {
		t.Fatalf("guard stdout/stderr must go to the root-owned log folder:\n%s", b)
	}
}
