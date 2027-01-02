// Package router — threads.go
//
// CTR thread registry. Tracks live agent threads/sessions (not just
// registered agents). Every open conversation, worker, or session that
// touches the router should register a thread, heartbeat while alive,
// and close when done. Horus reads this for the local-node live view.
//
// Schema is model-neutral: claude, codex, gemini, gemma, qwen, mcp,
// api, webhook, and future surfaces share the same shape.
package router

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	cryptorand "crypto/rand"
	"encoding/hex"

	"github.com/SirsiMaster/sirsi-pantheon/internal/routercfg"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
	"github.com/SirsiMaster/sirsi-pantheon/internal/stele"
	"golang.org/x/sys/unix"
)

// DefaultThreadStaleAfter is the grace window before a thread without
// a recent heartbeat is considered stale.
const DefaultThreadStaleAfter = 5 * time.Minute

// LeaseSessionTTL is the renewal window for session-keyed records on surfaces
// other than attended claude/codex sessions, which never expire on time
// (hasPerpetualRegistration).
const LeaseSessionTTL = 2 * time.Hour

// TerminalRetention is how long a terminal (closed/reaped) record is kept
// before opportunistic register-time compaction GCs it. PR #25 introduced
// this drain; codex's PID-identity refactor accidentally elided the const
// declaration, restored here.
const TerminalRetention = 3 * 24 * time.Hour

// ThreadStatus enumerates a thread's reported state.
type ThreadStatus string

const (
	ThreadStatusActive  ThreadStatus = "active"
	ThreadStatusIdle    ThreadStatus = "idle"
	ThreadStatusBlocked ThreadStatus = "blocked"
	ThreadStatusClosed  ThreadStatus = "closed"
	// ThreadStatusReaped is terminal: the recorded PID was confirmed gone or
	// defunct (Z) against the live OS process table. A reaped record MUST NOT
	// be revived by a late heartbeat — the only way back is re-registration.
	ThreadStatusReaped ThreadStatus = "reaped"
	// ThreadStatusStale marks a thread whose PID is alive but whose heartbeat
	// loop has gone quiet past the stale window — live-but-silent, not dead.
	ThreadStatusStale ThreadStatus = "stale-heartbeat"
	// ThreadStatusSuspended is a resumable, NON-terminal resting state (ADR-025):
	// the session ended cleanly (quit / compact / reconcile) with its memory
	// synced and continuation state snapshotted into SuspendPayload. It is
	// non-prunable (never removed by prune) and non-live (Heartbeat rejects it;
	// RegisterThread bypasses the live fast-path and routes through resume). The
	// only way back to active is `sirsi thread resume`.
	ThreadStatusSuspended ThreadStatus = "suspended"
	// ThreadStatusQuarantined is a reversible, NON-terminal parking state for a
	// record whose heartbeat aged out (threadquarantine.go). It is never pruned
	// or reaped and is excluded from live/stale counts and wake targeting. The
	// owning session's next heartbeat or re-register releases it.
	ThreadStatusQuarantined ThreadStatus = "quarantined"
)

// IsParked reports a non-live resting state excluded from liveness, counts and
// targeting: suspended (ADR-025) or quarantined.
func (s ThreadStatus) IsParked() bool {
	return s == ThreadStatusSuspended || s == ThreadStatusQuarantined
}

// hasPerpetualRegistration reports whether t is an attended claude/codex session.
// Its registration lasts until it is explicitly closed or superseded: time passing
// and its process exiting never end it, because a conversation can sit quiet
// indefinitely and resume in a new process. A quiet record reads as stale, so it
// never counts as a reachable watcher; any heartbeat or re-register renews it.
func hasPerpetualRegistration(t *Thread) bool {
	return t.SessionID != "" && IsAttendedSurface(t.Surface)
}

// IsTerminal reports whether a status is a final resting state that a heartbeat
// must never resurrect. Closed (operator/agent ended it) and Reaped (OS truth
// says the PID is gone/defunct) are both terminal; everything else is live.
func (s ThreadStatus) IsTerminal() bool {
	return s == ThreadStatusClosed || s == ThreadStatusReaped
}

// StaleActiveSupervisors returns supervisory registrations that still claim
// active after missing the heartbeat contract. These records must never be
// treated as healthy merely because a shared host PID is alive: automation and
// resident loops own their own renewal duty. Interactive Codex/Claude sessions
// are intentionally excluded because their task/session lease is a different
// liveness contract.
func StaleActiveSupervisors(reg *ThreadRegistry, now time.Time, window time.Duration) []*Thread {
	if reg == nil {
		return nil
	}
	var out []*Thread
	for _, thread := range reg.SortedThreads() {
		if thread.Status != ThreadStatusActive || !thread.IsStale(now, window) {
			continue
		}
		if thread.Surface != "automation" && thread.WakeMechanism != "resident-loop" {
			continue
		}
		out = append(out, thread)
	}
	return out
}

// Thread is one live registration of an agent session.
type Thread struct {
	// EnsureCompatible is a deny-only registration intent, never persisted as
	// authority. Occupied IDs must be exact compatible live bindings; absent
	// targets use insert-only CAS so a raced sibling cannot be overwritten.
	EnsureCompatible bool `json:"-"`
	// ownRowOnly (set by RegisterOwnThread) loads just this record's own row instead of the whole
	// registry history. Never persisted.
	ownRowOnly    bool
	ThreadID      string       `json:"thread_id"`
	AgentID       string       `json:"agent_id"`
	Surface       string       `json:"surface"`
	Repo          string       `json:"repo,omitempty"`
	Workstream    string       `json:"workstream,omitempty"`
	StartedAt     time.Time    `json:"started_at"`
	LastSeenAt    time.Time    `json:"last_seen_at"`
	Status        ThreadStatus `json:"status"`
	Watches       []string     `json:"watches,omitempty"`
	WakeMechanism string       `json:"wake_mechanism,omitempty"`
	CurrentItem   string       `json:"current_item,omitempty"`
	LastError     string       `json:"last_error,omitempty"`
	PID           int          `json:"pid,omitempty"`
	// StartTime is the OS start signature of PID captured at registration
	// (ADR-024 Amendment 1) — the generation half of the (pid, start_time)
	// composite identity that makes reaping resistant to PID reuse. Empty on
	// legacy records and platforms without a start-time probe (bare-PID fallback).
	StartTime string `json:"start_time,omitempty"`
	Host      string `json:"host,omitempty"`
	// MachineID is the stable per-machine identity captured at registration.
	// The reaper scopes OS-truth liveness to the machine that wrote the record
	// (ADR-022) via this, NOT via Host — a hostname is mutable across networks,
	// which stranded inboxes when a laptop's name changed. Empty on legacy
	// records (treated as local; the registry is per-machine). See machineid.go.
	MachineID string `json:"machine_id,omitempty"`
	// ConsumerCapable records whether this thread can actually DRAIN the agent's
	// inbox, as opposed to merely proving the process is alive.
	//
	// The distinction is the whole point: a wake loop with no declared consumer
	// heartbeats exactly like one that works the queue, and because armed[] was
	// computed from heartbeat freshness alone, a watch-only loop credited its own
	// lane as armed and suppressed the wake pass that would otherwise have
	// escalated it. Agent-session surfaces set this implicitly (they ARE the
	// consumer); worker loops set it only when a consumer resolved.
	ConsumerCapable bool `json:"consumer_capable,omitempty"`
	// AnswerRole records that this worker thread's lane granted it the answering role (registry
	// worker_answers). The router service refuses a worker thread's close/complete without it.
	AnswerRole bool `json:"answer_role"` // always sent: an ABSENT key means "writer predates the field" and the service keeps the stored grant

	// Lane is the honest, self-reported state of the worker behind this thread:
	// what its last consumer run did, any hold on dispatch, and when it last made
	// progress. It exists so a SENDER can ask "can this lane actually work right
	// now" (router ping) from a fresh record instead of inferring it from an
	// installed launch job and a live heartbeat — the two facts that read "armed"
	// for a lane that cannot log in, has no consumer, or cannot reach the relay.
	Lane *LaneState `json:"lane,omitempty"`

	// SessionID is the stable conversation identity for app-hosted surfaces that
	// have no durable OS PID (e.g. CLAUDE_CODE_SESSION_ID for Claude Code desktop
	// sessions). When set, the mint key is (session_id, surface) instead of
	// (pid, agent_id). pid becomes optional evidence — a null PID is the normal
	// shape for an app-hosted record, not an error state. One record per
	// (session_id, surface) is enforced at mint time: a returning hook fire finds
	// its own record and renews its lease (LastSeenAt) instead of minting a fresh
	// one. Populated from CLAUDE_CODE_SESSION_ID by `sirsi thread register`.
	SessionID string `json:"session_id,omitempty"`

	// SuspendPayload carries resumable continuation state while Status is
	// suspended (ADR-025). Nil for active/terminal threads.
	SuspendPayload *SuspendPayload `json:"suspend_payload,omitempty"`
	// ReapedFrom is the ThreadID of the reaped predecessor this thread was
	// minted to continue. Set on active successors minted by ReconcileExits.
	// This is the idempotency key: hasSuccessorFor checks this field so a
	// second reconcile pass does not mint a duplicate successor.
	ReapedFrom string `json:"reaped_from,omitempty"`
	// Quarantine records who parked this thread, when and why while Status is
	// quarantined; cleared on release.
	Quarantine *ThreadQuarantine `json:"quarantine,omitempty"`
	// RetirementReceipt retains the observed continuation until an authorized
	// recovery process can consume it. Its ID is stable across repeated reads.
	RetirementReceipt *routerstore.ThreadRetirementReceipt `json:"retirement_receipt,omitempty"`
}

// IsInboxConsumer reports whether this thread can actually drain its agent's
// inbox — the honest replacement for "has a fresh heartbeat".
//
// An agent-session surface (a live claude/codex/gemini session) IS a consumer:
// that is what drained claude-deck's queue while its worker loop sat watching.
// A worker loop is a consumer only if it resolved a declared consumer capability.
func (t *Thread) IsInboxConsumer() bool {
	if t == nil {
		return false
	}
	if t.ConsumerCapable {
		return true
	}
	// ALLOW-LIST, not a deny-list. The earlier shape credited every surface
	// except four named observers, so `automation`, `resident-loop`, `mcp`,
	// `api`, `webhook`, `vscode`, `jetbrains`, `cursor`, `gemini`, `gemma`,
	// `qwen` — and any surface spelling invented after this line was written —
	// became armed by default without ever declaring a consumer contract.
	//
	// That is the same false-green-by-default class this whole change exists to
	// remove: a thread credited as draining an inbox it cannot drain suppresses
	// its own rescue in WakePass. A new surface must now EARN the credit via
	// ConsumerCapable rather than inherit it by not being on a list someone
	// remembered to update (codex-pantheon, PR #389).
	switch t.Surface {
	case surfaceClaude, surfaceCodex:
		// Real agent sessions: a live one works its own inbox.
		return true
	default:
		return false
	}
}

// SuspendPayload is the resumable snapshot captured when a thread is suspended
// (ADR-025). It is what makes a clean exit recoverable: where memory was synced
// (ThothRef), what inbox work the agent still owns, and a one-line continuation.
type SuspendPayload struct {
	ThothRef       string    `json:"thoth_ref,omitempty"`        // Stele ledger id / commit xref where memory was synced
	OwnedOpenItems []string  `json:"owned_open_items,omitempty"` // router item ids still addressed to this agent
	ResumePrompt   string    `json:"resume_prompt,omitempty"`    // one-line continuation (e.g. NOTEBOOKS resume name)
	SuspendedAt    time.Time `json:"suspended_at"`               // when the suspend happened (UTC)
	ReapedFrom     string    `json:"reaped_from,omitempty"`      // set when this is a successor minted for a reaped record
}

// ThreadRegistry is the on-disk record of live threads.
type ThreadRegistry struct {
	Threads          map[string]*Thread `json:"threads"`
	baseline         map[string]routerstore.ThreadRecord
	legacyRaw        map[string]json.RawMessage
	legacyEnvelope   map[string]json.RawMessage
	legacyThreadsKey string
	createOnly       map[string]bool
	liveOnly         bool // loaded without terminal history (LoadLiveThreadRegistry): never saved
}

const threadsFilename = "threads.json"

func threadsPath(routerRoot string) string {
	return filepath.Join(routerRoot, threadsFilename)
}

// LoadThreadRegistry reads threads.json. Missing file → empty registry.
func LoadThreadRegistry(routerRoot string) (*ThreadRegistry, error) {
	return LoadThreadRegistryContext(context.Background(), routerRoot)
}
func LoadThreadRegistryContext(ctx context.Context, routerRoot string) (*ThreadRegistry, error) {
	return loadThreadRegistryContext(ctx, routerRoot, true)
}

// LoadThreadRegistryReadOnly never imports legacy records as a side effect of a read.
func LoadThreadRegistryReadOnly(routerRoot string) (*ThreadRegistry, error) {
	return loadThreadRegistryContext(context.Background(), routerRoot, false)
}

