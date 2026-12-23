package router

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
)

// Machine registry: Macs register with Ra the way threads do (owner 2026-10-16). One record per
// Mac in .agents/idea-router/machines.json; admission is a merge to main, and a host reads the
// origin-pinned snapshot that `registry sync` stores next to agents.json. Consumers (Mercury's
// run selector) offer only registered machines; discovery may find others, Ra admits.
// The checked-in records carry no addresses: those are read from the private peer file.

// Machine is one admitted Mac.
type Machine struct {
	ID          string `json:"id"` // stable name: M1, M5, M5-Studio
	Model       string `json:"model"`
	Chip        string `json:"chip,omitempty"`
	MemoryGiB   int    `json:"memory_gib,omitempty"`
	Tailscale   string `json:"tailscale,omitempty"`
	LAN         string `json:"lan,omitempty"` // DHCP, may drift
	MonitorPort int    `json:"monitor_port"`
	// MachineIDSHA256 fingerprints the Mac's stable machine id (what thread rows carry); optional. The
	// repository is public, so the id itself is never stored: see machineFingerprint.
	MachineIDSHA256 string `json:"machine_id_sha256,omitempty"`
	Retired         bool   `json:"retired,omitempty"` // admitted once, now out of the fabric: no peer repairs it
	RegisteredAt    string `json:"registered_at"`
	AdmittedBy      string `json:"admitted_by"`
}

type machineFile struct {
	Machines []Machine `json:"machines"`
}

func machinesWorkingPath(routerRoot string) string { return filepath.Join(routerRoot, "machines.json") }

func machinesSnapshotPath() string {
	if d := snapshotDir(); d != "" {
		return filepath.Join(d, "machines.json")
	}
	return ""
}

// LoadMachines reads the pinned snapshot when this host is pinned to origin, else the working tree.
func LoadMachines(routerRoot string) ([]Machine, error) {
	path := machinesWorkingPath(routerRoot)
	if _, pinned := registrySource(routerRoot); pinned {
		if sp := machinesSnapshotPath(); sp != "" {
			path = sp
		}
	}
	b, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("machine registry: %s not found: run `sirsi router registry sync` once machines.json is on origin/main", path)
		}
		return nil, fmt.Errorf("machine registry: %w", err)
	}
	ms, err := parseMachines(b)
	if err != nil {
		return nil, err
	}
	fillPrivateAddresses(ms)
	return ms, nil
}

var fleetAddrLogged atomic.Bool

// PeerFileHint says how to give a Mac its addresses; every missing-address message ends with it.
const PeerFileHint = "create ~/.sirsi/" + peerFleetFileName + ` (your own file, mode 0600) as ` +
	`{"peers":{"M1":{"dest":"user@alias","alias":"alias","hosts":["tailnet-address"]}}}, one entry per machine id`

// fillPrivateAddresses sets each Mac's addresses from the private peer file (loadPeerTargets), which
// wins over anything in the registry: the repository is public. A host in the tailnet range is the Tailscale
// address; a private address is the LAN one, and a .local name stands in only where LAN is empty.
// A missing or invalid file leaves the records as they were read.
func fillPrivateAddresses(ms []Machine) {
	var targets map[string]peerTarget
	path, err := peerFleetPathFn()
	if err == nil {
		targets, err = loadPeerTargets(path)
	}
	if err != nil {
		if fleetAddrLogged.CompareAndSwap(false, true) {
			log.Printf("machine registry: no machine addresses (%v); %s", err, PeerFileHint)
		}
		return
	}
	for i := range ms {
		var tail, lan, name string
		for _, h := range targets[ms[i].ID].hosts {
			a, perr := netip.ParseAddr(h)
			switch {
			case perr != nil:
				if name == "" && strings.HasSuffix(h, ".local") {
					name = h
				}
			case tailnetRange.Contains(a):
				if tail == "" {
					tail = h
				}
			case a.IsPrivate():
				if lan == "" {
					lan = h
				}
			}
		}
		if tail != "" {
			ms[i].Tailscale = tail
		}
		switch {
		case lan != "":
			ms[i].LAN = lan
		case ms[i].LAN == "":
			ms[i].LAN = name
		}
	}
}

func parseMachines(b []byte) ([]Machine, error) {
	var f machineFile
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, fmt.Errorf("machine registry: %w", err)
	}
	seen := map[string]bool{}
	for _, m := range f.Machines {
		if strings.TrimSpace(m.ID) == "" || m.Model == "" || m.AdmittedBy == "" || m.RegisteredAt == "" {
			return nil, fmt.Errorf("machine registry: record %q is missing id, model, registered_at or admitted_by", m.ID)
		}
		if seen[m.ID] {
			return nil, fmt.Errorf("machine registry: duplicate machine %q", m.ID)
		}
		seen[m.ID] = true
		if m.MachineIDSHA256 != "" {
			if seen["id:"+m.MachineIDSHA256] {
				return nil, fmt.Errorf("machine registry: machine_id_sha256 of %q is claimed twice", m.ID)
			}
			seen["id:"+m.MachineIDSHA256] = true
		}
	}
	if len(f.Machines) == 0 {
		return nil, errors.New("machine registry: no machines")
	}
	return f.Machines, nil
}

// tailnetRange is Tailscale's CGNAT address block; every node address falls inside it.
var tailnetRange = netip.MustParsePrefix("100.64.0.0/10")

// machineTailnetDomains renders each admitted Mac's Tailscale address as codex
// permission-table entries ("ip"="allow",...). It fails closed on an address that
// is not a tailnet IPv4 or is claimed twice: a bad registry record must never
// widen a lane's sandbox or break the table's syntax.
func machineTailnetDomains(ms []Machine) (string, error) {
	seen := map[netip.Addr]string{}
	var entries []string
	for _, m := range ms {
		if m.Tailscale == "" {
			continue
		}
		a, err := netip.ParseAddr(m.Tailscale)
		if err != nil || !a.Is4() || !tailnetRange.Contains(a) {
			return "", fmt.Errorf("machine %q tailscale %q is not a tailnet IPv4 address", m.ID, m.Tailscale)
		}
		if other, dup := seen[a]; dup {
			return "", fmt.Errorf("machines %q and %q both claim tailscale %s", other, m.ID, a)
		}
		seen[a] = m.ID
		entries = append(entries, fmt.Sprintf("%q=\"allow\"", a.String()))
	}
	if len(entries) == 0 {
		return "", fmt.Errorf("no machine has a tailscale address: %s", PeerFileHint)
	}
	return strings.Join(entries, ","), nil
}
