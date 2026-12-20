// Package router — peerheal.go
//
// Peer relay repair (2026-12-19: M1's relay was down 26 minutes and only the
// agents it cut off noticed). Each Mac's resident Horus already heartbeats its
// own supervisor thread through its own relay every 60 s, so a peer whose
// horus-supervisor row stops changing has a broken relay path (or no Horus).
// When that has lasted PeerHealSilentAfter by OUR monotonic clock, one elected
// peer asks that Mac over ssh to run its local guard once. The guard does
// nothing when the relay is healthy, so a false alarm costs one ssh call.
//
// Nothing here trusts the cloud for more than "did this value change": the
// ssh target comes from a fixed in-code map, the remote command is a constant,
// and the guard's output is only ever shown, never executed.
package router

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
)

const (
	// PeerHealSilentAfter is how long a peer's beacon value must stay unchanged on our clock.
	PeerHealSilentAfter = 3 * time.Minute
	// PeerHealStagger delays each lower-ranked peer so a failing elected peer is followed by the next.
	PeerHealStagger = 3 * time.Minute
	// PeerHealFollowUp is how long after a repair that reported success the beacon may stay silent before
	// the repair counts as not having worked (counted on our own awake clock, like the silence itself).
	PeerHealFollowUp = 5 * time.Minute
	// PeerHealMinGap is the least time between two attempts on one peer.
	PeerHealMinGap = 15 * time.Minute
	// PeerHealWindow and PeerHealMaxPerWindow stop a repair loop: 3 real attempts per hour per peer.
	PeerHealWindow       = time.Hour
	PeerHealMaxPerWindow = 3
	// PeerHealBudget bounds one whole duty pass so Horus's loop is never held up.
	PeerHealBudget = 45 * time.Second

	// peerHealSleepGap: a pass this long after the previous one means our own Mac slept; that time is not silence.
	peerHealSleepGap = 15 * time.Minute
	peerGuardMaxOut  = 4096

	// PeerGuardCommand is the ONLY thing a peer ever asks another Mac to run.
	PeerGuardCommand = "/usr/local/libexec/sirsi-pantheon/sirsi router relay guard --once"
)

// Guard exit codes (fixed contract with `sirsi router relay guard --once`).
const (
	guardHealthy   = 0
	guardRepaired  = 10
	guardHeld      = 11
	guardFailed    = 12
	guardCannotAct = 13
	sshConnectFail = 255
)

// PeerRunResult is what asking one peer produced. Out is untrusted.
type PeerRunResult struct {
	Exit int
	Out  string
	Err  error
}

// PeerNotifier opens at most one router item per outage, and only when a repair did not work. Nothing closes
// it: the duty runs as a headless worker, which may not answer router items.
type PeerNotifier interface {
	Open(title, body string) (id string, err error)
}

// PeerSnapshotPeer is one peer as the last pass saw it (what `router peer-status` prints).
type PeerSnapshotPeer struct {
	LastSeen     time.Time `json:"last_seen"`
	QuietSeconds int       `json:"quiet_seconds"`
	Beaten       bool      `json:"beaten_since_start"`
	Verdict      string    `json:"verdict"`
	Attempts     int       `json:"attempts"`
	Item         string    `json:"item,omitempty"`
}

// PeerSnapshot is written after every pass so a read-only command can show the live decision state.
type PeerSnapshot struct {
	UpdatedAt time.Time                   `json:"updated_at"`
	Self      string                      `json:"self"`
	Note      string                      `json:"note,omitempty"`
	Peers     map[string]PeerSnapshotPeer `json:"peers"`
}

// PeerHealer is the injectable duty. State is in memory on purpose: a restart
// of Horus means 3 more minutes before it acts, never an action on stale data.
type PeerHealer struct {
	Self     string
	Machines []Machine
	Now      func() time.Time
	Beats    func(ctx context.Context) (map[string]time.Time, error) // machine id -> horus-supervisor last_seen_at
	Run      func(ctx context.Context, machineID string) PeerRunResult
	Notify   PeerNotifier
	Save     func(PeerSnapshot)
	Log      func(format string, args ...any)

	lastRead time.Time
	blind    bool
	state    map[string]*peerState
	once     map[string]bool
}

type peerState struct {
	seen     time.Time // last value of the peer's beacon
	quiet    time.Duration
	beaten   bool // the value changed at least once since our process started
	attempts []time.Time
	hard     []time.Time // attempts that were not just "unreachable"
	itemID   string

	repaired    bool          // the last attempt reported "repaired" and the beacon has not moved since
	afterRepair time.Duration // our awake time since that repair with the beacon still unchanged
}

func (p *PeerHealer) logf(f string, a ...any) {
	if p.Log != nil {
		p.Log(f, a...)
	}
}

// logOnce logs a standing condition (an unrecognized Mac) once per process, not once per minute.
func (p *PeerHealer) logOnce(key, f string, a ...any) {
	if p.once == nil {
		p.once = map[string]bool{}
	}
	if p.once[key] {
		return
	}
	p.once[key] = true
	p.logf(f, a...)
}

