package router

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

type fakePeerNotifier struct {
	opened []string // titles
	bodies []string
	err    error
}

func (f *fakePeerNotifier) Open(title, body string) (string, error) {
	if f.err != nil {
		return "", f.err
	}
	f.opened = append(f.opened, title)
	f.bodies = append(f.bodies, body)
	return "item-" + title, nil
}

type peerHarness struct {
	t        *testing.T
	now      time.Time
	beats    map[string]time.Time
	beatsErr error
	runs     []string
	runCtxs  []context.Context
	result   PeerRunResult
	notif    *fakePeerNotifier
	snaps    []PeerSnapshot
	logs     []string
	seq      int
	h        *PeerHealer
}

func newPeerHarness(t *testing.T, self string) *peerHarness {
	t.Helper()
	p := &peerHarness{t: t, now: time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC), beats: map[string]time.Time{}, notif: &fakePeerNotifier{}}
	p.h = &PeerHealer{
		Self: self,
		Machines: []Machine{
			{ID: "M1"}, {ID: "M5"}, {ID: "M5-Studio"},
		},
		Now:    func() time.Time { return p.now },
		Beats:  func(context.Context) (map[string]time.Time, error) { return p.beats, p.beatsErr },
		Notify: p.notif,
		Save:   func(s PeerSnapshot) { p.snaps = append(p.snaps, s) },
		Log:    func(f string, a ...any) { p.logs = append(p.logs, strings.TrimSpace(fmt.Sprintf(f, a...))) },
		Run: func(ctx context.Context, id string) PeerRunResult {
			p.runs = append(p.runs, id)
			p.runCtxs = append(p.runCtxs, ctx)
			return p.result
		},
	}
	return p
}

// beat records a fresh heartbeat value for each named machine (a value that differs from the last one).
func (p *peerHarness) beat(ids ...string) {
	for _, id := range ids {
		p.seq++
		p.beats[id] = time.Date(2026, 12, 19, 8, 0, 0, 0, time.UTC).Add(time.Duration(p.seq) * time.Second)
	}
}

// step advances our own clock then runs one duty pass.
func (p *peerHarness) step(d time.Duration) {
	p.now = p.now.Add(d)
	p.h.Tick(context.Background())
}

// silentM1 builds the baseline: every peer beats twice (so each has "beaten since we started"), then M1 goes quiet.
// After it returns, M1's value last changed at our clock "silence start".
func (p *peerHarness) silentM1() {
	p.beat("M1", "M5", "M5-Studio")
	p.step(0)
	p.now = p.now.Add(time.Minute)
	p.beat("M1", "M5", "M5-Studio")
	p.step(0)
}

// quietTick advances d with only the listed machines still beating.
func (p *peerHarness) quietTick(d time.Duration, alive ...string) {
	p.now = p.now.Add(d)
	p.beat(alive...)
	p.h.Tick(context.Background())
}

func TestPeerHealRepairsSilentPeerAfterThreeMinutes(t *testing.T) {
	p := newPeerHarness(t, "M5")
	p.result = PeerRunResult{Exit: 10, Out: `{"status":"repaired"}`}
	p.silentM1()
	p.quietTick(2*time.Minute+59*time.Second, "M5", "M5-Studio")
	if len(p.runs) != 0 {
		t.Fatalf("acted before 3 minutes of silence: %v", p.runs)
	}
	p.quietTick(time.Second, "M5", "M5-Studio")
	if len(p.runs) != 1 || p.runs[0] != "M1" {
		t.Fatalf("runs = %v, want one repair of M1 at 3 minutes", p.runs)
	}
	if len(p.notif.opened) != 0 {
		t.Fatalf("a repair that worked is only logged, got items %v", p.notif.opened)
	}
}

func TestPeerHealNeverActsOnItselfOrRetired(t *testing.T) {
	p := newPeerHarness(t, "M5")
	p.h.Machines[0].Retired = true // M1 retired
	p.silentM1()
	p.quietTick(10*time.Minute, "M5", "M5-Studio")
	if len(p.runs) != 0 {
		t.Fatalf("retired peer was acted on: %v", p.runs)
	}
	// twin: same timeline, not retired, does act
	q := newPeerHarness(t, "M5")
	q.silentM1()
	q.quietTick(10*time.Minute, "M5", "M5-Studio")
	if len(q.runs) != 1 {
		t.Fatalf("twin without retirement must act once, got %v", q.runs)
	}
	for _, id := range q.runs {
		if id == "M5" {
			t.Fatal("acted on itself")
		}
	}
}

