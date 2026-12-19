package router

import (
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
)

// regOutcome is what a registration did, with minted ids normalized so two runs on separate stores compare.
type regOutcome struct {
	Result string // "mint", "reuse:<id>" ("reuse:dup" for either duplicate) or "err: ..."
	Status ThreadStatus
	Rows   map[string]string // every stored row after the call: id -> status (minted id shown as NEW)
}

func regExtras(now time.Time) map[string]*Thread {
	mk := func(id, status string, age time.Duration, f func(*Thread)) *Thread {
		th := &Thread{ThreadID: id, AgentID: "lane-r", Surface: "claude", SessionID: "s-x", Status: ThreadStatus(status), LastSeenAt: now.Add(-age)}
		if f != nil {
			f(th)
		}
		return th
	}
	return map[string]*Thread{
		"same_session":  mk("thr-same", "active", time.Minute, nil),
		"stale_session": mk("thr-same", "stale-heartbeat", 5*time.Hour, nil),
		"quarantined":   mk("thr-quar", "quarantined", 30*time.Hour, nil),
		"suspended":     mk("thr-susp", "suspended", time.Hour, nil),
		"closed_recent": mk("thr-closed", "closed", time.Hour, nil),
		"reaped_recent": mk("thr-reaped", "reaped", time.Hour, nil),
		"reaped_old":    mk("thr-old", "reaped", TerminalRetention+2*time.Hour, nil),
		"other_host":    mk("thr-foreign", "active", time.Minute, func(th *Thread) { th.Host, th.MachineID = "other-host", "other-machine" }),
		"dup_1":         mk("thr-dup-1", "active", time.Minute, nil),
		"dup_2":         mk("thr-dup-2", "active", 2*time.Minute, nil),
		"pid_old_sess":  mk("thr-pid", "active", time.Minute, func(th *Thread) { th.PID, th.SessionID = 4242, "s-old" }),
		"pid_no_sess":   mk("thr-pid", "active", time.Minute, func(th *Thread) { th.PID, th.SessionID = 4242, "" }),
	}
}

// register runs one registration with the given loader against a fresh fixture holding the named rows.
func register(t *testing.T, load func(string) (*ThreadRegistry, error), rows []string, in *Thread, mkSave func(*hookFixture) func(string, *ThreadRegistry) error) (regOutcome, *hookFixture) {
	t.Helper()
	now := time.Now().UTC()
	all := regExtras(now)
	var extras []*Thread
	for _, r := range rows {
		extras = append(extras, all[r])
	}
	f := newHookFixture(t, extras...)
	host, err := routerstore.ThreadOwnerHost()
	if err != nil {
		t.Fatal(err)
	}
	in.Host, in.MachineID = host, MachineID()
	if in.Surface == "" {
		in.Surface = "claude"
	}
	save := SaveThreadRegistry
	if mkSave != nil {
		save = mkSave(f)
	}
	out, err := registerThreadRetry(f.root, in, load, save)
	res := regOutcome{Rows: map[string]string{}}
	switch {
	case err != nil:
		res.Result = "err: " + err.Error()
	case out != nil && f.known(out.ThreadID, extras):
		res.Result, res.Status = "reuse:"+strings.Replace(out.ThreadID, "thr-dup-2", "thr-dup-1", 1), out.Status
		res.Result = strings.Replace(res.Result, "thr-dup-1", "dup", 1)
	default:
		res.Result, res.Status = "mint", out.Status
	}
	recs, lerr := f.inner.ListThreads()
	if lerr != nil {
		t.Fatal(lerr)
	}
	for _, r := range recs {
		id := r.ThreadID
		if err == nil && out != nil && id == out.ThreadID && res.Result == "mint" {
			id = "NEW"
		}
		res.Rows[id] = r.Status
	}
	return res, f
}

func (f *hookFixture) known(id string, extras []*Thread) bool {
	for _, e := range extras {
		if e.ThreadID == id {
			return true
		}
	}
	return false
}