// RetiredThreadReceipt is a retained recovery record, not a claim that its
// best-effort Stele publication succeeded.
type RetiredThreadReceipt struct {
	ThreadID string                              `json:"thread_id"`
	AgentID  string                              `json:"agent_id"`
	Host     string                              `json:"host"`
	Receipt  routerstore.ThreadRetirementReceipt `json:"receipt"`
}

// GetRetiredThreadReceipt is a bounded recovery read when the thread ID is
// known. A missing receipt is not proof that an in-flight write cannot arrive.
func GetRetiredThreadReceipt(routerRoot, threadID string) (*RetiredThreadReceipt, error) {
	reg, err := loadThreadRegistryOne(routerRoot, threadID)
	if err != nil {
		return nil, err
	}
	t := reg.Threads[threadID]
	if t == nil || t.Status != ThreadStatusClosed || t.RetirementReceipt == nil {
		return nil, fmt.Errorf("thread %q has no retained retirement receipt", threadID)
	}
	return &RetiredThreadReceipt{ThreadID: t.ThreadID, AgentID: t.AgentID, Host: t.Host, Receipt: *t.RetirementReceipt}, nil
}

// ListRetiredThreadReceipts discovers durable receipts even after a caller
// exits before receiving the mutation response. Existing store read authority
// and lane filtering remain in force; this does not change receipt state.
func ListRetiredThreadReceipts(routerRoot string) ([]RetiredThreadReceipt, error) {
	reg, err := LoadThreadRegistryReadOnly(routerRoot)
	if err != nil {
		return nil, err
	}
	var out []RetiredThreadReceipt
	for _, thread := range reg.SortedThreads() {
		if thread != nil && thread.Status == ThreadStatusClosed && thread.RetirementReceipt != nil {
			out = append(out, RetiredThreadReceipt{ThreadID: thread.ThreadID, AgentID: thread.AgentID, Host: thread.Host, Receipt: *thread.RetirementReceipt})
		}
	}
	return out, nil
}

// LoadLiveThreadRegistry is LoadThreadRegistry without the terminal (closed/reaped) history: the periodic
// readers (wake pass, supervisor, strand/attended checks, node status, census, work board, lane verdicts) only
// ever skip terminal records, and the full history was ~7 MB per call over the relay. The result is READ-ONLY:
// SaveThreadRegistry refuses it, because a save diffs the registry against its baseline and would treat the
// absent terminal rows as deletions. It never imports legacy records.
func LoadLiveThreadRegistry(routerRoot string) (*ThreadRegistry, error) {
	return LoadLiveThreadRegistryContext(context.Background(), routerRoot)
}

func LoadLiveThreadRegistryContext(ctx context.Context, routerRoot string) (*ThreadRegistry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !routercfg.StoreWake() {
		reg, err := loadLegacyThreadRegistry(routerRoot)
		if err != nil {
			return nil, err
		}
		for id, t := range reg.Threads {
			if t != nil && t.Status.IsTerminal() {
				delete(reg.Threads, id)
			}
		}
		reg.liveOnly = true
		return reg, nil
	}
	store, err := routerstore.ResolveReadOnlyLocal()
	if err != nil {
		return nil, err
	}
	defer store.Close()
	return loadLiveThreadRegistryStoreContext(ctx, store)
}

func loadLiveThreadRegistryStoreContext(ctx context.Context, store routerstore.Store) (*ThreadRegistry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var records []routerstore.ThreadRecord
	var err error
	if contextual, ok := store.(interface {
		ListNonTerminalThreadsContext(context.Context) ([]routerstore.ThreadRecord, error)
	}); ok {
		records, err = contextual.ListNonTerminalThreadsContext(ctx)
	} else {
		records, err = store.ListNonTerminalThreads()
	}
	if err != nil {
		return nil, err
	}
	reg, err := threadRegistryFromRecords(records)
	if err != nil {
		return nil, err
	}
	reg.liveOnly = true
	return reg, ctx.Err()
}

func loadThreadRegistryContext(ctx context.Context, routerRoot string, importLegacy bool) (*ThreadRegistry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if routercfg.StoreWake() {
		var store routerstore.Store
		var err error
		if importLegacy {
			store, err = openThreadStore()
		} else {
			store, err = routerstore.ResolveReadOnlyLocal()
		}
		if err != nil {
			return nil, err
		}
		defer store.Close()
		return loadThreadRegistryStoreContextWithImport(ctx, routerRoot, store, importLegacy)
	}
	return loadLegacyThreadRegistry(routerRoot)
}

// LoadThreadRegistrySince is LoadThreadRegistry for callers that only need the live rows plus terminal rows
// last seen at or after since (`thread reconcile`: ReconcileReapedLookback). The result is a normal,
// savable registry: SaveThreadRegistry only touches rows it loaded. A service that predates
// ListThreadsSince ("no such store method", and nothing else) and an empty store (legacy import) get
// today's full read; a network or auth error is returned, never retried wider.
func LoadThreadRegistrySince(routerRoot string, since time.Time) (*ThreadRegistry, error) {
	if !routercfg.StoreWake() {
		return LoadThreadRegistry(routerRoot)
	}
	store, err := openThreadStore()
	if err != nil {
		return nil, err
	}
	defer store.Close()
	records, err := store.ListThreadsSince(since.UTC().Format(time.RFC3339Nano))
	if err != nil {
		if strings.Contains(err.Error(), "no such store method") {
			return loadThreadRegistryStoreContextWithImport(context.Background(), routerRoot, store, true)
		}
		return nil, err
	}
	if len(records) == 0 {
		return loadThreadRegistryStoreContextWithImport(context.Background(), routerRoot, store, true)
	}
	return threadRegistryFromRecords(records)
}

func loadThreadRegistryStoreContextWithImport(ctx context.Context, routerRoot string, store routerstore.Store, importLegacy bool) (*ThreadRegistry, error) {
	list := func() ([]routerstore.ThreadRecord, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if contextual, ok := store.(interface {
			ListThreadsContext(context.Context) ([]routerstore.ThreadRecord, error)
		}); ok {
			return contextual.ListThreadsContext(ctx)
		}
		return store.ListThreads()
	}
	records, err := list()
	if err != nil {
		return nil, err
	}
	if importLegacy && len(records) == 0 {
		legacy, legacyErr := loadLegacyThreadRegistry(routerRoot)
		if legacyErr != nil {
			return nil, fmt.Errorf("read legacy threads before import: %w", legacyErr)
		}
		if len(legacy.Threads) > 0 {
			seed, seedErr := threadRecords(legacy)
			if seedErr != nil {
				return nil, seedErr
			}
			if importErr := store.ImportThreadsIfEmpty(seed); importErr != nil {
				return nil, importErr
			}
			records, err = list()
			if err != nil {
				return nil, err
			}
		}
	}
	reg, err := threadRegistryFromRecords(records)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return reg, nil
}

func threadRegistryFromRecords(records []routerstore.ThreadRecord) (*ThreadRegistry, error) {
	reg := &ThreadRegistry{Threads: make(map[string]*Thread, len(records)), baseline: make(map[string]routerstore.ThreadRecord, len(records))}
	for _, record := range records {
		var thread Thread
		if err := json.Unmarshal(record.Payload, &thread); err != nil {
			return nil, fmt.Errorf("parse store thread %q: %w", record.ThreadID, err)
		}
		if thread.ThreadID == "" {
			thread.ThreadID = record.ThreadID
		}
		reg.Threads[record.ThreadID] = &thread
		reg.baseline[record.ThreadID] = record
	}
	return reg, nil
}

// loadThreadRegistryOne is LoadThreadRegistry scoped to a single known
// thread_id — the bounded own-thread read lifecycle verbs (Heartbeat,
// CloseThread, SuspendThread, ResumeThread) use instead of the full
// ListThreads scan: each already knows the exact thread_id it owns, so paying
// for every OTHER thread's full payload on every call was pure relay
// overhead — the root cause of register/heartbeat responses large enough to
// hit relay body-size/timeout ceilings under load (every registered wake
// loop heartbeats once per A27 cycle). Preserves the same CAS/host/scope/
// closed guards: callers still mutate the in-memory *Thread and go through
// the normal SaveThreadRegistry path, which fences on reg.baseline exactly as
// before — only the load is bounded, not the write contract. Falls back to
// the full legacy JSON load when the store-backed registry is off; that path
// is already a single local file read, not the bottleneck this fixes.
func loadThreadRegistryOne(routerRoot, threadID string) (*ThreadRegistry, error) {
	if !routercfg.StoreWake() {
		return loadLegacyThreadRegistry(routerRoot)
	}
	store, err := openThreadStore()
	if err != nil {
		return nil, err
	}
	defer store.Close()
	return loadThreadRegistryOneStore(store, threadID)
}

func loadThreadRegistryOneStore(store routerstore.Store, threadID string) (*ThreadRegistry, error) {
	reg := &ThreadRegistry{Threads: map[string]*Thread{}, baseline: map[string]routerstore.ThreadRecord{}}
	record, err := store.GetThreadRecord(threadID)
	if errors.Is(err, routerstore.ErrThreadUnknown) {
		return reg, nil
	}
	if err != nil {
		return nil, err
	}
	var thread Thread
	if err := json.Unmarshal(record.Payload, &thread); err != nil {
		return nil, fmt.Errorf("parse store thread %q: %w", record.ThreadID, err)
	}
	if thread.ThreadID == "" {
		thread.ThreadID = record.ThreadID
	}
	reg.Threads[record.ThreadID] = &thread
	reg.baseline[record.ThreadID] = record
	return reg, nil
}

// LoadThreadRegistryOne is the exported one-row read for a command that acts on one known thread
// (suspend, the Gemma worker's role check): same fence baseline as the full load, one GetThreadRecord.
func LoadThreadRegistryOne(routerRoot, threadID string) (*ThreadRegistry, error) {
	return loadThreadRegistryOne(routerRoot, threadID)
}

// loadSweepRegistry is the read behind every pass that only acts on non-terminal rows (the reapers, the
// stale heal, the quarantine sweep, wake adoption). In store mode it fetches the live registry; the full
// history was ~7 MB per call. An EMPTY live set falls back to the full load so the one-time legacy import
// (which happens only when the store has no rows at all) is unchanged. Legacy file mode loads the whole
// file, which is also what it saves. A live-only result must be saved with saveSweptRows.
func loadSweepRegistry(routerRoot, agent string) (*ThreadRegistry, error) {
	if routercfg.StoreWake() {
		reg, err := LoadLiveThreadRegistry(routerRoot)
		// A failed live read (e.g. no store file yet, which the full loader creates and seeds from the
		// legacy file) also falls through, so a real store error resurfaces from the full load.
		if err == nil && len(reg.Threads) > 0 {
			return reg, nil
		}
	}
	// A scoped sweep must not import other agents from a legacy registry.
	// Preserve the pre-existing import behavior for legacy all-agent callers.
	if agent != "" {
		return LoadThreadRegistryReadOnly(routerRoot)
	}
	return LoadThreadRegistry(routerRoot)
}

// saveSweptRows persists ONLY the rows a sweep changed when it loaded the live registry. SaveThreadRegistry
// refuses a live-only registry on purpose; this hands it a registry holding just the changed rows and their
// load baselines, so the CAS fence is unchanged and no row that was not loaded can be deleted (a save only
// deletes baseline rows missing from Threads).
func saveSweptRows(routerRoot string, reg *ThreadRegistry, ids []string) error {
	if reg.liveOnly {
		rows := &ThreadRegistry{Threads: make(map[string]*Thread, len(ids)), baseline: make(map[string]routerstore.ThreadRecord, len(ids)), createOnly: reg.createOnly}
		for _, id := range ids {
			if t := reg.Threads[id]; t != nil {
				rows.Threads[id] = t
				if b, ok := reg.baseline[id]; ok {
					rows.baseline[id] = b
				}
			}
		}
		reg = rows
	}
	return SaveThreadRegistry(routerRoot, reg)
}

// saveSweptRowsEach reports each confirmed store mutation immediately. Store
// writes are independent RPCs: a later error cannot roll an earlier row back.
// File mode still uses its existing single atomic registry replacement.
func saveSweptRowsEach(routerRoot string, reg *ThreadRegistry, ids []string, saved func(string)) error {
	if len(ids) == 0 {
		return nil
	}
	if !routercfg.StoreWake() {
		if err := saveSweptRows(routerRoot, reg, ids); err != nil {
			return err
		}
		for _, id := range ids {
			saved(id)
		}
		return nil
	}
	host, err := routerstore.ThreadOwnerHost()
	if err != nil {
		return err
	}
	for _, id := range ids {
		t := reg.Threads[id]
		if t == nil || !ownsRecordHost(t.Host, host) {
			continue
		}
		row := &ThreadRegistry{Threads: map[string]*Thread{id: t}, baseline: map[string]routerstore.ThreadRecord{}, createOnly: reg.createOnly}
		if b, ok := reg.baseline[id]; ok {
			row.baseline[id] = b
		}
		if err := SaveThreadRegistry(routerRoot, row); err != nil {
			return err
		}
		saved(id)
	}
	return nil
}

func reapedIDs(rs []ReapedThread) []string {
	ids := make([]string, len(rs))
	for i, r := range rs {
		ids[i] = r.ThreadID
	}
	return ids
}