func TestPeerHealPeerThatNeverBeatSinceStartIsSkipped(t *testing.T) {
	p := newPeerHarness(t, "M5")
	// M1's value never changes after our first look: it has not beaten since our process started.
	p.beat("M1", "M5", "M5-Studio")
	p.step(0)
	for i := 0; i < 12; i++ {
		p.quietTick(time.Minute, "M5", "M5-Studio")
	}
	if len(p.runs) != 0 {
		t.Fatalf("acted on a peer we never saw beat: %v", p.runs)
	}
	// twin: it beat once after we started, then went quiet
	q := newPeerHarness(t, "M5")
	q.silentM1()
	q.quietTick(4*time.Minute, "M5", "M5-Studio")
	if len(q.runs) != 1 {
		t.Fatalf("twin must act, got %v", q.runs)
	}
}

func TestPeerHealOwnReadFailureMeansNoAction(t *testing.T) {
	p := newPeerHarness(t, "M5")
	p.silentM1()
	p.beatsErr = errors.New("relay: timeout")
	p.quietTick(10*time.Minute, "M5", "M5-Studio")
	if len(p.runs) != 0 {
		t.Fatalf("acted while our own read of the cloud failed: %v", p.runs)
	}
	// twin: identical timeline with a working read acts
	q := newPeerHarness(t, "M5")
	q.silentM1()
	q.quietTick(10*time.Minute, "M5", "M5-Studio")
	if len(q.runs) != 1 {
		t.Fatalf("twin: want one action when the read works, got %v", q.runs)
	}
}

// A cloud outage or redeploy: our read fails for a while, then every peer's value reappears unchanged.
// The silent clock must not have been running while we were blind.
func TestPeerHealCloudOutageDoesNotAgeSilence(t *testing.T) {
	p := newPeerHarness(t, "M5")
	p.silentM1()
	p.quietTick(2*time.Minute, "M5", "M5-Studio") // 2 min of silence seen
	p.beatsErr = errors.New("503")
	p.now = p.now.Add(20 * time.Minute)
	p.h.Tick(context.Background())
	p.beatsErr = nil
	p.quietTick(time.Minute, "M5", "M5-Studio") // first look after the outage: only 1 min since we could see
	if len(p.runs) != 0 {
		t.Fatalf("blind time counted as silence: %v", p.runs)
	}
}

func TestPeerHealClockSkewIsIgnored(t *testing.T) {
	p := newPeerHarness(t, "M5")
	skewed := time.Date(2026, 12, 19, 3, 0, 0, 0, time.UTC) // hours behind our clock
	for i := 0; i < 8; i++ {
		skewed = skewed.Add(time.Minute) // M1 keeps beating on its wrong clock
		p.beats["M1"] = skewed
		p.beat("M5", "M5-Studio")
		p.step(time.Minute)
	}
	if len(p.runs) != 0 {
		t.Fatalf("a beating peer with a wrong clock was treated as silent: %v", p.runs)
	}
	// twin: the same wrong clock but the value stops changing
	for i := 0; i < 4; i++ {
		p.quietTick(time.Minute, "M5", "M5-Studio")
	}
	if len(p.runs) != 1 {
		t.Fatalf("twin: frozen value must be acted on, got %v", p.runs)
	}
}

// The guard's own hold (exit 11) is the only hold: it is logged, opens no item, and counts as an attempt so
// the 15-minute gap keeps us from asking again at once.
func TestPeerHealGuardHoldIsRespectedViaExitCode(t *testing.T) {
	p := newPeerHarness(t, "M5")
	p.result = PeerRunResult{Exit: 11, Out: `{"state":"held","action":"none","reason":"hold file"}`}
	p.silentM1()
	p.quietTick(3*time.Minute, "M5", "M5-Studio")
	p.quietTick(5*time.Minute, "M5", "M5-Studio")
	if len(p.runs) != 1 || len(p.notif.opened) != 0 {
		t.Fatalf("held: runs=%v items=%v", p.runs, p.notif.opened)
	}
	if !strings.Contains(strings.Join(p.logs, "\n"), "guard state held, action none") {
		t.Fatalf("the guard's state and action must be logged: %v", p.logs)
	}
}

