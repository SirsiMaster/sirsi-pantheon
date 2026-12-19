// Package router — informercensus.go
//
// ADR-065 / rs-37 part B PR 5: make the informer VISIBLE and PROTECTED, and
// observation-only. It owns the informer's pidfile (A32 load-bearing
// recognition), the per-lane push status the informer publishes, and the one
// read-only doctor check over both. Nothing here starts, fixes or kills.
package router

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// informerPidFile is relative to ~/.sirsi, same shape as gemma-server.pid:
	// a bare decimal pid. internal/guard.loadBearingPidFiles lists it (A32).
	informerPidFile = "router-informer.pid"
	// informerStatusFile carries the per-lane last-push outcome (NC4).
	informerStatusFile = "router-informer-status.json"
	// informerCmdSubstr is the argv the census row and the doctor's OS-truth
	// probe both recognize.
	informerCmdSubstr = "sirsi router informer"
)

var (
	informerHomeMu sync.RWMutex
	informerHomeFn = os.UserHomeDir // A16/A21: tests inject a scratch home
)

func getInformerHomeFn() func() (string, error) {
	informerHomeMu.RLock()
	defer informerHomeMu.RUnlock()
	return informerHomeFn
}

func setInformerHomeFn(fn func() (string, error)) {
	informerHomeMu.Lock()
	defer informerHomeMu.Unlock()
	informerHomeFn = fn
}

func informerSirsiDir() (string, error) {
	home, err := getInformerHomeFn()()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".sirsi"), nil
}

// writeInformerPidFile publishes this process as the live informer and returns
// the cleanup. The cleanup removes the file only if it still names this pid.
func writeInformerPidFile() (func(), error) {
	dir, err := informerSirsiDir()
	if err != nil {
		return func() {}, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return func() {}, err
	}
	path, pid := filepath.Join(dir, informerPidFile), os.Getpid()
	if err := os.WriteFile(path, []byte(strconv.Itoa(pid)), 0o644); err != nil { //nolint:gosec // same mode as gemma-server.pid
		return func() {}, err
	}
	return func() {
		if b, rerr := os.ReadFile(path); rerr == nil && strings.TrimSpace(string(b)) == strconv.Itoa(pid) {
			_ = os.Remove(path)
		}
	}, nil
}

// LanePushStatus is the informer's last delivery outcome for one lane.
type LanePushStatus struct {
	OK       bool   `json:"ok"`
	Failures int    `json:"failures"` // cumulative since the status file was created
	LastErr  string `json:"last_error,omitempty"`
	At       string `json:"at"`
	// QuarantinedSince is when the shared dispatch gate quarantined this lane
	// (RFC3339 UTC); empty when it is not. It is NOT a push outcome: OK, Failures
	// and LastErr are never touched by it, and At is empty on a record that holds
	// only a quarantine.
	QuarantinedSince string `json:"quarantined_since,omitempty"`
	// DispatchHeld is why a lane served over the router SERVICE may not start new
	// consumers (rs-37 B PR 4): the service has not attested, fresh, that the lane
	// is pinned to this machine with enforcement on. Empty when authorized, and
	// never set for a local store. Like QuarantinedSince it is not a push outcome.
	DispatchHeld string `json:"dispatch_held,omitempty"`
}

var informerStatusMu sync.Mutex

// recordInformerPush stores the lane's latest push outcome. err == nil means the
// push (spawn + delivery marker) succeeded and clears the unreachable state. A
// publish failure is swallowed: status is observability, never a dispatch gate.
func recordInformerPush(agentID string, pushErr error) {
	updateInformerStatus(agentID, func(s *LanePushStatus) bool {
		s.OK, s.At = pushErr == nil, time.Now().UTC().Format(time.RFC3339)
		if pushErr != nil {
			s.Failures++
			s.LastErr = pushErr.Error()
		}
		return true
	})
}

// setInformerQuarantine records (since != "") or clears (since == "") the lane's
// quarantine. It writes only when the stored value differs, so a steady state
// never rewrites the file.
func setInformerQuarantine(agentID, since string) {
	updateInformerStatus(agentID, func(s *LanePushStatus) bool {
		if s.QuarantinedSince == since {
			return false
		}
		s.QuarantinedSince = since
		return true
	})
}

// setInformerDispatchHeld records (why != "") or clears (why == "") the lane's
// remote-authorization hold, writing only on a change.
func setInformerDispatchHeld(agentID, why string) {
	updateInformerStatus(agentID, func(s *LanePushStatus) bool {
		if s.DispatchHeld == why {
			return false
		}
		s.DispatchHeld = why
		return true
	})
}