func loadLegacyThreadRegistry(routerRoot string) (*ThreadRegistry, error) {
	data, err := os.ReadFile(threadsPath(routerRoot))
	if err != nil {
		if os.IsNotExist(err) {
			return &ThreadRegistry{Threads: map[string]*Thread{}}, nil
		}
		return nil, fmt.Errorf("read threads.json: %w", err)
	}
	if err := validateLegacyJSON(data); err != nil {
		return nil, fmt.Errorf("parse threads.json: %w", err)
	}
	var reg ThreadRegistry
	if err := json.Unmarshal(data, &reg); err != nil {
		return nil, fmt.Errorf("parse threads.json: %w", err)
	}
	if reg.Threads == nil {
		reg.Threads = map[string]*Thread{}
	}
	// Keep exact source row bytes independently of typed decoding. They are
	// the file observation used for a legacy receipt and unknown-field merge.
	if err := json.Unmarshal(data, &reg.legacyEnvelope); err != nil {
		return nil, fmt.Errorf("parse threads.json envelope: %w", err)
	}
	for key := range reg.legacyEnvelope {
		if strings.EqualFold(key, "threads") {
			if reg.legacyThreadsKey != "" {
				return nil, errors.New("threads.json has ambiguous threads keys")
			}
			reg.legacyThreadsKey = key
		}
	}
	if raw := reg.legacyEnvelope[reg.legacyThreadsKey]; len(raw) != 0 && !bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		if err := json.Unmarshal(raw, &reg.legacyRaw); err != nil {
			return nil, fmt.Errorf("parse threads.json rows: %w", err)
		}
	}
	for id, t := range reg.Threads {
		if t == nil {
			continue
		}
		if t.ThreadID == "" {
			t.ThreadID = id
		}
	}
	return &reg, nil
}

// ErrLostLifecycleFence reports that a compare-and-swap write found the row
// changed since the load baseline — a concurrent writer (a wake loop, a
// watcher, a sibling sweep) legitimately touched it in between. The fence did
// its job; this is a RECOVERABLE contention signal, not corruption, and the
// correct response for a re-derivable mutation is reload-and-redo.
var ErrLostLifecycleFence = errors.New("lost lifecycle fence")

// fenceRetryBackoff is the pause between reload-and-redo attempts. Contention
// here is brief (a competing writer finishing its own save), so a short fixed
// pause clears it without making a caller wait on a genuinely wedged store.
const fenceRetryBackoff = 50 * time.Millisecond

// retryOnLostFence re-runs a load-mutate-save pass that lost its CAS fence.
//
// Only safe for passes that RE-DERIVE their mutation from current state rather
// than accumulating it: ReapDeadThreads and ReapStrayThreads both recompute
// from OS truth plus the freshly-loaded registry, so a redo against the
// concurrent writer's result is the correct answer, not a clobber. Do not wrap
// a pass that applies a delta.
//
// Without this, a lost fence surfaces to callers as "OS-truth sweep
// incomplete" — and a failed sweep is byte-identical to "nothing to reap", so
// dead threads keep presenting 🟢 active until the next scheduled pass happens
// to win the race.
func retryOnLostFence(pass func() ([]ReapedThread, error)) ([]ReapedThread, error) {
	const attempts = 3
	var (
		out []ReapedThread
		err error
	)
	for i := 0; i < attempts; i++ {
		var result []ReapedThread
		result, err = pass()
		out = append(out, result...)
		if !errors.Is(err, ErrLostLifecycleFence) {
			return out, err
		}
		if i < attempts-1 {
			time.Sleep(fenceRetryBackoff)
		}
	}
	return out, err
}

// retryOnLostFenceErr is retryOnLostFence's counterpart for a load-mutate-save
// pass with no accumulated result to carry — a flat overwrite, re-derived from
// a fresh load on every attempt, is exactly as safe to redo as the []ReapedThread
// passes above. retryOnLostFence can't be reused directly: its signature is
// pinned to the two reap passes' result type. Same budget, same backoff, same
// contract — only the payload shape differs.
func retryOnLostFenceErr(pass func() error) error {
	const attempts = 3
	var err error
	for i := 0; i < attempts; i++ {
		err = pass()
		if !errors.Is(err, ErrLostLifecycleFence) {
			return err
		}
		if i < attempts-1 {
			time.Sleep(fenceRetryBackoff)
		}
	}
	return err
}

// saveThreadRegistryFn is the save seam for the mutators that retry a lost fence,
// so a test can inject ErrLostLifecycleFence without a racing writer.
var (
	saveThreadRegistryMu sync.RWMutex
	saveThreadRegistryFn = SaveThreadRegistry
)

func getSaveThreadRegistryFn() func(string, *ThreadRegistry) error {
	saveThreadRegistryMu.RLock()
	defer saveThreadRegistryMu.RUnlock()
	return saveThreadRegistryFn
}

// setSaveThreadRegistryFn installs a save double (nil restores the real save).
func setSaveThreadRegistryFn(fn func(string, *ThreadRegistry) error) {
	saveThreadRegistryMu.Lock()
	defer saveThreadRegistryMu.Unlock()
	if fn == nil {
		fn = SaveThreadRegistry
	}
	saveThreadRegistryFn = fn
}

// SaveThreadRegistry writes threads.json atomically.
// ownsRecordHost reports whether a thread record on recordHost belongs to this
// host (selfHost) and may therefore be written or pruned here. A non-empty host
// that differs from ours is ANOTHER host's record: the service's ADR-067
// authority check (serve.go) refuses our write of it, so we must not attempt
// one — attempting it, then aborting the whole registry save on the resulting
// 403, is what stranded the caller's own just-committed registration
// fabric-wide (confirmed 2026-09-26). An empty host is treated as ours (the
// service stamps this host's identity onto it); an empty selfHost (no probe)
// stays permissive so we never over-skip our own records. This narrows what we
// WRITE, never what the service ALLOWS — the boundary stays enforced server-side.
func ownsRecordHost(recordHost, selfHost string) bool {
	return recordHost == "" || selfHost == "" || recordHost == selfHost
}

func SaveThreadRegistry(routerRoot string, reg *ThreadRegistry) error {
	if reg.liveOnly {
		return errors.New("thread registry: a live-only registry (no terminal history) is read-only")
	}
	if reg.Threads == nil {
		reg.Threads = map[string]*Thread{}
	}
	if routercfg.StoreWake() {
		store, err := openThreadStore()
		if err != nil {
			return err
		}
		defer store.Close()
		return saveThreadRegistryStore(reg, store)
	}
	return saveLegacyThreadRegistry(routerRoot, reg)
}

func saveThreadRegistryStore(reg *ThreadRegistry, store routerstore.Store) error {
	records, err := threadRecords(reg)
	if err != nil {
		return err
	}
	// A host may only persist its OWN thread records. The service's ADR-067
	// authority check (serve.go) refuses a write or delete of another host's
	// thread, and a per-host registry save that aborts on that refusal
	// strands the caller's OWN registration — which committed moments before
	// (UpsertThreadCAS 200) — behind a foreign record it was never entitled
	// to touch. Confirmed 2026-09-26 via relay log: a plain
	// `sirsi thread register` did UpsertThreadCAS(self)=200 then
	// DeleteThreadCAS(a foreign terminal record)=403, and the 403 aborted the
	// whole save, so registration failed fabric-wide (blocking A27 heartbeat
	// registration + the MCP surface=mcp thread). Skip records this host does
	// not own — a non-empty Host that differs from ours. This narrows what we
	// WRITE, never what the service ALLOWS: the authority boundary stays
	// fully enforced server-side; we simply stop attempting a write we have
	// no right to make. An empty Host is treated as ours (the service stamps
	// it for this host); a genuine authority failure on one of OUR OWN
	// records still surfaces (negative control).
	selfHost, err := routerstore.ThreadOwnerHost()
	if err != nil {
		return err
	}
	dirty := records[:0]
	for _, record := range records {
		if !ownsRecordHost(record.Host, selfHost) {
			continue
		}
		old, exists := reg.baseline[record.ThreadID]
		if !exists || payloadChanged(record.ThreadID, old.Payload, record.Payload) {
			dirty = append(dirty, record)
		}
	}
	// Every row is an independent compare-and-swap. A row that loses its fence
	// must not stop the rows after it from being written: returning mid-loop
	// persisted an arbitrary prefix (map order) and dropped the rest, and the
	// caller's retry only hid that. Attempt them all, then report the first
	// lost fence so the caller still redoes from a fresh load. A real error
	// (not a lost CAS) still aborts immediately.
	var lost error
	for _, record := range dirty {
		if reg.createOnly[record.ThreadID] {
			record.CreateOnly = true
		} else if old, exists := reg.baseline[record.ThreadID]; exists {
			// Every existing-row writer must compare what it actually read.
			// LastSeenAt orders heartbeats, but a later timestamp cannot prove
			// this writer observed a concurrent same-owner change.
			if old.Agent == "" || record.Agent != old.Agent {
				return fmt.Errorf("thread %q owner changed during mutation", record.ThreadID)
			}
			record.Payload, err = mergeThreadPayload(old, record.Payload)
			if err != nil {
				return fmt.Errorf("thread %q merge observed payload: %w", record.ThreadID, err)
			}
			record.UpdateOnlyAgent = old.Agent
			record.Expected = routerstore.SnapshotThread(old)
			if t := reg.Threads[record.ThreadID]; t != nil && t.RetirementReceipt != nil {
				record.RetireWithReceipt = true
			}
		} else {
			// A row absent from the observed snapshot must not replace a
			// concurrently registered thread, even with a later timestamp.
			record.CreateOnly = true
		}
		applied, err := store.UpsertThreadCAS(record)
		if err != nil {
			return err
		}
		if !applied && lost == nil {
			lost = fmt.Errorf("thread %q mutation %w", record.ThreadID, ErrLostLifecycleFence)
		}
	}
	for id, old := range reg.baseline {
		if _, ok := reg.Threads[id]; !ok {
			if !ownsRecordHost(old.Host, selfHost) {
				continue // another host's terminal record — its owner/reaper prunes it, not us
			}
			deleted, err := store.DeleteThreadCAS(id, old.Status, old.LastSeenAt, selfHost)
			if err != nil {
				return err
			}
			if !deleted && lost == nil {
				lost = fmt.Errorf("thread %q prune %w", id, ErrLostLifecycleFence)
			}
		}
	}
	return lost
}

func saveLegacyThreadRegistry(routerRoot string, reg *ThreadRegistry) error {
	return saveLegacyThreadRegistryWithACL(routerRoot, reg, legacyNoExtendedACL)
}

