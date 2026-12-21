package router

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/dispatch"
	"github.com/SirsiMaster/sirsi-pantheon/internal/machineid"
)

// EnvPeerHeal set to "0" turns the duty off.
const EnvPeerHeal = "SIRSI_PEER_HEAL"

// peerTarget is one Mac's fixed ssh route: the login and pinned host-key alias that scripts/maat/fabric-run.sh
// uses, then the addresses to try in order — the tailnet address first, the Bonjour name only if that gave an
// ssh connect failure. A machine id that is not a key here can never reach an ssh argument.
type peerTarget struct {
	dest, alias string
	hosts       []string
}

// The route table is private fleet data (logins, tailnet addresses), so it is NOT in this public repository.
// It is read from ~/.sirsi/fleet-peers.json (mode 0600, owned by the user):
//
//	{"peers":{"<machineID>":{"dest":"user@alias","alias":"alias","hosts":["host-or-ip","host.local"]}}}
//
// A missing or invalid file turns the peer-heal duty off.
const peerFleetFileName = "fleet-peers.json"

var (
	peerIDRE    = regexp.MustCompile(`^[A-Za-z0-9-]{1,32}$`)
	peerTokenRE = regexp.MustCompile(`^[A-Za-z0-9@._][A-Za-z0-9@._-]*$`) // never starts with "-": these reach ssh argv
)

// peerFleetPathFn is the seam tests replace with a fixture path.
var peerFleetPathFn = func() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".sirsi", peerFleetFileName), nil
}

var (
	peerTargetsMu  sync.RWMutex
	peerTargetsCur = map[string]peerTarget{}
)

func peerTargets() map[string]peerTarget {
	peerTargetsMu.RLock()
	defer peerTargetsMu.RUnlock()
	return peerTargetsCur
}

func setPeerTargets(m map[string]peerTarget) {
	peerTargetsMu.Lock()
	defer peerTargetsMu.Unlock()
	peerTargetsCur = m
}