func TestPeerHealSnapshotSaysWhy(t *testing.T) {
	p := newPeerHarness(t, "M5")
	p.silentM1()
	p.quietTick(time.Minute, "M5", "M5-Studio")
	last := p.snaps[len(p.snaps)-1]
	if v := last.Peers["M1"].Verdict; !strings.HasPrefix(v, "no: beating") {
		t.Fatalf("a quiet-for-1-minute peer must read as beating, got %q", v)
	}
	p.quietTick(3*time.Minute, "M5", "M5-Studio")
	last = p.snaps[len(p.snaps)-1]
	if last.Peers["M1"].Attempts != 1 || last.Self != "M5" {
		t.Fatalf("snapshot after acting = %+v", last)
	}
}

func TestPeerHealUnknownSelfLogsOnceAndSaysNoAction(t *testing.T) {
	p := newPeerHarness(t, "")
	p.silentM1()
	for i := 0; i < 3; i++ {
		p.quietTick(time.Minute, "M5", "M5-Studio")
	}
	n := 0
	for _, l := range p.logs {
		if strings.Contains(l, "not recognized") {
			n++
		}
	}
	if n != 1 || len(p.runs) != 0 {
		t.Fatalf("want exactly one 'not recognized' line and no action; got %d lines, runs %v", n, p.runs)
	}
}

func TestPeerHealOnlyElectedPeerActsThenNextTakesOver(t *testing.T) {
	// M5-Studio is rank 1 behind M5 for a silent M1.
	p := newPeerHarness(t, "M5-Studio")
	p.result = PeerRunResult{Exit: 12}
	p.silentM1()
	p.quietTick(3*time.Minute, "M5", "M5-Studio")
	if len(p.runs) != 0 {
		t.Fatalf("non-elected peer acted at 3 minutes: %v", p.runs)
	}
	p.quietTick(3*time.Minute, "M5", "M5-Studio")
	if len(p.runs) != 1 {
		t.Fatalf("next peer must take over after another 3 minutes, got %v", p.runs)
	}
	// twin: M5 is silent too, so Studio is rank 0 and acts at 3 minutes
	q := newPeerHarness(t, "M5-Studio")
	q.beat("M1", "M5", "M5-Studio")
	q.step(0)
	q.now = q.now.Add(time.Minute)
	q.beat("M1", "M5", "M5-Studio")
	q.step(0)
	q.quietTick(3*time.Minute, "M5-Studio")
	if len(q.runs) == 0 {
		t.Fatalf("with the elected peer silent, rank 0 must act at 3 minutes")
	}
}

func TestPeerHealLimits(t *testing.T) {
	p := newPeerHarness(t, "M5")
	p.result = PeerRunResult{Exit: 12}
	p.silentM1()
	p.quietTick(3*time.Minute, "M5", "M5-Studio") // attempt 1
	p.quietTick(10*time.Minute, "M5", "M5-Studio")
	if len(p.runs) != 1 {
		t.Fatalf("retried inside the 15-minute gap: %v", p.runs)
	}
	p.quietTick(5*time.Minute, "M5", "M5-Studio") // 15 min since #1 -> attempt 2
	if len(p.runs) != 2 {
		t.Fatalf("want attempt 2 after 15 minutes, got %v", p.runs)
	}
	p.quietTick(15*time.Minute, "M5", "M5-Studio") // attempt 3 (31 min after start of the hour window)
	if len(p.runs) != 3 {
		t.Fatalf("want attempt 3, got %v", p.runs)
	}
	p.quietTick(15*time.Minute, "M5", "M5-Studio") // 4th inside one hour: refused
	if len(p.runs) != 3 {
		t.Fatalf("fourth attempt within an hour must not run: %v", p.runs)
	}
	if len(p.notif.opened) != 1 {
		t.Fatalf("exactly one outage item expected across all attempts, got %v", p.notif.opened)
	}
	// twin: once the first attempt is more than an hour old a new one is allowed
	p.quietTick(20*time.Minute, "M5", "M5-Studio")
	if len(p.runs) != 4 {
		t.Fatalf("twin: attempt allowed again after the hour window, got %v", p.runs)
	}
}

