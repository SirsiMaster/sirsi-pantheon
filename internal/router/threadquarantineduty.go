// Package router — threadquarantineduty.go
//
// "Keep track of the stale threads and quarantine them" (owner directive
// 2026-11-28). Hourly, on every Mac, the supervisor quarantines THIS host's own
// threads whose heartbeat has been quiet for 24h and writes a dated snapshot of
// the stale + quarantined threads to ~/.sirsi/evidence/stale-threads/. It never
// touches another host's rows and never uses --orphan-hosts (dead cloud hosts
// stay a deliberate Ra action). Quarantine is reversible and never reaps,
// closes or deletes a thread. ON by default; SIRSI_THREAD_QUARANTINE_DUTY=0 is
// the kill switch.
package router

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	// EnvThreadQuarantineDuty set to "0" turns the duty off.
	EnvThreadQuarantineDuty = "SIRSI_THREAD_QUARANTINE_DUTY"
	// DutyQuarantineStaleAfter is how quiet a heartbeat must be before the duty parks it.
	DutyQuarantineStaleAfter = 24 * time.Hour
	// StaleSnapshotKeep is how many dated snapshots are retained.
	StaleSnapshotKeep = 30

	staleSnapshotPrefix = "stale-threads-"
)

// Seam (Rule A16/A21): inert until cmd/sirsi wires the real pass, so library
// consumers and supervisor tests never write the owner's evidence directory.
var (
	threadQuarantineMu sync.RWMutex
	threadQuarantineFn = func(routerRoot, repoRoot string) error { return nil }
)

func getThreadQuarantineFn() func(string, string) error {
	threadQuarantineMu.RLock()
	defer threadQuarantineMu.RUnlock()
	return threadQuarantineFn
}

// SetThreadQuarantineFn installs the pass the thread-quarantine duty runs.
func SetThreadQuarantineFn(fn func(routerRoot, repoRoot string) error) {
	threadQuarantineMu.Lock()
	defer threadQuarantineMu.Unlock()
	if fn != nil {
		threadQuarantineFn = fn
	}
}

// StaleSnapshotRow is one stale or quarantined thread in a snapshot.
type StaleSnapshotRow struct {
	ThreadID    string            `json:"thread_id"`
	AgentID     string            `json:"agent_id"`
	Host        string            `json:"host"`
	Surface     string            `json:"surface"`
	Status      ThreadStatus      `json:"status"`
	IdleSeconds float64           `json:"idle_seconds"`
	Quarantine  *ThreadQuarantine `json:"quarantine,omitempty"`
}

// StaleSnapshot is the dated evidence file.
type StaleSnapshot struct {
	GeneratedAt time.Time          `json:"generated_at"`
	Host        string             `json:"host"`
	StaleAfter  string             `json:"stale_after"`
	Quarantined []StaleSnapshotRow `json:"quarantined"`
	Stale       []StaleSnapshotRow `json:"stale"`
}

// ThreadQuarantineDuty is the injectable form (clock + evidence dir).
type ThreadQuarantineDuty struct {
	Now         func() time.Time
	EvidenceDir string
	Log         func(format string, args ...any)
}

// RunThreadQuarantineDuty is the supervisor entry point with production defaults.
func RunThreadQuarantineDuty(routerRoot, _ string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	return ThreadQuarantineDuty{EvidenceDir: filepath.Join(home, ".sirsi", "evidence", "stale-threads")}.Run(routerRoot)
}

// Run quarantines this host's stale threads, writes the snapshot, prunes old ones.
func (d ThreadQuarantineDuty) Run(routerRoot string) error {
	if strings.TrimSpace(os.Getenv(EnvThreadQuarantineDuty)) == "0" {
		return nil
	}
	now := time.Now
	if d.Now != nil {
		now = d.Now
	}
	logf := func(f string, a ...any) { fmt.Fprintf(os.Stderr, f+"\n", a...) }
	if d.Log != nil {
		logf = d.Log
	}
	changes, err := QuarantineThreads(routerRoot, "", DutyQuarantineStaleAfter, "thread-quarantine-duty", "supervisor duty: heartbeat quiet for 24h", false)
	if err != nil {
		return fmt.Errorf("thread-quarantine: %w", err)
	}
	parked := 0
	for _, c := range changes {
		if c.Action == QuarantineActionQuarantined {
			parked++
		}
	}
	// The snapshot only reports quarantined/stale rows and skips terminal ones, so the live read is enough.
	reg, err := LoadLiveThreadRegistry(routerRoot)
	if err != nil {
		return fmt.Errorf("thread-quarantine: reload: %w", err)
	}
	at := now().UTC()
	snap := buildStaleSnapshot(reg, at)
	file, err := writeStaleSnapshot(d.EvidenceDir, snap)
	if err != nil {
		return fmt.Errorf("thread-quarantine: snapshot: %w", err)
	}
	logf("thread-quarantine: parked %d this pass, %d quarantined and %d stale in total, snapshot %s", parked, len(snap.Quarantined), len(snap.Stale), file)
	return nil
}

func buildStaleSnapshot(reg *ThreadRegistry, at time.Time) StaleSnapshot {
	host, _ := os.Hostname()
	snap := StaleSnapshot{GeneratedAt: at, Host: host, StaleAfter: DutyQuarantineStaleAfter.String(), Quarantined: []StaleSnapshotRow{}, Stale: []StaleSnapshotRow{}}
	sorted := reg.SortedThreads()
	newest := NewestActiveByAgent(sorted)
	for _, t := range sorted {
		row := StaleSnapshotRow{ThreadID: t.ThreadID, AgentID: t.AgentID, Host: t.Host, Surface: t.Surface, Status: t.Status,
			IdleSeconds: at.Sub(t.LastSeenAt).Seconds(), Quarantine: t.Quarantine}
		switch {
		case t.Status == ThreadStatusQuarantined:
			snap.Quarantined = append(snap.Quarantined, row)
		case t.Status.IsTerminal() || t.Status == ThreadStatusSuspended:
		case EffectiveStaleForNewest(t, at, DefaultThreadStaleAfter, newest[t.AgentID] == t.ThreadID):
			snap.Stale = append(snap.Stale, row)
		}
	}
	return snap
}

// writeStaleSnapshot writes the dated file and keeps only the newest StaleSnapshotKeep.
func writeStaleSnapshot(dir string, snap StaleSnapshot) (string, error) {
	if dir == "" {
		return "", fmt.Errorf("no evidence directory")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	b, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, staleSnapshotPrefix+snap.GeneratedAt.UTC().Format("20060102T150405Z")+".json")
	if err := os.WriteFile(path, append(b, '\n'), 0o644); err != nil {
		return "", err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return path, err
	}
	var names []string
	for _, e := range entries {
		if n := e.Name(); strings.HasPrefix(n, staleSnapshotPrefix) && strings.HasSuffix(n, ".json") {
			names = append(names, n)
		}
	}
	sort.Strings(names) // UTC timestamp in the name: lexical order is age order
	for len(names) > StaleSnapshotKeep {
		if err := os.Remove(filepath.Join(dir, names[0])); err != nil {
			return path, err
		}
		names = names[1:]
	}
	return path, nil
}
