// Package router — informercensus.go
//
// ADR-065 / rs-37 part B PR 5: make the informer VISIBLE and PROTECTED, and
// observation-only. It owns the informer's pidfile (A32 load-bearing
// recognition), the per-lane push status the informer publishes, and the one
// read-only doctor check over both. Nothing here starts, fixes or kills.
package router

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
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
	informerRunFile    = "router-informer-run"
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

// beginInformerRun publishes a fresh run identifier while the caller owns the lease.
func newInformerIdentity() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}

func beginInformerRun() (string, error) {
	dir, err := informerSirsiDir()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	token, err := newInformerIdentity()
	if err != nil {
		return "", err
	}
	tmp := filepath.Join(dir, informerRunFile+".tmp")
	if err := os.WriteFile(tmp, []byte(token), 0o600); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, filepath.Join(dir, informerRunFile)); err != nil {
		return "", err
	}
	return token, nil
}

// LanePushStatus is the informer's last delivery outcome for one lane.
type LanePushStatus struct {
	OwnerRun     string `json:"owner_run,omitempty"`
	OwnerAttempt string `json:"owner_attempt,omitempty"`
	OwnerPID     int    `json:"owner_pid,omitempty"`
	OwnerStart   string `json:"owner_start,omitempty"`
	Quarantined  bool   `json:"quarantined,omitempty"`
	OK           bool   `json:"ok"`
	Failures     int    `json:"failures"` // cumulative since the status file was created
	LastErr      string `json:"last_error,omitempty"`
	At           string `json:"at"`
}

var informerStatusMu sync.Mutex

// recordInformerPush stores the lane's latest push outcome. err == nil means the
// push (spawn + delivery marker) succeeded and clears the unreachable state. A
// publish failure is swallowed: status is observability, never a dispatch gate.
func recordInformerPush(agentID string, pushErr error) {
	err := updateInformerLaneStatus(agentID, func(s *LanePushStatus) {
		s.OK, s.At = pushErr == nil, time.Now().UTC().Format(time.RFC3339)
		if pushErr != nil {
			s.Failures++
			s.LastErr = pushErr.Error()
		}
	})
	if err != nil {
		log.Printf("informer %s: unable to publish delivery status: %v", agentID, err)
	}
}

// recordInformerQuarantine updates lane state without touching session liveness.
func recordInformerQuarantine(agentID string, quarantined bool) error {
	return updateInformerLaneStatus(agentID, func(lane *LanePushStatus) { lane.Quarantined = quarantined })
}

func markInformerServing(agentID, runID string) error {
	return markInformerServingAttempt(agentID, runID, runID, false)
}

func markInformerServingAttempt(agentID, runID, attemptID string, quarantined bool) error {
	if runID == "" || attemptID == "" {
		return fmt.Errorf("empty informer run or subscription identity")
	}
	start := getPIDStartFn()(os.Getpid())
	if start == "" {
		return fmt.Errorf("cannot verify informer process start")
	}
	return updateInformerLaneStatus(agentID, func(lane *LanePushStatus) {
		lane.OwnerPID, lane.OwnerStart, lane.OwnerRun, lane.OwnerAttempt, lane.Quarantined = os.Getpid(), start, runID, attemptID, quarantined
	})
}

func markInformerStopped(agentID, runID string) error {
	return updateInformerLaneStatus(agentID, func(lane *LanePushStatus) {
		if runID != "" && lane.OwnerRun == runID {
			lane.OwnerRun = ""
		}
	})
}

func updateInformerLaneStatus(agentID string, update func(*LanePushStatus)) error {
	dir, err := informerSirsiDir()
	if err != nil {
		return err
	}
	informerStatusMu.Lock()
	defer informerStatusMu.Unlock()
	st := map[string]LanePushStatus{}
	b, err := os.ReadFile(filepath.Join(dir, informerStatusFile))
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if err == nil {
		if err := json.Unmarshal(b, &st); err != nil {
			return fmt.Errorf("decode informer status: %w", err)
		}
		if st == nil {
			return fmt.Errorf("decode informer status: expected object")
		}
	}
	lane := st[agentID]
	old := lane
	update(&lane)
	if lane == old {
		return nil
	}
	st[agentID] = lane
	b, err = json.Marshal(st)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp := filepath.Join(dir, informerStatusFile+".tmp")
	if err = os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, informerStatusFile))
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
// lanes whose last push failed. It never starts, fixes or kills anything.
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

	alive, why := informerAlive(dir)
	if !alive {
		out = append(out, fmt.Sprintf("lane(s) %s set delivery.informer=true but no live informer process exists (%s) — nothing is delivering to them", strings.Join(lanes, ", "), why))
	}
	st := map[string]LanePushStatus{}
	data, readErr := os.ReadFile(filepath.Join(dir, informerStatusFile))
	if readErr == nil {
		readErr = json.Unmarshal(data, &st)
		if readErr == nil && st == nil {
			readErr = fmt.Errorf("expected status object")
		}
	}
	if readErr != nil {
		if alive || !os.IsNotExist(readErr) {
			out = append(out, fmt.Sprintf("informer lane status UNKNOWN: cannot read status: %v", readErr))
		}
		return out
	}
	pidBytes, _ := os.ReadFile(filepath.Join(dir, informerPidFile))
	pid, _ := strconv.Atoi(strings.TrimSpace(string(pidBytes)))
	runBytes, _ := os.ReadFile(filepath.Join(dir, informerRunFile))
	runID := strings.TrimSpace(string(runBytes))
	for _, id := range lanes {
		s, ok := st[id]
		current := alive && ok && pid > 0 && s.OwnerPID == pid && s.OwnerStart != "" && getPIDStartFn()(pid) == s.OwnerStart && runID != "" && s.OwnerRun == runID && s.OwnerAttempt != ""
		if current {
			active, err := informerSubscriptionActive(dir, id, s.OwnerAttempt)
			current = err == nil && active
		}
		if alive && !current {
			out = append(out, fmt.Sprintf("lane %s informer state UNKNOWN: no current subscription evidence", id))
			continue
		}
		if ok && s.Quarantined {
			if current {
				out = append(out, fmt.Sprintf("lane %s QUARANTINED via informer: repeated consumers made no progress", id))
			} else {
				out = append(out, fmt.Sprintf("lane %s last recorded QUARANTINED via informer; current state unknown", id))
			}
		} else if ok && !s.OK && s.At != "" {
			out = append(out, fmt.Sprintf("lane %s UNREACHABLE via informer: last push at %s failed (%d failure(s) total): %s", id, s.At, s.Failures, s.LastErr))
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