// loadPeerTargets reads and strictly validates the private peer file. It refuses a symlink, a file not owned by
// this uid, and any group/world access bit.
func loadPeerTargets(path string) (map[string]peerTarget, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, errors.New("not a regular file (symlinks are refused)")
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("mode %04o: must be 0600 (no group or world access)", fi.Mode().Perm())
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); !ok || int(st.Uid) != os.Getuid() {
		return nil, errors.New("not owned by the current user")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var raw struct {
		Peers map[string]struct {
			Dest  string   `json:"dest"`
			Alias string   `json:"alias"`
			Hosts []string `json:"hosts"`
		} `json:"peers"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return nil, fmt.Errorf("invalid JSON: %w", err)
	}
	if len(raw.Peers) == 0 {
		return nil, errors.New("no peers listed")
	}
	out := map[string]peerTarget{}
	for id, p := range raw.Peers {
		if !peerIDRE.MatchString(id) {
			return nil, errors.New("a machine id is not [A-Za-z0-9-]{1,32}")
		}
		if len(p.Hosts) == 0 || len(p.Hosts) > 4 {
			return nil, fmt.Errorf("peer %s: needs 1 to 4 hosts", id)
		}
		for _, v := range append([]string{p.Dest, p.Alias}, p.Hosts...) {
			if !peerTokenRE.MatchString(v) {
				return nil, fmt.Errorf("peer %s: a dest/alias/host value has characters outside [A-Za-z0-9@._-] or starts with '-'", id)
			}
		}
		out[id] = peerTarget{dest: p.Dest, alias: p.Alias, hosts: p.Hosts}
	}
	return out, nil
}

// peerSSHArgv builds the argv (after /usr/bin/ssh) for running command on one peer at one address. The strict
// options of fabric-run.sh (key only, pinned host key under a fixed alias), plus -F /dev/null so no user ssh
// config can change the route. No ProxyCommand, no dependence on a checkout.
func peerSSHArgv(machineID, host, command string) ([]string, error) {
	t, ok := peerTargets()[machineID]
	if !ok {
		return nil, fmt.Errorf("peer-heal: %q is not a known machine", machineID)
	}
	known := false
	for _, h := range t.hosts {
		known = known || h == host
	}
	if !known {
		return nil, fmt.Errorf("peer-heal: %q is not a known address of %s", host, machineID)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	argv := []string{
		"-F", "/dev/null", "-n", "-oBatchMode=yes", "-oPasswordAuthentication=no", "-oKbdInteractiveAuthentication=no",
		"-oPreferredAuthentications=publickey", "-oStrictHostKeyChecking=yes", "-oConnectTimeout=10",
		"-oServerAliveInterval=15", "-oServerAliveCountMax=2", "-oProxyJump=none", "-oControlMaster=no", "-oControlPath=none",
		"-oHostName=" + host,
		"-oUserKnownHostsFile=" + filepath.Join(home, ".ssh", "sirsi_known_hosts"), "-oGlobalKnownHostsFile=/dev/null",
		"-oKnownHostsCommand=none", "-oVerifyHostKeyDNS=no", "-oUpdateHostKeys=no",
		"-oHostKeyAlias=" + t.alias, "-oHostKeyAlgorithms=ssh-ed25519",
	}
	if key := filepath.Join(home, ".ssh", "id_ed25519"); fileExists(key) {
		argv = append(argv, "-oIdentitiesOnly=yes", "-i", key)
	}
	return append(argv, t.dest, command), nil
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

type capWriter struct {
	buf bytes.Buffer
	max int
}

func (c *capWriter) Write(b []byte) (int, error) {
	if room := c.max - c.buf.Len(); room > 0 {
		c.buf.Write(b[:min(room, len(b))])
	}
	return len(b), nil
}

// sshOnceFn is the seam tests replace so no test ever runs a real ssh.
var sshOnceFn = runSSHOnce

func runSSHOnce(ctx context.Context, argv []string) PeerRunResult {
	out := &capWriter{max: peerGuardMaxOut + 1}
	cmd := exec.CommandContext(ctx, "/usr/bin/ssh", argv...)
	cmd.Stdin, cmd.Stdout = nil, out
	cmd.WaitDelay = 2 * time.Second
	err := cmd.Run()
	var ee *exec.ExitError
	switch {
	case err == nil:
		return PeerRunResult{Exit: 0, Out: out.buf.String()}
	case ctx.Err() != nil:
		return PeerRunResult{Err: errors.New("no answer inside the 45 second budget")}
	case errors.As(err, &ee):
		return PeerRunResult{Exit: ee.ExitCode(), Out: out.buf.String()}
	default:
		return PeerRunResult{Err: err}
	}
}

// sshRunnerWith runs command on a peer: tailnet address first, the Bonjour name only after an ssh connect
// failure (exit 255), all inside the caller's context budget.
func sshRunnerWith(command string) func(context.Context, string) PeerRunResult {
	return func(ctx context.Context, id string) PeerRunResult {
		t, ok := peerTargets()[id]
		if !ok {
			return PeerRunResult{Err: fmt.Errorf("%q is not a known machine", id)}
		}
		var res PeerRunResult
		for _, host := range t.hosts {
			argv, err := peerSSHArgv(id, host, command)
			if err != nil {
				return PeerRunResult{Err: err}
			}
			if res = sshOnceFn(ctx, argv); res.Err != nil || res.Exit != sshConnectFail || ctx.Err() != nil {
				return res
			}
		}
		return res
	}
}

// dispatchPeerNotifier opens one item to ra per outage, deduped by title. It never closes it (see PeerNotifier).
type dispatchPeerNotifier struct{ routerRoot string }

func (n dispatchPeerNotifier) Open(title, body string) (string, error) {
	f, err := dispatch.OpenRoot(n.routerRoot)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	open, err := f.Inbox("ra")
	if err != nil {
		return "", err
	}
	for _, it := range open {
		if it.Title == title {
			return it.ID, nil
		}
	}
	res, err := f.Send("horus", "ra", title, "", body)
	if err != nil {
		return "", err
	}
	return res.ID, nil
}

// BeaconRow is one horus-supervisor thread row as the live loader returns it. The raw machine id is used only
// to compute a fingerprint and is never serialized (the repository is public; so is anything we print).
type BeaconRow struct {
	Host      string    `json:"host"`
	MachineID string    `json:"-"`
	ThreadID  string    `json:"thread_id"`
	LastSeen  time.Time `json:"last_seen_at"`
	Status    string    `json:"status"`
}

// loadBeaconRows reads every live horus-supervisor row through the same loader the supervisor uses.
func loadBeaconRows(ctx context.Context, routerRoot string) ([]BeaconRow, error) {
	reg, err := LoadLiveThreadRegistryContext(ctx, routerRoot)
	if err != nil {
		return nil, err
	}
	var rows []BeaconRow
	for _, t := range reg.SortedThreads() {
		if t.AgentID == SupervisorAgentID {
			rows = append(rows, BeaconRow{Host: t.Host, MachineID: t.MachineID, ThreadID: t.ThreadID, LastSeen: t.LastSeenAt, Status: string(t.Status)})
		}
	}
	return rows, nil
}

// beatsFromRows maps rows onto registered machines (newest row wins). Rows it cannot place are reported once
// through unknown, never guessed.
func beatsFromRows(rows []BeaconRow, ms []Machine, selfID, ownMachineID string, unknown func(BeaconRow, string)) map[string]time.Time {
	out := map[string]time.Time{}
	for _, r := range rows {
		id, why := recognizeRow(ms, r.Host, r.MachineID, selfID, ownMachineID)
		if id == "" {
			if unknown != nil {
				unknown(r, why)
			}
			continue
		}
		if r.LastSeen.After(out[id]) {
			out[id] = r.LastSeen
		}
	}
	return out
}

func peerStatePath(routerRoot string) string {
	return filepath.Join(routerRoot, "logs", "peer-heal-state.json")
}

func writePeerSnapshot(routerRoot string, s PeerSnapshot) {
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return
	}
	p := peerStatePath(routerRoot)
	if os.MkdirAll(filepath.Dir(p), 0o755) != nil {
		return
	}
	tmp := p + ".tmp"
	if os.WriteFile(tmp, append(b, '\n'), 0o644) == nil {
		_ = os.Rename(tmp, p)
	}
}

var (
	peerHealOnce sync.Once
	peerHealer   *PeerHealer
)

// RunPeerHealDuty is the supervisor entry point. Its in-memory state lives as long as Horus does. It reads
// only the machine registry (or the built-in table when that is unreadable) and the live thread rows, so it
// works the same from a checkout, /Applications/Pantheon.app or /usr/local/libexec.
func RunPeerHealDuty(routerRoot, _ string) error {
	if strings.TrimSpace(os.Getenv(EnvPeerHeal)) == "0" {
		return nil
	}
	peerHealOnce.Do(func() {
		peerHealer = &PeerHealer{
			Now:    time.Now,
			Notify: dispatchPeerNotifier{routerRoot: routerRoot},
			Run:    sshRunnerWith(PeerGuardCommand),
			Save:   func(s PeerSnapshot) { writePeerSnapshot(routerRoot, s) },
			Log:    func(f string, a ...any) { fmt.Fprintf(os.Stderr, f+"\n", a...) },
		}
	})
	// Load the private route table once per cycle; without it the duty is OFF (one log line, never a panic).
	path, perr := peerFleetPathFn()
	var targets map[string]peerTarget
	if perr == nil {
		targets, perr = loadPeerTargets(path)
	}
	if perr != nil {
		setPeerTargets(map[string]peerTarget{})
		peerHealer.logOnce("fleet-file", "peer-heal: OFF: ~/.sirsi/%s missing or invalid (%v)", peerFleetFileName, perr)
		return nil
	}
	setPeerTargets(targets)
	loaded, lerr := LoadMachines(routerRoot)
	ms, note := registryWithFallback(loaded, lerr)
	if note != "" {
		peerHealer.logOnce("registry", "peer-heal: %s (%v)", note, lerr)
	}
	host, _ := hostnameFn()
	own := machineid.MachineID()
	self, why := recognizeSelf(ms, hwModelFn(), own, host)
	if self == "" {
		peerHealer.logOnce("self-why", "peer-heal: %s", why)
	}
	peerHealer.Machines, peerHealer.Self = ms, self
	peerHealer.Beats = func(ctx context.Context) (map[string]time.Time, error) {
		rows, err := loadBeaconRows(ctx, routerRoot)
		if err != nil {
			return nil, err
		}
		return beatsFromRows(rows, ms, self, own, func(r BeaconRow, why string) {
			peerHealer.logOnce("row:"+r.ThreadID, "peer-heal: supervisor row %s not placed on any registered Mac: %s", r.ThreadID, why)
		}), nil
	}
	peerHealer.Tick(context.Background())
	return nil
}

// PeerStatusMac is one registered Mac in `sirsi router peer-status`.
type PeerStatusMac struct {
	Machine      string     `json:"machine"`
	Retired      bool       `json:"retired,omitempty"`
	Row          *BeaconRow `json:"row,omitempty"`
	RecognizedBy string     `json:"recognized_by"`
	WouldAct     string     `json:"would_act"`
}

// PeerStatus is the read-only view of the peer-repair duty on THIS Mac.
type PeerStatus struct {
	ThisHost     string          `json:"this_host"`
	HwModel      string          `json:"hw_model"`
	Self         string          `json:"self"`
	SelfWhy      string          `json:"self_why"`
	RegistryNote string          `json:"registry_note,omitempty"`
	Macs         []PeerStatusMac `json:"macs"`
	Unplaced     []BeaconRow     `json:"unplaced_rows,omitempty"`
	DutyPass     *PeerSnapshot   `json:"last_duty_pass,omitempty"`
}

// CollectPeerStatus uses the same registry, recognition and row loader as the duty. It changes nothing.
func CollectPeerStatus(ctx context.Context, routerRoot string, now time.Time) (*PeerStatus, error) {
	loaded, lerr := LoadMachines(routerRoot)
	ms, note := registryWithFallback(loaded, lerr)
	host, _ := hostnameFn()
	own := machineid.MachineID()
	st := &PeerStatus{ThisHost: host, HwModel: hwModelFn(), RegistryNote: note}
	st.Self, st.SelfWhy = recognizeSelf(ms, st.HwModel, own, host)
	rows, err := loadBeaconRows(ctx, routerRoot)
	if err != nil {
		return nil, fmt.Errorf("read supervisor rows: %w", err)
	}
	if b, rerr := os.ReadFile(peerStatePath(routerRoot)); rerr == nil {
		var snap PeerSnapshot
		if json.Unmarshal(b, &snap) == nil {
			st.DutyPass = &snap
		}
	}
	placed := map[string]*BeaconRow{}
	by := map[string]string{}
	for i := range rows {
		r := rows[i]
		id, why := recognizeRow(ms, r.Host, r.MachineID, st.Self, own)
		if id == "" {
			st.Unplaced = append(st.Unplaced, r)
			continue
		}
		if cur := placed[id]; cur == nil || r.LastSeen.After(cur.LastSeen) {
			placed[id], by[id] = &rows[i], why
		}
	}
	for _, m := range ms {
		mac := PeerStatusMac{Machine: m.ID, Retired: m.Retired, Row: placed[m.ID], RecognizedBy: by[m.ID]}
		if mac.Row == nil {
			mac.RecognizedBy = "no supervisor row placed on it"
		}
		switch {
		case m.Retired:
			mac.WouldAct = "no: retired"
		case m.ID == st.Self:
			mac.WouldAct = "n/a: this Mac"
		case st.Self == "":
			mac.WouldAct = "no: this Mac is not recognized"
		case st.DutyPass == nil || now.Sub(st.DutyPass.UpdatedAt) > PeerHealSilentAfter:
			mac.WouldAct = "unknown: no peer-heal pass recorded in the last 3 minutes (Horus on this Mac is not running the duty)"
		default:
			if p, ok := st.DutyPass.Peers[m.ID]; ok {
				mac.WouldAct = p.Verdict
			} else {
				mac.WouldAct = "no: no pass verdict for it"
			}
		}
		st.Macs = append(st.Macs, mac)
	}
	return st, nil
}

// Seam (Rule A16/A21): inert until cmd/sirsi wires the real pass, so supervisor tests never run ssh.
var (
	peerHealMu sync.RWMutex
	peerHealFn = func(_, _ string) error { return nil }
)

func getPeerHealFn() func(string, string) error {
	peerHealMu.RLock()
	defer peerHealMu.RUnlock()
	return peerHealFn
}

// SetPeerHealFn installs the pass the peer-relay-heal duty runs (wired from cmd/sirsi).
func SetPeerHealFn(fn func(routerRoot, repoRoot string) error) {
	peerHealMu.Lock()
	defer peerHealMu.Unlock()
	if fn != nil {
		peerHealFn = fn
	}
}