func saveLegacyThreadRegistryWithACL(routerRoot string, reg *ThreadRegistry, noACL func(*os.File) bool) error {
	// Preserve unknown fields on every loaded row and the outer envelope. JSON
	// formatting can change; the receipt separately retains exact prior bytes.
	envelope := make(map[string]json.RawMessage, len(reg.legacyEnvelope)+1)
	for key, raw := range reg.legacyEnvelope {
		envelope[key] = raw
	}
	rows := make(map[string]json.RawMessage, len(reg.Threads))
	for id, thread := range reg.Threads {
		if thread == nil {
			rows[id] = json.RawMessage("null")
			continue
		}
		payload, err := json.Marshal(thread)
		if err != nil {
			return fmt.Errorf("marshal thread %q: %w", id, err)
		}
		if raw := reg.legacyRaw[id]; len(raw) != 0 && !bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			payload, err = mergeLegacyThreadPayload(raw, payload)
			if err != nil {
				return fmt.Errorf("preserve legacy thread %q: %w", id, err)
			}
		}
		rows[id] = payload
	}
	key := reg.legacyThreadsKey
	if key == "" {
		key = "threads"
	}
	var err error
	envelope[key], err = json.Marshal(rows)
	if err != nil {
		return fmt.Errorf("marshal legacy rows: %w", err)
	}
	data, err := json.MarshalIndent(envelope, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal threads.json: %w", err)
	}
	tmp, err := os.CreateTemp(routerRoot, ".threads.json-*")
	if err != nil {
		return fmt.Errorf("create temp threads.json: %w", err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	defer func() { _ = tmp.Close() }()
	// Keep the existing POSIX identity and permission bits together: preserving
	// group bits under a different group could otherwise grant new access.
	// New files are private.
	mode := os.FileMode(0o600)
	var original *os.File
	info, err := os.Lstat(threadsPath(routerRoot))
	if err == nil {
		if !info.Mode().IsRegular() {
			return errors.New("threads.json is not a regular file")
		}
		fd, openErr := unix.Open(threadsPath(routerRoot), unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
		if openErr != nil {
			return fmt.Errorf("open threads.json before save: %w", openErr)
		}
		original = os.NewFile(uintptr(fd), "threads.json")
		defer func() { _ = original.Close() }()
		observed, statErr := original.Stat()
		if statErr != nil || !os.SameFile(info, observed) {
			return errors.New("threads.json changed while opening")
		}
		info = observed
		if info.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 {
			return errors.New("threads.json special mode bits cannot be preserved")
		}
		if !noACL(original) {
			return errors.New("threads.json ACL present or unverifiable")
		}
		if !legacyNoExtendedAttributes(original) {
			return errors.New("threads.json extended attributes present or unverifiable")
		}
		mode = info.Mode().Perm()
		oldStat, ok := info.Sys().(*syscall.Stat_t)
		if !ok {
			return errors.New("threads.json ownership unavailable")
		}
		tmpInfo, statErr := tmp.Stat()
		if statErr != nil {
			return fmt.Errorf("stat temp threads.json: %w", statErr)
		}
		tmpStat, ok := tmpInfo.Sys().(*syscall.Stat_t)
		if !ok {
			return errors.New("temp threads.json ownership unavailable")
		}
		if tmpStat.Uid != oldStat.Uid || tmpStat.Gid != oldStat.Gid {
			if err := tmp.Chown(int(oldStat.Uid), int(oldStat.Gid)); err != nil {
				return fmt.Errorf("preserve threads.json ownership: %w", err)
			}
			updated, statErr := tmp.Stat()
			if statErr != nil {
				return fmt.Errorf("verify temp threads.json ownership: %w", statErr)
			}
			stat, ok := updated.Sys().(*syscall.Stat_t)
			if !ok || stat.Uid != oldStat.Uid || stat.Gid != oldStat.Gid {
				return errors.New("temp threads.json ownership mismatch")
			}
		}
		current, readErr := io.ReadAll(original)
		if readErr != nil {
			return fmt.Errorf("read threads.json before save: %w", readErr)
		}
		if err := validateLegacyJSON(current); err != nil {
			return fmt.Errorf("parse threads.json before save: %w", err)
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("stat threads.json: %w", err)
	}
	// Creation can inherit an ACL granting read access despite mode 0600.
	// Refuse before placing registry bytes in the staged file.
	if !noACL(tmp) {
		return errors.New("temp threads.json ACL present or unverifiable")
	}
	if !legacyNoExtendedAttributes(tmp) {
		return errors.New("temp threads.json extended attributes present or unverifiable")
	}
	if _, err := tmp.Write(data); err != nil {
		return fmt.Errorf("write temp threads.json: %w", err)
	}
	if err := tmp.Chmod(mode); err != nil {
		return fmt.Errorf("chmod temp threads.json: %w", err)
	}
	if !noACL(tmp) {
		return errors.New("temp threads.json ACL present or unverifiable")
	}
	if !legacyNoExtendedAttributes(tmp) {
		return errors.New("temp threads.json extended attributes present or unverifiable")
	}
	currentInfo, statErr := os.Lstat(threadsPath(routerRoot))
	if original == nil {
		if !os.IsNotExist(statErr) {
			return errors.New("threads.json appeared before replacement")
		}
	} else {
		if statErr != nil || !os.SameFile(info, currentInfo) || currentInfo.Mode() != info.Mode() || !noACL(original) || !legacyNoExtendedAttributes(original) {
			return errors.New("threads.json changed or ACL became unverifiable before replacement")
		}
		before, ok := info.Sys().(*syscall.Stat_t)
		after, afterOK := currentInfo.Sys().(*syscall.Stat_t)
		if !ok || !afterOK || before.Uid != after.Uid || before.Gid != after.Gid {
			return errors.New("threads.json ownership changed before replacement")
		}
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp threads.json: %w", err)
	}
	if err := os.Rename(tmpPath, threadsPath(routerRoot)); err != nil {
		return fmt.Errorf("replace threads.json: %w", err)
	}
	return nil
}

// A replacement cannot preserve arbitrary xattrs. Refuse when any are visible
// or listing is unavailable; this does not claim visibility of every security
// label under every filesystem or access policy.
func legacyNoExtendedAttributes(f *os.File) bool {
	n, err := unix.Flistxattr(int(f.Fd()), nil)
	return err == nil && n == 0
}

// threadTimestamp is the SQLite lifecycle ordering key. Normalize offsets here
// so every caller emits UTC with exactly nine fractional digits, including zero.
func threadTimestamp(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000000000Z07:00")
}

func threadRecords(reg *ThreadRegistry) ([]routerstore.ThreadRecord, error) {
	records := make([]routerstore.ThreadRecord, 0, len(reg.Threads))
	for id, thread := range reg.Threads {
		if thread == nil {
			continue
		}
		payload, err := json.Marshal(thread)
		if err != nil {
			return nil, fmt.Errorf("marshal store thread %q: %w", id, err)
		}
		if raw := reg.legacyRaw[id]; len(raw) != 0 && !bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			payload, err = mergeLegacyThreadPayload(raw, payload)
			if err != nil {
				return nil, fmt.Errorf("preserve imported thread %q: %w", id, err)
			}
		}
		// Origin host travels with the record; the local name only fills a
		// legacy thread that never recorded one (SSA 2026-09-10).
		host := thread.Host
		if host == "" {
			var err error
			host, err = routerstore.ThreadOwnerHost()
			if err != nil {
				return nil, err
			}
		}
		records = append(records, routerstore.ThreadRecord{ThreadID: id, Agent: thread.AgentID, Status: string(thread.Status), LastSeenAt: threadTimestamp(thread.LastSeenAt), Payload: payload, Host: host})
	}
	return records, nil
}

func openThreadStore() (routerstore.Store, error) {
	store, err := routerstore.Resolve()
	if err != nil {
		return nil, fmt.Errorf("open thread store: %w", err)
	}
	return store, nil
}

// NewThreadID returns a short opaque thread identifier.
func NewThreadID() string {
	var b [8]byte
	if _, err := cryptorand.Read(b[:]); err != nil {
		// Fallback to time-based ID if entropy is unavailable.
		return fmt.Sprintf("thr-%d", time.Now().UnixNano())
	}
	return "thr-" + hex.EncodeToString(b[:])
}

// RegisterThread upserts a thread record. If t.ThreadID is empty, a new ID
// is generated and stored on t before saving.
func RegisterThread(routerRoot string, t *Thread) (*Thread, error) {
	if t == nil {
		return nil, fmt.Errorf("thread is nil")
	}
	if t.EnsureCompatible && !routercfg.StoreWake() {
		return nil, fmt.Errorf("compatible registration requires the normal canonical CAS mode; explicit legacy mode is not overridden")
	}
	if t.AgentID == "" {
		return nil, fmt.Errorf("agent_id is required")
	}
	if t.Surface == "" {
		return nil, fmt.Errorf("surface is required")
	}
	ownerHost, hostErr := routerstore.ThreadOwnerHost()
	if hostErr != nil {
		return nil, hostErr
	}
	if strings.TrimSpace(os.Getenv(routerstore.EnvCloudHost)) != "" && t.Host != "" && t.Host != ownerHost {
		return nil, fmt.Errorf("cloud thread host differs from scoped executor identity")
	}
	if t.Host == "" {
		t.Host = ownerHost
	}
	// Capture native identity once, not on each contention retry.
	if t.MachineID == "" {
		t.MachineID = MachineID()
	}
	if t.StartTime == "" && t.PID >= minAgentPID {
		t.StartTime = PIDStartTimeOf(t.PID)
	}
	return registerThreadRetry(routerRoot, t, registerLoader(t), SaveThreadRegistry)
}

// registerLoader is the read a registration needs. A pinned ThreadID touches only its own row (the
// cross-lane guard, the compatible-ensure check, the contention re-check), so it reads that row alone.
// An unpinned registration runs the session/PID reuse scans, which only ever adopt a live row (terminal
// rows are skipped and suspended ones refused), so it reads the non-terminal rows, never the history.
func registerLoader(t *Thread) func(string) (*ThreadRegistry, error) {
	if t.ThreadID != "" {
		id := t.ThreadID
		return func(root string) (*ThreadRegistry, error) { return loadThreadRegistryOne(root, id) }
	}
	return loadRegistrationRegistry
}

// loadRegistrationRegistry reads the non-terminal rows into a registry that SaveThreadRegistry accepts: a
// save only upserts changed rows and only deletes baseline rows missing from Threads, and the baseline
// holds exactly the rows loaded, so no unloaded terminal row can be touched. An empty live set falls back
// to the full load so the one-time legacy import (store has no rows at all) is unchanged.
func loadRegistrationRegistry(routerRoot string) (*ThreadRegistry, error) {
	if !routercfg.StoreWake() {
		return LoadThreadRegistry(routerRoot)
	}
	store, err := openThreadStore()
	if err != nil {
		return nil, err
	}
	defer store.Close()
	reg, err := loadLiveThreadRegistryStoreContext(context.Background(), store)
	if err != nil {
		return nil, err
	}
	if len(reg.Threads) == 0 {
		return loadThreadRegistryStoreContextWithImport(context.Background(), routerRoot, store, true)
	}
	reg.liveOnly = false
	return reg, nil
}

// CompactTerminalThreads removes terminal (closed/reaped) records older than TerminalRetention that this
// host owns. It is the compaction that used to ride on every unpinned registration (so every session
// start paid a full-history read for it); the supervisor now runs it once a day. Same predicate, same
// save path, same retirement fences: only the place and the cadence changed.
func CompactTerminalThreads(routerRoot string, now time.Time) (int, error) {
	var n int
	err := retryOnLostFenceErr(func() error {
		reg, err := LoadThreadRegistry(routerRoot)
		if err != nil {
			return err
		}
		n = reg.PruneClosed(now, TerminalRetention)
		if n == 0 {
			return nil
		}
		return getSaveThreadRegistryFn()(routerRoot, reg)
	})
	return n, err
}

// RunThreadCompactionDuty is the supervisor duty wrapper for CompactTerminalThreads.
func RunThreadCompactionDuty(routerRoot, _ string) error {
	_, err := CompactTerminalThreads(routerRoot, time.Now().UTC())
	return err
}

// RegisterOwnThread is RegisterThread for a resident caller that re-registers the one thread it
// already owns on a timer (the Horus supervisor, every tick). t.ThreadID must be set. It reads only
// that thread's own row (GetThreadRecord) instead of the ~7 MB whole-registry history, and keeps
// the same identity guards and CAS fence. What it skips is RegisterThread's opportunistic compaction
// of old terminal rows, which still runs on every unpinned registration (any session start) and in
// the prune verb. With no ThreadID it falls back to RegisterThread.
func RegisterOwnThread(routerRoot string, t *Thread) (*Thread, error) {
	if t != nil {
		t.ownRowOnly = true
	}
	return RegisterThread(routerRoot, t)
}

// Retry only re-derived CAS mutations; never replay a previously saved delta.
func registerThreadRetry(root string, input *Thread, load func(string) (*ThreadRegistry, error), save func(string, *ThreadRegistry) error) (*Thread, error) {
	intent := *input
	intent.Watches = append([]string(nil), input.Watches...)
	mintID := NewThreadID()
	var selected *Thread
	var selectedExisted bool
	var out *Thread
	err := retryOnLostFenceErr(func() error {
		reg, err := load(root)
		if err != nil {
			return err
		}
		if intent.EnsureCompatible {
			if intent.ThreadID == "" || intent.SessionID == "" || intent.MachineID == "" || intent.StartTime == "" {
				return fmt.Errorf("compatible registration requires exact session/native identity")
			}
			if existing := reg.Threads[intent.ThreadID]; existing != nil {
				if !compatibleRegistration(existing, &intent) {
					return fmt.Errorf("registration target is occupied by a conflicting or retired binding")
				}
				if existing.Status == ThreadStatusQuarantined {
					announce := releaseQuarantine(existing, "proved alive")
					existing.LastSeenAt = time.Now().UTC()
					if err := save(root, reg); err != nil {
						return err
					}
					announce()
				}
				copy := *existing
				copy.Watches = append([]string(nil), existing.Watches...)
				out = &copy
				return nil // exact duplicate: no overwrite, timestamp or compaction
			}
			reg.createOnly = map[string]bool{intent.ThreadID: true}
		}
		if selected != nil && reg.Threads[selected.ThreadID] == nil && routercfg.StoreWake() {
			// A live-only load omits a row that went terminal mid-contention: read that one row so the
			// retired/disappeared checks below see exactly what a full load showed.
			one, oneErr := loadThreadRegistryOne(root, selected.ThreadID)
			if oneErr != nil {
				return oneErr
			}
			if row := one.Threads[selected.ThreadID]; row != nil {
				reg.Threads[selected.ThreadID] = row
				if reg.baseline == nil {
					reg.baseline = map[string]routerstore.ThreadRecord{}
				}
				reg.baseline[selected.ThreadID] = one.baseline[selected.ThreadID]
			}
		}
		if selected != nil {
			current := reg.Threads[selected.ThreadID]
			if current == nil && selectedExisted {
				return fmt.Errorf("registration target disappeared during contention")
			}
			if current != nil && (current.Status.IsTerminal() || current.Status == ThreadStatusSuspended) {
				return fmt.Errorf("registration target changed or retired during contention")
			}
			if current != nil && (current.AgentID != selected.AgentID || current.Host != selected.Host || current.MachineID != selected.MachineID || current.Surface != selected.Surface || current.SessionID != selected.SessionID || current.PID != selected.PID || current.StartTime != selected.StartTime) {
				return fmt.Errorf("registration target identity changed during contention")
			}
		}
		attempt := intent
		attempt.Watches = append([]string(nil), intent.Watches...)
		baselines := make(map[string]Thread, len(reg.Threads))
		for id, row := range reg.Threads {
			if row != nil {
				baselines[id] = *row
			}
		}
		reuseID := ""
		if selected != nil {
			reuseID = selected.ThreadID
		}
		out, err = registerThreadAttempt(root, &attempt, reg, mintID, reuseID, save)
		if errors.Is(err, ErrLostLifecycleFence) && out != nil && selected == nil {
			if baseline, ok := baselines[out.ThreadID]; ok {
				selected = &baseline
				selectedExisted = true
			} else {
				copy := *out
				selected = &copy
			}
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	*input = *out
	return out, nil
}

func compatibleRegistration(existing, intent *Thread) bool {
	return !existing.Status.IsTerminal() && existing.Status != ThreadStatusSuspended &&
		existing.ThreadID == intent.ThreadID &&
		existing.AgentID == intent.AgentID && existing.SessionID == intent.SessionID &&
		existing.Host == intent.Host && existing.MachineID == intent.MachineID &&
		existing.Surface == intent.Surface && existing.PID == intent.PID && existing.StartTime == intent.StartTime &&
		existing.Repo == intent.Repo && existing.Workstream == intent.Workstream &&
		existing.WakeMechanism == intent.WakeMechanism && existing.CurrentItem == intent.CurrentItem &&
		slices.Equal(existing.Watches, intent.Watches)
}

func registerThreadAttempt(routerRoot string, t *Thread, reg *ThreadRegistry, mintID, reuseID string, save func(string, *ThreadRegistry) error) (*Thread, error) {
	now := time.Now().UTC()

	// Compaction of terminal (closed/reaped) records older than TerminalRetention (PR #25, A28 residue)
	// now runs in CompactTerminalThreads (a daily supervisor duty): an unpinned registration loads only
	// the non-terminal rows, so there is nothing for it to compact here. The call stays for the pinned
	// one-row path, where it keeps an expired terminal row for the pinned id out of the guards below.
	reg.PruneClosed(now, TerminalRetention)

	// Idempotent registration: if the caller did not pin a ThreadID but this
	// (agent_id, pid) already has a LIVE (non-terminal) record, reuse it instead
	// of minting a new thread + heartbeat loop. Without this, every register/
	// discover call for the same session spawned a duplicate record and a
	// duplicate caffeinate loop — 150+ loops for ~10 live PIDs, all waking each
	// minute. One live session → one thread.
	// Capture the composite-identity discriminator once (ADR-024 Amendment 1):
	// the OS start signature of this PID. Empty on legacy callers / unsupported
	// platforms, which keeps the bare-PID behavior.
	newStart := t.StartTime

	// Session-keyed reuse path (app-hosted surfaces, e.g. Claude Code desktop).
	// App-hosted sessions have no durable PID — each hook fire gets a fresh OS
	// process. The stable identity is the session_id (CLAUDE_CODE_SESSION_ID),
	// which is constant across all turns of one conversation. If the caller
	// provides one, search for an existing LIVE record keyed on (session_id,
	// surface) and renew it instead of minting. This is what structurally bounds
	// the pile: one record per (session_id, surface) is now impossible to exceed.
	if t.ThreadID == "" && t.SessionID != "" {
		for _, existing := range reg.Threads {
			if existing == nil || (reuseID != "" && existing.ThreadID != reuseID) {
				continue
			}

			// A shared session or PID is not authority to adopt another host.
			if (existing.Host != "" && t.Host != "" && existing.Host != t.Host) ||
				(existing.MachineID != "" && t.MachineID != "" && existing.MachineID != t.MachineID) {
				continue
			}
			// Identity: (session_id, surface, agent_id). AgentID is required so that
			// two lanes registering from the same Claude session (same ambient
			// CLAUDE_CODE_SESSION_ID) cannot adopt each other's records — e.g.
			// `sirsi thread register --agent claude-deck` run inside a claude-home
			// session must mint a fresh record, not renew claude-home's. Without
			// this guard, the incoming watches are re-scoped onto the EXISTING
			// agent's id via normalizeWatches(existing.AgentID, ...), silently
			// corrupting the record while returning apparent success (see #444).
			if existing.SessionID != t.SessionID || existing.Surface != t.Surface || existing.AgentID != t.AgentID {
				continue
			}
			if existing.Status.IsTerminal() || existing.Status == ThreadStatusSuspended {
				continue
			}
			// Stale is intentionally reusable here: a stale session-keyed record is
			// a live conversation that has simply gone quiet between turns (no hook
			// fire). Renewing it is exactly the lease semantics — the session is
			// still alive; only its last_seen_at has drifted. Terminal and suspended
			// are the only non-renewable states (checked above).
			//
			// Found the live record for this session — renew the lease.
			existing.LastSeenAt = now
			announce := releaseQuarantine(existing, "proved alive")
			if existing.MachineID == "" {
				existing.MachineID = t.MachineID
			}
			// Carry forward the caller's PID as optional evidence (may vary
			// turn-to-turn on app-hosted surfaces; the session_id is the
			// true identity, so PID is evidence-only, not the key).
			if t.PID >= minAgentPID {
				// PID and OS start describe one process. A changed PID must not
				// inherit a signature belonging to the old process, even if the
				// new signature is unavailable. Preserve known same-PID evidence.
				if existing.PID != t.PID || newStart != "" {
					existing.StartTime = newStart
				}
				existing.PID = t.PID
			}
			if t.CurrentItem != "" {
				existing.CurrentItem = t.CurrentItem
			}
			if len(t.Watches) > 0 {
				existing.Watches = normalizeWatches(existing.AgentID, t.Watches)
			}
			if t.Workstream != "" {
				existing.Workstream = t.Workstream
			}
			if t.WakeMechanism != "" {
				existing.WakeMechanism = t.WakeMechanism
			}
			if t.Repo != "" {
				existing.Repo = t.Repo
			}
			// RAISE-only (never clear). A resident consumer publishes its own
			// capability by re-registering (A27/A33 follow-up to PR #389), and
			// that must land on the record the reuse path returns — otherwise
			// the flag is silently dropped for exactly the long-lived workers
			// it exists for. Clearing is NOT the inverse: credit lapses by
			// going stale in the armed predicate, so a bare heartbeat-style
			// re-register must not wipe a capability already proven.
			if t.ConsumerCapable {
				existing.ConsumerCapable = true
			}
			if err := save(routerRoot, reg); err != nil {
				return existing, err
			}
			announce()
			return existing, nil
		}
	}

	if t.ThreadID == "" && t.PID >= minAgentPID {
		for id, existing := range reg.Threads {
			if existing == nil || (reuseID != "" && existing.ThreadID != reuseID) {
				continue
			}

			// A shared session or PID is not authority to adopt another host.
			if (existing.Host != "" && t.Host != "" && existing.Host != t.Host) ||
				(existing.MachineID != "" && t.MachineID != "" && existing.MachineID != t.MachineID) {
				continue
			}
			// Several real provider sessions can share one durable host PID.
			// PID fallback must not undo the session/surface check above, or a
			// helper can overwrite its parent's metadata and receive its thread.
			// Two legacy empty-session records still deduplicate normally.
			if existing.SessionID != t.SessionID || existing.Surface != t.Surface {
				continue
			}
			// ADR-025: a suspended record must NOT be revived by the live
			// fast-path — resuming is an explicit transition (`thread resume`)
			// that restores the payload + re-arms the watcher. Skip it here so
			// register mints a fresh thread rather than silently reactivating a
			// suspended one without restoring its continuation state.
			if existing.AgentID == t.AgentID && existing.PID == t.PID &&
				!existing.Status.IsTerminal() && existing.Status != ThreadStatusSuspended {
				// (pid, start_time) composite (ADR-024 Amendment 1): only reuse
				// when the start signatures agree (or either is unknown). A
				// mismatch means the OS recycled this PID onto a DIFFERENT
				// process — adopting the stale record would resurrect a dead
				// thread, so mint a fresh one instead.
				// An offset-shaped gap is the same process printed under another
				// local zone: adopt. Any other gap is a recycled PID: mint fresh.
				if existing.StartTime != "" && newStart != "" && existing.StartTime != newStart &&
					!legacyStartMismatchAmbiguous(existing.StartTime, newStart) {
					continue
				}
				existing.LastSeenAt = now
				announce := releaseQuarantine(existing, "proved alive")
				if existing.MachineID == "" {
					existing.MachineID = t.MachineID // backfill legacy record in place
				}
				if t.CurrentItem != "" {
					existing.CurrentItem = t.CurrentItem
				}
				// REPLACE-when-non-empty (claude-home design call, 2026-06-19): a
				// re-register with a non-empty declaration AUTHORITATIVELY re-states
				// the live thread's watches/metadata. This fixes the bug where new
				// --watch values were silently dropped on the reuse path (codex-home,
				// item 133134) AND lets an agent NARROW its watch set — "re-register
				// tightens the live declaration." An empty incoming field is a bare
				// heartbeat-style register and must NOT wipe the existing value.
				// (Union was rejected: it accretes watches forever and can never narrow.)
				if len(t.Watches) > 0 {
					existing.Watches = normalizeWatches(existing.AgentID, t.Watches)
				}
				if t.Workstream != "" {
					existing.Workstream = t.Workstream
				}
				if t.WakeMechanism != "" {
					existing.WakeMechanism = t.WakeMechanism
				}
				if t.Repo != "" {
					existing.Repo = t.Repo
				}
				// RAISE-only — see the session-keyed branch above. A resident
				// worker is PID-backed, so this is the path its re-register
				// actually takes. This matters on PROMOTION: the first record
				// for a PID may have been minted without the capability (a
				// plain register, or a restart that raced the declaration), and
				// without this the worker could never publish it afterwards.
				if t.ConsumerCapable {
					existing.ConsumerCapable = true
				}
				if err := save(routerRoot, reg); err != nil {
					return existing, err
				}
				announce()
				_ = id
				return existing, nil
			}
		}
	}

	// Cross-lane identity guard (owner directive 2026-08-03; identity tuple is
	// (thread_id, agent_id, workstream, watches, durable-host), not a shared repo
	// or OS process family). A pinned ThreadID that already belongs to a DIFFERENT
	// agent must never be relabeled/adopted — one thread ID belongs to one lane for
	// life. Without this, a caller pinning another lane's ID (e.g. codex-inference
	// pinning codex-home's `019f8fc4-…`) would silently overwrite the owner's record
	// below. A mismatched identity is a blocker to route to the owner, not a repair.
	if t.ThreadID != "" {
		if existing, ok := reg.Threads[t.ThreadID]; ok && existing != nil && existing.AgentID != t.AgentID {
			return nil, fmt.Errorf("thread %q is bound to agent %q; refusing to register it as %q (cross-lane identity adoption is prohibited)", t.ThreadID, existing.AgentID, t.AgentID)
		}
		if existing := reg.Threads[t.ThreadID]; existing != nil && (existing.SessionID != t.SessionID || existing.Surface != t.Surface) {
			return nil, fmt.Errorf("thread %q belongs to a different provider session or surface; refusing identity adoption", t.ThreadID)
		}
	}

	if t.ThreadID == "" {
		t.ThreadID = mintID
	}
	if t.StartTime == "" {
		t.StartTime = newStart
	}
	announce := func() {}
	if prev := reg.Threads[t.ThreadID]; prev != nil && prev.Status == ThreadStatusQuarantined {
		announce = releaseQuarantine(prev, "proved alive") // pinned re-register of a parked thread: keep its start time
		if t.StartedAt.IsZero() {
			t.StartedAt = prev.StartedAt
		}
	}
	if t.StartedAt.IsZero() {
		t.StartedAt = now
	}
	t.LastSeenAt = now
	if t.Status == "" {
		t.Status = ThreadStatusActive
	}
	// normalizeWatches puts self first + dedupes, so empty input → just [self] and a
	// declaration omitting self still watches its own inbox (the A27 contract).
	t.Watches = normalizeWatches(t.AgentID, t.Watches)

	reg.Threads[t.ThreadID] = t
	if err := save(routerRoot, reg); err != nil {
		return t, err
	}
	announce()
	return t, nil
}

// normalizeWatches returns the watch set with the thread's OWN agent id FIRST,
// then the declared watches stable-de-duped with blank/whitespace entries dropped.
// Every thread watches its own inbox (A27), so self is GUARANTEED present and
// primary even when a register/re-register declares only other agents — that
// self-watch is the precursor honest liveness depends on (codex-validated #76
// follow-up: a thread that doesn't watch its own inbox can never be truthfully
// "armed"). A blank agentID is ignored. Used on both the mint and reuse paths.
func normalizeWatches(agentID string, watches []string) []string {
	seen := make(map[string]struct{}, len(watches)+1)
	out := make([]string, 0, len(watches)+1)
	add := func(w string) {
		w = strings.TrimSpace(w)
		if w == "" {
			return
		}
		if _, ok := seen[w]; ok {
			return
		}
		seen[w] = struct{}{}
		out = append(out, w)
	}
	add(agentID) // self FIRST — the inbox a thread must always watch
	for _, w := range watches {
		add(w)
	}
	return out
}

// HeartbeatThread updates LastSeenAt and optionally status/current_item/last_error.
type HeartbeatUpdate struct {
	Status      ThreadStatus
	CurrentItem *string
	LastError   *string
	// Lane, when non-nil, REPLACES the thread's published lane state.
	Lane *LaneState
	// ExpectedPID/ExpectedStart fence a resident observer to its actual native
	// runtime. Ordinary callers leave both zero; wake controllers supply both.
	ExpectedPID   int
	ExpectedStart string
}

// ErrHeartbeatThreadUnavailable means this exact observer no longer owns a
// live registration. It is distinct from a transient store/transport failure.
var ErrHeartbeatThreadUnavailable = errors.New("heartbeat registration unavailable")

// ErrLiveWakeController prevents a short-lived consumer from closing the
// still-running launchagent controller whose router identity it was handed.
// This is an accident guard; normal service/host authorization is unchanged.
var ErrLiveWakeController = errors.New("live wake controller must close its own registration")

// Heartbeat updates a thread's last_seen_at and optional fields.
// Returns the updated thread, or an error if the thread is unknown.
//
// Retries on a lost lifecycle fence (same class as setThreadConsumerCapable,
// PR #619): Heartbeat is the single highest-frequency registry mutator —
// every registered wake loop calls it once per cycle (A27) — so under
// fleet-wide write contention an unretried CAS loss here is not a rare edge
// case, it is a retry storm: the same lane logging "mutation lost lifecycle
// fence" on every tick (65x in one lane's log on 2026-10-05) because the
// write was never retried, just surfaced as a hard failure. The mutation is
// re-derived from a fresh load every attempt (same shape retryOnLostFenceErr
// requires).
func Heartbeat(routerRoot, threadID string, upd HeartbeatUpdate) (*Thread, error) {
	return heartbeatWithRegistry(routerRoot, threadID, upd, loadThreadRegistryOne, SaveThreadRegistry)
}

func heartbeatWithRegistry(routerRoot, threadID string, upd HeartbeatUpdate, load func(string, string) (*ThreadRegistry, error), save func(string, *ThreadRegistry) error) (*Thread, error) {
	if threadID == "" {
		return nil, fmt.Errorf("thread_id is required")
	}
	var t *Thread
	err := retryOnLostFenceErr(func() error {
		reg, err := load(routerRoot, threadID)
		if err != nil {
			return err
		}
		cur, ok := reg.Threads[threadID]
		if !ok {
			return fmt.Errorf("thread %q not registered: %w", threadID, ErrHeartbeatThreadUnavailable)
		}
		if upd.ExpectedPID > 0 && (cur.PID != upd.ExpectedPID || cur.StartTime != upd.ExpectedStart) {
			return fmt.Errorf("thread %q belongs to a different native runtime: %w", threadID, ErrHeartbeatThreadUnavailable)
		}
		// reaped-is-terminal: a closed/reaped record must never be revived by a
		// late heartbeat. Refusing the write here is what stops a dead PID from
		// reappearing as `active` with a fresh last_seen_at while still carrying
		// `last_error: reaped`. Reopening requires a new registration (new ID).
		if cur.Status.IsTerminal() {
			return fmt.Errorf("thread %q is %s and cannot be revived by heartbeat (last_error=%q); register a new thread to resume: %w", threadID, cur.Status, cur.LastError, ErrHeartbeatThreadUnavailable)
		}
		// ADR-025: suspended is resumable but NOT live. A heartbeat must not
		// revive it or refresh last_seen_at — that would mask a session that
		// has actually ended. Restoring requires the explicit resume transition.
		if cur.Status == ThreadStatusSuspended {
			return fmt.Errorf("thread %q is suspended and cannot heartbeat; run `sirsi thread resume --thread %s` to restore it", threadID, threadID)
		}
		cur.LastSeenAt = time.Now().UTC()
		announce := releaseQuarantine(cur, "proved alive")
		if upd.Status != "" {
			cur.Status = upd.Status
		}
		if upd.CurrentItem != nil {
			cur.CurrentItem = *upd.CurrentItem
		}
		if upd.LastError != nil {
			cur.LastError = *upd.LastError
		}
		if upd.Lane != nil {
			l := *upd.Lane
			l.PublishedAt = cur.LastSeenAt
			cur.Lane = &l
		}
		if err := save(routerRoot, reg); err != nil {
			return err
		}
		announce()
		t = cur
		return nil
	})
	if err != nil {
		return nil, err
	}
	return t, nil
}

// CloseThread marks a thread closed (does not delete it; callers may prune).
func CloseThread(routerRoot, threadID string) (*Thread, error) {
	return closeThreadWithRegistry(routerRoot, threadID, loadThreadRegistryOne, SaveThreadRegistry)
}

func closeThreadWithRegistry(routerRoot, threadID string, load func(string, string) (*ThreadRegistry, error), save func(string, *ThreadRegistry) error) (*Thread, error) {
	reg, err := load(routerRoot, threadID)
	if err != nil {
		return nil, err
	}
	t, ok := reg.Threads[threadID]
	if !ok {
		return nil, fmt.Errorf("thread %q not registered", threadID)
	}
	if t.Status.IsTerminal() {
		return t, nil // retain the original terminal verdict and timestamp
	}
	// WakeMechanism is inherited from lane policy by ordinary bounded Ma'at
	// executors too. Only a resident observer publishes Lane state before it
	// hands its identity to a consumer. Do not turn a successful bounded run
	// into cleanup debt merely because its wrapper has not exited yet.
	if t.Lane != nil && t.Surface == surfaceWorker && t.WakeMechanism == WakeLaunchAgent &&
		t.PID >= minAgentPID && t.PID != os.Getpid() && !DeadByOSTruth(PIDStateOfThread(t)) {
		return nil, fmt.Errorf("thread %q PID %d: %w; stop that exact service through its lifecycle controller, not a consumer cleanup", threadID, t.PID, ErrLiveWakeController)
	}
	t.Status = ThreadStatusClosed
	t.LastSeenAt = time.Now().UTC()
	if err := save(routerRoot, reg); err != nil {
		return nil, err
	}
	return t, nil
}

// SuspendThread transitions a thread to the resumable suspended state (ADR-025),
// snapshotting the supplied continuation payload. It is idempotent: a thread
// already suspended is returned unchanged. A terminal (closed/reaped) thread
// cannot be suspended — terminal is final.
func SuspendThread(routerRoot, threadID string, payload *SuspendPayload) (*Thread, error) {
	if threadID == "" {
		return nil, fmt.Errorf("thread_id is required")
	}
	var out *Thread
	// Re-derived from a fresh load on every attempt, so redoing after a lost
	// fence applies the transition to the concurrent writer's result.
	err := retryOnLostFenceErr(func() error {
		reg, err := loadThreadRegistryOne(routerRoot, threadID)
		if err != nil {
			return err
		}
		t, ok := reg.Threads[threadID]
		if !ok {
			return fmt.Errorf("thread %q not registered", threadID)
		}
		if t.Status == ThreadStatusSuspended {
			out = t
			return nil // idempotent
		}
		if t.Status.IsTerminal() {
			return fmt.Errorf("thread %q is %s (terminal) and cannot be suspended", threadID, t.Status)
		}
		p := payload
		if p == nil {
			p = &SuspendPayload{}
		}
		if p.SuspendedAt.IsZero() {
			p.SuspendedAt = time.Now().UTC()
		}
		t.Status = ThreadStatusSuspended
		t.SuspendPayload = p
		t.LastSeenAt = time.Now().UTC()
		if err := getSaveThreadRegistryFn()(routerRoot, reg); err != nil {
			return err
		}
		out = t
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ResumeThread transitions a suspended thread back to active (ADR-025), clearing
// the stored payload. The returned thread RETAINS the payload in memory so the
// caller can re-surface owned items and print the resume prompt; the persisted
// record has it cleared. Errors if the thread is not suspended.
func ResumeThread(routerRoot, threadID string) (*Thread, error) {
	if threadID == "" {
		return nil, fmt.Errorf("thread_id is required")
	}
	var out *Thread
	err := retryOnLostFenceErr(func() error {
		reg, err := loadThreadRegistryOne(routerRoot, threadID)
		if err != nil {
			return err
		}
		t, ok := reg.Threads[threadID]
		if !ok {
			return fmt.Errorf("thread %q not registered", threadID)
		}
		if t.Status != ThreadStatusSuspended {
			return fmt.Errorf("thread %q is %s, not suspended; nothing to resume", threadID, t.Status)
		}
		payload := t.SuspendPayload
		t.Status = ThreadStatusActive
		t.LastSeenAt = time.Now().UTC()
		t.SuspendPayload = nil
		if routercfg.StoreWake() {
			store, err := openThreadStore()
			if err != nil {
				return err
			}
			defer store.Close()
			records, err := threadRecords(&ThreadRegistry{Threads: map[string]*Thread{threadID: t}})
			if err != nil {
				return err
			}
			old := reg.baseline[threadID]
			if old.Agent == "" || old.Agent != records[0].Agent {
				return fmt.Errorf("thread %q owner changed during resume", threadID)
			}
			records[0].Payload, err = mergeThreadPayload(old, records[0].Payload)
			if err != nil {
				return fmt.Errorf("thread %q merge observed payload: %w", threadID, err)
			}
			records[0].UpdateOnlyAgent = old.Agent
			records[0].Expected = routerstore.SnapshotThread(old)
			records[0].ResumeSuspended = true
			applied, err := store.UpsertThreadCAS(records[0])
			if err != nil {
				return err
			}
			if !applied {
				return fmt.Errorf("thread %q resume %w", threadID, ErrLostLifecycleFence)
			}
		} else if err := getSaveThreadRegistryFn()(routerRoot, reg); err != nil {
			return err
		}
		t.SuspendPayload = payload // re-attach for the caller (not persisted)
		out = t
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ReconcileReapedLookback bounds how far back a reaped record is still eligible
// for successor-minting / unrecoverable-warning during SessionStart reconciliation.
// Reaped records older than this are presumed already handled (or about to be
// pruned) and are left alone — this keeps reconciliation from re-warning forever
// about ancient post-reboot reaps.
const ReconcileReapedLookback = 24 * time.Hour

// RetroSyncFn retroactively captures memory for a thread that exited without
// syncing it, returning the resumable payload (with a fresh ThothRef) and whether
// the session transcript was still recoverable. It is injected so reconciliation
// stays pure and host-independent (Rule A16): the CLI wires it to `sirsi thoth
// sync` + an on-disk transcript check; tests stub it. For the stale-active heal
// the bool is ignored (the transcript is the live session's, always present); for
// a reaped record it gates whether a successor can be minted at all.
type RetroSyncFn func(t *Thread) (payload *SuspendPayload, transcriptAvailable bool)

// ReconcileAction names the healing transition reconciliation performed for one
// dirty-exit record.
type ReconcileAction string

const (
	// ReconcileSuspendedStale: a stale active record (the /clear / soft-exit case)
	// was healed in place — retro-synced then transitioned active→suspended.
	ReconcileSuspendedStale ReconcileAction = "suspended-stale"
	// ReconcileMintedSuccessor: a reaped (terminal) record got a NEW active
	// successor with ReapedFrom set; the reaped record stays reaped (ADR-022).
	// The successor is active so the session can heartbeat into it immediately
	// without requiring a `sirsi thread resume` first.
	ReconcileMintedSuccessor ReconcileAction = "minted-successor"
	// ReconcileUnrecoverable: a reaped record had no recoverable transcript, so no
	// successor could be minted. The caller MUST surface this visibly — memory was
	// lost, never silently.
	ReconcileUnrecoverable ReconcileAction = "warn-unrecoverable"
)

// ReconcileOutcome is one action ReconcileExits took, in declaration order.
type ReconcileOutcome struct {
	ThreadID    string          `json:"thread_id"`              // the dirty record acted on
	AgentID     string          `json:"agent_id"`               // its agent
	Action      ReconcileAction `json:"action"`                 // what healing happened
	SuccessorID string          `json:"successor_id,omitempty"` // minted active thread (minted-successor only)
}

// hasSuccessorFor reports whether a successor already exists for the given
// reaped thread id — the idempotency guard that stops every SessionStart from
// minting a fresh successor for the same reaped record.
//
// Checks both the top-level Thread.ReapedFrom (active successors, current
// shape) and the legacy SuspendPayload.ReapedFrom (suspended successors minted
// before this field moved to the top level).
func (r *ThreadRegistry) hasSuccessorFor(reapedID string) bool {
	for _, t := range r.Threads {
		if t == nil {
			continue
		}
		if t.ReapedFrom == reapedID {
			return true
		}
		if t.SuspendPayload != nil && t.SuspendPayload.ReapedFrom == reapedID {
			return true
		}
	}
	return false
}

// ReconcileExits heals the two dirty-exit shapes ADR-025 §4 defines, on this host
// (and optionally scoped to one agent — each surface heals its own lineage at its
// own SessionStart, rather than one start sweeping every agent). It is the
// authoritative gate: SessionEnd is best-effort, but this always runs at start.
//
//   - Stale active record (heartbeat quiet, never transitioned): healed IN PLACE
//     to suspended after a retro sync. It was never terminal, so this is legal —
//     ADR-022's terminal invariant is untouched.
//   - Reaped record (terminal, hard-kill case): NEVER revived. If the transcript
//     is recoverable, a new ACTIVE successor is minted with Thread.ReapedFrom set
//     so the session can heartbeat immediately without `thread resume`;
//     otherwise an unrecoverable warning is recorded for the caller to surface.
//     Idempotent via hasSuccessorFor + a recency lookback.
//
// reg is mutated in place; the caller saves it. Outcomes are returned in a
// deterministic (sorted-id) order for stable output and tests.
func ReconcileExits(reg *ThreadRegistry, host, agentFilter string, now time.Time, staleAfter time.Duration, retro RetroSyncFn) []ReconcileOutcome {
	if reg == nil || reg.Threads == nil {
		return nil
	}
	if staleAfter <= 0 {
		staleAfter = DefaultThreadStaleAfter
	}
	if retro == nil {
		retro = func(*Thread) (*SuspendPayload, bool) { return &SuspendPayload{}, false }
	}
	thisMachine := MachineID()
	// Snapshot ids: we mint successors into reg.Threads while iterating.
	ids := make([]string, 0, len(reg.Threads))
	for id := range reg.Threads {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	var outcomes []ReconcileOutcome
	for _, id := range ids {
		t := reg.Threads[id]
		if t == nil {
			continue
		}
		if host != "" && t.Host != "" && t.Host != host {
			continue // another machine's process table is unobservable here
		}
		if agentFilter != "" && t.AgentID != agentFilter {
			continue
		}

		switch {
		case t.Status == ThreadStatusReaped:
			if now.Sub(t.LastSeenAt) > ReconcileReapedLookback || reg.hasSuccessorFor(t.ThreadID) {
				continue // too old, or already healed — idempotent
			}
			_, ok := retro(t)
			if !ok {
				outcomes = append(outcomes, ReconcileOutcome{ThreadID: t.ThreadID, AgentID: t.AgentID, Action: ReconcileUnrecoverable})
				continue
			}
			// Mint an ACTIVE successor so the session can heartbeat into it
			// immediately without needing `sirsi thread resume`. A suspended
			// successor was the root cause of the "lane-needs-you" false escalation
			// loop: heartbeat refused the suspended record, WakePass saw no armed
			// thread, and horus escalated to owner on every conduit pass.
			//
			// The successor carries no SuspendPayload (per ADR-025, that field is
			// nil for active threads). ReapedFrom on the Thread struct is the
			// idempotency key: hasSuccessorFor checks it so a second reconcile pass
			// does not mint a duplicate.
			//
			// ConsumerCapable is carried from the predecessor: it is earned at
			// runtime (set by setThreadConsumerCapable after the wake loop resolves
			// a consumer) and not derivable from Surface alone for all agents. A
			// successor minted without it silently un-earns consumer credit for
			// lanes that earned it explicitly (non-claude/codex surfaces), leaving
			// WakePass to skip the lane and repeat the false lane-needs-you loop
			// for exactly that subset.
			//
			// MachineID is carried (added in PR #596) to preserve the reaper's
			// OS-truth scope: without it the reaper's PID liveness check runs
			// against the wrong machine's process table.
			succ := &Thread{
				ThreadID:        NewThreadID(),
				AgentID:         t.AgentID,
				Surface:         t.Surface,
				Repo:            t.Repo,
				Workstream:      t.Workstream,
				Host:            t.Host,
				MachineID:       t.MachineID,
				ConsumerCapable: t.ConsumerCapable,
				StartedAt:       now,
				LastSeenAt:      now,
				Status:          ThreadStatusActive,
				ReapedFrom:      t.ThreadID}
			reg.Threads[succ.ThreadID] = succ
			outcomes = append(outcomes, ReconcileOutcome{ThreadID: t.ThreadID, AgentID: t.AgentID, Action: ReconcileMintedSuccessor, SuccessorID: succ.ThreadID})

		case t.Status.IsParked() || t.Status.IsTerminal():
			continue // parked or cleanly closed — nothing to heal

		case hasPerpetualRegistration(t):
			continue // quiet, not ended: its next heartbeat renews it

		case t.IsStale(now, staleAfter):
			// Idle is not exit. A record whose PID is still ALIVE belongs to a
			// session that simply has not fired a hook lately (a desktop session
			// sitting between prompts idles well past staleAfter). Suspending it
			// drove mint churn: the session's next hook fire found no ACTIVE
			// record for its anchor pid and minted a fresh one, so the same live
			// process cycled through thread ids every few minutes and each new id
			// read as unarmed and spawned another /loop watcher (claude-home run
			// 20260726-2013 — 6 concurrent claude-home records, two watchers still
			// heartbeating store-absent threads after 2d16h).
			//
			// OS truth is the discriminator ReapDeadThreads already uses: only a
			// gone/defunct PID proves the session ended. PIDUnknown (foreign
			// machine, unreadable table) keeps the old idle-based behavior rather
			// than pinning a record alive forever.
			if t.PID > 0 && SameMachine(t.MachineID, thisMachine) &&
				getPIDStateFn()(t.PID) == PIDAlive {
				continue // live session, just quiet — leave it active
			}
			payload, _ := retro(t) // transcript is the live session's; always present
			if payload == nil {
				payload = &SuspendPayload{}
			}
			if payload.SuspendedAt.IsZero() {
				payload.SuspendedAt = now
			}
			t.Status = ThreadStatusSuspended
			t.SuspendPayload = payload
			t.LastSeenAt = now
			outcomes = append(outcomes, ReconcileOutcome{ThreadID: t.ThreadID, AgentID: t.AgentID, Action: ReconcileSuspendedStale})
		}
	}
	return outcomes
}

// ReapedThread records one thread the reaper retired against OS truth.
type ReapedThread struct {
	ThreadID string
	AgentID  string
	PID      int
	State    PIDState // gone | defunct
}

// ReapDeadThreads retires non-terminal threads whose recorded PID is confirmed
// dead by OS truth — gone, or defunct (zombie Z). Such records are set to
// ThreadStatusReaped with a descriptive last_error; the Heartbeat guard then
// refuses to revive them. This is what stops a dead PID from re-presenting as
// `active` after a late heartbeat.
//
// The sweep is scoped to THIS machine's process table by stable machine identity
// (MachineID / SameMachine), not hostname — a record with a different machine id
// is provably foreign and left untouched. Unknown identity is treated as local
// only for the legacy per-machine registry. Threads without a PID are also handled
// (stale phantoms retire; fresh pid-less surfaces stay alive).
//
// Returns the reaped records (empty if none). The registry is saved only when
// at least one thread was reaped.
func ReapDeadThreads(routerRoot string) ([]ReapedThread, error) {
	return ReapDeadThreadsForAgent(routerRoot, "")
}

// ReapDeadThreadsForAgent restricts the existing machine-scoped sweep to agent;
// an empty agent is the existing all-agent behavior.
func ReapDeadThreadsForAgent(routerRoot, agent string) ([]ReapedThread, error) {
	return retryOnLostFence(func() ([]ReapedThread, error) {
		return reapDeadThreadsOnce(routerRoot, agent)
	})
}

// A shared registry can contain threads from every enrolled machine.
// Missing identity does not establish which process table owns a PID.
func threadReapMachineMatches(recordID, localID string, shared bool) bool {
	if shared && (recordID == "" || localID == "") {
		return false
	}
	return SameMachine(recordID, localID)
}

func reapDeadThreadsOnce(routerRoot, agent string) ([]ReapedThread, error) {
	reg, err := loadSweepRegistry(routerRoot, agent)
	if err != nil {
		return nil, err
	}
	var reaped []ReapedThread
	now := time.Now().UTC()
	thisMachine := MachineID()
	shared := routercfg.StoreWake()
	for _, t := range reg.Threads {
		if t == nil || t.Status.IsTerminal() || (agent != "" && t.AgentID != agent) {
			continue
		}
		// ADR-025: suspended is resumable, not dead. Its PID is EXPECTED to be
		// gone (the session ended cleanly), so the reaper must NOT retire it to
		// terminal `reaped` — that would destroy the recoverable continuation
		// state. Suspended leaves the OS-truth sweep untouched.
		if t.Status.IsParked() {
			continue
		}
		// Scope to THIS machine's process table by stable machine identity, not
		// hostname. A hostname is mutable across networks, so the old host-equality
		// guard treated a laptop's own older records (written under a prior name)
		// as a foreign host and NEVER reaped their dead PIDs — the root cause of a
		// 1d16h stranded inbox. A record with a DIFFERENT machine id is provably
		// foreign. The legacy id-less fallback applies only to a local registry.
		if !threadReapMachineMatches(t.MachineID, thisMachine, shared) {
			continue
		}
		// An attended session's thread lasts until it is closed. Reaping it on a
		// lease or on its old PID's death burned a thread id and left the router
		// blind to a working lane (claude-m5-compasspoint and ra, 2026-10-27).
		if hasPerpetualRegistration(t) {
			continue
		}
		// Phantom PID (<minAgentPID, i.e. 0/launchd-1) is "unverifiable" by
		// the cmdline-identity check, but PR #29 established: a stale phantom
		// heartbeat is dead — reap it. A pid-less surface (e.g. MCP server)
		// that is freshly heartbeating stays alive; only stale phantoms retire.
		// A session-keyed one has no OS-truth claim to probe, so it gets the
		// longer LeaseSessionTTL.
		if t.PID < minAgentPID {
			ttl := DefaultThreadStaleAfter
			if t.SessionID != "" {
				ttl = LeaseSessionTTL
			}
			if now.Sub(t.LastSeenAt) > ttl {
				t.Status = ThreadStatusReaped
				t.LastSeenAt = now
				if t.SessionID != "" {
					t.LastError = fmt.Sprintf("reaped: session %s lease expired (no renewal in > %s) at %s", t.SessionID, ttl, now.Format(time.RFC3339))
				} else {
					t.LastError = fmt.Sprintf("reaped: phantom PID %d stale > %s at %s", t.PID, ttl, now.Format(time.RFC3339))
				}
				reaped = append(reaped, ReapedThread{ThreadID: t.ThreadID, AgentID: t.AgentID, PID: t.PID, State: PIDUnknown})
			}
			continue
		}
		state := PIDStateOfThread(t)
		if !DeadByOSTruth(state) {
			continue
		}
		t.Status = ThreadStatusReaped
		t.LastSeenAt = now
		t.LastError = fmt.Sprintf("reaped: PID %d %s per OS truth at %s", t.PID, state, now.Format(time.RFC3339))
		reaped = append(reaped, ReapedThread{ThreadID: t.ThreadID, AgentID: t.AgentID, PID: t.PID, State: state})
	}
	byID := make(map[string]ReapedThread, len(reaped))
	for _, row := range reaped {
		byID[row.ThreadID] = row
	}
	var confirmed []ReapedThread
	err = saveSweptRowsEach(routerRoot, reg, reapedIDs(reaped), func(id string) {
		confirmed = append(confirmed, byID[id])
	})
	return confirmed, err
}

// isLiveWatcher reports whether t is a live process currently holding its
// surface: a non-suspended, non-terminal record whose PID is alive by OS truth.
// Suspended is excluded even if its PID happens to linger — it is a parked
// resting state (ADR-025), never an anchor that supersedes a sibling.
func isLiveWatcher(t *Thread) bool {
	if t == nil || t.Status.IsTerminal() || t.Status.IsParked() {
		return false
	}
	if t.PID < minAgentPID {
		return false
	}
	return !DeadByOSTruth(PIDStateOfThread(t))
}

// ReapStrayThreads enforces the ADR-024 invariant "one live watcher per
// (agent, surface, machine)". After ReapDeadThreads has retired dead-PID actives,
// any group that still has a LIVE watcher has its remaining NON-live siblings —
// superseded suspends and any leftover dead-PID stray — retired to `closed`.
// This is what bounds the ghost pile: the moment a successor session registers a
// live watcher, every prior record for that surface is provably superseded and
// swept, so a churny surface (the scheduled conduit re-registers every 15 min)
// can never accrete hundreds of tombstones.
//
// SAFETY — ADR-025 preserved: a suspended record is retired ONLY when a live
// sibling supersedes it. An un-superseded suspend (its group has NO live watcher)
// is a genuine resumable pause and is left untouched; the resume-later guarantee
// holds until a successor actually takes the surface. A live PID is NEVER retired
// (OS-truth): if two real watchers race the same surface, both survive until one
// dies — we only sweep records that are not themselves alive.
//
// NOTHING LOST — owner directive 2026-07-22: before retiring any record that
// carries salvageable state (a non-boilerplate resume prompt, owned open items,
// a thoth ref, or an in-flight current item), its continuation is inscribed to
// the Stele ledger so the state is durably captured even as the record is swept.
// Owned open items are additionally safe because the live successor shares the
// same agent inbox — they are never stranded, only recorded.
//
// Returns the retired records (empty if none). The registry is saved only when at
// least one record was retired.
func ReapStrayThreads(routerRoot string) ([]ReapedThread, error) {
	return ReapStrayThreadsForAgent(routerRoot, "")
}

// ReapStrayThreadsForAgent restricts both supersession passes to agent.
func ReapStrayThreadsForAgent(routerRoot, agent string) ([]ReapedThread, error) {
	return retryOnLostFence(func() ([]ReapedThread, error) {
		return reapStrayThreadsOnce(routerRoot, agent)
	})
}

func reapStrayThreadsOnce(routerRoot, agent string) ([]ReapedThread, error) {
	reg, err := loadSweepRegistry(routerRoot, agent)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	thisMachine := MachineID()
	shared := routercfg.StoreWake()

	type groupKey struct{ agent, surface string }
	// Pass 1: find the canonical live watcher per group (newest by last_seen).
	live := map[groupKey]*Thread{}
	for _, t := range reg.Threads {
		if t == nil || (agent != "" && t.AgentID != agent) || !threadReapMachineMatches(t.MachineID, thisMachine, shared) {
			continue
		}
		// Unknown liveness protects this record from retirement, but cannot
		// prove it is a live successor that supersedes another session.
		if !isLiveWatcher(t) || PIDStateOfThread(t) != PIDAlive {
			continue
		}
		k := groupKey{t.AgentID, t.Surface}
		if cur, ok := live[k]; !ok || t.LastSeenAt.After(cur.LastSeenAt) {
			live[k] = t
		}
	}
	if len(live) == 0 {
		return nil, nil // nothing anchors a supersession — leave every record be
	}

	// Pass 2: sweep non-live siblings of any group that has a live watcher.
	//
	// The salvage PAYLOAD is computed here, against pre-mutation state (it records
	// prior_status, which the very next line overwrites), but the Stele INSCRIPTION
	// is deferred until the save actually persists. Splitting the pure decision from
	// the side effect is exactly what Rule A16 built straySalvage/inscribeStraySalvage
	// for; this uses that seam.
	// repo is carried beside the payload rather than folded into it: the inscribed
	// map is a consumer-visible shape, and Inscribe takes repo as its own argument.
	type pendingSalvage struct {
		repo string
		data map[string]string
	}
	var (
		retired []ReapedThread
		salvage = map[string]pendingSalvage{}
	)
	for _, t := range reg.Threads {
		if t == nil || t.Status.IsTerminal() || t.Status == ThreadStatusQuarantined || (agent != "" && t.AgentID != agent) || !threadReapMachineMatches(t.MachineID, thisMachine, shared) {
			continue
		}
		anchor, ok := live[groupKey{t.AgentID, t.Surface}]
		if !ok || anchor.ThreadID == t.ThreadID || isLiveWatcher(t) {
			continue // no live anchor, this IS the anchor, or itself still live
		}
		data, hasSalvage := straySalvage(t, anchor.ThreadID)
		if hasSalvage || t.Status == ThreadStatusSuspended {
			if !hasSalvage {
				data = map[string]string{"thread_id": t.ThreadID, "superseded_by": anchor.ThreadID}
			}
			observed, ok := reg.baseline[t.ThreadID]
			source := ""
			if !ok {
				before := reg.legacyRaw[t.ThreadID]
				if len(before) == 0 {
					return nil, fmt.Errorf("thread %q has no observed source payload for retirement", t.ThreadID)
				}
				// File observations are not a store-transaction witness. Preserve
				// the exact source bytes and mark the declared origin explicitly.
				observed = routerstore.ThreadRecord{ThreadID: t.ThreadID, Agent: t.AgentID, Status: string(t.Status), LastSeenAt: threadTimestamp(t.LastSeenAt), Host: t.Host, Payload: before}
				source = "legacy-file"
			}
			receipt := &routerstore.ThreadRetirementReceipt{Source: source, ID: NewThreadID(), Before: append([]byte(nil), observed.Payload...), Observed: routerstore.SnapshotThread(observed), Repo: t.Repo, Data: data}
			t.RetirementReceipt = receipt
			data["retirement_receipt_id"] = receipt.ID
			if hasSalvage {
				salvage[t.ThreadID] = pendingSalvage{repo: t.Repo, data: data}
			}
		}
		t.Status = ThreadStatusClosed
		t.LastSeenAt = now
		t.LastError = fmt.Sprintf("retired: superseded by live watcher %s (ADR-024 one-watcher-per-surface) at %s",
			anchor.ThreadID, now.Format(time.RFC3339))
		retired = append(retired, ReapedThread{ThreadID: t.ThreadID, AgentID: t.AgentID, PID: t.PID, State: PIDStateOfThread(t)})
	}
	byID := make(map[string]ReapedThread, len(retired))
	for _, row := range retired {
		byID[row.ThreadID] = row
	}
	var confirmed []ReapedThread
	err = saveSweptRowsEach(routerRoot, reg, reapedIDs(retired), func(id string) {
		confirmed = append(confirmed, byID[id])
		if s, ok := salvage[id]; ok {
			getInscribeSalvageFn()(s.repo, s.data)
		}
	})
	return confirmed, err
}

// boilerplateResumePrompts are the auto-generated continuation strings that carry
// no salvageable work (the SessionEnd hook stamps "session ended"). A stray whose
// only state is one of these is an empty tombstone — swept without a ledger entry.
var boilerplateResumePrompts = map[string]bool{"": true, "session ended": true}

// straySalvage checks a soon-to-be-retired stray against durable memory and
// returns its salvageable continuation state, or ok=false when the record is an
// empty tombstone (nothing to save). This is the pure decision half of the
// "nothing lost" guarantee — the check runs on every reap; inscribeStraySalvage
// wraps it with the Stele side effect (Rule A16 keeps the side effect isolated
// and the predicate unit-testable without touching the ledger).
func straySalvage(t *Thread, supersededBy string) (map[string]string, bool) {
	if t == nil {
		return nil, false
	}
	p := t.SuspendPayload
	hasResume := p != nil && !boilerplateResumePrompts[strings.TrimSpace(p.ResumePrompt)] && p.ResumePrompt != ""
	hasThothRef := p != nil && p.ThothRef != ""
	hasOwned := p != nil && len(p.OwnedOpenItems) > 0
	hasCurrent := t.CurrentItem != ""
	if !hasResume && !hasThothRef && !hasOwned && !hasCurrent {
		return nil, false // checked: nothing salvageable — safe to sweep
	}
	data := map[string]string{
		"thread_id":     t.ThreadID,
		"agent":         t.AgentID,
		"surface":       t.Surface,
		"prior_status":  string(t.Status),
		"superseded_by": supersededBy,
	}
	if hasCurrent {
		data["current_item"] = t.CurrentItem
	}
	if hasResume {
		data["resume_prompt"] = p.ResumePrompt
	}
	if hasThothRef {
		data["thoth_ref"] = p.ThothRef
	}
	if hasOwned {
		data["owned_open_items"] = strings.Join(p.OwnedOpenItems, ",")
	}
	return data, true
}

// inscribeSalvage is the Stele side effect of the stray reap, injectable per Rule
// A16 so the "nothing inscribed unless it persisted" invariant is testable without
// writing to the real ledger (stele.Inscribe is a process-global singleton bound to
// $HOME, so it cannot be sandboxed per-test). Guarded per Rule A21: reaps run from
// supervisor duties, so the pointer has concurrent readers.
var (
	inscribeSalvageMu sync.RWMutex
	inscribeSalvageFn = func(repo string, data map[string]string) {
		stele.Inscribe("horus", stele.TypeThreadReap, repo, data)
	}
)

func getInscribeSalvageFn() func(string, map[string]string) {
	inscribeSalvageMu.RLock()
	defer inscribeSalvageMu.RUnlock()
	return inscribeSalvageFn
}

func setInscribeSalvageFn(fn func(string, map[string]string)) {
	inscribeSalvageMu.Lock()
	defer inscribeSalvageMu.Unlock()
	inscribeSalvageFn = fn
}

// inscribeStraySalvage (removed 2026-08-07) inscribed a stray's salvage inline,
// during the sweep loop and therefore BEFORE the save that decides whether the
// stray is retired at all. reapStrayThreadsOnce now collects the payloads and
// inscribes them only after SaveThreadRegistry persists, so the ledger records a
// reap only when a reap actually happened — and the pass became safe to retry.
// The "nothing lost" guarantee (owner directive 2026-07-22) is unchanged: the
// check still runs on every reap, and every salvageable stray still inscribes.

// IsStale reports whether a thread should be considered stale given now and
// the configured stale-after window. Closed threads are not stale.
func (t *Thread) IsStale(now time.Time, staleAfter time.Duration) bool {
	if t == nil || t.Status.IsTerminal() {
		return false
	}
	// Suspended threads are intentionally parked, not stale (ADR-025).
	if t.Status == ThreadStatusSuspended {
		return false
	}
	if staleAfter <= 0 {
		staleAfter = DefaultThreadStaleAfter
	}
	return now.Sub(t.LastSeenAt) > staleAfter
}

// SortedThreads returns thread records sorted by LastSeenAt descending.
func (r *ThreadRegistry) SortedThreads() []*Thread {
	out := make([]*Thread, 0, len(r.Threads))
	for _, t := range r.Threads {
		if t == nil {
			continue
		}
		out = append(out, t)
	}
	// Tiebreak on ThreadID. Ordering by LastSeenAt alone is NOT a total order:
	// sort.Slice is unstable, so any two threads sharing a timestamp come back in
	// arbitrary order that varies run to run. Shared timestamps are routine —
	// heartbeats land in the same second, and a fixed test clock makes every
	// record identical — so this randomly reordered the fleet board between
	// refreshes and randomly reddened CI for every PR in the repo via
	// TestStaleActiveSupervisors.
	sort.Slice(out, func(i, j int) bool {
		if !out[i].LastSeenAt.Equal(out[j].LastSeenAt) {
			return out[i].LastSeenAt.After(out[j].LastSeenAt)
		}
		return out[i].ThreadID < out[j].ThreadID
	})
	return out
}

// PruneClosed removes terminal threads (closed or reaped) older than maxAge.
// Returns the count removed.
func (r *ThreadRegistry) PruneClosed(now time.Time, maxAge time.Duration) int {
	if maxAge <= 0 {
		return 0
	}
	removed := 0
	for id, t := range r.Threads {
		if t == nil {
			delete(r.Threads, id)
			continue
		}
		if t.Status.IsTerminal() && t.RetirementReceipt == nil && now.Sub(t.LastSeenAt) > maxAge {
			delete(r.Threads, id)
			removed++
		}
	}
	return removed
}

// SuspendedRetention is the default window a suspended record is preserved before
// PruneStaleSuspended treats it as abandoned. Generous enough for the multi-day
// NOTEBOOKS "resume name" pattern, bounded enough that suspended records — which
// the reaper AND PruneClosed both intentionally skip (ADR-025) — cannot accrete
// unbounded in threads.json (the A27 write-amplification → Spotlight mds_stores
// class, dogfooded 2026-06-02: 7 orphaned pid=0 suspends from one churny session).
const SuspendedRetention = 7 * 24 * time.Hour

// PruneStaleSuspended removes suspended records (ADR-025) whose suspend time is
// older than retention — abandoned pauses that were never resumed. It is the
// retention bound that keeps ADR-025's deliberately non-prunable `suspended`
// state from accreting forever. OPT-IN by design: callers pass an explicit
// retention, so the default prune path (PruneClosed) still never touches
// suspended — the resume-later guarantee holds for any *recent* suspend. Suspend
// time is SuspendPayload.SuspendedAt when present, else LastSeenAt (the
// transition timestamp). retention<=0 is a no-op (never a blanket wipe). Returns
// the count removed.
func (r *ThreadRegistry) PruneStaleSuspended(now time.Time, retention time.Duration) int {
	if retention <= 0 {
		return 0
	}
	removed := 0
	for id, t := range r.Threads {
		if t == nil || t.Status != ThreadStatusSuspended {
			continue
		}
		ts := t.LastSeenAt
		if t.SuspendPayload != nil && !t.SuspendPayload.SuspendedAt.IsZero() {
			ts = t.SuspendPayload.SuspendedAt
		}
		if now.Sub(ts) > retention {
			delete(r.Threads, id)
			removed++
		}
	}
	return removed
}

// payloadChanged reports whether a save would change what a thread record SAYS, not merely its bytes. A
// record this process did not mutate re-encodes differently whenever another encoder wrote it: an older
// binary without a newer field, a newer one with it, or the service's answer_role carry-over (which
// re-marshals in sorted key order). Comparing bytes marked every such record dirty, so each save rewrote
// every same-host record and lost the fence on the first one a concurrent writer had just closed
// (2026-10-19: every v0.24.117 heartbeat on the M1 failed, the Ma'at gate's included).
func payloadChanged(id string, stored, next []byte) bool {
	if string(stored) == string(next) {
		return false
	}
	var t Thread
	if json.Unmarshal(stored, &t) != nil {
		return true
	}
	if t.ThreadID == "" {
		t.ThreadID = id // LoadThreadRegistry fills the id the same way
	}
	canon, err := json.Marshal(&t)
	return err != nil || string(canon) != string(next)
}