func TestPeerHealOutcomes(t *testing.T) {
	cases := []struct {
		name     string
		res      PeerRunResult
		wantItem bool
	}{
		{"healthy-no-item", PeerRunResult{Exit: 0}, false},
		{"repaired-log-only", PeerRunResult{Exit: 10}, false},
		{"held-no-item", PeerRunResult{Exit: 11}, false},
		{"failed-item", PeerRunResult{Exit: 12}, true},
		{"cannot-act-item", PeerRunResult{Exit: 13}, true},
		{"unreachable-log-only", PeerRunResult{Exit: 255}, false},
		{"unknown-exit-log-only", PeerRunResult{Exit: 99}, false},
		{"our-own-run-error-opens-item", PeerRunResult{Err: errors.New("ssh: no such file")}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := newPeerHarness(t, "M5")
			p.result = c.res
			p.silentM1()
			p.quietTick(3*time.Minute, "M5", "M5-Studio")
			if len(p.runs) != 1 {
				t.Fatalf("runs = %v", p.runs)
			}
			if got := len(p.notif.opened) == 1; got != c.wantItem {
				t.Fatalf("item opened = %v, want %v (logs %v)", got, c.wantItem, p.logs)
			}
			if len(p.logs) == 0 {
				t.Fatal("every attempt must leave a local log line")
			}
		})
	}
}

func TestPeerHealUnreachableDoesNotUseTheHourlyStop(t *testing.T) {
	p := newPeerHarness(t, "M5")
	p.result = PeerRunResult{Exit: 255}
	p.silentM1()
	p.quietTick(3*time.Minute, "M5", "M5-Studio")
	for i := 0; i < 4; i++ {
		p.quietTick(15*time.Minute, "M5", "M5-Studio")
	}
	if len(p.runs) != 5 {
		t.Fatalf("unreachable probes keep their 15-minute rhythm without hitting the stop, got %d runs", len(p.runs))
	}
}

func TestPeerHealRepairThatHoldsOpensNoItem(t *testing.T) {
	p := newPeerHarness(t, "M5")
	p.result = PeerRunResult{Exit: 10}
	p.silentM1()
	p.quietTick(3*time.Minute, "M5", "M5-Studio")
	p.quietTick(time.Minute, "M1", "M5", "M5-Studio") // beating again
	p.quietTick(10*time.Minute, "M1", "M5", "M5-Studio")
	if len(p.notif.opened) != 0 {
		t.Fatalf("repair worked, no item expected: %v", p.notif.opened)
	}
}

func TestPeerHealRepairThatDoesNotHoldOpensOneItemAfterFollowUp(t *testing.T) {
	p := newPeerHarness(t, "M5")
	p.result = PeerRunResult{Exit: 10}
	p.silentM1()
	p.quietTick(3*time.Minute, "M5", "M5-Studio") // repaired
	p.quietTick(4*time.Minute, "M5", "M5-Studio")
	if len(p.notif.opened) != 0 {
		t.Fatalf("item opened before the follow-up time: %v", p.notif.opened)
	}
	p.quietTick(time.Minute, "M5", "M5-Studio") // 5 minutes after the repair, still silent
	p.quietTick(time.Minute, "M5", "M5-Studio")
	if len(p.notif.opened) != 1 || !strings.Contains(p.notif.opened[0], "M1") {
		t.Fatalf("want exactly one item naming M1, got %v", p.notif.opened)
	}
	if strings.Contains(p.notif.bodies[0], "closes itself") {
		t.Fatalf("nothing closes the item, the text must not promise it: %q", p.notif.bodies[0])
	}
}

func TestPeerHealItemFailureNeverStopsRepair(t *testing.T) {
	p := newPeerHarness(t, "M5")
	p.result = PeerRunResult{Exit: 12}
	p.notif.err = errors.New("router down")
	p.silentM1()
	p.quietTick(3*time.Minute, "M5", "M5-Studio")
	if len(p.runs) != 1 {
		t.Fatalf("repair must not depend on the item: %v", p.runs)
	}
}

func TestPeerHealBoundsTheRun(t *testing.T) {
	p := newPeerHarness(t, "M5")
	p.silentM1()
	p.quietTick(3*time.Minute, "M5", "M5-Studio")
	if len(p.runCtxs) != 1 {
		t.Fatal("no run")
	}
	dl, ok := p.runCtxs[0].Deadline()
	if !ok || time.Until(dl) > PeerHealBudget+time.Second {
		t.Fatalf("run context must carry the %s budget", PeerHealBudget)
	}
}

func TestPeerHealSelfUnknownMeansInert(t *testing.T) {
	p := newPeerHarness(t, "")
	p.silentM1()
	p.quietTick(10*time.Minute, "M5", "M5-Studio")
	if len(p.runs) != 0 {
		t.Fatalf("a Mac that cannot identify itself must never act: %v", p.runs)
	}
}