func (p *PeerHealer) st(id string) *peerState {
	if p.state == nil {
		p.state = map[string]*peerState{}
	}
	s := p.state[id]
	if s == nil {
		s = &peerState{}
		p.state[id] = s
	}
	return s
}

// Tick is one duty pass. It never returns an error: every failure is logged and the next pass tries again.
func (p *PeerHealer) Tick(ctx context.Context) {
	if !p.selfKnown() {
		p.logOnce("self", "peer-heal: this Mac is not recognized in the machine registry; no action")
		p.save(PeerSnapshot{UpdatedAt: p.Now(), Self: p.Self, Note: "this Mac is not recognized; no action"})
		return
	}
	ctx, cancel := context.WithTimeout(ctx, PeerHealBudget)
	defer cancel()
	beats, err := p.Beats(ctx)
	if err != nil { // our own read of the cloud failed: outage, redeploy or our own network. Judge nothing.
		p.blind = true
		p.logf("peer-heal: cannot read peer beacons, no action: %v", err)
		p.save(PeerSnapshot{UpdatedAt: p.Now(), Self: p.Self, Note: "cannot read peer beacons; no action"})
		return
	}
	now := p.Now()
	var elapsed time.Duration
	if !p.lastRead.IsZero() && !p.blind {
		if elapsed = now.Sub(p.lastRead); elapsed < 0 || elapsed > peerHealSleepGap {
			elapsed = 0
		}
	}
	p.lastRead, p.blind = now, false

	ids := p.peerIDs()
	for _, id := range ids {
		v, ok := beats[id]
		if !ok {
			continue
		}
		s := p.st(id)
		switch {
		case s.seen.IsZero():
			s.seen = v
		case !v.Equal(s.seen):
			s.seen, s.quiet, s.beaten = v, 0, true
			if s.repaired || s.itemID != "" {
				p.logf("peer-heal: %s is beating again at %s", id, now.UTC().Format("15:04Z"))
			}
			s.repaired, s.afterRepair, s.itemID = false, 0, "" // the outage is over; the next one gets its own item
		default:
			s.quiet += elapsed
			if s.repaired {
				s.afterRepair += elapsed
			}
		}
	}

	live := p.liveSet(ids)
	for _, id := range ids {
		s := p.state[id]
		if s == nil {
			continue
		}
		if ctx.Err() != nil {
			break
		}
		if act, _ := p.verdict(id, s, live, now); act {
			p.act(ctx, id, s, now)
		}
		if s.repaired && s.afterRepair >= PeerHealFollowUp {
			s.repaired = false
			p.openItem(id, s, fmt.Sprintf("%s repaired the relay of %s, but its beacon is still silent %s later. Horus may be down on it, or the repair did not hold: check it by hand.",
				p.Self, id, s.afterRepair.Round(time.Minute)))
		}
	}
	p.save(p.snapshot(ids, live, now))
}

func (p *PeerHealer) liveSet(ids []string) []string {
	live := []string{p.Self}
	for _, id := range ids {
		if s := p.state[id]; s != nil && s.beaten && s.quiet < PeerHealSilentAfter {
			live = append(live, id)
		}
	}
	return live
}

func (p *PeerHealer) save(s PeerSnapshot) {
	if p.Save != nil {
		p.Save(s)
	}
}

func (p *PeerHealer) snapshot(ids, live []string, now time.Time) PeerSnapshot {
	snap := PeerSnapshot{UpdatedAt: now, Self: p.Self, Peers: map[string]PeerSnapshotPeer{}}
	for _, id := range ids {
		s := p.state[id]
		if s == nil {
			snap.Peers[id] = PeerSnapshotPeer{Verdict: "no: no supervisor beacon seen for it"}
			continue
		}
		_, why := p.verdict(id, s, live, now)
		snap.Peers[id] = PeerSnapshotPeer{LastSeen: s.seen, QuietSeconds: int(s.quiet.Seconds()), Beaten: s.beaten,
			Verdict: why, Attempts: len(s.attempts), Item: s.itemID}
	}
	return snap
}

func (p *PeerHealer) selfKnown() bool {
	if p.Self == "" {
		return false
	}
	for _, m := range p.Machines {
		if m.ID == p.Self && !m.Retired {
			return true
		}
	}
	return false
}

// peerIDs are the registered, non-retired Macs other than us, in a stable order.
func (p *PeerHealer) peerIDs() []string {
	var ids []string
	for _, m := range p.Machines {
		if m.ID != p.Self && !m.Retired {
			ids = append(ids, m.ID)
		}
	}
	sort.Strings(ids)
	return ids
}