// Registration reads only the live rows now, so every session/PID reuse decision must come out exactly as it
// did with the whole history loaded: same session renews, a new session or a recycled PID mints, a suspended
// row is not revived, a quarantined one is released, terminal rows (recent or past the window) are never
// adopted, another host's row is never adopted, and duplicates resolve to one of the duplicates.
func TestRegistrationOutcomeMatchesTheFullRead(t *testing.T) {
	cases := []struct {
		name string
		rows []string
		in   func() *Thread
		want string
	}{
		{"new_session", nil, func() *Thread { return &Thread{AgentID: "lane-r", SessionID: "s-x"} }, "mint"},
		{"same_session_reregisters", []string{"same_session"}, func() *Thread { return &Thread{AgentID: "lane-r", SessionID: "s-x"} }, "reuse:thr-same"},
		{"stale_row_same_session_renews", []string{"stale_session"}, func() *Thread { return &Thread{AgentID: "lane-r", SessionID: "s-x"} }, "reuse:thr-same"},
		{"same_pid_new_session", []string{"pid_old_sess"}, func() *Thread { return &Thread{AgentID: "lane-r", SessionID: "s-new", PID: 4242} }, "mint"},
		{"same_pid_no_session_dedupes", []string{"pid_no_sess"}, func() *Thread { return &Thread{AgentID: "lane-r", PID: 4242} }, "reuse:thr-pid"},
		{"duplicate_live", []string{"dup_1", "dup_2"}, func() *Thread { return &Thread{AgentID: "lane-r", SessionID: "s-x"} }, "reuse:dup"},
		{"suspended_is_not_revived", []string{"suspended"}, func() *Thread { return &Thread{AgentID: "lane-r", SessionID: "s-x"} }, "mint"},
		{"quarantined_is_released", []string{"quarantined"}, func() *Thread { return &Thread{AgentID: "lane-r", SessionID: "s-x"} }, "reuse:thr-quar"},
		{"closed_row_same_session", []string{"closed_recent"}, func() *Thread { return &Thread{AgentID: "lane-r", SessionID: "s-x"} }, "mint"},
		{"reaped_row_same_session", []string{"reaped_recent"}, func() *Thread { return &Thread{AgentID: "lane-r", SessionID: "s-x"} }, "mint"},
		{"reaped_row_past_the_window", []string{"reaped_old"}, func() *Thread { return &Thread{AgentID: "lane-r", SessionID: "s-x"} }, "mint"},
		{"another_host", []string{"other_host"}, func() *Thread { return &Thread{AgentID: "lane-r", SessionID: "s-x"} }, "mint"},
		{"other_agent_same_session", []string{"same_session"}, func() *Thread { return &Thread{AgentID: "lane-other", SessionID: "s-x"} }, "mint"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			old, of := register(t, LoadThreadRegistry, tc.rows, tc.in(), nil)
			cur, nf := register(t, registerLoader(tc.in()), tc.rows, tc.in(), nil)
			if nf.counter.full.Load() != 0 {
				t.Fatalf("registration listed the whole thread history %d times, want 0", nf.counter.full.Load())
			}
			if of.counter.full.Load() == 0 {
				t.Fatal("setup: the old read must be the full read")
			}
			if old.Result != tc.want || cur.Result != tc.want {
				t.Fatalf("outcome old=%q new=%q, want %q", old.Result, cur.Result, tc.want)
			}
			if old.Status != cur.Status {
				t.Fatalf("status old=%q new=%q", old.Status, cur.Status)
			}
			// The only stored difference is the old pass's compaction, which moved (see below).
			delete(old.Rows, "thr-old")
			delete(cur.Rows, "thr-old")
			if !reflect.DeepEqual(old.Rows, cur.Rows) {
				t.Fatalf("stored rows differ\n old: %v\n new: %v", old.Rows, cur.Rows)
			}
		})
	}
}

