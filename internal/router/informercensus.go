// Package router — informercensus.go
//
// ADR-065 / rs-37 part B PR 5: make the informer VISIBLE and PROTECTED, and
// observation-only. It owns the informer's pidfile (A32 load-bearing
// recognition), the per-lane push status the informer publishes, and the one
// read-only doctor check over both. Nothing here starts, fixes or kills.
package router

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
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
	informerStatusFile     = "router-informer-status.json"
	informerRunFile        = "router-informer-run"
	informerStatusInitFile = "router-informer-status.initialized"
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

// ensureInformerStatusStore distinguishes first use from loss of an already
// initialized status file. The global informer lease must be held by caller.
func ensureInformerStatusStore() error {
	dir, err := informerSirsiDir()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	unlock, err := acquireInformerStatusLock(dir)
	if err != nil {
		return err
	}
	defer unlock()
	marker := filepath.Join(dir, informerStatusInitFile)
	status := filepath.Join(dir, informerStatusFile)
	_, err = os.Lstat(marker)
	if err == nil {
		if err := validateAndSyncInformerMarker(marker); err != nil {
			return err
		}
		if err := validateAndSyncInformerStatus(status); err != nil {
			return fmt.Errorf("initialized informer status unavailable: %w", err)
		}
		return syncInformerDirectory(dir)
	}
	if !os.IsNotExist(err) {
		return err
	}
	if _, err := os.Lstat(status); os.IsNotExist(err) {
		// The final pathname is created only after the full initial document
		// is written and synced; Link refuses to overwrite another writer.
		f, err := os.CreateTemp(dir, ".informer-status-init-*")
		if err != nil {
			return err
		}
		tmpStatus := f.Name()
		defer func() { _ = os.Remove(tmpStatus) }()
		_, writeErr := f.Write([]byte("{}"))
		if writeErr == nil {
			writeErr = f.Sync()
		}
		closeErr := f.Close()
		if writeErr != nil {
			return writeErr
		}
		if closeErr != nil {
			return closeErr
		}
		if err := os.Link(tmpStatus, status); err != nil && !os.IsExist(err) {
			return err
		}
	} else if err != nil {
		return err
	}
	if err := validateAndSyncInformerStatus(status); err != nil {
		return err
	}
	if err := syncInformerDirectory(dir); err != nil {
		return err
	}
	tmp, err := writeInformerTemp(dir, ".informer-init-marker-*", []byte("v1\n"), true)
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp) }()
	if err := os.Link(tmp, marker); err != nil {
		if !os.IsExist(err) {
			return err
		}
		if err := validateAndSyncInformerMarker(marker); err != nil {
			return err
		}
	}
	return syncInformerDirectory(dir)
}

func validateAndSyncInformerMarker(path string) error {
	f, err := openInformerStatus(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("informer status marker is not a regular file")
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return err
	}
	if string(data) != "v1\n" {
		return fmt.Errorf("invalid informer status initialization marker")
	}
	if err := f.Sync(); err != nil {
		return err
	}
	current, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !os.SameFile(info, current) {
		return fmt.Errorf("informer status marker changed during validation")
	}
	return nil
}

func validateAndSyncInformerStatus(path string) error {
	f, err := openInformerStatus(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("informer status is not a regular file")
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return err
	}
	var status map[string]LanePushStatus
	if err := json.Unmarshal(data, &status); err != nil || status == nil {
		return fmt.Errorf("informer status is malformed")
	}
	err = f.Sync()
	if err != nil {
		return err
	}
	current, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !os.SameFile(info, current) {
		return fmt.Errorf("informer status changed during validation")
	}
	return nil
}

func readInformerStatusFile(path string) ([]byte, error) {
	f, err := openInformerStatus(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("informer status is not a regular file")
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return nil, err
	}
	current, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !os.SameFile(info, current) {
		return nil, fmt.Errorf("informer status changed during read")
	}
	return data, nil
}

func writeInformerTemp(dir, pattern string, data []byte, durable bool) (string, error) {
	f, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return "", err
	}
	path := f.Name()
	n, err := f.Write(data)
	if err == nil && n != len(data) {
		err = io.ErrShortWrite
	}
	if err == nil && durable {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(path)
		return "", err
	}
	return path, nil
}

