package router

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"strings"
)

// Which Mac is which. The registry (machines.json) names a Mac "M1", "M5", "M5-Studio" and records its
// hw.model; a thread row carries a self-asserted host string and the stable machine id of the Mac that wrote
// it. The M5's hostname is literally "Mac", so names alone cannot identify it. A Mac is recognized only when
// the evidence is unambiguous; anything else is "unknown", never a guess.
//
// A machine id is the Mac's hardware UUID. It is fingerprinted because this repository is public: only the
// fingerprint is ever stored or printed, and ids are fingerprinted at compare time.

// machineFingerprint is the hex SHA-256 of "sirsi-peer-v1:" plus the upper-cased id. An empty id has no
// fingerprint and so never matches anything.
func machineFingerprint(id string) string {
	id = strings.TrimSpace(id)
	if id == "" {
		return ""
	}
	sum := sha256.Sum256([]byte("sirsi-peer-v1:" + strings.ToUpper(id)))
	return hex.EncodeToString(sum[:])
}

// builtinMachineIDs backs the registry when it carries no machine_id_sha256 yet (or cannot be read at all,
// e.g. Horus running from an app bundle without a checkout). These are fingerprints of the three admitted
// Macs' machine ids, never the ids. A registry value always wins.
var builtinMachineIDs = []Machine{
	{ID: "M1", Model: "MacBookPro18,1", MachineIDSHA256: "419a808f106888642f1ac713384d6f8bf220901fd6041f2098c3dc122f54b22c"},
	{ID: "M5", Model: "Mac17,6", MachineIDSHA256: "b21566a78e5d7acffbadf4d05300d40c207babe1441067a840a20c15be342bb8"},
	{ID: "M5-Studio", Model: "Mac17,14", MachineIDSHA256: "adc2842c783a8257acef19fb8d2099475504f1ce773754c4017203b1d9e1feda"},
}

// registryWithFallback merges the built-in ids into the loaded registry and, when the registry could not be
// loaded at all, uses the built-in table. The note says which happened.
func registryWithFallback(ms []Machine, loadErr error) ([]Machine, string) {
	if loadErr != nil || len(ms) == 0 {
		out := make([]Machine, len(builtinMachineIDs))
		copy(out, builtinMachineIDs)
		return out, "registry unavailable, using the built-in table"
	}
	out := make([]Machine, len(ms))
	copy(out, ms)
	for i := range out {
		if out[i].MachineIDSHA256 != "" {
			continue
		}
		for _, b := range builtinMachineIDs {
			if b.ID == out[i].ID {
				out[i].MachineIDSHA256 = b.MachineIDSHA256
			}
		}
	}
	return out, ""
}

// hwModelFn reads this Mac's model identifier; replaced in tests.
var hwModelFn = func() string {
	out, err := exec.Command("/usr/sbin/sysctl", "-n", "hw.model").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// hostnameFn reads this Mac's hostname; replaced in tests.
var hostnameFn = os.Hostname

// machineForHost maps a thread's host string to a registered machine id ("m1.local" -> "M1").
func machineForHost(host string, machines []Machine) string {
	h, _, _ := strings.Cut(strings.TrimSpace(host), ".")
	if h == "" {
		return ""
	}
	for _, m := range machines {
		if strings.EqualFold(h, m.ID) {
			return m.ID
		}
	}
	return ""
}

func machineByID(ms []Machine, id string) *Machine {
	for i := range ms {
		if ms[i].ID == id {
			return &ms[i]
		}
	}
	return nil
}

// recognizeSelf says which registered Mac this one is: by its own machine id when the registry knows it,
// else by a hw.model that exactly one registered Mac has. A hostname that names a DIFFERENT registered Mac, or
// two methods that disagree, make it unknown.
func recognizeSelf(ms []Machine, hwModel, ownMachineID, hostname string) (string, string) {
	byID := ""
	if fp := machineFingerprint(ownMachineID); fp != "" {
		for _, m := range ms {
			if m.MachineIDSHA256 == fp {
				byID = m.ID
			}
		}
	}
	byModel, n := "", 0
	if hwModel != "" {
		for _, m := range ms {
			if !m.Retired && m.Model == hwModel {
				byModel = m.ID
				n++
			}
		}
	}
	if n > 1 {
		byModel = ""
	}
	id, how := byID, "machine id"
	if id == "" {
		id, how = byModel, "hw.model "+hwModel
	}
	switch {
	case id == "":
		return "", "unknown: no unique match for hw.model " + hwModel + " and machine id not in the registry"
	case byID != "" && byModel != "" && byID != byModel:
		return "", "unknown: machine id says " + byID + " but hw.model says " + byModel
	}
	if byName := machineForHost(hostname, ms); byName != "" && byName != id {
		return "", "unknown: hostname " + hostname + " names " + byName + " but " + how + " says " + id
	}
	if m := machineByID(ms, id); m == nil || m.Retired {
		return "", "unknown: " + id + " is retired or not registered"
	}
	return id, how
}

// recognizeRow says which registered Mac wrote a supervisor row: by machine id, else by its own machine id
// matching ours (a row we wrote), else by host name — and a name is refused when the registry knows a
// different machine id for that Mac.
func recognizeRow(ms []Machine, host, rowMachineID, selfID, ownMachineID string) (string, string) {
	byID := ""
	rowFP := machineFingerprint(rowMachineID)
	if rowFP != "" {
		for _, m := range ms {
			if m.MachineIDSHA256 == rowFP {
				byID = m.ID
			}
		}
		if byID == "" && selfID != "" && rowFP == machineFingerprint(ownMachineID) {
			byID = selfID
		}
	}
	byName := machineForHost(host, ms)
	if byName != "" && byID == "" && rowFP != "" {
		if m := machineByID(ms, byName); m != nil && m.MachineIDSHA256 != "" && m.MachineIDSHA256 != rowFP {
			return "", "host name " + host + " matches " + byName + " but its machine id differs"
		}
	}
	switch {
	case byID != "" && byName != "" && byID != byName:
		return "", "machine id says " + byID + " but host name " + host + " says " + byName
	case byID != "":
		return byID, "machine id matches"
	case byName != "":
		return byName, "host name"
	}
	return "", "no match (host " + host + ")"
}