// Contention: the fence is lost after the row was chosen. A retry reuses it; if it went terminal meanwhile
// the retry refuses, with the same error as before even though the live read no longer lists the row.
func TestRegistrationContentionRetryMatchesTheFullRead(t *testing.T) {
	in := func() *Thread { return &Thread{AgentID: "lane-r", SessionID: "s-x"} }
	lose := func(closeFirst bool) func(*hookFixture) func(string, *ThreadRegistry) error {
		return func(f *hookFixture) func(string, *ThreadRegistry) error {
			calls := 0
			return func(root string, reg *ThreadRegistry) error {
				calls++
				if calls > 1 {
					return SaveThreadRegistry(root, reg)
				}
				if closeFirst {
					if _, err := CloseThread(root, "thr-same"); err != nil {
						return err
					}
					return ErrLostLifecycleFence
				}
				if err := SaveThreadRegistry(root, reg); err != nil {
					return err
				}
				return ErrLostLifecycleFence
			}
		}
	}
	for _, tc := range []struct {
		name       string
		closeFirst bool
		want       string
	}{
		{"fence_lost_then_renewed", false, "reuse:thr-same"},
		{"row_closed_mid_contention", true, "err: registration target changed or retired during contention"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old, _ := register(t, LoadThreadRegistry, []string{"same_session"}, in(), lose(tc.closeFirst))
			cur, nf := register(t, registerLoader(in()), []string{"same_session"}, in(), lose(tc.closeFirst))
			if old.Result != tc.want || cur.Result != tc.want {
				t.Fatalf("outcome old=%q new=%q, want %q", old.Result, cur.Result, tc.want)
			}
			if !reflect.DeepEqual(old.Rows, cur.Rows) {
				t.Fatalf("stored rows differ\n old: %v\n new: %v", old.Rows, cur.Rows)
			}
			if nf.counter.full.Load() != 0 {
				t.Fatalf("contention retry listed the whole history %d times", nf.counter.full.Load())
			}
		})
	}
}

// Every session-start registration path reads no history: thread register (unpinned), ensure (pinned,
// compatible), the wake loop's first registration (pinned), and the census (unpinned).
func TestSessionStartRegistrationsListNoHistory(t *testing.T) {
	host, _ := os.Hostname()
	t.Run("register_unpinned", func(t *testing.T) {
		f := newHookFixture(t)
		out, err := RegisterThread(f.root, &Thread{AgentID: "lane-n", Surface: "claude", SessionID: "sess-new"})
		if err != nil {
			t.Fatal(err)
		}
		f.wantFull(t, "register unpinned", 0)
		if f.counter.live.Load() == 0 || f.status(t, out.ThreadID) != "active" {
			t.Fatalf("registration did not read the live set or persist: live=%d", f.counter.live.Load())
		}
		f.historyIntact(t)
	})
	t.Run("ensure_compatible", func(t *testing.T) {
		f := newHookFixture(t)
		in := func() *Thread {
			return &Thread{ThreadID: "thr-ens", AgentID: "lane-n", Surface: "codex", SessionID: "sess-e", MachineID: MachineID(), StartTime: "t0", PID: 4243, Host: host, Watches: []string{"lane-n"}, EnsureCompatible: true}
		}
		if _, err := RegisterThread(f.root, in()); err != nil {
			t.Fatal(err)
		}
		if _, err := RegisterThread(f.root, in()); err != nil { // the exact duplicate: no overwrite
			t.Fatal(err)
		}
		f.wantFull(t, "ensure", 0)
		if f.status(t, "thr-ens") != "active" {
			t.Fatal("ensure did not persist")
		}
		f.historyIntact(t)
	})
	t.Run("wake_loop_first_registration", func(t *testing.T) {
		f := newHookFixture(t)
		if _, err := adoptWorkerThread(f.root, "lane-w", os.Getpid()); err != nil {
			t.Fatal(err)
		}
		if _, err := RegisterThread(f.root, &Thread{ThreadID: NewThreadID(), AgentID: "lane-w", Surface: surfaceWorker, WakeMechanism: WakeLaunchAgent, PID: os.Getpid(), Host: host, Status: ThreadStatusActive}); err != nil {
			t.Fatal(err)
		}
		f.wantFull(t, "wake-loop start", 0)
		f.historyIntact(t)
	})
	t.Run("census", func(t *testing.T) {
		f := newHookFixture(t)
		acts := RunCensus(f.root, []CensusProc{{PID: 4244, Command: censusMatchers[0].substr}})
		if len(acts) != 1 || acts[0].Outcome != CensusRegistered {
			t.Fatalf("census = %+v", acts)
		}
		f.wantFull(t, "census", 0)
		f.historyIntact(t)
	})
}

