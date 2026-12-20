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
	"strings"
	"sync"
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

var peerSSHTarget = map[string]peerTarget{
	"M1":        {"sirsimasterdev@sirsi-m1", "sirsi-m1", []string{"100.88.242.95", "M1.local"}},
	"M5":        {"thekryptodragon@sirsi-m5", "sirsi-m5", []string{"100.92.193.26", "M5.local"}},
	"M5-Studio": {"sirsimasterdev@sirsi-studio", "sirsi-studio", []string{"100.87.95.88", "M5-Studio.local"}},
}

// peerSSHArgv builds the argv (after /usr/bin/ssh) for running command on one peer at one address. The strict
// options of fabric-run.sh (key only, pinned host key under a fixed alias), plus -F /dev/null so no user ssh
// config can change the route. No ProxyCommand, no dependence on a checkout.
func peerSSHArgv(machineID, host, command string) ([]string, error) {
	t, ok := peerSSHTarget[machineID]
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
		t, ok := peerSSHTarget[id]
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

// dispatchPeerNotifier opens one item to ra per outage, deduped by title, and closes it with a final line.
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

func (n dispatchPeerNotifier) Close(id, note string) error {
	f, err := dispatch.OpenRoot(n.routerRoot)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	return f.Store().CloseItem(id, note)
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
