// ADR-062 Migration step 1 (rs-01). Keep in sync with SQLiteStore.

package routerstore

import (
	"context"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/desktopcustody"

	"github.com/SirsiMaster/sirsi-pantheon/internal/maat/schedule"
)

// Store is the router ledger contract every consumer programs against.
// SQLiteStore is the in-process backend (Anubis); ADR-062 adds a Postgres
// backend and an HTTP client behind the same interface. No production code
// may depend on the concrete type.
type Store interface {
	ObserveSessionThread(context.Context) (SessionThreadObservation, error)
	LaneClaimBarrier(context.Context, LaneClaimBarrierRequest) (LaneClaimBarrierResult, error)
	TaskYieldCapabilities(agent string) (TaskYieldProtocol, error)
	YieldTaskLease(agent, taskID, token, disposition, evidenceRef, dependency string) error
	MaatDelegation(action string, req schedule.Delegation) (schedule.Delegation, error)
	MaatGetDelegation(pod string) (*schedule.Delegation, error)
	MaatAuthorityReserve(machine string, req schedule.Reservation) (schedule.ReserveResult, error)
	MaatReconcile(machine, pod string, epoch int, rows []schedule.Reservation) (int64, error)
	DesktopSleep(context.Context, desktopcustody.CustodyCall) (desktopcustody.CustodyState, error)
	CompareAndSwapState(key, expected string, exists bool, value string) (bool, error)
	MaatReserve(req schedule.Reservation, queue bool) (schedule.ReserveResult, error)
	MaatReserveMulti(reqs []schedule.Reservation) (schedule.MultiResult, error)
	MaatMutate(action, id, value string) (*schedule.Reservation, error)
	MaatRead(kind, resource string) ([]schedule.Reservation, error)
	AckItem(id string) error
	AckWakeEvent(eventID, token, ackRef string) error
	AddRequirement(title, source, sourceRef, owner string) (Requirement, error)
	// AdoptTokenMachineID binds the caller's live host token to a stable machine
	// id (ADR-067). host is injected server-side from the authenticated session.
	AdoptTokenMachineID(host, machineID string) error
	AddTask(t Task) error
	AllocateIdentifier(namespace, title, owner string) (Identifier, error)
	Backfill(items []Item) (BackfillReport, error)
	// ImportAuthorityID identifies the logical ledger for a remote import.
	ImportAuthorityID() (string, error)
	// ImportReceiptPage returns a bounded page of an import's recorded decisions.
	ImportReceiptPage(batchID string, from, limit int) (ImportReceiptPage, error)
	BindItemSession(id, session string) error
	BindTaskSession(agent, taskID, session string) error
	Block(id, token, reason string) error
	Breakers() ([]Breaker, error)
	ClaimIdentifierNumber(namespace string, number int, title, slug, owner string) (Identifier, error)
	// ClaimItem claims one exact, already-known inbox item. It preserves every
	// ClaimNext eligibility, breaker, budget, and fencing rule; the caller only
	// supplies selection, never permission to bypass the queue contract.
	ClaimItem(agent, id string, ttl time.Duration) (*Lease, error)
	ClaimNext(agent string, ttl time.Duration) (*Lease, error)
	ClaimNextTask(agent, worker, threadID string, ttl time.Duration) (*TaskLease, error)
	ClaimTask(agent, taskID, worker, threadID string, ttl time.Duration) (*TaskLease, error)
	// ResumeTaskClaim inspects or grants one evidence/CAS-bound own-lane
	// recovery lease without resetting history. Completion uses CompleteTaskLease.
	ResumeTaskClaim(ctx context.Context, req TaskResumeRequest) (TaskResumeResult, error)
	ClaimWakeEvent(ttl time.Duration) (*WakeEvent, error)
	ClaimWakeEventFor(agent string, ttl time.Duration) (*WakeEvent, error)
	ClassifyLane(agent string, wakeRoutable bool, recentWithin time.Duration) (LaneOperationalState, error)
	// ClassifyLanes is ClassifyLane for many lanes in one served call (same results, request order).
	ClassifyLanes(reqs []LaneClassifyReq, recentWithin time.Duration) ([]LaneOperationalState, error)
	Close() error
	CloseItem(id, result string) error
	// ConvertItemToTask closes an open item and adds it to agent's ledger in one transaction (convert.go).
	// actor is overwritten server-side with the authenticated session over the wire.
	ConvertItemToTask(itemID, agent, taskID, actor string) (Task, error)
	ReconcileMailboxNotice(ctx context.Context, req MailboxReconcileRequest) (MailboxReconcileResult, error)
	// RelocateTaskEvidence only relocates exact references on the authenticated
	// actor's own rows; never a task lifecycle/completion or generic update.
	RelocateTaskEvidence(ctx context.Context, req TaskEvidenceRequest) (TaskEvidenceResult, error)
	Complete(id, token, result string) error
	CompleteTaskLease(agent, taskID, token, resultRef string) error
	// CompleteTaskByOwner and CancelTask are owner sign-off and cancel (receipts.go). Over the wire they are
	// served ONLY to an @ledger-editor token (the IAP board) acting for a board:<email> actor (serve.go ownerTerminals).
	CompleteTaskByOwner(agent, taskID, actor, reason string) error
	CancelTask(agent, taskID, actor, reason string) error
	// WithdrawTask retires the lane's own task in favor of supersededBy ("agent/task-id"); never done.
	// actor is overwritten server-side with the authenticated session over the wire.
	WithdrawTask(agent, taskID, supersededBy, actor, reason string) error
	// WithdrawTaskLease uses the authenticated holder's unexpired task fence.
	WithdrawTaskLease(agent, taskID, token, supersededBy, actor, reason string) error
	// LaneCancelTask ends the lane's own task with no successor (terminal canceled, reason required; never done).
	LaneCancelTask(agent, taskID, actor, reason string) error
	// LaneCancelTaskLease cancels under the authenticated holder's unexpired task fence.
	LaneCancelTaskLease(agent, taskID, token, actor, reason string) error
	Counters() (DispatchCounters, error)
	// DeleteThreadCAS retires the exact ordinary row to a retained pruned key
	// with empty user payload. Existing fences remain unchanged. True means
	// this CAS retired one row; stale predicates and repeat retirement are no-ops.
	DeleteThreadCAS(threadID, status, lastSeenAt, host string) (bool, error)
	// DiscardMintedToken revokes ONE freshly minted token and only the sessions it issued
	// (sessions.token_id, v29). Server-side only (notServed); the publish-failure cleanup.
	DiscardMintedToken(tokenID string) error
	ExportItem(dir, id string) (string, error)
	ExportMarkdown(dir string) (int, error)
	Fail(id, token, reason, failureClass string) error
	FailWakeEvent(eventID, token, failure string) error
	ForceOwner(id, action, reason string) error
	GC(keep time.Duration) (int64, error)
	Get(id string) (Item, error)
	GetAgent(id string) (Agent, error)
	GetSession(id string) (Session, error)
	GetState(key string) (string, bool, error)
	GetTask(agent, taskID string) (Task, error)
	// GetThreadRecord is the bounded own-thread read: one visible row by
	// thread_id, including its payload. ErrThreadUnknown when absent or pruned.
	// See threads.go.
	GetThreadRecord(threadID string) (ThreadRecord, error)
	Heartbeat(id string) error
	// HostIdentity resolves an identity string to its canonical machine id via
	// adopted host tokens (ADR-067 §3.3). Server-internal (notServed): read by
	// threadAuthority and MintSession, never reachable over the wire.
	HostIdentity(id string) (string, error)
	ImportThreadsIfEmpty(records []ThreadRecord) error
	Inbox(agent string) ([]Item, error)
	// IngestDecision durably records one Ma'at decision ledger record
	// (SSA gate 20261009-184021). host/session are the server-verified
	// caller identity, never taken from the payload.
	IngestDecision(host, session string, rec DecisionIngest) (DecisionIngestReceipt, error)
	ItemSession(id string) (string, error)
	ListAgents() ([]Agent, error)
	ListAll(ctx context.Context) ([]Item, error)
	// ListActive is ListAll without the terminal history (plus blocked_by targets).
	ListActive(ctx context.Context) ([]Item, error)
	CountClosed(ctx context.Context) (int, error)
	// ListSince is ListActive plus items closed at or after since (RFC3339).
	ListSince(ctx context.Context, since string) ([]Item, error)
	// ListSinceHeaders is ListSince with instructions/result empty (pace surfaces).
	ListSinceHeaders(ctx context.Context, since string) ([]Item, error)
	// ListPage is ListAll in id order, one bounded page at a time: items with id > afterID, at most
	// limit (clamped to [1, ListPageMax]). The full-ledger read grows without bound and crossed the
	// spool's 64 MiB response ceiling; callers that need history page with ListAllPaged.
	ListPage(ctx context.Context, afterID string, limit int) ([]Item, error)
	ListHostTokens() ([]HostToken, error)
	// Lane-to-Mac pins (v30, lanepins.go). Operator-only: none is served over the wire or forwarded by the relay.
	// SetLanePin is idempotent for an existing active pin; RetireLanePin keeps the row (history); ListLanePins
	// optionally includes retired rows; ActiveLanePinMachines is the evaluator's read (active pins only).
	SetLanePin(agent, machineID, setBy, reason string) (LanePin, error)
	RetireLanePin(agent, machineID string) error
	ListLanePins(includeRetired bool) ([]LanePin, error)
	ActiveLanePinMachines(agent string) ([]string, error)
	ListIdentifiers(namespace string) ([]Identifier, error)
	ListRequirements(owner string) ([]Requirement, error)
	ListTasks(agent string) ([]Task, error)
	// ListOpenTasks is ListTasks("") minus the terminal rows (done, canceled, withdrawn), same order. For
	// fleet-wide readers that only count live work; the full ledger was ~22 MB per call over the relay.
	ListOpenTasks() ([]Task, error)
	// ListThreads omits internal pruned rows; ThreadBinding and raw migration
	// retain their ID/agent/host/status fence visibility.
	ListThreads() ([]ThreadRecord, error)
	// ScanRetirementReceiptIDs scans at most limit closed rows for one agent.
	// The cursor advances even when a page contains no receipt IDs.
	ScanRetirementReceiptIDs(ctx context.Context, agent, after string, limit int) (RetirementReceiptIDPage, error)
	// ListNonTerminalThreads is ListThreads without the terminal history (closed/reaped): the live,
	// idle, blocked, stale, suspended and quarantined rows. Periodic readers that only care about
	// threads that can still act use it; the full history was ~7 MB per call (relay spool churn).
	ListNonTerminalThreads() ([]ThreadRecord, error)
	// ListThreadsSince is ListNonTerminalThreads plus the closed/reaped rows last seen at or after since
	// (RFC3339). `thread reconcile` needs exactly that: every live row, and terminal rows recent enough
	// to mint a successor from. Older history stays out of the read. Pruned rows are omitted.
	ListThreadsSince(since string) ([]ThreadRecord, error)
	ListWakeEvents(agent string) ([]WakeEvent, error)
	ListenNotify(ctx context.Context, agent string) (<-chan struct{}, error)
	LookupHostToken(plaintext string) (HostToken, error)
	MarkRequirementAudit(agent, evidenceRef string) error
	MintHostToken(host, label string) (string, HostToken, error)
	// MintScopedHostToken mints a token confined to the listed agents (v25 lane scope); server-side only.
	MintScopedHostToken(host, label string, agents []string) (string, HostToken, error)
	MintSession(host, agent, runtimeHash string) (Session, error)
	MintSessionForThread(host, agent, runtimeHash, threadID string) (Session, error)
	ThreadBinding(threadID string) (ThreadBinding, error)
	RecordAudience(e AudienceEntry) error
	AudienceSince(since string) (AudienceReport, error)
	NotifyAgent(agent string)
	NotifyPath(agent string) string
	OperationalAgents() ([]string, error)
	// LedgerSchemaVersion is the live ledger schema (Postgres: verified at open; SQLite: user_version).
	LedgerSchemaVersion() (int, error)
	PublishIdentifier(namespace string, number int, slug string) error
	Put(it Item) error
	ReclaimExpiredTaskLeases(dryRun bool) ([]ExpiredLeaseReclaim, error)
	// RecheckTaskReceipts re-verifies done tasks' pr/ci/tag receipts on the
	// service (which holds the verifier) and reopens any now proven false.
	RecheckTaskReceipts(olderThan time.Duration) ([]ReceiptRecheck, error)
	ReconcileOperationalState(agent string, wakeRoutable bool) (ReconcileReport, error)
	RecordEvidence(reqID string, ev Evidence) error
	RegisterAgent(id string, pid int) error
	ReleaseTaskLease(agent, taskID, token, reason string) error
	Render(id string) (string, error)
	RenewLease(id, token string, ttl time.Duration) error
	RenewTaskLease(agent, taskID, token string, ttl time.Duration) error
	ResetBreaker(domain string) error
	ResetTaskAttempts(agent, taskID string) error
	ResumeThreadCAS(record ThreadRecord, suspendedAt string) error
	RevokeHostToken(id string) error
	RevokeSession(id string) error
	RunnableFor(agent string) (RunnableState, error)
	Satisfy(reqID string) error
	Send(from, to, title, msgType, instructions string) (string, error)
	SendGuarded(r SendReq) (string, bool, error)
	RecipientLoad(agent string) (RecipientLoad, error)
	// ReopenItem returns a closed item to open, preserving its close result in the
	// body (inverse of CloseItem). Authorization is dispatch's.
	ReopenItem(id, note string) error
	// ReassignItem moves an unclaimed open item to another recipient, keeping its
	// id and history (ADR-072 C5 alias draining). Authorization is dispatch's.
	ReassignItem(id, from, to, note string) error
	SetBlockedBy(id, blockedBy string) error
	SetState(key, value string) error
	SetWake(id, status, attemptedAt, adapter, wakeErr string) error
	StartWork(id, token string) error
	// TaskEligibility diagnoses row predicates only, not caller/session eligibility.
	TaskEligibility(agent, taskID string) (TaskEligibility, error)
	// RecordTaskLeaseEvent is server-side only — a lane never writes the
	// task-lease audit log itself (mirrors RecordAudience).
	RecordTaskLeaseEvent(e TaskLeaseLogEntry) error
	// TaskLeaseEventsSince is the read-only audit query: every task_lease_log
	// row at or after `since`, optionally narrowed to one (agent, taskID).
	TaskLeaseEventsSince(agent, taskID, since string) ([]TaskLeaseLogEntry, error)
	// TransferAliasTasks re-keys every task row of a retired alias to its successor (tasktransfer.go),
	// skipping live leases. Over the wire actor is the authenticated session and the alias is checked
	// against the service registry.
	TransferAliasTasks(from, to, actor, reason string, dryRun bool) (TaskTransferReport, error)
	// ReverseAliasTasks moves one alias pair's transferred rows back, driven by their audit rows.
	ReverseAliasTasks(from, to, actor, reason string, dryRun bool) (TaskTransferReport, error)
	TaskSession(agent, taskID string) (string, error)
	TouchSession(id string) error
	UnmetRequirements(owner string) ([]Requirement, error)
	UpdateTask(agent, taskID string, u TaskUpdate) (Task, error)
	UpsertThreadCAS(r ThreadRecord) (bool, error)
	UpsertThreads(records []ThreadRecord) error
	VerifyCompletion(agent string) (CompletionReport, error)
	VerifyLease(id, token string) (bool, error)
	Wait(ctx context.Context, agent string, timeout time.Duration) (bool, error)
	Waive(reqID, reason, ownerDecisionRef string) error
	// WakeLatencySamples is the read-only M0-T4 instrument: opened -> first-claim
	// (first_claimed_at, set once at first claim) elapsed time per item, newest
	// first. agent="" is every agent. Pre-v27 claims are excluded (no backfill).
	// lease_updated/first_claimed_at are deliberately NOT exposed via Item/itemCols
	// (TestFieldFidelityWithWorkItem) — this is a separate measurement-only path.
	WakeLatencySamples(agent string, limit int) ([]WakeLatencySample, error)
	WithdrawIdentifier(namespace string, number int) error
}

var _ Store = (*SQLiteStore)(nil)