// `thread discover` indexes live and recently reaped rows by PID. The windowed read gives ReconcileDiscovery
// the same verdicts for everything inside TerminalRetention; the only row it leaves out is one past it,
// which registration used to delete at the first registration of the very same run.
func TestDiscoverWindowedReadGivesTheSameVerdicts(t *testing.T) {
	now := time.Now().UTC()
	row := func(id, status string, pid int, age time.Duration) *Thread {
		return &Thread{ThreadID: id, AgentID: "lane-d", Surface: "claude", Status: ThreadStatus(status), PID: pid, LastSeenAt: now.Add(-age)}
	}
	f := newHookFixture(t,
		row("thr-d-live", "active", 7001, time.Minute),
		row("thr-d-reaped", "reaped", 7002, time.Hour),
		row("thr-d-closed", "closed", 7003, time.Hour),
		row("thr-d-ancient", "reaped", 7005, TerminalRetention+time.Hour),
	)
	reg := &Registry{Agents: map[string]AgentConfig{"lane-d": {Type: "claude", Cwd: "/work/lane-d"}}}
	procs := []DiscoveredProc{{PID: 7001, Surface: "claude", Cwd: "/work/lane-d"}, {PID: 7002, Surface: "claude", Cwd: "/work/lane-d"},
		{PID: 7003, Surface: "claude", Cwd: "/work/lane-d"}, {PID: 7004, Surface: "claude", Cwd: "/work/lane-d"}, {PID: 7005, Surface: "claude", Cwd: "/work/lane-d"}}
	full, err := LoadThreadRegistry(f.root)
	if err != nil {
		t.Fatal(err)
	}
	win, err := LoadThreadRegistrySince(f.root, now.Add(-TerminalRetention))
	if err != nil {
		t.Fatal(err)
	}
	fa := ReconcileDiscovery(reg, full, procs, "", "/home/x")
	wa := ReconcileDiscovery(reg, win, procs, "", "/home/x")
	for i := range procs {
		if procs[i].PID == 7005 {
			if fa[i].Outcome != OutcomeSkip || wa[i].Outcome != OutcomeRegister {
				t.Fatalf("past-retention row: full=%v window=%v, want skip then register", fa[i].Outcome, wa[i].Outcome)
			}
			continue
		}
		if fa[i].Outcome != wa[i].Outcome || fa[i].Reason != wa[i].Reason {
			t.Fatalf("pid %d: full=%+v window=%+v", procs[i].PID, fa[i], wa[i])
		}
	}
	if f.counter.full.Load() != 1 || f.counter.since.Load() != 1 {
		t.Fatalf("reads full=%d since=%d, want 1 (the control) and 1", f.counter.full.Load(), f.counter.since.Load())
	}
}

func seedCompaction(now time.Time) []*Thread {
	mk := func(id, status string, age time.Duration, f func(*Thread)) *Thread {
		th := &Thread{ThreadID: id, AgentID: "lane-c", Surface: "claude", SessionID: "sc-" + id, Status: ThreadStatus(status), LastSeenAt: now.Add(-age)}
		if f != nil {
			f(th)
		}
		return th
	}
	old := TerminalRetention + 2*time.Hour
	return []*Thread{
		mk("thr-c-closed-old", "closed", old, nil),
		mk("thr-c-reaped-old", "reaped", old+24*time.Hour, nil),
		mk("thr-c-reaped-recent", "reaped", TerminalRetention-time.Hour, nil),
		mk("thr-c-foreign-old", "closed", old, func(th *Thread) { th.Host, th.MachineID = "other-host", "other-machine" }),
		mk("thr-c-suspended-old", "suspended", 30*24*time.Hour, nil),
		mk("thr-c-quarantined-old", "quarantined", 30*24*time.Hour, nil),
		mk("thr-c-active-old", "active", 30*24*time.Hour, func(th *Thread) { th.PID = 4245 }),
	}
}

