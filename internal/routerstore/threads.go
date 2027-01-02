package routerstore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// ThreadRecord is the store-owned envelope for a CTR thread payload.
type ThreadRecord struct {
	// CreateOnly narrows this one CAS to INSERT ... ON CONFLICT DO NOTHING.
	// It is transient intent, never a persisted grant or payload field.
	CreateOnly bool `json:",omitempty"`
	// UpdateOnlyAgent requires an existing row owned by this exact agent.
	UpdateOnlyAgent string          `json:",omitempty"`
	Expected        *ThreadSnapshot `json:",omitempty"`
	// RetireWithReceipt selects a fail-closed, versioned retirement protocol.
	RetireWithReceipt bool `json:",omitempty"`
	// AcknowledgeReceipt selects the narrow terminal-row receipt ack protocol.
	AcknowledgeReceipt bool `json:",omitempty"`
	// ResumeSuspended selects the snapshot-fenced suspended-to-active protocol.
	ResumeSuspended bool `json:",omitempty"`
	ThreadID        string
	Agent           string
	Status          string
	LastSeenAt      string
	Payload         []byte
	Host            string // the machine the thread runs on (Rule of Ra binding); "" for legacy rows
}

// ThreadRetirementReceipt remains in the terminal row until an authorized
// recovery process has retained its continuation. Before is the exact row
// payload observed by the retiring writer, including unknown fields.
type ThreadRetirementReceipt struct {
	// Source is a declared origin, not a server attestation. Legacy-file
	// observations have no store transaction or cross-process CAS guarantee.
	Source       string                       `json:"source,omitempty"`
	ID           string                       `json:"id"`
	Before       []byte                       `json:"before"`
	Observed     *ThreadSnapshot              `json:"observed,omitempty"`
	Repo         string                       `json:"repo,omitempty"`
	Data         map[string]string            `json:"data"`
	Acknowledged *ThreadReceiptAcknowledgment `json:"acknowledged,omitempty"`
}

type ThreadReceiptAcknowledgment struct {
	ReceiptID          string `json:"receipt_id"`
	PriorPayloadSHA256 []byte `json:"prior_payload_sha256"`
}

func equalThreadSnapshot(a, b *ThreadSnapshot) bool {
	return a != nil && b != nil && a.Status == b.Status && a.LastSeenAt == b.LastSeenAt && a.Host == b.Host && bytes.Equal(a.PayloadSHA256, b.PayloadSHA256)
}

// ThreadSnapshot holds observed row metadata and a fixed-size payload digest.
// The digest compares concurrent state; it is not an authorization credential.
type ThreadSnapshot struct {
	Status        string
	LastSeenAt    string
	PayloadSHA256 []byte
	Host          string
}

// SnapshotThread creates a compact, non-authoritative concurrency comparison.
func SnapshotThread(r ThreadRecord) *ThreadSnapshot {
	digest := sha256.Sum256(r.Payload)
	return &ThreadSnapshot{Status: r.Status, LastSeenAt: r.LastSeenAt, PayloadSHA256: digest[:], Host: r.Host}
}

// Keep existing RPC authority checks. Restrictive variants use versioned
// arguments so old servers fail closed; legacy object-shaped calls are unchanged.
func decodeThreadCASArgument(raw []byte, record *ThreadRecord) error {
	*record = ThreadRecord{}
	if bytes.HasPrefix(bytes.TrimSpace(raw), []byte("[")) {
		var parts []json.RawMessage
		if err := json.Unmarshal(raw, &parts); err != nil {
			return err
		}
		if len(parts) != 2 {
			return fmt.Errorf("%w: invalid restricted thread argument", ErrInvalidInput)
		}
		var version string
		if err := json.Unmarshal(parts[0], &version); err != nil || (version != "thread-insert-only.v1" && version != "thread-owned-update.v3" && version != "thread-owned-update.v4" && version != "thread-retirement-receipt.v1" && version != "thread-retirement-ack.v1" && version != "thread-resume-snapshot.v1") {
			return fmt.Errorf("%w: unsupported restricted thread version", ErrInvalidInput)
		}
		if version == "thread-owned-update.v4" || version == "thread-retirement-receipt.v1" || version == "thread-retirement-ack.v1" || version == "thread-resume-snapshot.v1" {
			var wire ownedThreadWireV4
			decoder := json.NewDecoder(bytes.NewReader(parts[1]))
			decoder.DisallowUnknownFields()
			if err := decoder.Decode(&wire); err != nil {
				return err
			}
			if wire.Agent == "" || wire.Expected == nil || wire.Payload85 == nil || len(wire.Expected.PayloadSHA256) != sha256.Size {
				return fmt.Errorf("%w: invalid compact thread restriction", ErrInvalidInput)
			}
			payload, err := decodeCompactPayload(*wire.Payload85)
			if err != nil {
				return err
			}
			*record = ThreadRecord{ThreadID: wire.ThreadID, Agent: wire.Agent, Status: wire.Status, LastSeenAt: wire.LastSeenAt, Host: wire.Host, Payload: payload, UpdateOnlyAgent: wire.Agent, Expected: wire.Expected, RetireWithReceipt: version == "thread-retirement-receipt.v1", AcknowledgeReceipt: version == "thread-retirement-ack.v1", ResumeSuspended: version == "thread-resume-snapshot.v1"}
			return nil
		}
		if err := json.Unmarshal(parts[1], record); err != nil {
			return err
		}
		if record.RetireWithReceipt || record.AcknowledgeReceipt || record.ResumeSuspended || version == "thread-insert-only.v1" && (!record.CreateOnly || record.UpdateOnlyAgent != "" || record.Expected != nil) || version == "thread-owned-update.v3" && (record.CreateOnly || record.UpdateOnlyAgent == "" || record.UpdateOnlyAgent != record.Agent || record.Expected == nil || len(record.Expected.PayloadSHA256) != sha256.Size) {
			return fmt.Errorf("%w: invalid thread restriction", ErrInvalidInput)
		}
		return nil
	}
	if err := json.Unmarshal(raw, record); err != nil {
		return err
	}
	if record.CreateOnly || record.UpdateOnlyAgent != "" || record.Expected != nil || record.RetireWithReceipt || record.AcknowledgeReceipt || record.ResumeSuspended {
		return fmt.Errorf("%w: restricted thread write requires versioned argument", ErrInvalidInput)
	}
	return nil
}

// ThreadBinding is what the Rule of Ra gate needs about a thread.
type ThreadBinding struct {
	ThreadID   string `json:"thread_id"`
	Agent      string `json:"agent"`
	Host       string `json:"host"`
	Status     string `json:"status"`
	LastSeenAt string `json:"last_seen_at"`
}

// ErrThreadUnknown: no registered thread with that id.
var ErrThreadUnknown = errors.New("routerstore: thread not registered")

// ErrLegacyThreadWriter signals an explicit operator cutover; update the writer.
var ErrLegacyThreadWriter = errors.New("routerstore: legacy thread write disabled; upgrade the writer or finish import before cutover")

