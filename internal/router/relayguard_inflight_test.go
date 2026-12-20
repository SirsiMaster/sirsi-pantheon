package router

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// touchDir stamps a spool directory with the fake clock: the fixture's clock is fake, but the
// kernel stamps real time, so a test that wants "the relay changed this folder now" says so.
func (fx *guardFixture) touchDir(lane, d string) {
	p := filepath.Join(fx.paths.Spool, lane, d)
	_ = os.Chtimes(p, fx.now, fx.now)
}

// A relay frozen on a busy Mac almost always holds claimed work in inflight/. That work raises
// the bar to 150 s; it must not hide the freeze forever.
func TestStallFrozenRelayWithAnInflightLeftoverIsRestartedAtTheHigherBar(t *testing.T) {
	fx := newGuardFixture(t)
	c := newChurn(fx, []string{"a", "b", "c"}, 30*time.Second, 0)
	p := filepath.Join(fx.paths.Spool, "a", "inflight", "9-9-zz.json")
	if err := os.WriteFile(p, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := fx.now.Add(-2 * time.Hour)
	_ = os.Chtimes(filepath.Dir(p), old, old)
	kicks := fx.runFor(c, 5*time.Minute)
	if len(kicks) != 1 {
		t.Fatalf("a frozen relay holding in-flight work must be restarted once; kicks=%v", kicks)
	}
	if kicks[0] < 145*time.Second || kicks[0] > 180*time.Second {
		t.Fatalf("restart at %v: with in-flight work the bar is 150 s added up, not 45 s", kicks[0])
	}
}

// Slow cloud: every forward hangs for its full 25 s, but the relay keeps claiming new requests
// (each claim renames into inflight/, which changes that folder). Claims are activity.
func TestStallSlowCloudWithForwardsHangingButClaimsContinuingNeverRestarts(t *testing.T) {
	fx := newGuardFixture(t)
	fx.laneDirs("a", fx.now.Add(-time.Hour))
	type held struct {
		path string
		till time.Time
	}
	var inflight []held
	n := 0
	for i := 0; i < 120; i++ { // ten simulated minutes
		fx.now = fx.now.Add(5 * time.Second)
		n++
		req := filepath.Join(fx.paths.Spool, "a", "req", fmt.Sprintf("%d.json", n))
		_ = os.WriteFile(req, []byte("{}"), 0o600)
		_ = os.Chtimes(req, fx.now, fx.now)
		// The relay claims a request once it has waited 10 s (all 8 slots were busy until then).
		reqs, _ := filepath.Glob(filepath.Join(fx.paths.Spool, "a", "req", "*.json"))
		for _, r := range reqs {
			if fi, err := os.Stat(r); err == nil && fx.now.Sub(fi.ModTime()) >= 10*time.Second {
				dst := filepath.Join(fx.paths.Spool, "a", "inflight", filepath.Base(r))
				if os.Rename(r, dst) == nil {
					inflight = append(inflight, held{dst, fx.now.Add(25 * time.Second)})
					fx.touchDir("a", "inflight")
				}
			}
		}
		keep := inflight[:0]
		for _, h := range inflight {
			if !fx.now.Before(h.till) { // the forward finished: answered, inflight file removed
				_ = os.Remove(h.path)
				fx.touchDir("a", "inflight")
				fx.touchDir("a", "res")
			} else {
				keep = append(keep, h)
			}
		}
		inflight = keep
		fx.g.Step()
	}
	if k := fx.fake.count("kickstart"); k != 0 {
		t.Fatalf("restarted a relay that was claiming under a slow cloud: %d", k)
	}
}

// All 8 slots of every lane hold hung forwards and nothing is claimed until a forward times out.
// The relay's forward timeout is 25 s per attempt (a never-reached re-dial may add one more), so
// no claim for ~50 s is normal; the bar must sit above that plus 30 s.
func TestStallCapFullAndHungNeverRestartsBeforeTheForwardTimeoutPasses(t *testing.T) {
	const forwardTimeout = 25 * time.Second // spool.go: http.Client Timeout; ResponseHeaderTimeout 20 s
	if worst := 2*forwardTimeout + 30*time.Second; guardWindowNeedInflight <= worst {
		t.Fatalf("in-flight bar %v must exceed two forward timeouts plus 30 s (%v)", guardWindowNeedInflight, worst)
	}
	fx := newGuardFixture(t)
	fx.laneDirs("a", fx.now.Add(-time.Hour))
	mkHung := func() {
		for i := 0; i < 8; i++ {
			p := filepath.Join(fx.paths.Spool, "a", "inflight", fmt.Sprintf("h%d-%d.json", i, fx.now.Unix()))
			_ = os.WriteFile(p, []byte("{}"), 0o600)
		}
		fx.touchDir("a", "inflight")
	}
	mkHung()
	n := 0
	for i := 0; i < 60; i++ { // five simulated minutes: hang 50 s, time out, claim, hang again
		fx.now = fx.now.Add(5 * time.Second)
		n++
		req := filepath.Join(fx.paths.Spool, "a", "req", fmt.Sprintf("%d.json", n))
		_ = os.WriteFile(req, []byte("{}"), 0o600)
		_ = os.Chtimes(req, fx.now, fx.now)
		if i%10 == 9 { // 50 s: the hung forwards time out; the queue is claimed at once
			old, _ := filepath.Glob(filepath.Join(fx.paths.Spool, "a", "inflight", "*.json"))
			for _, f := range old {
				_ = os.Remove(f)
			}
			reqs, _ := filepath.Glob(filepath.Join(fx.paths.Spool, "a", "req", "*.json"))
			for _, r := range reqs {
				_ = os.Remove(r)
			}
			fx.touchDir("a", "res")
			mkHung()
		}
		fx.g.Step()
		if k := fx.fake.count("kickstart"); k != 0 {
			t.Fatalf("restarted at %v into a full, hung cap that was still inside the forward timeouts", time.Duration(i+1)*5*time.Second)
		}
	}
}

func TestGuardOnceReadsTheInflightBarFromTheResidentRecord(t *testing.T) {
	write := func(fx *guardFixture, secs, polls, need int) {
		line := fmt.Sprintf("%s\t%d\t%d\t%d\t%d\n", fx.now.UTC().Format(time.RFC3339), secs, polls, 0, need)
		if err := os.WriteFile(filepath.Join(fx.paths.StateDir, guardWindowFileName), []byte(line), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for name, c := range map[string]struct {
		secs, polls, need int
		acts              bool
	}{
		"45 s bar reached":                        {50, 9, 45, true},
		"150 s bar, only 60 s added up":           {60, 12, 150, false},
		"150 s bar reached":                       {155, 31, 150, true},
		"a record that lowers the bar below 45 s": {30, 9, 10, false},
	} {
		t.Run(name, func(t *testing.T) {
			fx, _ := onceFixture(t)
			write(fx, c.secs, c.polls, c.need)
			r := fx.g.once()
			if c.acts != (fx.fake.count("kickstart") == 1) {
				t.Fatalf("code %d kickstarts %d: %s", r.Code, fx.fake.count("kickstart"), r.line())
			}
		})
	}
}