func bindings(t *testing.T, f *hookFixture, extras []*Thread) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, e := range extras {
		b, err := f.inner.ThreadBinding(e.ThreadID)
		if err != nil {
			out[e.ThreadID] = "absent"
			continue
		}
		out[e.ThreadID] = b.Status
	}
	return out
}

// The compaction removes exactly the rows it removed before (terminal, this host's, past TerminalRetention;
// never live, suspended, quarantined, recent or another host's), now in a duty instead of every
// registration. Registration itself no longer removes any.
func TestCompactionRemovesTheSameRowsInTheDuty(t *testing.T) {
	now := time.Now().UTC()
	extras := seedCompaction(now)

	// Before: the compaction every unpinned registration ran, on a full load, then saved.
	fo := newHookFixture(t, extras...)
	reg, err := LoadThreadRegistry(fo.root)
	if err != nil {
		t.Fatal(err)
	}
	reg.PruneClosed(now, TerminalRetention)
	if err := SaveThreadRegistry(fo.root, reg); err != nil {
		t.Fatal(err)
	}
	before := bindings(t, fo, extras)

	// After: the duty.
	fn := newHookFixture(t, extras...)
	fn.counter.full.Store(0)
	if err := RunThreadCompactionDuty(fn.root, ""); err != nil {
		t.Fatal(err)
	}
	after := bindings(t, fn, extras)
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("compaction removed different rows\n before: %v\n duty:   %v", before, after)
	}
	if n := fn.counter.full.Load(); n != 1 {
		t.Fatalf("the duty made %d full reads, want exactly 1", n)
	}
	for id, want := range map[string]string{
		"thr-c-closed-old": "pruned", "thr-c-reaped-old": "pruned", // removed (retired fence kept)
		"thr-c-reaped-recent": "reaped", "thr-c-foreign-old": "closed", "thr-c-suspended-old": "suspended",
		"thr-c-quarantined-old": "quarantined", "thr-c-active-old": "active",
	} {
		if after[id] != want {
			t.Fatalf("%s = %q after compaction, want %q (all: %v)", id, after[id], want, after)
		}
	}

	// Registration no longer compacts: every aged terminal row is still there afterwards.
	fr := newHookFixture(t, extras...)
	if _, err := RegisterThread(fr.root, &Thread{AgentID: "lane-n", Surface: "claude", SessionID: "sess-new"}); err != nil {
		t.Fatal(err)
	}
	for id, st := range bindings(t, fr, extras) {
		for _, e := range extras {
			if e.ThreadID == id && string(e.Status) != st {
				t.Fatalf("registration changed %s from %s to %s", id, e.Status, st)
			}
		}
	}
}

func TestBuildRulesDutyIsScheduledOncePerDay(t *testing.T) {
	for _, d := range supervisorDuties() {
		if d.Name == "build-rules" {
			if d.Cadence != 24*time.Hour || d.GoRun == nil {
				t.Fatalf("build-rules duty = %+v, want a native duty on a 24h cadence", d)
			}
			return
		}
	}
	t.Fatal("build-rules duty is not registered in supervisorDuties()")
}

func TestCompactionDutyIsScheduledOncePerDay(t *testing.T) {
	for _, d := range supervisorDuties() {
		if d.Name == "thread-compaction" {
			if d.Cadence != 24*time.Hour || d.GoRun == nil {
				t.Fatalf("thread-compaction duty = %+v, want a native duty on a 24h cadence", d)
			}
			return
		}
	}
	t.Fatal("thread-compaction duty is not registered in supervisorDuties()")
}