func syncInformerDirectory(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	err = d.Sync()
	closeErr := d.Close()
	if err != nil {
		return err
	}
	return closeErr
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
func newRouterOperationID() (string, error) {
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
	token, err := newRouterOperationID()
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
	OwnerRun                          string `json:"owner_run,omitempty"`
	OwnerAttempt                      string `json:"owner_attempt,omitempty"`
	OwnerPID                          int    `json:"owner_pid,omitempty"`
	OwnerStart                        string `json:"owner_start,omitempty"`
	Quarantined                       bool   `json:"quarantined,omitempty"`
	OK                                bool   `json:"ok"`
	Failures                          int    `json:"failures"` // cumulative since the status file was created
	LastErr                           string `json:"last_error,omitempty"`
	At                                string `json:"at"`
	PendingDelivery                   string `json:"pending_delivery,omitempty"`
	LastDeliveryID                    string `json:"last_delivery_id,omitempty"`
	LastDeliveryFingerprint           string `json:"last_delivery_fingerprint,omitempty"`
	LastDeliveryProjectionFingerprint string `json:"last_delivery_projection_fingerprint,omitempty"`
	LastDeliveryAt                    string `json:"last_delivery_at,omitempty"`
	LastDeliveryAttempted             bool   `json:"last_delivery_attempted,omitempty"`
	LastDeliveryOK                    bool   `json:"last_delivery_ok,omitempty"`
	LastDeliveryError                 string `json:"last_delivery_error,omitempty"`
	LastDeliveryFailureCount          int    `json:"last_delivery_failure_count,omitempty"`
}

var informerStatusMu sync.Mutex

// Test seam for an error after rename but before directory sync.
var informerAfterRenameMu sync.RWMutex
var informerAfterRenameFn = func() error { return nil }
var informerBeforeWriteFn = func() error { return nil }

func getInformerBeforeWriteFn() func() error {
	informerAfterRenameMu.RLock()
	defer informerAfterRenameMu.RUnlock()
	return informerBeforeWriteFn
}

func setInformerBeforeWriteFn(fn func() error) {
	informerAfterRenameMu.Lock()
	defer informerAfterRenameMu.Unlock()
	if fn == nil {
		fn = func() error { return nil }
	}
	informerBeforeWriteFn = fn
}

func getInformerAfterRenameFn() func() error {
	informerAfterRenameMu.RLock()
	defer informerAfterRenameMu.RUnlock()
	return informerAfterRenameFn
}

func setInformerAfterRenameFn(fn func() error) {
	informerAfterRenameMu.Lock()
	defer informerAfterRenameMu.Unlock()
	if fn == nil {
		fn = func() error { return nil }
	}
	informerAfterRenameFn = fn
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
	return updateInformerLaneStatusChecked(agentID, false, func(s *LanePushStatus) error {
		update(s)
		return nil
	})
}

func updateInformerLaneStatusChecked(agentID string, durable bool, update func(*LanePushStatus) error) error {
	dir, err := informerSirsiDir()
	if err != nil {
		return err
	}
	informerStatusMu.Lock()
	defer informerStatusMu.Unlock()
	unlock, err := acquireInformerStatusLock(dir)
	if err != nil {
		return err
	}
	defer unlock()
	st := map[string]LanePushStatus{}
	b, err := readInformerStatusFile(filepath.Join(dir, informerStatusFile))
	if os.IsNotExist(err) {
		if _, markerErr := os.Lstat(filepath.Join(dir, informerStatusInitFile)); markerErr == nil {
			return fmt.Errorf("initialized informer status is missing")
		} else if !os.IsNotExist(markerErr) {
			return markerErr
		}
	}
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
	if err := update(&lane); err != nil {
		return err
	}
	// Every replacement of the shared file must preserve recorded delivery
	// fences and outcomes durably, including updates for a different lane.
	if !durable {
		for _, existing := range st {
			if existing.PendingDelivery != "" || existing.LastDeliveryID != "" {
				durable = true
				break
			}
		}
	}
	if lane == old && !durable {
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
	if err := getInformerBeforeWriteFn()(); err != nil {
		return err
	}
	tmp, err := writeInformerTemp(dir, ".informer-status-update-*", b, durable)
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp) }()
	if err = os.Rename(tmp, filepath.Join(dir, informerStatusFile)); err != nil {
		return err
	}
	if durable {
		if err := getInformerAfterRenameFn()(); err != nil {
			return err
		}
		return syncInformerDirectory(dir)
	}
	return nil
}