func TestMachineForHost(t *testing.T) {
	ms := []Machine{{ID: "M1"}, {ID: "M5"}, {ID: "M5-Studio"}}
	for host, want := range map[string]string{"M1": "M1", "m1.local": "M1", "M5-Studio.local": "M5-Studio", "m5": "M5", "other": "", "": ""} {
		if got := machineForHost(host, ms); got != want {
			t.Errorf("machineForHost(%q) = %q, want %q", host, got, want)
		}
	}
}

func TestParseGuardLineIsStrictAndBounded(t *testing.T) {
	if s, a, ok := parseGuardLine(`{"state":"repaired","action":"kickstart","reason":"stalled"}` + "\n"); !ok || s != "repaired" || a != "kickstart" {
		t.Fatalf("valid line: %q %q %v", s, a, ok)
	}
	for name, in := range map[string]string{
		"garbage":    "restarted ok",
		"two-lines":  "{\"state\":\"a\"}\n{\"state\":\"b\"}\n",
		"array":      `["x"]`,
		"trailing":   `{"state":"a"} extra`,
		"huge":       `{"state":"` + strings.Repeat("a", 5000) + `"}`,
		"empty":      "",
		"wrong-key":  `{"status":"repaired"}`,
		"state-null": `{"state":null}`,
	} {
		if _, _, ok := parseGuardLine(in); ok {
			t.Errorf("%s: accepted", name)
		}
	}
	s, a, ok := parseGuardLine(`{"state":"ok; rm -rf / \u001b[31m","action":"$(reboot)"}`)
	if !ok || strings.ContainsAny(s+a, "\x1b;/$()") {
		t.Fatalf("state and action must be reduced to safe tokens for the log: %q %q", s, a)
	}
}

func TestPeerSSHArgvFixedAndStrict(t *testing.T) {
	argv, err := peerSSHArgv("M1", "100.88.242.95", PeerGuardCommand)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(argv, " ")
	for _, want := range []string{"-F /dev/null", "-oBatchMode=yes", "-oPasswordAuthentication=no", "-oStrictHostKeyChecking=yes",
		"-oHostKeyAlias=sirsi-m1", "-oHostKeyAlgorithms=ssh-ed25519", "-oUserKnownHostsFile=", "-oConnectTimeout=10", "-n",
		"-oHostName=100.88.242.95", "sirsimasterdev@sirsi-m1"} {
		if !strings.Contains(joined, want) {
			t.Errorf("argv missing %q: %s", want, joined)
		}
	}
	for _, banned := range []string{"ProxyCommand", "python", "fabric-endpoints"} {
		if strings.Contains(joined, banned) {
			t.Errorf("argv must not depend on %q: %s", banned, joined)
		}
	}
	if argv[0] != "-F" || argv[1] != "/dev/null" {
		t.Errorf("-F /dev/null must come first so no user ssh config applies: %v", argv[:2])
	}
	if argv[len(argv)-1] != PeerGuardCommand {
		t.Fatalf("last arg must be the fixed command, got %q", argv[len(argv)-1])
	}
	if PeerGuardCommand != "/usr/local/libexec/sirsi-pantheon/sirsi router relay guard --once" {
		t.Fatalf("fixed command drifted: %q", PeerGuardCommand)
	}
	if a, _ := peerSSHArgv("M5", "100.92.193.26", "x"); !strings.Contains(strings.Join(a, " "), "thekryptodragon@sirsi-m5") {
		t.Error("M5 must map to its own login")
	}
	if a, _ := peerSSHArgv("M5-Studio", "M5-Studio.local", "x"); !strings.Contains(strings.Join(a, " "), "sirsimasterdev@sirsi-studio") {
		t.Error("Studio mapping")
	}
	for _, bad := range []string{"", "M1; rm -rf /", "m1", "evil"} {
		if _, err := peerSSHArgv(bad, "100.88.242.95", "x"); err == nil {
			t.Errorf("unknown machine %q accepted", bad)
		}
	}
	// an address that is not in the fixed table can never reach ssh, even for a known machine
	for _, bad := range []string{"", "evil.example", "-oProxyCommand=x", "100.92.193.26"} {
		if _, err := peerSSHArgv("M1", bad, "x"); err == nil {
			t.Errorf("address %q accepted for M1", bad)
		}
	}
}