// verdict decides whether THIS Mac should ask peer id to repair now, and says why in plain words.
func (p *PeerHealer) verdict(id string, s *peerState, live []string, now time.Time) (bool, string) {
	if !s.beaten {
		return false, "no: not seen beating since this process started"
	}
	if s.quiet < PeerHealSilentAfter {
		return false, "no: beating"
	}
	var electors []string
	for _, l := range live {
		if l != id {
			electors = append(electors, l)
		}
	}
	sort.Strings(electors)
	rank := sort.SearchStrings(electors, p.Self)
	if need := PeerHealSilentAfter + time.Duration(rank)*PeerHealStagger; s.quiet < need {
		return false, fmt.Sprintf("not yet: silent, but %d peer(s) go first (this Mac acts after %s of silence)", rank, need)
	}
	if n := len(s.attempts); n > 0 && now.Sub(s.attempts[n-1]) < PeerHealMinGap {
		return false, "no: asked it less than 15 minutes ago"
	}
	recent := 0
	for _, t := range s.hard {
		if now.Sub(t) < PeerHealWindow {
			recent++
		}
	}
	if recent >= PeerHealMaxPerWindow {
		return false, "no: already asked 3 times in the last hour"
	}
	return true, "YES: silent and this Mac is next to act"
}

func (p *PeerHealer) act(ctx context.Context, id string, s *peerState, now time.Time) {
	res := p.Run(ctx, id)
	s.attempts = append(s.attempts, now)
	if res.Err != nil || res.Exit != sshConnectFail {
		s.hard = append(s.hard, now)
	}
	p.outcome(id, s, res, now)
}

func (p *PeerHealer) outcome(id string, s *peerState, res PeerRunResult, now time.Time) {
	state, action, parsed := parseGuardLine(res.Out)
	if !parsed {
		state, action = "unparsed", "-"
	}
	var what string
	openItem := false
	switch {
	case res.Err != nil:
		what, openItem = "this Mac could not even ask: "+cleanText(res.Err.Error(), 160), true
	case res.Exit == guardHealthy:
		what = "relay healthy, beacon silent (Horus down or parked?)"
	case res.Exit == guardRepaired:
		what = "relay repaired"
		s.repaired, s.afterRepair = true, 0 // an item opens only if the beacon stays silent for PeerHealFollowUp
	case res.Exit == guardHeld:
		what = "held by its maintenance hold"
	case res.Exit == guardFailed:
		what, openItem = "relay repair tried and failed", true
	case res.Exit == guardCannotAct:
		what, openItem = "guard cannot act", true
	case res.Exit == sshConnectFail:
		what = "unreachable (asleep, traveling or off the network)"
	default:
		what = fmt.Sprintf("unexpected exit %d", res.Exit)
	}
	p.logf("peer-heal: %s silent %s: %s (exit %d, guard state %s, action %s) via %s", id, s.quiet.Round(time.Second), what, res.Exit, state, action, p.Self)
	if !openItem {
		return
	}
	body := fmt.Sprintf("%s asked %s to run its relay guard at %s: %s (exit %d). The beacon is the horus-supervisor heartbeat.",
		p.Self, id, now.UTC().Format("15:04Z"), what, res.Exit)
	if res.Err != nil {
		body = fmt.Sprintf("%s wanted to repair %s (its relay beacon stopped at %s) but could not reach it to ask: %s. Check the ssh route from %s, or repair %s by hand.",
			p.Self, id, s.seen.UTC().Format("15:04Z"), cleanText(res.Err.Error(), 160), p.Self, id)
	}
	p.openItem(id, s, body)
}

// openItem opens the one router item for this outage. Nothing closes it: the duty is a headless worker.
func (p *PeerHealer) openItem(id string, s *peerState, body string) {
	if s.itemID != "" || p.Notify == nil {
		return
	}
	title := fmt.Sprintf("peer-heal: %s relay silent since %s", id, s.seen.UTC().Format("15:04Z"))
	itemID, err := p.Notify.Open(title, body)
	if err != nil {
		p.logf("peer-heal: could not open the outage item for %s: %v", id, err)
		return
	}
	s.itemID = itemID
}

// cleanText reduces untrusted text to printable ASCII of at most max bytes, for logs and item bodies.
func cleanText(s string, max int) string {
	var b strings.Builder
	for _, r := range s {
		if b.Len() >= max {
			break
		}
		if r >= ' ' && r < 0x7f {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// parseGuardLine reads the guard's one JSON status line ({"state":…,"action":…,"reason":…}). The exit code is
// the authority; this is for the log only. It accepts a single short JSON object and reduces "state" and
// "action" to safe tokens.
func parseGuardLine(out string) (state, action string, ok bool) {
	if len(out) == 0 || len(out) > peerGuardMaxOut {
		return "", "", false
	}
	line := strings.TrimSuffix(out, "\n")
	if strings.ContainsAny(line, "\n\r") {
		return "", "", false
	}
	var v struct {
		State  *string `json:"state"`
		Action *string `json:"action"`
	}
	if err := json.Unmarshal([]byte(line), &v); err != nil || v.State == nil {
		return "", "", false
	}
	token := func(s string) string {
		var b strings.Builder
		for _, r := range s {
			if b.Len() >= 32 {
				break
			}
			if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
				b.WriteRune(r)
			}
		}
		return b.String()
	}
	action = "-"
	if v.Action != nil {
		action = token(*v.Action)
	}
	return token(*v.State), action, true
}