// beginInformerDelivery is a write-ahead fence: a different or previously
// unresolved operation must be reconciled before another can be attempted.
func beginInformerDelivery(agentID, opID string) error {
	if opID == "" {
		return fmt.Errorf("empty delivery operation identity")
	}
	return updateInformerLaneStatusChecked(agentID, true, func(s *LanePushStatus) error {
		if s.PendingDelivery != "" && s.PendingDelivery != opID {
			return fmt.Errorf("unresolved delivery operation %s", s.PendingDelivery)
		}
		if s.LastDeliveryID == opID {
			return fmt.Errorf("delivery operation already completed")
		}
		s.PendingDelivery = opID
		return nil
	})
}

// abandonUnstartedInformerDelivery is only for the same live control flow
// that received a fence-write error before invoking admission.
func abandonUnstartedInformerDelivery(agentID, opID string) error {
	return updateInformerLaneStatusChecked(agentID, true, func(s *LanePushStatus) error {
		if opID == "" || s.LastDeliveryID == opID {
			return fmt.Errorf("cannot abandon completed or unnamed operation")
		}
		if s.PendingDelivery != "" && s.PendingDelivery != opID {
			return fmt.Errorf("another delivery operation remains unresolved")
		}
		s.PendingDelivery = ""
		return nil
	})
}

// completeInformerDelivery first durably records the exact result while the
// pending fence remains, then clears it in a second durable replacement.
func completeInformerDelivery(agentID, opID string, at time.Time, outcome error, attempted bool) error {
	fingerprint, err := stageInformerDelivery(agentID, opID, at, outcome, attempted)
	if err != nil {
		return err
	}
	return clearStagedInformerDelivery(agentID, opID, fingerprint)
}

func informerDeliveryFingerprint(at string, attempted, ok bool, message string) (string, error) {
	encoded, err := json.Marshal([]any{attempted, at, !ok, message})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:]), nil
}

func informerDeliveryProjectionFingerprint(s *LanePushStatus) (string, error) {
	encoded, err := json.Marshal([]any{s.OK, s.At, s.LastErr, s.Failures})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:]), nil
}

func verifyStagedInformerDelivery(s *LanePushStatus, opID, fingerprint string) error {
	if opID == "" || fingerprint == "" || s.LastDeliveryID != opID || s.LastDeliveryFingerprint != fingerprint {
		return fmt.Errorf("staged delivery result identity mismatch")
	}
	calculated, err := informerDeliveryFingerprint(s.LastDeliveryAt, s.LastDeliveryAttempted, s.LastDeliveryOK, s.LastDeliveryError)
	if err != nil || calculated != fingerprint {
		return fmt.Errorf("staged delivery outcome failed validation")
	}
	if s.Failures != s.LastDeliveryFailureCount {
		return fmt.Errorf("staged delivery failure count is inconsistent")
	}
	projection, err := informerDeliveryProjectionFingerprint(s)
	if err != nil || projection != s.LastDeliveryProjectionFingerprint {
		return fmt.Errorf("staged delivery projection failed validation")
	}
	if s.LastDeliveryAttempted && (s.OK != s.LastDeliveryOK || s.At != s.LastDeliveryAt || (!s.LastDeliveryOK && s.LastErr != s.LastDeliveryError)) {
		return fmt.Errorf("staged delivery projection is inconsistent")
	}
	return nil
}

