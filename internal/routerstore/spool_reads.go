package routerstore

// pureReads are the Store methods that only read: no write, no claim, no lease,
// no notification. The spool relay never queues them. A read held through an
// outage is useless (its caller gave up after ~30 s) and its signature is dead
// after 60 s, so when the service is not reached the lane gets an immediate 503
// (not reached, not queued, safe to retry) instead of a held request.
//
// If you are unsure whether a method is a pure read, it is NOT one: leave it out
// and list it in notPureReads (the classification test forces every Store
// method into exactly one of the two lists).
var pureReads = map[string]bool{
	"Get": true, "Inbox": true, "ListAll": true, "ListActive": true, "CountClosed": true,
	"ListSince": true, "ListSinceHeaders": true, "ListPage": true,
	"GetAgent": true, "ListAgents": true, "GetState": true,
	"GetTask": true, "ListTasks": true, "ListOpenTasks": true,
	"GetThreadRecord": true, "ListThreads": true, "ListNonTerminalThreads": true, "ListThreadsSince": true,
	"ScanRetirementReceiptIDs": true,
	"ListIdentifiers":          true, "ListRequirements": true, "ListWakeEvents": true,
	"RunnableFor":   true, // one read-only transaction of COUNT(*) queries
	"Wait":          true, // blocks on Inbox; "observes, never claims" (dispatch.go)
	"MaatRead":      true,
	"AudienceSince": true, "TaskLeaseEventsSince": true, "WakeLatencySamples": true,
	// read-only constant of the service (Postgres: the version verified at open;
	// SQLite: PRAGMA user_version on a mode=ro handle). Neither store writes.
	"LedgerSchemaVersion": true,
}

// notPureReads is every other Store method: mutations, claims, leases, server-
// internal calls, local-only calls, and reads not yet verified side-effect free.
// Only the classification test reads this map; its job is to make a new Store
// method fail that test until someone classifies it.
var notPureReads = map[string]bool{
	// mutations, claims, leases, sends, registration
	"AckItem": true, "AckWakeEvent": true, "AddRequirement": true, "AddTask": true,
	"AdoptTokenMachineID": true, "AllocateIdentifier": true, "Backfill": true,
	"BindItemSession": true, "BindTaskSession": true, "Block": true,
	"ClaimIdentifierNumber": true, "ClaimItem": true, "ClaimNext": true, "ClaimNextTask": true,
	"ClaimTask": true, "ClaimWakeEvent": true, "ClaimWakeEventFor": true,
	"CloseItem": true, "ConvertItemToTask": true, "Complete": true, "CompleteTaskLease": true,
	"CompleteTaskByOwner": true, "CancelTask": true, "WithdrawTask": true, "WithdrawTaskLease": true,
	"LaneCancelTask": true, "LaneCancelTaskLease": true, "DeleteThreadCAS": true,
	"Fail": true, "FailWakeEvent": true, "ForceOwner": true, "GC": true, "Heartbeat": true,
	"ImportThreadsIfEmpty": true, "IngestDecision": true, "MarkRequirementAudit": true,
	"MintSession": true, "MintSessionForThread": true, "RecordAudience": true,
	"PublishIdentifier": true, "Put": true, "ReclaimExpiredTaskLeases": true,
	"RecheckTaskReceipts": true, "ReconcileOperationalState": true, "RecordEvidence": true,
	"RegisterAgent": true, "ReleaseTaskLease": true, "RenewLease": true, "RenewTaskLease": true,
	"ResetBreaker": true, "ResetTaskAttempts": true, "ResumeThreadCAS": true, "RevokeSession": true,
	"Satisfy": true, "Send": true, "SendGuarded": true, "ReopenItem": true, "ReassignItem": true,
	"SetBlockedBy": true, "SetState": true, "SetWake": true, "StartWork": true,
	"RecordTaskLeaseEvent": true, "TransferAliasTasks": true, "ReverseAliasTasks": true,
	"TouchSession": true, "UpdateTask": true, "UpsertThreadCAS": true, "UpsertThreads": true,
	"Waive": true, "WithdrawIdentifier": true, "YieldTaskLease": true, "TaskYieldCapabilities": true,
	"ReconcileMailboxNotice": true, "RelocateTaskEvidence": true, "ResumeTaskClaim": true,
	"LaneClaimBarrier": true, "DesktopSleep": true, "CompareAndSwapState": true,
	"MaatDelegation": true, "MaatAuthorityReserve": true, "MaatReconcile": true,
	"MaatReserve": true, "MaatReserveMulti": true, "MaatMutate": true,
	"ImportAuthorityID": true, // writes its authority key on first call
	"SetLanePin":        true, "RetireLanePin": true,
	// server-internal, operator-only or in-process: never a relayed read
	"GetSession": true, "ItemSession": true, "TaskSession": true, "HostIdentity": true,
	"LookupHostToken": true, "ListHostTokens": true, "MintHostToken": true,
	"MintScopedHostToken": true, "RevokeHostToken": true, "DiscardMintedToken": true,
	"Close": true, "ListenNotify": true, "NotifyAgent": true, "NotifyPath": true,
	"ExportItem": true, "ExportMarkdown": true, // write files
	"ListLanePins": true, "ActiveLanePinMachines": true,
	// reads whose side-effect freedom is not verified (helpers, caches, probes):
	// conservative, so they keep today's queue-and-hold behavior
	"ObserveSessionThread": true, "MaatGetDelegation": true, "ImportReceiptPage": true,
	"ThreadBinding": true, "ClassifyLane": true, "ClassifyLanes": true, "Counters": true,
	"Breakers": true, "OperationalAgents": true, "UnmetRequirements": true,
	"TaskEligibility": true, "RecipientLoad": true, "VerifyLease": true,
	"VerifyCompletion": true, "Render": true,
}

// isPureRead reports whether the relay may refuse to queue method.
func isPureRead(method string) bool { return pureReads[method] }

// leaseClaims produce a time-limited capability that must reach the waiting
// caller. A provably unsent claim is not safe to replay after that caller has
// been told the operation is merely queued.
var leaseClaims = map[string]bool{
	"ClaimItem": true, "ClaimNext": true,
	"ClaimTask": true, "ClaimNextTask": true, "ResumeTaskClaim": true,
	"ClaimWakeEvent": true, "ClaimWakeEventFor": true,
}

func isLeaseClaim(method string) bool { return leaseClaims[method] }