// threadStatusPruned is the reserved store-internal retirement fence. Pruning
// retains this key; ordinary writers cannot create, revive or collect it.
const threadStatusPruned = "pruned"

func rejectPrunedThreadInput(records ...ThreadRecord) error {
	for _, record := range records {
		if record.Status == threadStatusPruned {
			return fmt.Errorf("routerstore: thread %q uses reserved pruned status", record.ThreadID)
		}
	}
	return nil
}

func rejectUnversionedRetirement(records ...ThreadRecord) error {
	for _, record := range records {
		var object map[string]json.RawMessage
		if json.Unmarshal(record.Payload, &object) == nil {
			for key := range object {
				if strings.EqualFold(key, "retirement_receipt") && !record.RetireWithReceipt && !record.AcknowledgeReceipt {
					return fmt.Errorf("%w: retirement receipt requires the versioned operation", ErrInvalidInput)
				}
			}
		}
	}
	return nil
}

func rejectRetirementInOtherMethods(records ...ThreadRecord) error {
	for _, r := range records {
		if r.RetireWithReceipt || r.AcknowledgeReceipt || r.ResumeSuspended {
			return fmt.Errorf("%w: restricted thread write requires UpsertThreadCAS", ErrInvalidInput)
		}
	}
	return rejectUnversionedRetirement(records...)
}

// ThreadBinding returns the gate view of one thread; ErrThreadUnknown when
// there is no such row. It deliberately keeps reserved fences visible to the
// authorization check with their original identity and non-live status.
func (s *SQLiteStore) ThreadBinding(threadID string) (ThreadBinding, error) {
	var b ThreadBinding
	err := s.db.QueryRow(`SELECT thread_id,agent,host,status,last_seen_at FROM threads WHERE thread_id=?`, threadID).
		Scan(&b.ThreadID, &b.Agent, &b.Host, &b.Status, &b.LastSeenAt)
	if errors.Is(err, sql.ErrNoRows) {
		return ThreadBinding{}, ErrThreadUnknown
	}
	if err != nil {
		return ThreadBinding{}, fmt.Errorf("routerstore: ThreadBinding: %w", err)
	}
	return b, nil
}