func stageInformerDelivery(agentID, opID string, at time.Time, outcome error, attempted bool) (string, error) {
	message := ""
	if outcome != nil {
		message = outcome.Error()
		if len(message) > 4096 {
			message = message[:4096]
		}
	}
	fingerprint, err := informerDeliveryFingerprint(at.UTC().Format(time.RFC3339Nano), attempted, outcome == nil, message)
	if err != nil {
		return "", err
	}
	if err := updateInformerLaneStatusChecked(agentID, true, func(s *LanePushStatus) error {
		if s.LastDeliveryID == opID {
			return verifyStagedInformerDelivery(s, opID, fingerprint)
		}
		if opID == "" || s.PendingDelivery != opID {
			return fmt.Errorf("delivery operation identity mismatch")
		}
		if attempted {
			s.OK, s.At = outcome == nil, at.UTC().Format(time.RFC3339Nano)
			if outcome != nil {
				s.Failures++
				s.LastErr = message
			}
		}
		s.LastDeliveryID, s.LastDeliveryFingerprint = opID, fingerprint
		s.LastDeliveryAt, s.LastDeliveryAttempted, s.LastDeliveryOK, s.LastDeliveryError = at.UTC().Format(time.RFC3339Nano), attempted, outcome == nil, message
		s.LastDeliveryFailureCount = s.Failures
		projection, err := informerDeliveryProjectionFingerprint(s)
		if err != nil {
			return err
		}
		s.LastDeliveryProjectionFingerprint = projection
		return nil
	}); err != nil {
		return "", err
	}
	return fingerprint, nil
}

func clearStagedInformerDelivery(agentID, opID, fingerprint string) error {
	return updateInformerLaneStatusChecked(agentID, true, func(s *LanePushStatus) error {
		if err := verifyStagedInformerDelivery(s, opID, fingerprint); err != nil {
			return err
		}
		if s.PendingDelivery != "" && s.PendingDelivery != opID {
			return fmt.Errorf("another delivery operation is pending")
		}
		s.PendingDelivery = ""
		return nil
	})
}

// A staged result contains the exact recorded outcome. Re-sync it before
// clearing an interrupted finalization; an unstaged operation stays unknown.
func reconcileStagedInformerDelivery(agentID string) error {
	dir, err := informerSirsiDir()
	if err != nil {
		return err
	}
	informerStatusMu.Lock()
	data, err := readInformerStatusFile(filepath.Join(dir, informerStatusFile))
	informerStatusMu.Unlock()
	if os.IsNotExist(err) {
		if _, markerErr := os.Lstat(filepath.Join(dir, informerStatusInitFile)); markerErr == nil {
			return fmt.Errorf("initialized informer status is missing")
		} else if !os.IsNotExist(markerErr) {
			return markerErr
		}
		return nil
	}
	if err != nil {
		return err
	}
	var snapshot map[string]LanePushStatus
	if err := json.Unmarshal(data, &snapshot); err != nil || snapshot == nil {
		return fmt.Errorf("cannot inspect informer status for reconciliation")
	}
	if snapshot[agentID].PendingDelivery == "" {
		return nil
	}
	var opID, fingerprint string
	if err := updateInformerLaneStatusChecked(agentID, true, func(s *LanePushStatus) error {
		if s.PendingDelivery == "" {
			return nil
		}
		if s.PendingDelivery != s.LastDeliveryID || s.LastDeliveryFingerprint == "" {
			return fmt.Errorf("unresolved delivery operation %s", s.PendingDelivery)
		}
		if err := verifyStagedInformerDelivery(s, s.PendingDelivery, s.LastDeliveryFingerprint); err != nil {
			return err
		}
		opID, fingerprint = s.PendingDelivery, s.LastDeliveryFingerprint
		return nil
	}); err != nil {
		return err
	}
	if opID == "" {
		return nil
	}
	return clearStagedInformerDelivery(agentID, opID, fingerprint)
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
	data, readErr := readInformerStatusFile(filepath.Join(dir, informerStatusFile))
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
		if ok && s.PendingDelivery != "" {
			out = append(out, fmt.Sprintf("lane %s delivery outcome UNKNOWN: operation %s is unresolved", id, s.PendingDelivery))
		}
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
		} else if ok && s.PendingDelivery == "" && !s.OK && s.At != "" {
			out = append(out, fmt.Sprintf("lane %s UNREACHABLE via informer: last push at %s failed (%d failure(s) total): %s", id, s.At, s.Failures, s.LastErr))
		}
		if ok && s.PendingDelivery == "" && s.LastDeliveryID != "" && !s.LastDeliveryAttempted && s.LastDeliveryError != "" {
			out = append(out, fmt.Sprintf("lane %s informer admission failed before delivery: %s", id, s.LastDeliveryError))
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
