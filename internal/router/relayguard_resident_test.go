package router

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A wedged lane beside lanes that keep working is the relay's problem, not a dead relay's.
func TestStallWedgedLaneBesideWorkingLanesIsLeftAlone(t *testing.T) {
	for name, age := range map[string]time.Duration{"wedged 2 min": 2 * time.Minute, "dead client's leftover from hours ago": 6 * time.Hour} {
		t.Run(name, func(t *testing.T) {
			fx := newGuardFixture(t)
			fx.req("wedged", "1-1-aa", age)
			fx.laneDirs("busy", fx.now)
			for i := 0; i < 60; i++ { // five minutes; the relay answers something on another lane every poll
				fx.now = fx.now.Add(5 * time.Second)
				_ = os.Chtimes(filepath.Join(fx.paths.Spool, "busy", "res"), fx.now, fx.now)
				fx.g.Step()
			}
			if n := fx.fake.count("kickstart"); n != 0 {
				t.Fatalf("restarted a working relay %d times", n)
			}
		})
	}
}

// An unreadable leftover that a restart cannot clear must not loop: its window earned its restart.
func TestStallFilesOfARestartedWindowNeverCountAgain(t *testing.T) {
	fx := newGuardFixture(t)
	fx.req("x", "1-1-aa", 20*time.Second)
	if kicks := fx.runFor(nil, 20*time.Minute); len(kicks) != 1 {
		t.Fatalf("one stalled window earns one restart, and its files never count again: %v", kicks)
	}
}

// A healthy relay claims within ~150 ms, so a request under 5 s old proves nothing.
func TestStallRequestsYoungerThanFiveSecondsNeverCount(t *testing.T) {
	fx := newGuardFixture(t)
	fx.laneDirs("a", fx.now.Add(-time.Hour)) // no activity at all
	for i := 0; i < 60; i++ {
		fx.now = fx.now.Add(5 * time.Second)
		p := filepath.Join(fx.paths.Spool, "a", "req", time.Duration(i).String()+".json")
		_ = os.WriteFile(p, []byte("{}"), 0o600)
		at := fx.now.Add(-time.Second)
		_ = os.Chtimes(p, at, at)
		fx.g.Step()
		_ = os.Remove(p)
	}
	if n := fx.fake.count("kickstart"); n != 0 {
		t.Fatalf("restarted on requests too young to be evidence: %d", n)
	}
}

// In-flight work raises the bar to 150 s; it no longer hides a freeze (see relayguard_inflight_test.go).
func TestStallInflightWorkDoesNotRestartBeforeTheHigherBar(t *testing.T) {
	fx := newGuardFixture(t)
	c := newChurn(fx, []string{"a", "b", "c"}, 30*time.Second, 0)
	p := filepath.Join(fx.paths.Spool, "a", "inflight", "9-9-zz.json")
	_ = os.WriteFile(p, []byte("{}"), 0o600)
	old := fx.now.Add(-2 * time.Hour)
	_ = os.Chtimes(filepath.Dir(p), old, old)
	if kicks := fx.runFor(c, 140*time.Second); len(kicks) != 0 {
		t.Fatalf("restarted under in-flight work before 150 s: %v", kicks)
	}
}

func TestStallStatusReportsTheUnclaimedWindow(t *testing.T) {
	fx := newGuardFixture(t)
	c := newChurn(fx, []string{"a", "b"}, 30*time.Second, 0)
	fx.runFor(c, 30*time.Second)
	fx.g.flushStatus(fx.now.Add(time.Hour)) // force a write
	var st guardStatus
	if err := json.Unmarshal([]byte(fx.readFile(fx.paths.Status)), &st); err != nil {
		t.Fatal(err)
	}
	if st.UnclaimedSeconds < 15 || st.UnclaimedSeconds >= 45 || st.RestartsDidNotHelp {
		t.Fatalf("status %+v", st)
	}
	fx.runFor(c, 25*time.Minute)
	fx.g.flushStatus(fx.now.Add(time.Hour))
	_ = json.Unmarshal([]byte(fx.readFile(fx.paths.Status)), &st)
	if !st.RestartsDidNotHelp || st.State != "degraded" {
		t.Fatalf("status after two useless restarts: %+v", st)
	}
}

func TestGuardOnceActsOnTheResidentGuardsStalledWindow(t *testing.T) {
	write := func(fx *guardFixture, at time.Time, secs, polls, fruitless int) {
		line := fmt.Sprintf("%s\t%d\t%d\t%d\t45\n", at.UTC().Format(time.RFC3339), secs, polls, fruitless)
		if err := os.WriteFile(filepath.Join(fx.paths.StateDir, guardWindowFileName), []byte(line), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("fresh and stalled", func(t *testing.T) {
		fx, _ := onceFixture(t)
		write(fx, fx.now, 50, 9, 0)
		if r := fx.g.once(); r.Code != GuardOnceRepaired || fx.fake.count("kickstart") != 1 {
			t.Fatalf("code %d kickstarts %d %s", r.Code, fx.fake.count("kickstart"), r.line())
		}
	})
	for name, f := range map[string]func(fx *guardFixture){
		"stale verdict":                 func(fx *guardFixture) { write(fx, fx.now.Add(-time.Minute), 50, 9, 0) },
		"not yet 45 s":                  func(fx *guardFixture) { write(fx, fx.now, 30, 6, 0) },
		"restarts already did not help": func(fx *guardFixture) { write(fx, fx.now, 50, 9, 2) },
		"nothing written":               func(fx *guardFixture) {},
	} {
		t.Run(name, func(t *testing.T) {
			fx, _ := onceFixture(t)
			f(fx)
			if r := fx.g.once(); r.Code != GuardOnceHealthy || fx.fake.count("kickstart") != 0 {
				t.Fatalf("code %d kickstarts %d %s", r.Code, fx.fake.count("kickstart"), r.line())
			}
		})
	}
	t.Run("a relay that looks loaded with a pid is not restarted for a silent Mac alone", func(t *testing.T) {
		fx, _ := onceFixture(t)
		if r := fx.g.once(); r.Code != GuardOnceHealthy || fx.fake.count("kickstart") != 0 {
			t.Fatalf("code %d %s", r.Code, r.line())
		}
	})
}