// ImportThreadsIfEmpty atomically seeds the store at cutover. A non-empty
// table is already authoritative and is never blended with a stale JSON file.
func (s *SQLiteStore) ImportThreadsIfEmpty(records []ThreadRecord) error {
	if err := rejectPrunedThreadInput(records...); err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("routerstore: begin thread import: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	// Count raw rows so an all-fenced store is not mistaken for first use.
	var count int
	if err := tx.QueryRow(`SELECT count(*) FROM threads`).Scan(&count); err != nil {
		return fmt.Errorf("routerstore: count threads: %w", err)
	}
	if count > 0 {
		return tx.Commit()
	}
	for _, r := range records {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO threads(thread_id,agent,status,last_seen_at,payload,host) VALUES(?,?,?,?,?,?)`, r.ThreadID, r.Agent, r.Status, r.LastSeenAt, r.Payload, r.Host); err != nil {
			return fmt.Errorf("routerstore: import thread %q: %w", r.ThreadID, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("routerstore: commit thread import: %w", err)
	}
	return nil
}

// UpsertThreads applies row-scoped lifecycle mutations. It never deletes rows
// absent from the caller's snapshot, so two processes registering distinct
// threads cannot erase one another. Terminal and suspended states win over a
// stale active/idle/blocked heartbeat, preventing late liveness from reviving
// an explicitly closed, reaped, or parked session.
func (s *SQLiteStore) UpsertThreads(records []ThreadRecord) error {
	if err := rejectPrunedThreadInput(records...); err != nil {
		return err
	}
	if err := rejectRetirementInOtherMethods(records...); err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("routerstore: begin thread upsert: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, r := range records {
		if _, err := tx.Exec(`
INSERT INTO threads(thread_id,agent,status,last_seen_at,payload,host) VALUES(?,?,?,?,?,?)
ON CONFLICT(thread_id) DO UPDATE SET
 agent=excluded.agent,status=excluded.status,last_seen_at=excluded.last_seen_at,payload=excluded.payload,
 host=CASE WHEN excluded.host='' THEN threads.host ELSE excluded.host END
WHERE threads.status NOT IN ('closed','reaped','suspended','pruned')
  AND (threads.host='' OR excluded.host='' OR threads.host=excluded.host)
  AND (excluded.last_seen_at > threads.last_seen_at
       OR excluded.last_seen_at = threads.last_seen_at
          AND (excluded.status IN ('closed','reaped','suspended','quarantined') OR threads.status = 'quarantined'
               OR excluded.status = threads.status AND excluded.payload > threads.payload))`, r.ThreadID, r.Agent, r.Status, r.LastSeenAt, r.Payload, r.Host); err != nil {
			return fmt.Errorf("routerstore: upsert thread %q: %w", r.ThreadID, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("routerstore: commit thread upsert: %w", err)
	}
	return nil
}

// UpsertThreadCAS applies one explicitly mutated lifecycle row and reports
// whether its fence accepted the write. Snapshot reconciliation uses
// UpsertThreads, where an unrelated stale row is an expected no-op; lifecycle
// verbs use this method so losing their own target fence fails loudly.
func (s *SQLiteStore) UpsertThreadCAS(r ThreadRecord) (bool, error) {
	if err := rejectPrunedThreadInput(r); err != nil {
		return false, err
	}
	if err := rejectUnversionedRetirement(r); err != nil {
		return false, err
	}
	if (r.RetireWithReceipt || r.AcknowledgeReceipt || r.ResumeSuspended) && (r.UpdateOnlyAgent == "" || r.Expected == nil || r.CreateOnly || (r.RetireWithReceipt && r.AcknowledgeReceipt) || (r.ResumeSuspended && (r.RetireWithReceipt || r.AcknowledgeReceipt))) {
		return false, fmt.Errorf("%w: retirement requires an observed row", ErrInvalidInput)
	}
	if r.UpdateOnlyAgent != "" || r.Expected != nil {
		return s.updateOwnedThreadCAS(r)
	}
	if r.CreateOnly {
		result, err := s.db.Exec(`INSERT INTO threads(thread_id,agent,status,last_seen_at,payload,host) VALUES(?,?,?,?,?,?) ON CONFLICT(thread_id) DO NOTHING`, r.ThreadID, r.Agent, r.Status, r.LastSeenAt, r.Payload, r.Host)
		if err != nil {
			return false, fmt.Errorf("routerstore: insert-only thread: %w", err)
		}
		n, err := result.RowsAffected()
		return n == 1, err
	}
	result, err := s.db.Exec(`
INSERT INTO threads(thread_id,agent,status,last_seen_at,payload,host) VALUES(?,?,?,?,?,?)
ON CONFLICT(thread_id) DO UPDATE SET
 agent=excluded.agent,status=excluded.status,last_seen_at=excluded.last_seen_at,payload=excluded.payload,
 host=CASE WHEN excluded.host='' THEN threads.host ELSE excluded.host END
WHERE threads.status NOT IN ('closed','reaped','suspended','pruned')
  AND (threads.host='' OR excluded.host='' OR threads.host=excluded.host)
  AND (excluded.last_seen_at > threads.last_seen_at
       OR excluded.last_seen_at = threads.last_seen_at
          AND (excluded.status IN ('closed','reaped','suspended','quarantined') OR threads.status = 'quarantined'
               OR excluded.status = threads.status AND excluded.payload > threads.payload))`,
		r.ThreadID, r.Agent, r.Status, r.LastSeenAt, r.Payload, r.Host)
	if err != nil {
		return false, fmt.Errorf("routerstore: upsert thread %q: %w", r.ThreadID, err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("routerstore: count upsert thread %q: %w", r.ThreadID, err)
	}
	return affected == 1, nil
}

func validateRetirementReceipt(r ThreadRecord, before []byte) error {
	var payload struct {
		Receipt *ThreadRetirementReceipt `json:"retirement_receipt"`
	}
	var raw struct {
		Receipt map[string]json.RawMessage `json:"retirement_receipt"`
	}
	if err := json.Unmarshal(r.Payload, &payload); err != nil || !bytes.Contains(r.Payload, []byte(`"retirement_receipt":`)) || payload.Receipt == nil || payload.Receipt.Acknowledged != nil || r.Status != "closed" || payload.Receipt.ID == "" || payload.Receipt.Data["thread_id"] != r.ThreadID || !bytes.Equal(payload.Receipt.Before, before) || !equalThreadSnapshot(payload.Receipt.Observed, r.Expected) {
		return fmt.Errorf("%w: retirement receipt does not bind the observed row", ErrInvalidInput)
	}
	if json.Unmarshal(r.Payload, &raw) != nil {
		return fmt.Errorf("%w: invalid retirement receipt", ErrInvalidInput)
	}
	for key := range raw.Receipt {
		if strings.EqualFold(key, "acknowledged") {
			return fmt.Errorf("%w: retirement cannot already be acknowledged", ErrInvalidInput)
		}
	}
	return nil
}

// A suspended sibling may retire only beside a structurally matching live
// successor. The caller still supplies OS liveness; the service checks the
// successor's current row under the same transaction, not a stale preflight.
func (s *SQLiteStore) validateSuspendedSuccessor(tx *txHandle, r ThreadRecord, before []byte) error {
	var desired struct {
		Receipt *ThreadRetirementReceipt `json:"retirement_receipt"`
	}
	var prior struct {
		Agent   string `json:"agent_id"`
		Surface string `json:"surface"`
		Machine string `json:"machine_id"`
	}
	if json.Unmarshal(r.Payload, &desired) != nil || desired.Receipt == nil || json.Unmarshal(before, &prior) != nil || prior.Agent != r.Agent || prior.Machine == "" {
		return fmt.Errorf("%w: suspended retirement lacks a valid prior identity", ErrInvalidInput)
	}
	id := desired.Receipt.Data["superseded_by"]
	if id == "" || id == r.ThreadID {
		return fmt.Errorf("%w: suspended retirement needs a different successor", ErrInvalidInput)
	}
	lock := ""
	if s.dialect().name == "postgres" {
		lock = " FOR SHARE"
	}
	var agent, status, host string
	var payload []byte
	if err := tx.QueryRow(`SELECT agent,status,host,payload FROM threads WHERE thread_id=?`+lock, id).Scan(&agent, &status, &host, &payload); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: successor not found", ErrInvalidInput)
		}
		return fmt.Errorf("routerstore: read retirement successor: %w", err)
	}
	var successor struct {
		ID      string `json:"thread_id"`
		Agent   string `json:"agent_id"`
		Status  string `json:"status"`
		Surface string `json:"surface"`
		Machine string `json:"machine_id"`
		PID     int    `json:"pid"`
	}
	if json.Unmarshal(payload, &successor) != nil || successor.ID != id || agent != r.Agent || successor.Agent != agent || successor.Status != status || host != r.Host || successor.Surface != prior.Surface || successor.Machine != prior.Machine || successor.PID < 2 || (status != "active" && status != "idle" && status != "blocked" && status != "stale-heartbeat") {
		return fmt.Errorf("%w: successor identity or state does not match", ErrInvalidInput)
	}
	return nil
}

// validateReceiptAcknowledgment allows exactly one addition: the acknowledgment
// for the already-retained receipt, bound to the observed closed-row payload.
func validateReceiptAcknowledgment(r ThreadRecord, before []byte) error {
	var a, b map[string]json.RawMessage
	if r.Status != "closed" || r.Expected == nil || r.Expected.Status != "closed" || r.LastSeenAt != r.Expected.LastSeenAt || r.Host != r.Expected.Host || !bytes.Contains(r.Payload, []byte(`"retirement_receipt":`)) || json.Unmarshal(before, &a) != nil || json.Unmarshal(r.Payload, &b) != nil || a == nil || b == nil {
		return fmt.Errorf("%w: invalid receipt acknowledgment envelope", ErrInvalidInput)
	}
	var oldReceipt, newReceipt map[string]json.RawMessage
	if json.Unmarshal(a["retirement_receipt"], &oldReceipt) != nil || json.Unmarshal(b["retirement_receipt"], &newReceipt) != nil || oldReceipt == nil || newReceipt == nil || oldReceipt["acknowledged"] != nil {
		return fmt.Errorf("%w: invalid receipt acknowledgment state", ErrInvalidInput)
	}
	var id string
	var ack ThreadReceiptAcknowledgment
	var retained ThreadRetirementReceipt
	if json.Unmarshal(a["retirement_receipt"], &retained) != nil || retained.Data["thread_id"] != r.ThreadID || retained.Observed == nil {
		return fmt.Errorf("%w: invalid retained retirement receipt", ErrInvalidInput)
	}
	prior := sha256.Sum256(retained.Before)
	decoder := json.NewDecoder(bytes.NewReader(newReceipt["acknowledged"]))
	decoder.DisallowUnknownFields()
	if !bytes.Equal(prior[:], retained.Observed.PayloadSHA256) || json.Unmarshal(oldReceipt["id"], &id) != nil || id == "" || decoder.Decode(&ack) != nil || ack.ReceiptID != id || !bytes.Equal(ack.PriorPayloadSHA256, r.Expected.PayloadSHA256) {
		return fmt.Errorf("%w: receipt acknowledgment does not match", ErrInvalidInput)
	}
	delete(newReceipt, "acknowledged")
	oldValue, _ := json.Marshal(oldReceipt)
	newValue, _ := json.Marshal(newReceipt)
	delete(a, "retirement_receipt")
	delete(b, "retirement_receipt")
	oldEnvelope, _ := json.Marshal(a)
	newEnvelope, _ := json.Marshal(b)
	if !bytes.Equal(oldValue, newValue) || !bytes.Equal(oldEnvelope, newEnvelope) {
		return fmt.Errorf("%w: receipt acknowledgment changes other data", ErrInvalidInput)
	}
	return nil
}

// updateOwnedThreadCAS compares the observed row metadata and payload digest;
// it cannot insert or change the canonical owner. The existing host and lifecycle
// fences still apply. The statement is shared by local and scoped RPC writes.
func (s *SQLiteStore) updateOwnedThreadCAS(r ThreadRecord) (bool, error) {
	if r.CreateOnly || r.UpdateOnlyAgent == "" || r.UpdateOnlyAgent != r.Agent || r.Expected == nil || len(r.Expected.PayloadSHA256) != sha256.Size {
		return false, fmt.Errorf("%w: invalid owned thread update", ErrInvalidInput)
	}
	tx, err := s.beginImmediate()
	if err != nil {
		return false, fmt.Errorf("routerstore: begin owned thread update: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	lock := ""
	if s.dialect().name == "sqlite" {
		// Reserve SQLite's writer before reading; this statement changes no rows.
		if _, err := tx.Exec(`UPDATE threads SET thread_id=thread_id WHERE 0`); err != nil {
			return false, fmt.Errorf("routerstore: reserve thread writer: %w", err)
		}
	} else {
		lock = " FOR UPDATE"
	}
	var agent, status, seen, host string
	var payload []byte
	err = tx.QueryRow(`SELECT agent,status,last_seen_at,payload,host FROM threads WHERE thread_id=?`+lock, r.ThreadID).Scan(&agent, &status, &seen, &payload, &host)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("routerstore: read owned thread %q: %w", r.ThreadID, err)
	}
	if r.AcknowledgeReceipt && r.Status == "closed" && agent == r.Agent && status == "closed" && host == r.Host && seen == r.LastSeenAt && bytes.Equal(payload, r.Payload) {
		var stored struct {
			Receipt *ThreadRetirementReceipt `json:"retirement_receipt"`
		}
		if json.Unmarshal(payload, &stored) == nil && stored.Receipt != nil && stored.Receipt.Acknowledged != nil && stored.Receipt.Acknowledged.ReceiptID == stored.Receipt.ID && bytes.Equal(stored.Receipt.Acknowledged.PriorPayloadSHA256, r.Expected.PayloadSHA256) && r.Expected.Status == "closed" && r.Expected.LastSeenAt == seen && r.Expected.Host == host {
			return true, nil
		}
	}
	// A retry of an identical operation can confirm its committed receipt;
	// a different desired payload or operation ID never counts as success.
	if r.RetireWithReceipt && r.Status == "closed" && agent == r.Agent && status == "closed" && host == r.Host && seen == r.LastSeenAt && bytes.Equal(payload, r.Payload) && bytes.Contains(payload, []byte(`"retirement_receipt":`)) {
		var stored struct {
			Receipt *ThreadRetirementReceipt `json:"retirement_receipt"`
		}
		if json.Unmarshal(payload, &stored) == nil && stored.Receipt != nil && stored.Receipt.ID != "" && stored.Receipt.Data["thread_id"] == r.ThreadID {
			prior := sha256.Sum256(stored.Receipt.Before)
			if bytes.Equal(prior[:], r.Expected.PayloadSHA256) && equalThreadSnapshot(stored.Receipt.Observed, r.Expected) {
				return true, nil
			}
		}
	}
	digest := sha256.Sum256(payload)
	if agent != r.UpdateOnlyAgent || status != r.Expected.Status || seen != r.Expected.LastSeenAt || host != r.Expected.Host || !bytes.Equal(digest[:], r.Expected.PayloadSHA256) {
		return false, nil
	}
	if r.ResumeSuspended && (status != "suspended" || r.Status != "active" || r.Expected.Status != "suspended") {
		return false, fmt.Errorf("%w: resume requires the observed suspended row and active target", ErrInvalidInput)
	}
	if r.RetireWithReceipt {
		if err := validateRetirementReceipt(r, payload); err != nil {
			return false, err
		}
		if status == "quarantined" {
			return false, fmt.Errorf("%w: quarantined thread cannot be retired", ErrInvalidInput)
		}
		if status == "suspended" {
			if err := s.validateSuspendedSuccessor(tx, r, payload); err != nil {
				return false, err
			}
		}
	}
	if r.AcknowledgeReceipt {
		if err := validateReceiptAcknowledgment(r, payload); err != nil {
			return false, err
		}
		result, err := tx.Exec(`UPDATE threads SET payload=? WHERE thread_id=? AND agent=? AND status=? AND last_seen_at=? AND payload=? AND host=?`, r.Payload, r.ThreadID, agent, status, seen, payload, host)
		if err != nil {
			return false, fmt.Errorf("routerstore: acknowledge retirement receipt: %w", err)
		}
		n, err := result.RowsAffected()
		if err != nil || n != 1 {
			return false, err
		}
		if err := tx.Commit(); err != nil {
			return false, fmt.Errorf("routerstore: commit retirement acknowledgment: %w", err)
		}
		return true, nil
	}
	lifecycle := `status NOT IN ('closed','reaped','suspended','pruned')`
	if r.ResumeSuspended {
		lifecycle = `status='suspended'`
	}
	if r.RetireWithReceipt {
		// ADR-024 explicitly permits a superseded suspended sibling to close;
		// only the snapshot-bound receipt protocol may perform that transition.
		lifecycle = `status NOT IN ('closed','reaped','pruned')`
	}
	result, err := tx.Exec(`
UPDATE threads SET status=?,last_seen_at=?,payload=?,
 host=CASE WHEN ?='' THEN host ELSE ? END
WHERE thread_id=? AND agent=? AND status=? AND last_seen_at=? AND payload=? AND host=?
 AND `+lifecycle+`
 AND (host='' OR ?='' OR host=?)
 AND (? OR ? > last_seen_at OR ? = last_seen_at
      AND (? IN ('closed','reaped','suspended','quarantined') OR status='quarantined'
           OR ? = status AND ? > payload))`,
		r.Status, r.LastSeenAt, r.Payload, r.Host, r.Host, r.ThreadID, r.UpdateOnlyAgent,
		status, seen, payload, host, r.Host, r.Host, r.ResumeSuspended, r.LastSeenAt, r.LastSeenAt, r.Status, r.Status, r.Payload)
	if err != nil {
		return false, fmt.Errorf("routerstore: update owned thread %q: %w", r.ThreadID, err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("routerstore: count owned thread %q: %w", r.ThreadID, err)
	}
	if n != 1 {
		return false, nil
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("routerstore: commit owned thread %q: %w", r.ThreadID, err)
	}
	return true, nil
}

// ResumeThreadCAS is the sole suspended-to-active transition. Requiring the
// exact suspended row observed by the caller prevents a heartbeat that loaded
// before a concurrent suspend from implicitly resuming the thread.
func (s *SQLiteStore) ResumeThreadCAS(record ThreadRecord, suspendedAt string) error {
	if err := rejectPrunedThreadInput(record); err != nil {
		return err
	}
	if err := rejectRetirementInOtherMethods(record); err != nil {
		return err
	}
	result, err := s.db.Exec(`UPDATE threads
SET agent=?,status=?,last_seen_at=?,payload=?,host=CASE WHEN ?='' THEN host ELSE ? END
WHERE thread_id=? AND status='suspended' AND last_seen_at=? AND (host='' OR ?='' OR host=?)`,
		record.Agent, record.Status, record.LastSeenAt, record.Payload, record.Host, record.Host, record.ThreadID, suspendedAt, record.Host, record.Host)
	if err != nil {
		return fmt.Errorf("routerstore: resume thread %q: %w", record.ThreadID, err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("routerstore: count resumed thread %q: %w", record.ThreadID, err)
	}
	if affected != 1 {
		return fmt.Errorf("routerstore: resume thread %q lost suspended-state fence", record.ThreadID)
	}
	return nil
}

// Lane scope on a write (schema v25, round 2): a scoped token's write must refuse an existing row owned
// by an agent outside its scope. A separate pre-check (read the row, then call the plain write) races a
// legitimate concurrent write to that same row between the read and the write — the row can change owner
// in between, and the write proceeds against stale information (SSA PR #1079 review round 2,
// TestSSAConcurrentExistingAgentChange). So the scope check below is part of THIS statement's WHERE
// clause, evaluated atomically with the write by the database itself, exactly like the pre-existing host
// check above. A thread id with no existing row (the INSERT branch) has no owner to protect and is always
// accepted — a new registration, same as the unscoped methods.
func scopeInClause(scope []string) (string, []any) {
	ph := make([]byte, 0, len(scope)*2)
	args := make([]any, len(scope))
	for i, a := range scope {
		if i > 0 {
			ph = append(ph, ',')
		}
		ph = append(ph, '?')
		args[i] = a
	}
	return string(ph), args
}

// scopeViolation runs inside the same transaction as a scoped write that affected 0 rows, to classify
// WHY: an existing row owned outside scope (loud ErrLaneScope refusal), or one of the pre-existing benign
// no-op reasons (closed/suspended/host mismatch/stale heartbeat — silent, matching the unscoped method's
// existing contract). It is read-only and runs AFTER the atomic write attempt already completed, so it
// cannot itself be raced into approving an overwrite — the overwrite already did or didn't happen.
func scopeViolation(q interface {
	QueryRow(string, ...any) *sql.Row
}, threadID string, scope map[string]bool) error {
	var agent string
	err := q.QueryRow(`SELECT agent FROM threads WHERE thread_id=?`, threadID).Scan(&agent)
	if errors.Is(err, sql.ErrNoRows) {
		return nil // can't happen after a conflict, but not our call to diagnose further
	}
	if err != nil {
		return fmt.Errorf("%w: cannot verify scoped thread owner: %v", ErrLaneScope, err)
	}
	if !scope[agent] {
		return fmt.Errorf("%w: thread %q is owned by %q", ErrLaneScope, threadID, agent)
	}
	return nil // benign: some other existing predicate (status/host/freshness) blocked the write
}

// UpsertThreadsScoped is UpsertThreads with the scope check folded into the write's own predicate (see above).
func (s *SQLiteStore) UpsertThreadsScoped(records []ThreadRecord, scope []string) error {
	if err := rejectPrunedThreadInput(records...); err != nil {
		return err
	}
	if err := rejectRetirementInOtherMethods(records...); err != nil {
		return err
	}
	if len(scope) == 0 {
		return fmt.Errorf("%w: scoped write with an empty scope", ErrLaneScope)
	}
	scopeSet := make(map[string]bool, len(scope))
	for _, a := range scope {
		scopeSet[a] = true
	}
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("routerstore: begin scoped thread upsert: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	ph, scopeArgs := scopeInClause(scope)
	for _, r := range records {
		args := append([]any{r.ThreadID, r.Agent, r.Status, r.LastSeenAt, r.Payload, r.Host}, scopeArgs...)
		res, err := tx.Exec(`
INSERT INTO threads(thread_id,agent,status,last_seen_at,payload,host) VALUES(?,?,?,?,?,?)
ON CONFLICT(thread_id) DO UPDATE SET
 agent=excluded.agent,status=excluded.status,last_seen_at=excluded.last_seen_at,payload=excluded.payload,
 host=CASE WHEN excluded.host='' THEN threads.host ELSE excluded.host END
WHERE threads.status NOT IN ('closed','reaped','suspended','pruned')
  AND (threads.host='' OR excluded.host='' OR threads.host=excluded.host)
  AND (excluded.last_seen_at > threads.last_seen_at
       OR excluded.last_seen_at = threads.last_seen_at
          AND (excluded.status IN ('closed','reaped','suspended','quarantined') OR threads.status = 'quarantined'
               OR excluded.status = threads.status AND excluded.payload > threads.payload))
  AND threads.agent IN (`+ph+`)`, args...)
		if err != nil {
			return fmt.Errorf("routerstore: upsert thread %q: %w", r.ThreadID, err)
		}
		if affected, _ := res.RowsAffected(); affected == 0 {
			if verr := scopeViolation(tx, r.ThreadID, scopeSet); verr != nil {
				return verr
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("routerstore: commit scoped thread upsert: %w", err)
	}
	return nil
}

// UpsertThreadCASScoped is UpsertThreadCAS with the scope check folded into the write's own predicate.
func (s *SQLiteStore) UpsertThreadCASScoped(r ThreadRecord, scope []string) (bool, error) {
	if err := rejectPrunedThreadInput(r); err != nil {
		return false, err
	}
	if err := rejectUnversionedRetirement(r); err != nil {
		return false, err
	}
	if len(scope) == 0 {
		return false, fmt.Errorf("%w: scoped write with an empty scope", ErrLaneScope)
	}
	if (r.RetireWithReceipt || r.AcknowledgeReceipt || r.ResumeSuspended) && (r.UpdateOnlyAgent == "" || r.Expected == nil || r.CreateOnly || (r.RetireWithReceipt && r.AcknowledgeReceipt) || (r.ResumeSuspended && (r.RetireWithReceipt || r.AcknowledgeReceipt))) {
		return false, fmt.Errorf("%w: retirement requires an observed row", ErrInvalidInput)
	}
	scopeSet := make(map[string]bool, len(scope))
	for _, a := range scope {
		scopeSet[a] = true
	}
	if r.UpdateOnlyAgent != "" || r.Expected != nil {
		if !scopeSet[r.Agent] {
			return false, ErrLaneScope
		}
		return s.updateOwnedThreadCAS(r)
	}
	tx, err := s.db.Begin()
	if err != nil {
		return false, fmt.Errorf("routerstore: begin scoped thread upsert: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	ph, scopeArgs := scopeInClause(scope)
	args := append([]any{r.ThreadID, r.Agent, r.Status, r.LastSeenAt, r.Payload, r.Host}, scopeArgs...)
	var result sql.Result
	if r.CreateOnly {
		if !scopeSet[r.Agent] {
			return false, ErrLaneScope
		}
		result, err = tx.Exec(`INSERT INTO threads(thread_id,agent,status,last_seen_at,payload,host) VALUES(?,?,?,?,?,?) ON CONFLICT(thread_id) DO NOTHING`, r.ThreadID, r.Agent, r.Status, r.LastSeenAt, r.Payload, r.Host)
	} else {
		result, err = tx.Exec(`
INSERT INTO threads(thread_id,agent,status,last_seen_at,payload,host) VALUES(?,?,?,?,?,?)
ON CONFLICT(thread_id) DO UPDATE SET
 agent=excluded.agent,status=excluded.status,last_seen_at=excluded.last_seen_at,payload=excluded.payload,
 host=CASE WHEN excluded.host='' THEN threads.host ELSE excluded.host END
WHERE threads.status NOT IN ('closed','reaped','suspended','pruned')
  AND (threads.host='' OR excluded.host='' OR threads.host=excluded.host)
  AND (excluded.last_seen_at > threads.last_seen_at
       OR excluded.last_seen_at = threads.last_seen_at
          AND (excluded.status IN ('closed','reaped','suspended','quarantined') OR threads.status = 'quarantined'
               OR excluded.status = threads.status AND excluded.payload > threads.payload))
  AND threads.agent IN (`+ph+`)`, args...)
	}
	if err != nil {
		return false, fmt.Errorf("routerstore: upsert thread %q: %w", r.ThreadID, err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("routerstore: count upsert thread %q: %w", r.ThreadID, err)
	}
	if affected == 0 {
		if verr := scopeViolation(tx, r.ThreadID, scopeSet); verr != nil {
			return false, verr
		}
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("routerstore: commit scoped thread upsert: %w", err)
	}
	return affected == 1, nil
}

// ResumeThreadCASScoped is ResumeThreadCAS with the scope check folded into the write's own predicate.
func (s *SQLiteStore) ResumeThreadCASScoped(record ThreadRecord, suspendedAt string, scope []string) error {
	if err := rejectPrunedThreadInput(record); err != nil {
		return err
	}
	if err := rejectRetirementInOtherMethods(record); err != nil {
		return err
	}
	if len(scope) == 0 {
		return fmt.Errorf("%w: scoped write with an empty scope", ErrLaneScope)
	}
	scopeSet := make(map[string]bool, len(scope))
	for _, a := range scope {
		scopeSet[a] = true
	}
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("routerstore: begin scoped thread resume: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	ph, scopeArgs := scopeInClause(scope)
	args := append([]any{record.Agent, record.Status, record.LastSeenAt, record.Payload, record.Host, record.Host,
		record.ThreadID, suspendedAt, record.Host, record.Host}, scopeArgs...)
	result, err := tx.Exec(`UPDATE threads
SET agent=?,status=?,last_seen_at=?,payload=?,host=CASE WHEN ?='' THEN host ELSE ? END
WHERE thread_id=? AND status='suspended' AND last_seen_at=? AND (host='' OR ?='' OR host=?)
  AND agent IN (`+ph+`)`, args...)
	if err != nil {
		return fmt.Errorf("routerstore: resume thread %q: %w", record.ThreadID, err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("routerstore: count resumed thread %q: %w", record.ThreadID, err)
	}
	if affected != 1 {
		if verr := scopeViolation(tx, record.ThreadID, scopeSet); verr != nil {
			return verr
		}
		return fmt.Errorf("routerstore: resume thread %q lost suspended-state fence", record.ThreadID)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("routerstore: commit scoped thread resume: %w", err)
	}
	return nil
}

// Host ownership (the Rule of Ra, SSA 2026-09-10 r2): every mutation above
// and below carries the caller's host INSIDE its predicate — a row on another
// host is never rewritten, resumed or deleted, and two hosts adopting one
// blank legacy row cannot both win: the first commit sets host, the second
// statement's predicate fails. A blank caller host ('' — a local file store
// with no host identity; the service always stamps the session host) passes
// through unchanged.

const retireThreadSQL = `UPDATE threads SET status='pruned',payload=? WHERE thread_id=? AND status=? AND last_seen_at=? AND (host='' OR ?='' OR host=?) AND status<>'pruned'`

const retirementPayloadLimit = 4 << 20

func (s *SQLiteStore) boundedThreadPayloadExpr() string {
	// SQLite's BLOB affinity does not prevent legacy TEXT values. length(TEXT)
	// counts characters and stops at NUL, so use its byte representation.
	if s.dialect().name == "sqlite" {
		return `CASE WHEN length(CAST(payload AS BLOB))>4194304 THEN NULL ELSE payload END`
	}
	return `CASE WHEN length(payload)>4194304 THEN NULL ELSE payload END`
}

func (s *SQLiteStore) threadPayloadClassExpr() string {
	if s.dialect().name == "sqlite" {
		return `typeof(payload)`
	}
	return `''`
}

// Keep SQLite storage class and bytes: either can change after observation.
func (s *SQLiteStore) threadPayloadFence(payload []byte, class string) (string, []any) {
	if s.dialect().name == "sqlite" {
		return ` AND typeof(payload)=? AND CAST(payload AS BLOB)=?`, []any{class, payload}
	}
	return ` AND payload=?`, []any{payload}
}

// A malformed, non-object or oversized payload is conservatively retained.
// Decode the key, rather than looking for a literal JSON spelling: whitespace,
// case aliases and JSON escapes are all accepted by existing readers/imports.
func mayContainRetirementReceipt(payload []byte) bool {
	if len(payload) == 0 || len(payload) > retirementPayloadLimit || !utf8.Valid(payload) {
		return true
	}
	if !json.Valid(payload) {
		return true
	}
	decoder := json.NewDecoder(bytes.NewReader(payload))
	opening, err := decoder.Token()
	if err != nil || opening != json.Delim('{') {
		return true
	}
	for decoder.More() {
		token, err := decoder.Token()
		key, ok := token.(string)
		if err != nil || !ok || strings.EqualFold(key, "retirement_receipt") {
			return true
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return true
		}
	}
	return false
}

// DeleteThreadCAS retires only the exact ordinary row observed by the pruning
// read on the caller's host. It clears user payload while retaining the primary
// key and authority identity, so a stale INSERT cannot recreate the thread.
// A concurrent heartbeat/status transition makes retirement a safe no-op.
// The existing API name and affected-row contract remain unchanged.
func (s *SQLiteStore) DeleteThreadCAS(threadID, status, lastSeenAt, host string) (bool, error) {
	var payload []byte
	var class string
	err := s.db.QueryRow(`SELECT `+s.boundedThreadPayloadExpr()+`,`+s.threadPayloadClassExpr()+` FROM threads WHERE thread_id=?`, threadID).Scan(&payload, &class)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("routerstore: inspect thread %q before prune: %w", threadID, err)
	}
	if mayContainRetirementReceipt(payload) {
		return false, nil
	}
	fence, fenceArgs := s.threadPayloadFence(payload, class)
	args := append([]any{[]byte("{}"), threadID, status, lastSeenAt, host, host}, fenceArgs...)
	result, err := s.db.Exec(retireThreadSQL+fence, args...)
	if err != nil {
		return false, fmt.Errorf("routerstore: delete thread %q: %w", threadID, err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("routerstore: count deleted thread %q: %w", threadID, err)
	}
	return affected == 1, nil
}

// DeleteThreadCASScoped binds both lane ownership and the observed row identity
// to the retirement statement; an agent reassignment cannot race a preflight check.
func (s *SQLiteStore) DeleteThreadCASScoped(threadID, status, lastSeenAt, host string, scope []string) (bool, error) {
	if len(scope) == 0 {
		return false, ErrLaneScope
	}
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	ph, scopeArgs := scopeInClause(scope)
	var payload []byte
	var class string
	selectArgs := append([]any{threadID}, scopeArgs...)
	err = tx.QueryRow(`SELECT `+s.boundedThreadPayloadExpr()+`,`+s.threadPayloadClassExpr()+` FROM threads WHERE thread_id=? AND agent IN (`+ph+`)`, selectArgs...).Scan(&payload, &class)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("routerstore: inspect scoped thread %q before prune: %w", threadID, err)
	}
	if errors.Is(err, sql.ErrNoRows) || mayContainRetirementReceipt(payload) {
		allowed := make(map[string]bool, len(scope))
		for _, agent := range scope {
			allowed[agent] = true
		}
		if err := scopeViolation(tx, threadID, allowed); err != nil {
			return false, err
		}
		return false, nil
	}
	fence, fenceArgs := s.threadPayloadFence(payload, class)
	args := append([]any{[]byte("{}"), threadID, status, lastSeenAt, host, host}, fenceArgs...)
	args = append(args, scopeArgs...)
	result, err := tx.Exec(retireThreadSQL+fence+` AND agent IN (`+ph+`)`, args...)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	if n == 0 {
		allowed := make(map[string]bool, len(scope))
		for _, agent := range scope {
			allowed[agent] = true
		}
		if err := scopeViolation(tx, threadID, allowed); err != nil {
			return false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return n == 1, nil
}

// GetThreadRecord returns one thread's full durable record (including its
// payload), or ErrThreadUnknown. This is the bounded own-thread read lifecycle
// verbs (Heartbeat, CloseThread, SuspendThread, ResumeThread) use instead of
// ListThreads: those callers already know the exact thread_id they own, so
// fetching every other thread's full payload to find it was pure relay
// overhead — a live registry returns hundreds of KB for a single-row lookup,
// which large enough to hit relay body-size/timeout ceilings under load.
func (s *SQLiteStore) GetThreadRecord(threadID string) (ThreadRecord, error) {
	return s.GetThreadRecordContext(context.Background(), threadID)
}

// GetThreadRecordContext permits bounded callers to cancel a queued local read.
func (s *SQLiteStore) GetThreadRecordContext(ctx context.Context, threadID string) (ThreadRecord, error) {
	var r ThreadRecord
	err := s.db.QueryRowContext(ctx, `SELECT thread_id,agent,status,last_seen_at,payload,host FROM threads WHERE thread_id=? AND status<>'pruned'`, threadID).
		Scan(&r.ThreadID, &r.Agent, &r.Status, &r.LastSeenAt, &r.Payload, &r.Host)
	if errors.Is(err, sql.ErrNoRows) {
		return ThreadRecord{}, ErrThreadUnknown
	}
	if err != nil {
		return ThreadRecord{}, fmt.Errorf("routerstore: GetThreadRecord: %w", err)
	}
	return r, nil
}

// ListThreads returns every non-pruned thread payload. ThreadBinding and raw
// migration intentionally retain reserved fence identity.
func (s *SQLiteStore) ListThreads() ([]ThreadRecord, error) {
	return s.listThreads(`status<>'pruned'`)
}

// RetirementReceiptIDPage bounds one discovery read without transferring
// continuation payloads. A full scan restarts at an empty cursor: concurrent
// insertions behind a cursor are discovered on the next scan.
type RetirementReceiptIDPage struct {
	IDs     []string `json:"ids"`
	Next    string   `json:"next,omitempty"`
	Scanned int      `json:"scanned"`
}

func (s *SQLiteStore) ScanRetirementReceiptIDs(ctx context.Context, agent, after string, limit int) (RetirementReceiptIDPage, error) {
	var out RetirementReceiptIDPage
	if agent == "" || len(agent) > 1024 || len(after) > 1024 || limit < 1 || limit > 64 {
		return out, fmt.Errorf("%w: invalid retirement scan scope or limit", ErrInvalidInput)
	}
	if err := s.verifyRetirementDiscoveryIndex(ctx); err != nil {
		return out, err
	}
	// Transfer at most 4 MiB per row and conservatively return oversized or
	// malformed rows for inspection. JSON key decoding handles all accepted
	// spellings, including escaped and case-folded keys.
	payload := s.boundedThreadPayloadExpr()
	from := `threads INDEXED BY idx_threads_retirement_discovery`
	if s.dialect().name == "postgres" {
		from = `threads`
	}
	rows, err := s.db.QueryContext(ctx, `SELECT thread_id,`+payload+` FROM `+from+` WHERE agent=? AND status='closed' AND thread_id>? ORDER BY thread_id LIMIT ?`, agent, after, limit)
	if err != nil {
		return out, fmt.Errorf("routerstore: scan retirement IDs: %w", err)
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return RetirementReceiptIDPage{}, err
		}
		var id string
		var payload []byte
		if err := rows.Scan(&id, &payload); err != nil {
			return RetirementReceiptIDPage{}, err
		}
		if len(id) > 1024 {
			return RetirementReceiptIDPage{}, fmt.Errorf("%w: retirement thread ID too long", ErrInvalidInput)
		}
		count++
		out.Scanned = count
		out.Next = id
		if mayContainRetirementReceipt(payload) {
			out.IDs = append(out.IDs, id)
		}
	}
	if err := ctx.Err(); err != nil {
		return RetirementReceiptIDPage{}, err
	}
	if err := rows.Err(); err != nil {
		return RetirementReceiptIDPage{}, err
	}
	if count < limit {
		out.Next = ""
	}
	return out, nil
}

// ListNonTerminalThreads is ListThreads minus closed/reaped rows (router.ThreadStatus.IsTerminal).
func (s *SQLiteStore) ListNonTerminalThreads() ([]ThreadRecord, error) {
	return s.listThreads(`status NOT IN ('pruned','closed','reaped')`)
}

// ListThreadsSince is ListNonTerminalThreads plus closed/reaped rows with last_seen_at >= since. The
// cutoff is normalized to the fixed-width layout last_seen_at is stored in (idx_threads_last_seen), so
// the comparison is lexicographically correct.
func (s *SQLiteStore) ListThreadsSince(since string) ([]ThreadRecord, error) {
	t, err := time.Parse(time.RFC3339Nano, since)
	if err != nil {
		return nil, fmt.Errorf("routerstore: ListThreadsSince: bad cutoff %q: %w", since, err)
	}
	return s.listThreads(`status<>'pruned' AND (status NOT IN ('closed','reaped') OR last_seen_at>=?)`, t.UTC().Format(AudienceTS))
}

func (s *SQLiteStore) listThreads(where string, args ...any) ([]ThreadRecord, error) {
	rows, err := s.db.Query(`SELECT thread_id,agent,status,last_seen_at,payload,host FROM threads WHERE `+where+` ORDER BY thread_id`, args...)
	if err != nil {
		return nil, fmt.Errorf("routerstore: list threads: %w", err)
	}
	defer rows.Close()
	var out []ThreadRecord
	for rows.Next() {
		var r ThreadRecord
		if err := rows.Scan(&r.ThreadID, &r.Agent, &r.Status, &r.LastSeenAt, &r.Payload, &r.Host); err != nil {
			return nil, fmt.Errorf("routerstore: scan thread: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("routerstore: iterate threads: %w", err)
	}
	return out, nil
}

// AudienceEntry is one gated call as the Rule of Ra saw it.
type AudienceEntry struct {
	TS        string `json:"ts"`
	Method    string `json:"method"`
	SessionID string `json:"session_id"`
	Agent     string `json:"agent"`
	Host      string `json:"host"`
	ThreadID  string `json:"thread_id"`
	Verdict   string `json:"verdict"` // allowed | would_refuse | refused
	Reason    string `json:"reason,omitempty"`
}

// AudienceTS is the fixed-width UTC timestamp the audience log stores
// (RFC3339Nano is variable-width, so "…:00Z" would sort after "…:00.5Z").
const AudienceTS = "2006-01-02T15:04:05.000000000Z07:00"

// NormalizeAudienceTS renders any RFC3339 instant in the log's fixed width;
// a value that does not parse is returned unchanged.
func NormalizeAudienceTS(ts string) string {
	if t, err := time.Parse(time.RFC3339Nano, ts); err == nil {
		return t.UTC().Format(AudienceTS)
	}
	return ts
}

// RecordAudience appends one gate verdict (ADR-062 20b.3).
func (s *SQLiteStore) RecordAudience(e AudienceEntry) error {
	if e.TS == "" {
		e.TS = s.clock().UTC().Format(AudienceTS)
	} else {
		e.TS = NormalizeAudienceTS(e.TS)
	}
	_, err := s.exec(`INSERT INTO audience_log(ts,method,session_id,agent,host,thread_id,verdict,reason) VALUES(?,?,?,?,?,?,?,?)`,
		e.TS, e.Method, e.SessionID, e.Agent, e.Host, e.ThreadID, e.Verdict, e.Reason)
	if err != nil {
		return fmt.Errorf("routerstore: RecordAudience: %w", err)
	}
	return nil
}

// AudienceReport is the 20b.3 audit, two separate questions:
//
//	(a) history — every gated call since `since` as the gate saw it AT THAT
//	    MOMENT (Gated/Allowed/Failures/ByAgent); the log row is written before
//	    the mutation runs and a write failure refuses the call, so a
//	    mutation without a row does not exist;
//	(b) live coverage — sessions seen since `since`, not revoked, that carry no
//	    thread (Unbound), read from the sessions table, independent of (a).
//
// Recorded is false when the window holds no rows at all: "nothing recorded"
// is not "everything allowed", and the CLI says so. Mode is filled by the
// server (the store does not know the gate mode).
type AudienceReport struct {
	Since    string          `json:"since"`
	Mode     string          `json:"mode,omitempty"`
	Recorded bool            `json:"recorded"`
	Gated    int             `json:"gated"`
	Allowed  int             `json:"allowed"`
	Failures []AudienceEntry `json:"failures"` // would_refuse | refused
	ByAgent  map[string]int  `json:"failures_by_agent"`
	Unbound  []string        `json:"live_sessions_without_thread"` // "agent@host session" — live sessions with no thread
}

// AudienceSince builds the report over audience_log rows with ts >= since
// (fixed-width comparison) and the live session population.
func (s *SQLiteStore) AudienceSince(since string) (AudienceReport, error) {
	// `since` reaches here over the generic remote API, so validate before any
	// slice/query — a malformed value is a normal error, never a panic (SSA
	// 2026-09-10, PR #726 r2 P2).
	t, perr := time.Parse(time.RFC3339Nano, strings.TrimSpace(since))
	if perr != nil {
		return AudienceReport{}, fmt.Errorf("%w: routerstore: AudienceSince: invalid since %q (want RFC3339): %w", ErrInvalidInput, since, perr)
	}
	t = t.UTC()
	sinceLog := t.Format(AudienceTS) // fixed-width, for the nanosecond audience_log
	// Sessions store last_seen at whole-second RFC3339. A fractional `since`
	// (e.g. 15:00:00.5Z) must EXCLUDE a session at the previous whole second
	// (15:00:00Z is the instant 15:00:00.0, before .5), so ceil the threshold
	// to the next whole second when `since` has a sub-second part.
	sinceSec := t.Truncate(time.Second)
	if t.After(sinceSec) {
		sinceSec = sinceSec.Add(time.Second)
	}
	sinceSess := sinceSec.Format(time.RFC3339)
	rep := AudienceReport{Since: sinceLog, ByAgent: map[string]int{}, Failures: []AudienceEntry{}, Unbound: []string{}}
	// Import outcome records are not registration-gate verdicts. Keep them
	// out of this report's gated-call and unregistered-caller statistics.
	rows, err := s.db.Query(`SELECT ts,method,session_id,agent,host,thread_id,verdict,reason FROM audience_log WHERE ts >= ? AND method <> 'BackfillItem' ORDER BY ts`, sinceLog)
	if err != nil {
		return rep, fmt.Errorf("routerstore: AudienceSince: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var e AudienceEntry
		if scanErr := rows.Scan(&e.TS, &e.Method, &e.SessionID, &e.Agent, &e.Host, &e.ThreadID, &e.Verdict, &e.Reason); scanErr != nil {
			return rep, scanErr
		}
		rep.Recorded = true
		rep.Gated++
		if e.Verdict == "allowed" {
			rep.Allowed++
			continue
		}
		rep.Failures = append(rep.Failures, e)
		rep.ByAgent[e.Agent]++
	}
	if rerr := rows.Err(); rerr != nil {
		return rep, rerr
	}
	// (b) live coverage: the session table itself. Session timestamps are
	// RFC3339 (second precision); compare on the same width.
	live, err := s.db.Query(`SELECT session_id,agent,host FROM sessions WHERE revoked='' AND thread_id='' AND last_seen >= ? ORDER BY agent,host,session_id`, sinceSess)
	if err != nil {
		return rep, fmt.Errorf("routerstore: AudienceSince sessions: %w", err)
	}
	defer func() { _ = live.Close() }()
	for live.Next() {
		var id, agent, host string
		if scanErr := live.Scan(&id, &agent, &host); scanErr != nil {
			return rep, scanErr
		}
		rep.Unbound = append(rep.Unbound, agent+"@"+host+" "+id)
	}
	return rep, live.Err()
}