// updateInformerStatus applies mut to the lane's record and publishes the file
// only if mut reports a change. A record that becomes empty is removed.
func updateInformerStatus(agentID string, mut func(*LanePushStatus) bool) {
	dir, err := informerSirsiDir()
	if err != nil {
		return
	}
	informerStatusMu.Lock()
	defer informerStatusMu.Unlock()
	st := readInformerStatus(dir)
	s := st[agentID]
	if !mut(&s) {
		return
	}
	if s == (LanePushStatus{}) {
		delete(st, agentID)
	} else {
		st[agentID] = s
	}
	b, merr := json.Marshal(st)
	if merr != nil || os.MkdirAll(dir, 0o755) != nil {
		return
	}
	tmp := filepath.Join(dir, informerStatusFile+".tmp")
	if os.WriteFile(tmp, b, 0o644) == nil { //nolint:gosec // observability file
		_ = os.Rename(tmp, filepath.Join(dir, informerStatusFile))
	}
}

func readInformerStatus(dir string) map[string]LanePushStatus {
	st := map[string]LanePushStatus{}
	if b, err := os.ReadFile(filepath.Join(dir, informerStatusFile)); err == nil {
		_ = json.Unmarshal(b, &st)
	}
	return st
}

// InformerFindings is the read-only doctor check (NC3 + NC4). It is silent when
// no lane is opted in. Otherwise it reports (a) opted-in lanes with no live
// informer process (pidfile AND OS process table must agree) and (b) opted-in
// lanes whose last push failed, and (c) opted-in lanes the shared gate has
// quarantined (rs-37 part C). It never starts, fixes or kills anything.
func InformerFindings(reg *Registry) []string {
	if reg == nil {
		return nil
	}
	var lanes []string
	for id, cfg := range reg.Agents {
		if informerOptedIn(cfg) {
			lanes = append(lanes, id)
		}
	}
	if len(lanes) == 0 {
		return nil
	}
	sort.Strings(lanes)
	var out []string
	dir, derr := informerSirsiDir()
	if derr != nil {
		return []string{fmt.Sprintf("informer state UNKNOWN for opted-in lane(s) %s: cannot resolve home: %v", strings.Join(lanes, ", "), derr)}
	}

	if alive, why := informerAlive(dir); !alive {
		out = append(out, fmt.Sprintf("lane(s) %s set delivery.informer=true but no live informer process exists (%s) — nothing is delivering to them", strings.Join(lanes, ", "), why))
	}
	st := readInformerStatus(dir)
	for _, id := range lanes {
		s, ok := st[id]
		if ok && s.At != "" && !s.OK { // At == "": the record holds only a quarantine, no push
			out = append(out, fmt.Sprintf("lane %s UNREACHABLE via informer: last push at %s failed (%d failure(s) total): %s", id, s.At, s.Failures, s.LastErr))
		}
		if ok && s.QuarantinedSince != "" {
			out = append(out, fmt.Sprintf("lane %s QUARANTINED by the informer since %s: dispatching stopped after repeated no-progress consumers — it needs a human, not another spawn", id, s.QuarantinedSince))
		}
		if ok && s.DispatchHeld != "" {
			out = append(out, fmt.Sprintf("lane %s HELD by the informer: new dispatch is off until the router service attests the lane is pinned to this machine with enforcement on (%s)", id, s.DispatchHeld))
		}
	}
	return out
}

// informerAlive requires the pidfile's pid to be present in the OS process
// table with the informer's argv — a stale pidfile or a reused pid is not alive.
func informerAlive(dir string) (bool, string) {
	b, err := os.ReadFile(filepath.Join(dir, informerPidFile))
	if err != nil {
		return false, "no " + informerPidFile
	}
	pid, perr := strconv.Atoi(strings.TrimSpace(string(b)))
	if perr != nil || pid <= 0 {
		return false, informerPidFile + " is unreadable"
	}
	procs, eerr := enumerateProcsFn()
	if eerr != nil {
		return false, "process table unreadable: " + eerr.Error()
	}
	for _, p := range procs {
		if p.PID == pid && strings.Contains(p.Command, informerCmdSubstr) {
			return true, ""
		}
	}
	return false, fmt.Sprintf("pid %d in %s is not a running informer", pid, informerPidFile)
}
