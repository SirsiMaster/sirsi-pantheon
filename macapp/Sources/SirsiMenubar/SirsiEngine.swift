import Foundation
import Combine

// Finding mirrors one entry in ~/.config/pantheon/findings/latest-scan.json,
// the manifest the Go cleaner persists. The Swift surface NEVER computes what is
// safe to delete — it only renders what Go already decided and shells `sirsi`
// to act. Go stays the single source of truth (and the only thing that deletes).
struct Finding: Decodable, Identifiable {
    let id = UUID()
    let path: String
    let sizeBytes: Int64
    let severity: String
    let description: String
    // Optional richer fields the Go scanner already persists — used by the
    // drill-in detail so every row can answer "what / where / whose is this."
    let rule: String?
    let category: String?
    let advisory: String?
    let remediation: String?
    let fileCount: Int?

    enum CodingKeys: String, CodingKey {
        case path, severity, description, rule, category, advisory, remediation
        case sizeBytes = "size_bytes"
        case fileCount = "file_count"
    }
}

struct ScanResult: Decodable {
    let totalSize: Int64
    let timestamp: String
    let findings: [Finding]
    let coverage: String?

    var valid: Bool {
        guard pantheonObservationDate(timestamp) != nil, totalSize >= 0, findings.count <= 250_000 else { return false }
        var total: Int64 = 0
        for finding in findings {
            guard finding.sizeBytes >= 0, ["safe", "caution", "warning"].contains(finding.severity) else { return false }
            let (next, overflow) = total.addingReportingOverflow(finding.sizeBytes)
            guard !overflow else { return false }
            total = next
        }
        return total == totalSize
    }

    var coverageWarning: String? {
        switch coverage {
        case "no_reported_errors": return nil
        case "partial": return "Some scan stages failed. These findings are incomplete."
        default: return "The completeness of these saved findings is unverified."
        }
    }

    enum CodingKeys: String, CodingKey {
        case timestamp, findings, coverage
        case totalSize = "total_size"
    }
}

enum SavedScanState { case unchecked, missing, unavailable, tooLarge, available }

// DiagFinding mirrors one entry of `sirsi diagnose --json`.
// severity (Go scale): 0 = OK, 1 = Info, 2 = Warn, 3 = Critical.
// trend: true for a 7-day historical pattern (Jetsam/crashes/hangs) — amber, not
// act-now red. See the green/amber/red rubric in guard.HealthStatus.
struct DiagFinding: Decodable, Identifiable {
    let id = UUID()
    let check: String
    let severity: Int
    let message: String
    let detail: String?
    let trend: Bool?
    let fix: String?   // safe CLI command that resolves this finding (nil = informational)
    let fixKind: String?  // "instant" | "relief" | "guidance" — how honest to be about the fix
    // "repair" | "maat_review" | "information". Older installed CLIs omit
    // this field, so the native view preserves a safe severity-based fallback.
    let resolution: String?

    enum CodingKeys: String, CodingKey { case check, severity, message, detail, trend, fix, fixKind, resolution }
}

// DiagnosticResolutionRoute is the native product's closed answer to "what can
// I do next?" A diagnostic may be completed evidence, a safe repair, a
// documented command, or a Ma'at review. There is intentionally no
// "informational dead end" state.
enum DiagnosticResolutionRoute: Equatable {
    case repair
    case command
    case maatReview
    case accepted
}

func diagnosticResolutionRoute(
    resolution: String?,
    severity: Int,
    hasFix: Bool,
    hasRecommendedCommand: Bool
) -> DiagnosticResolutionRoute {
    // A typed review disposition is authoritative over legacy inferred actions.
    if resolution == "maat_review" { return .maatReview }
    if hasFix { return .repair }
    if hasRecommendedCommand { return .command }
    if resolution == "information" || (resolution == nil && severity <= 1) {
        return .accepted
    }
    // Explicit Ma'at review, unknown future resolution values, and every
    // unresolved warning/critical must all receive a visible evidence-bound
    // resolution route rather than leaving the operator with raw status text.
    return .maatReview
}

// DiagReport carries the findings plus the CANONICAL roll-up `status`
// (green/amber/red) the surface must show — never re-derive it from severities.
struct DiagReport: Decodable {
    let findings: [DiagFinding]
    let status: String?
}

// CommandResult is the uniform structured output the Go CLI emits for the
// scan-family commands (clean, audit, maat audit, scan, risk…): a one-line
// summary, evidence facts, and next_actions — follow-up commands the UI turns
// into buttons, including the `--confirm` applies. This contract is the spine of
// one-click remediation: the CLI tells the surface what can be done next.
struct CRFact: Decodable, Identifiable {
    let id = UUID()
    let label: String
    let value: String
    enum CodingKeys: String, CodingKey { case label, value }
    var displayLabel: String { SirsiEngine.stripANSI(label) }
    var displayValue: String { SirsiEngine.stripANSI(value) }
}

struct CRAction: Decodable, Identifiable {
    let id = UUID()
    let label: String
    let command: String
    let description: String?
    enum CodingKeys: String, CodingKey { case label, command, description }
    // A --confirm action mutates state (trash, heal) — the UI confirms first.
    var isApply: Bool { command.contains("--confirm") }
    var displayLabel: String { SirsiEngine.stripANSI(label) }
    var displayDescription: String? { description.map { SirsiEngine.stripANSI($0) } }
}

struct CommandResult: Decodable {
    let command: String?
    let summary: String
    let evidence: [CRFact]
    let nextActions: [CRAction]
    let status: String?     // "ok" | "error" — drives success/failure affordances
    let errors: [String]
    enum CodingKeys: String, CodingKey { case command, summary, evidence, status, errors; case nextActions = "next_actions" }

    // Some results omit evidence/next_actions entirely (e.g. `maat audit`'s
    // honest "not inside a code repository"). Treat absent as empty so those
    // still render as the structured summary card, not the raw-text fallback.
    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        command = try c.decodeIfPresent(String.self, forKey: .command)
        summary = try c.decode(String.self, forKey: .summary)
        evidence = try c.decodeIfPresent([CRFact].self, forKey: .evidence) ?? []
        nextActions = try c.decodeIfPresent([CRAction].self, forKey: .nextActions) ?? []
        status = try c.decodeIfPresent(String.self, forKey: .status)
        errors = try c.decodeIfPresent([String].self, forKey: .errors) ?? []
    }

    // Did the command actually succeed? An explicit "error" status or any
    // errors entry means no — so the toast must not flash a green ✓ over it
    // (owner, 2026-07-09: a green checkmark sat above "Error: … not installed").
    var ok: Bool { status != "error" && errors.isEmpty }
    var displaySummary: String { SirsiEngine.stripANSI(summary) }
    var displayErrors: [String] { errors.map { SirsiEngine.stripANSI($0) } }
}

// ── Router board (fabric liveness) ───────────────────────────────────────────
//
// The Router view reads ~/.sirsi/router-board.json — the lean board the
// claude-home conduit regenerates each cycle — falling back to shelling
// `sirsi router node-status --json` when that file is absent. Both share the
// NodeStatus contract (schema_version 1.0.0), so ONE set of Decodables covers
// both sources. The surface only RENDERS what Go already decided; it never
// re-aggregates fabric state.

// RBAgentHealth mirrors agent_health[]. Metadata-only node status reports
// authentication as unverified; an explicitly supplied diagnostic can report
// success or an authentication failure. authOk==false alone is ambiguous.
struct RBAgentHealth: Decodable, Identifiable {
    var id: String { agentType }
    let agentType: String
    let cliFound: Bool
    let authOk: Bool
    let needsLogin: Bool?
    let degraded: Bool?
    let blockedItems: Int?
    let authError: String?
    enum CodingKeys: String, CodingKey {
        case agentType = "agent_type"
        case cliFound = "cli_found"
        case authOk = "auth_ok"
        case needsLogin = "needs_login"
        case degraded
        case blockedItems = "blocked_items"
        case authError = "auth_error"
    }
}

// RBLaunchAgent mirrors launch_agents[]. A router daemon that is NOT installed (or
// installed but its program is missing) is a CURRENT, fixable blocker: work
// strands until it is installed. The menubar's "router" daemons exclude the
// menubar app itself and the legacy daemon.
struct RBLaunchAgent: Decodable, Identifiable {
    var id: String { label }
    let label: String
    let role: String
    let installed: Bool
    let programFound: Bool?
    let legacy: Bool?
    enum CodingKeys: String, CodingKey {
        case label, role, installed
        case programFound = "program_found"
        case legacy
    }
    // A router-relay daemon (not the menubar app, not the legacy daemon) that is
    // missing or broken — the actionable set `sirsi router install-daemons` fixes.
    var isRouterDaemon: Bool {
        !(legacy ?? false) && role != "menubar"
    }
    var isBroken: Bool { isRouterDaemon && (!installed || !(programFound ?? true)) }
}

// RBStranded mirrors stranded_inbox[]: an agent with open items and no armed
// thread to watch them — work that sits until the agent is (re)armed.
struct RBStranded: Decodable, Identifiable {
    var id: String { agentId }
    let agentId: String
    let openItems: Int
    enum CodingKeys: String, CodingKey {
        case agentId = "agent_id"
        case openItems = "open_items"
    }
}

// RBUnverifiedInbox mirrors unverified_inbox[]: pending work whose loop
// liveness cannot be verified from this node's process scope.
struct RBUnverifiedInbox: Decodable, Identifiable {
    var id: String { agentId }
    let agentId: String
    let openItems: Int
    let osScope: String
    enum CodingKeys: String, CodingKey {
        case agentId = "agent_id"
        case openItems = "open_items"
        case osScope = "os_scope"
    }
    var scopeLabel: String {
        switch osScope {
        case "remote": return "Remote machine · unverified here"
        case "unknown": return "Machine scope unknown"
        default: return "Scope unverified"
        }
    }
}

// RBOutbox mirrors one entry of node-status's outbox[] (ADR-069,
// routerstore.SpoolAgentOutbox) — a relay host's held-for-retry queue depth
// per agent. unreadable (with error set) means the outbox directory exists
// but could not be listed; this is NOT "zero queued" and must render as a
// blocker, never silently dropped (the same false-quiet class PR #931 fixed
// on the CLI side — a decoder that models this field but never surfaces it
// would reintroduce the identical bug one layer up).
struct RelayOutboxScope: Decodable, Equatable {
    let canonicalSpool: String
    let rootDevice: UInt64
    let rootInode: UInt64
    enum CodingKeys: String, CodingKey {
        case canonicalSpool = "canonical_spool"
        case rootDevice = "root_device"
        case rootInode = "root_inode"
    }
}

struct RelayOutboxRepairApproval: Equatable {
    let agent: String
    let scope: RelayOutboxScope
}

struct RBOutboxCoverage: Decodable {
    let complete: Bool
    let source: String?
    let startedAt: String?
    let observedAt: String?
    enum CodingKeys: String, CodingKey {
        case complete, source
        case startedAt = "started_at"
        case observedAt = "observed_at"
    }
    func isCurrent(at now: Date) -> Bool {
        guard source == "direct-metadata" || source == "relay-producer",
              let start = pantheonObservationDate(startedAt), let end = pantheonObservationDate(observedAt),
              (0...1).contains(end.timeIntervalSince(start)) else { return false }
        return pantheonObservationIsCurrent(start, at: now, maxAge: 15) && pantheonObservationIsCurrent(end, at: now, maxAge: 15)
    }
}

struct RBOutbox: Decodable, Identifiable {
    var id: String { agent }
    let agent: String
    let queuedForRetry: Int?
    let unreadable: Bool?
    let error: String?
    let observerAccess: String?
    let retryState: String?
    let retryCount: Int?
    let retrySource: String?
    let retryObservedAt: String?
    let retryStartedAt: String?
    let repairEligible: Bool?
    let repairSpool: String?
    let scope: RelayOutboxScope?

    func retryIsCurrent(at now: Date) -> Bool {
        guard retrySource == "relay-producer" || retrySource == "direct-metadata",
              let end = pantheonObservationDate(retryObservedAt),
              pantheonObservationIsCurrent(end, at: now, maxAge: 15),
              pantheonObservationIsCurrent(pantheonObservationDate(retryStartedAt) ?? end, at: now, maxAge: 15) else { return false }
        if let startValue = retryStartedAt {
            guard let start = pantheonObservationDate(startValue), (0...1).contains(end.timeIntervalSince(start)) else { return false }
        }
        if retryState == "absent" { return retryCount == nil }
        return retryState == "observed" && retryCount.map { (0...16384).contains($0) } == true
    }

    func serviceObservationIsCurrent(at now: Date) -> Bool {
        observerAccess == "service-private" && retrySource == "relay-producer" && retryIsCurrent(at: now)
    }

    func observationText(at now: Date) -> String {
        guard retryIsCurrent(at: now), let date = pantheonObservationDate(retryObservedAt) else {
            if let retained = retryCount, (0...16384).contains(retained) {
                return "Retry observation unavailable · last observed \(retained) retries (retained, not current) · refresh to revalidate"
            }
            return "Retry count unavailable · refresh to validate the relay observation"
        }
        let prefix = observerAccess == "service-private" ? "Service-managed private outbox" : "Relay outbox"
        let count = retryState == "absent" ? "no outbox present at observation" : "\(retryCount!) retries observed"
        return "\(prefix) · \(count) · updated \(date.formatted(date: .omitted, time: .standard))"
    }
    enum CodingKeys: String, CodingKey {
        case agent
        case queuedForRetry = "queued_for_retry"
        case unreadable, error
        case observerAccess = "observer_access"
        case retryState = "retry_state"
        case retryCount = "retry_count"
        case retrySource = "retry_source"
        case retryObservedAt = "retry_observed_at"
        case retryStartedAt = "retry_started_at"
        case repairEligible = "repair_eligible"
        case repairSpool = "repair_spool"
        case scope
    }
}

// RouterBoard is the decoded fabric view. Only the fields the surface renders are
// modeled; unknown fields are ignored (additive-tolerant, ADR-026).
// MemoryVitals decodes `sirsi vitals --json` — the memory-first read.
struct MemoryVitals: Decodable {
    let totalBytes: Int64
    let usedBytes: Int64
    let freeBytes: Int64
    let swapUsedBytes: Int64
    let pressure: String          // "normal" | "warn" | "critical"
    let top: [VitalsProc]?
    enum CodingKeys: String, CodingKey {
        case totalBytes = "total_bytes"
        case usedBytes = "used_bytes"
        case freeBytes = "free_bytes"
        case swapUsedBytes = "swap_used_bytes"
        case pressure, top
    }
}

struct VitalsProc: Decodable, Identifiable {
    let name: String
    let pid: Int
    let rssBytes: Int64
    var id: Int { pid }
    enum CodingKeys: String, CodingKey {
        case name, pid
        case rssBytes = "rss_bytes"
    }
}

// OwnerGated mirrors one owner_gated[] record (board schema 1.1.0): an open
// `to: user` router item awaiting the OWNER's hand. The full body is
// intentionally not on the board — the action screen shells
// `sirsi router show <id>` on open.
struct OwnerGated: Decodable, Identifiable {
    let id: String
    let title: String
    let type: String
    let from: String
    let opened: String?
    let ageHours: Double?
    let why: String?
    let refs: [String]?
    enum CodingKeys: String, CodingKey {
        case id, title, type, from, opened, why, refs
        case ageHours = "age_hours"
    }
    var ageLabel: String {
        guard let h = ageHours else { return "" }
        return h < 48 ? String(format: "%.0f h old", h) : String(format: "%.0f days old", h / 24)
    }
}


// What happened to an owner action; `text` is what the owner reads.
struct OwnerActionOutcome: Equatable {
    // failed: the answer was not sent. closeFailed: only the close was tried.
    enum State { case done, sentButOpen, unconfirmed, failed, closeFailed }
    let state: State
    let text: String
    var detail: String? = nil

    var allowsSend: Bool { state == .failed || state == .closeFailed }

    // The close button's name; nil hides it. Unconfirmed hides it because
    // closing could drop an item whose answer never arrived.
    var closeTitle: String? {
        switch state {
        case .done, .unconfirmed: nil
        case .sentButOpen: "Close this item"
        case .failed, .closeFailed: "Mark handled"
        }
    }

    var notice: Notice {
        let kind: Notice.Kind = switch state {
        case .done: .done
        case .sentButOpen: .sentButOpen
        case .unconfirmed: .unknown
        case .failed, .closeFailed: .failed
        }
        return Notice(kind: kind, message: text, detail: detail)
    }

    var record: String { [text, detail].compactMap { $0 }.joined(separator: " ") }
}

// MARK: - Fleet board (shared producer)
//
// Decoded verbatim from `sirsi router fleet --json` — the SAME computation
// Horus serves at /api/fleet. The menubar used to render its own fabric view
// from `router node-status` while Horus rendered from ledger.Build, so the two
// disagreed by construction: different read models cannot produce the same
// numbers, and no fix to either surface makes them agree. There is now one
// producer and the surfaces are consumers of it.
struct FleetLane: Decodable, Identifiable {
    let agent: String
    let state: String
    let open: Int
    let active: Int
    let stalled: Int
    let blocked: Int
    let touchedAgo: String?
    var id: String { agent }

    enum CodingKeys: String, CodingKey {
        case agent, state, open, active, stalled, blocked
        case touchedAgo = "touched_ago"
    }
}

struct FleetSummary: Decodable {
    let total: Int, done: Int, inFlight: Int, active: Int
    let assigned: Int, stalled: Int, blocked: Int
    let idleLanes: Int, pctDone: Int, lanesTotal: Int, lanesWorking: Int

    enum CodingKeys: String, CodingKey {
        case total, done, active, assigned, stalled, blocked
        case inFlight = "in_flight"
        case idleLanes = "idle_lanes"
        case pctDone = "pct_done"
        case lanesTotal = "lanes_total"
        case lanesWorking = "lanes_working"
    }
}

struct FleetBoard: Decodable {
    let summary: FleetSummary
    let lanes: [FleetLane]
}

struct RouterBoard: Decodable {
    let schemaVersion: String?
    let totalPending: Int?
    let liveThreadCount: Int?
    let agentHealth: [RBAgentHealth]?
    let launchAgents: [RBLaunchAgent]?
    let strandedInbox: [RBStranded]?
    let unverifiedInbox: [RBUnverifiedInbox]?
    // agent id → open item ids: the fabric's actual work map.
    let pendingByAgent: [String: [String]]?
    let ownerGated: [OwnerGated]?
    // Spool relay outbox health (ADR-069) — absent on any host that isn't
    // running the relay (routerstore.SpoolDir == ""), per-agent otherwise.
    let outbox: [RBOutbox]?
    let outboxHealthError: String?
    let outboxCoverage: RBOutboxCoverage?
    // On-device model state (board 1.2.0) — feeds the Ask Sirsi panel. `var`
    // because loadRouterBoard grafts it onto a live node-status read (which
    // does not carry local_llm) when the board file has gone stale.
    var localLLM: LocalLLM?
    enum CodingKeys: String, CodingKey {
        case schemaVersion = "schema_version"
        case totalPending = "total_pending"
        case liveThreadCount = "live_thread_count"
        case agentHealth = "agent_health"
        case launchAgents = "launch_agents"
        case strandedInbox = "stranded_inbox"
        case unverifiedInbox = "unverified_inbox"
        case pendingByAgent = "pending_by_agent"
        case ownerGated = "owner_gated"
        case outbox
        case outboxHealthError = "outbox_health_error"
        case outboxCoverage = "outbox_coverage"
        case localLLM = "local_llm"
    }
}

// LocalLLM is the conduit's on-device model block (board schema 1.2.0). The
// GUI shows this as "Local AI" — model identifiers stay out of user-facing
// copy per the brand-over-model-name rule; `model` is rendered only as the
// small technical footnote line.
struct LocalLLM: Decodable {
    let port: Int?
    let healthy: Bool?
    let endpoint: String?
    let queryAPI: String?
    let model: String?
    let rssMB: Int?
    let uptime: String?
    let kvCacheCapBytes: Int64?
    enum CodingKeys: String, CodingKey {
        case port, healthy, endpoint, model, uptime
        case queryAPI = "query_api"
        case rssMB = "rss_mb"
        case kvCacheCapBytes = "kv_cache_cap_bytes"
    }
}

// ── CTR thread roster — the ambient "live threads / heartbeat" board ──────────
// Owner directive 20260709-182003: the CTR board must be an ALWAYS-VISIBLE
// passive surface, not something you run `sirsi thread list` to see. TWRow is
// one raw per-thread record from `sirsi thread list --json`; AgentHeartbeat
// aggregates them by agent (the raw list is ~72 rows, many claude-home CCD
// sessions — reference_claude_home_ccd_duplicate_records — so a per-agent roll-up
// is the at-a-glance ambient view the owner asked for).
struct TWRow: Decodable {
    let idleSeconds: Double
    let stale: Bool
    let thread: Inner
    struct Inner: Decodable {
        let agentId: String?
        let surface: String?
        let status: String?
        let watches: [String]?
        enum CodingKeys: String, CodingKey { case agentId = "agent_id", surface, status, watches }
    }
    enum CodingKeys: String, CodingKey { case idleSeconds = "idle_seconds", stale, thread }
}

// AgentHeartbeat is one roster row: an agent, its thread liveness counts, the
// freshest thread's idle age (the heartbeat), and the surfaces it runs on.
struct AgentHeartbeat: Identifiable {
    let agent: String
    let live: Int
    let idle: Int
    let staleN: Int
    let freshestIdle: Double     // seconds since the freshest thread was last seen
    let surfaces: [String]
    var id: String { agent }
    var total: Int { live + idle + staleN }
    // Status semantics match the rest of the surface (surfaces-current+actionable):
    // 🟢 something live, 💤 only idle, ⚠️ only stale (the one genuinely actionable
    // state — a stale thread may need reaping).
    var glyph: String {
        if live > 0 { return "🟢" }
        if idle > 0 { return "💤" }
        return "⚠️"
    }
    var isStale: Bool { live == 0 && idle == 0 && staleN > 0 }
    // Heartbeat pulse fraction (1 = just seen, →0 as it goes quiet over ~10 min).
    var pulse: Double { max(0, min(1, 1 - freshestIdle / 600)) }
}

// ActivityEntry is one line of the provenance ledger — every action taken from
// the UI, with cause + outcome, persisted so the user can see (and trust) what
// Pantheon did. Reversibility + provenance is what earns autonomy.
struct ActivityEntry: Codable, Identifiable {
    var id = UUID()
    let title: String
    let command: String
    let when: String
    let result: String
    // Optional and string-backed so old ledger rows decode unchanged and a
    // future status value remains unknown evidence rather than breaking history.
    var executionOutcome: ActivityExecutionOutcome? = nil
    enum CodingKeys: String, CodingKey { case id, title, command, when, result, executionOutcome }

    var resolution: ActivityResolution { activityResolution(for: result, executionOutcome: executionOutcome) }
}

extension ActivityEntry {
    // Historical entries did not encode IDs. New entries retain theirs across
    // reads so a future reconciliation can identify the original operation.
    init(from decoder: Decoder) throws {
        let values = try decoder.container(keyedBy: CodingKeys.self)
        id = try values.decodeIfPresent(UUID.self, forKey: .id) ?? UUID()
        title = try values.decode(String.self, forKey: .title)
        command = try values.decode(String.self, forKey: .command)
        when = try values.decode(String.self, forKey: .when)
        result = try values.decode(String.self, forKey: .result)
        executionOutcome = try values.decodeIfPresent(ActivityExecutionOutcome.self, forKey: .executionOutcome)
    }
}

struct ActivityExecutionOutcome: Codable, Equatable {
    let complete: Bool
    let exitCode: Int32?
    let structuredStatus: String? // String-backed for forward-compatible, fail-closed decoding.
    let hasStructuredErrors: Bool
    let truncated: Bool
}

struct CapturedRepairActivity: Equatable {
    let evidence: String
    let outcome: ActivityExecutionOutcome

    var resolution: ActivityResolution { activityResolution(for: evidence, executionOutcome: outcome) }
}

let activityEvidenceLimitBytes = 64 * 1024
let activityAcceptedStructuredStatuses: Set<String> = ["ok", "success"]

func boundedActivityEvidence(_ text: String) -> (text: String, truncated: Bool) {
    let bytes = Array(text.utf8)
    guard bytes.count > activityEvidenceLimitBytes else { return (text, false) }

    let marker = "\n\n[Activity receipt truncated at 64 KiB; middle content omitted. Truncated evidence is not accepted as completion.]\n\n"
    let markerSize = marker.utf8.count
    let suffixBudget = min(512, max(0, activityEvidenceLimitBytes - markerSize))
    let prefixBudget = max(0, activityEvidenceLimitBytes - markerSize - suffixBudget)

    var prefixEnd = min(prefixBudget, bytes.count)
    while prefixEnd > 0,
          String(data: Data(bytes[0..<prefixEnd]), encoding: .utf8) == nil {
        prefixEnd -= 1
    }
    var suffixStart = max(prefixEnd, bytes.count - suffixBudget)
    while suffixStart < bytes.count, bytes[suffixStart] & 0xC0 == 0x80 {
        suffixStart += 1
    }

    let prefix = String(data: Data(bytes[0..<prefixEnd]), encoding: .utf8) ?? ""
    let suffix = String(data: Data(bytes[suffixStart..<bytes.count]), encoding: .utf8) ?? ""
    return (prefix + marker + suffix, true)
}

func firstMeaningfulActivityLine(_ text: String) -> String {
    for line in text.split(separator: "\n") {
        let trimmed = line.trimmingCharacters(in: .whitespaces)
        if !trimmed.isEmpty { return trimmed }
    }
    return "done"
}

func nonreceiptActivityEvidence(_ text: String) -> String {
    boundedActivityEvidence(firstMeaningfulActivityLine(text)).text
}

func capturedRepairActivity(_ receipt: CommandExecution) -> CapturedRepairActivity {
    let bounded = boundedActivityEvidence(receipt.displayText)
    let structured = receipt.result
    return CapturedRepairActivity(
        evidence: bounded.text,
        outcome: ActivityExecutionOutcome(
            complete: receipt.complete,
            exitCode: receipt.exitCode,
            structuredStatus: structured?.status,
            hasStructuredErrors: structured.map { !$0.errors.isEmpty } ?? false,
            truncated: bounded.truncated
        )
    )
}

// Activity is a user-facing ledger, not a terminal transcript.  An entry must
// say whether Pantheon can attest completion and, when it cannot, route the
// person back into Ma'at instead of leaving them with an opaque command result.
enum ActivityResolution: Equatable {
    case resolved
    case maatReview
    case evidenceOnly

    var title: String {
        switch self {
        case .resolved: return "Completed"
        case .maatReview: return "Needs review"
        case .evidenceOnly: return "Evidence needs verification"
        }
    }

    var summary: String {
        switch self {
        case .resolved:
            return "Pantheon retained a completed outcome for this action."
        case .maatReview:
            return "This action did not produce an accepted completion. Ma’at can re-assess it and guide the next safe step."
        case .evidenceOnly:
            return "Pantheon retained the action, but could not attest its result. Ma’at can re-check the evidence and offer the next step."
        }
    }

    var symbol: String {
        switch self {
        case .resolved: return "checkmark.seal.fill"
        case .maatReview: return "exclamationmark.triangle.fill"
        case .evidenceOnly: return "doc.text.magnifyingglass"
        }
    }
}

func activityResolution(for result: String, executionOutcome: ActivityExecutionOutcome? = nil) -> ActivityResolution {
    if let executionOutcome {
        guard executionOutcome.complete, !executionOutcome.truncated,
              let exitCode = executionOutcome.exitCode else { return .evidenceOnly }
        if exitCode != 0 || executionOutcome.structuredStatus == "error" ||
            executionOutcome.hasStructuredErrors || executionOutcome.structuredStatus == "skipped" {
            return .maatReview
        }
        return activityAcceptedStructuredStatuses.contains(executionOutcome.structuredStatus ?? "") ? .resolved : .evidenceOnly
    }

    let normalized = result.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
    if normalized.isEmpty || normalized == "done" ||
        normalized.contains("no readable structured result") ||
        normalized.contains("no repair is claimed") ||
        normalized.contains("[activity receipt truncated at 64 kib;") ||
        normalized.hasPrefix("capture deadline expired; execution outcome is not confirmed") ||
        normalized.hasPrefix("cancelled; execution outcome is not confirmed") ||
        normalized.hasPrefix("output exceeded the shared 4 mib capture budget;") ||
        normalized.contains("owned child exit is unknown") {
        return .evidenceOnly
    }
    let receiptLines = normalized.split(separator: "\n").map { $0.trimmingCharacters(in: .whitespaces) }.filter { !$0.isEmpty }
    if !receiptLines.isEmpty && receiptLines.allSatisfy({
        $0 == "stdout:" || $0 == "stderr:" || $0.hasPrefix("exit status:")
    }) {
        return .evidenceOnly
    }
    if normalized.contains("error") || normalized.contains("exit status") ||
        normalized.contains("failed") || normalized.contains("denied") ||
        normalized.contains("cannot ") || normalized.contains("not found") {
        return .maatReview
    }
    return .resolved
}

// An activity row is evidence, not executable input.  When its completion is
// ambiguous, Ma'at receives the retained command and outcome as quoted facts so
// it can create the canonical review case.  The app never replays the command
// that produced the entry.
func activityMaatReviewArgs(for entry: ActivityEntry) -> [String] {
    let outcome = entry.result.trimmingCharacters(in: .whitespacesAndNewlines)
    let message = outcome.isEmpty
        ? "Pantheon retained this activity without a readable outcome."
        : outcome
    let command = entry.command.trimmingCharacters(in: .whitespacesAndNewlines)
    let detail = command.isEmpty
        ? "Pantheon activity has no retained command text."
        : "Retained Pantheon activity command: sirsi \(command)"
    return [
        "maat", "record-resolution",
        "--check", "Pantheon activity: \(entry.title)",
        "--message", message,
        "--detail", detail,
        "--confirm",
    ]
}

// SirsiEngine is the observable model behind every view. All deletion happens in
// the Go `sirsi` binary (safety-gated, trash-first, protected paths hardcoded);
// this type only reads the persisted scan and runs the CLI.
@MainActor
final class SirsiEngine: ObservableObject {
    lazy var localStackLab = StackLabLocalModel()
    // Frame-owned operation state survives workspace unmounts without keeping
    // hidden view trees or polling tasks alive.
    lazy var legacyRelayMaintenance = maatCaseOperations.legacyMaintenance
    @Published var workspaceVisible = true
    // One bounded, direct Ra read for the native Fleet surface.  Keep this
    // data rather than a prose convention so a later refactor cannot quietly
    // reintroduce `board-serve --once` and its server-start latency.
    nonisolated static let fleetReadArgs = ["router", "fleet", "--json"]
    nonisolated static let fleetReadTimeoutSeconds = 20
    struct FabricHandoffOutcome {
        let text: String
        let succeeded: Bool
        var unconfirmed = false
        var detail: String? = nil

        var notice: Notice {
            Notice(kind: succeeded ? .done : unconfirmed ? .unknown : .failed, message: text, detail: detail)
        }
    }

    @Published var findings: [Finding] = []
    @Published var totalSize: Int64 = 0
    @Published var scannedAt: String = ""
    @Published private(set) var savedScanState: SavedScanState = .unchecked
    @Published private(set) var scanGeneration = UUID()
    private var savedScanData: Data?
    @Published var scanCoverageWarning: String?
    @Published var busy = false
    @Published var lastError: String?
    @Published var lastScanError: String?
    @Published private(set) var scanInProgress = false
    @Published private(set) var scanOutcomeUnknown = false
    private var scanTask: Task<Void, Never>?
    private var scanAttempt = UUID()
    private var scanExitObserved = false

    // Whether the app currently holds Full Disk Access. Drives whether the
    // "Grant Full Disk Access…" row is shown — once granted, the nag disappears.
    // Re-probed on every refresh()/popover open, so granting then reopening the
    // panel clears it without a relaunch.
    @Published var hasFDA = false

    // Bumped each time the panel is (re)opened. RootView pops navigation to
    // Home on change so a reopened panel never shows a screen whose command
    // output predates the reopen (the stale-RTK-tutorial bug, 2026-07-16).
    @Published var reopenTick = 0

    // Memory-First (canon: RAM is the pre-eminent view, not storage). Live
    // Periodic capacity reads never request whole-host process ranking.
    @Published var vitals: MemoryVitals?
    nonisolated static let vitalsReadArguments = ["vitals", "--summary", "--json"]

    func fetchVitals() async {
        let data = await Self.runJSON(args: Self.vitalsReadArguments)
        if let v = try? JSONDecoder().decode(MemoryVitals.self, from: data) {
            vitals = v
        }
    }

    // Autonomous mode — the master action switch (`sirsi autonomous`, #203):
    // ON = Pantheon applies approved fixes unattended (the auto-heal loop);
    // OFF = observe + propose only. Mirrors ~/.sirsi/brain.yaml via the CLI.
    @Published var autonomousOn = false

    func fetchAutonomous() async {
        let data = await Self.runJSON(args: ["autonomous", "status", "--json"])
        if let obj = try? JSONDecoder().decode([String: Bool].self, from: data) {
            autonomousOn = obj["autonomous"] ?? false
        }
    }

    func setAutonomous(_ on: Bool) async {
        _ = await Self.run(args: ["autonomous", on ? "on" : "off"], stdin: nil)
        await fetchAutonomous()
        recordActivity(title: "Autonomous mode turned \(on ? "ON" : "OFF")",
                       command: "sirsi autonomous \(on ? "on" : "off")",
                       result: on ? "self-managing" : "observe + propose")
    }

    // Provenance ledger — actions taken from the UI, newest first.
    @Published var activity: [ActivityEntry] = []
    @Published private(set) var activityWarning: String?
    private enum ManualActivityReason { case uncertain, entryTooLarge, snapshotTooLarge }
    private struct PendingActivity { let entry: ActivityEntry; var ticket: UUID?; var manual: ManualActivityReason? }
    private var unsavedActivity: [PendingActivity] = []
    var hasPendingActivity: Bool { !unsavedActivity.isEmpty }
    private let activityPath: String
    private let activityStoreFactory: (URL) -> ActivityPrivateStore

    func checkFDA() { hasFDA = Self.probeFullDiskAccess() }

    // probeFullDiskAccess attempts a TCC-guarded open(); success == we have FDA.
    // TCC.db exists on every Mac and is readable only with Full Disk Access.
    nonisolated static func probeFullDiskAccess() -> Bool {
        let probe = FileManager.default.homeDirectoryForCurrentUser.path
            + "/Library/Application Support/com.apple.TCC/TCC.db"
        let fd = open(probe, O_RDONLY)
        if fd >= 0 { close(fd); return true }
        return false
    }

    // Health (Horus — Ops): findings from `sirsi diagnose`.
    @Published var health: [DiagFinding] = []
    @Published var healthLoading = false
    @Published var healthReadAt: Date?
    @Published var healthReadError: String?
    var healthIsCurrent: Bool {
        healthReadError == nil && healthReadAt.map { Date().timeIntervalSince($0) >= 0 && Date().timeIntervalSince($0) < Self.diagnoseTTL } == true
    }
    // Canonical green/amber/red roll-up from diagnose --json `status` — the surface
    // shows THIS, never a re-derived worst-severity (which made trends read red).
    @Published var healthStatus: String = "green"
    // Issues = Warn (2) or Critical (3) in the Go severity scale; Info (1) is not.
    var healthIssueCount: Int { health.filter { $0.severity >= 2 }.count }
    var healthSummary: String {
        if health.isEmpty { return "tap to check" }
        let n = healthIssueCount
        return n == 0 ? "all healthy" : "\(n) issue\(n == 1 ? "" : "s")"
    }

    // ── Router board (fabric liveness) ───────────────────────────────────────
    @Published var routerBoard: RouterBoard?
    // ponytail: in memory only, so an app restart forgets these and offers Send
    // again; persist them if that ever bites.
    @Published private(set) var ownerOutcomes: [String: OwnerActionOutcome] = [:]
    @Published var routerLoading = false
    @Published var routerReadAt: Date?
    @Published var routerReadError: String?
    // Shared by every Ma'at root/detail; remounting a workspace cannot reset
    // the guard or lose an invocation's result. Go retains effect authority.
    let fabricProjection: FabricProjectionStore
    let maatCaseOperations: MaatCaseOperationStore

    init(maatCaseOperations: MaatCaseOperationStore? = nil, fabricProjection: FabricProjectionStore? = nil,
         activityURL: URL? = nil, activityStoreFactory: ((URL) -> ActivityPrivateStore)? = nil,
         scanURL: URL? = nil, routerBoardURL: URL? = nil) {
        self.activityPath = activityURL?.path ?? (("~/.config/pantheon/menubar-activity.json") as NSString).expandingTildeInPath
        self.activityStoreFactory = activityStoreFactory ?? { ActivityPrivateStore(legacyURL: $0) }
        self.scanPath = scanURL?.path ?? (("~/.config/pantheon/findings/latest-scan.json") as NSString).expandingTildeInPath
        self.routerBoardPath = routerBoardURL?.path ?? (("~/.sirsi/router-board.json") as NSString).expandingTildeInPath
        self.fabricProjection = fabricProjection ?? FabricProjectionStore()
        self.maatCaseOperations = maatCaseOperations ?? MaatCaseOperationStore()
    }
    func routerObservationIsCurrent(at now: Date) -> Bool {
        routerReadError == nil && pantheonObservationIsCurrent(routerReadAt, at: now, maxAge: 30)
    }
    @Published var fleetBoard: FleetBoard?
    @Published var fleetLoading = false
    // Non-nil when the fleet read itself failed. Rendering an empty board on a
    // failed read would say "no work" when the truth is "we could not look".
    @Published var fleetError: String?
    private let routerBoardPath: String

    // ── Owner-facing run report (local sovereignty, owner directive
    // 2026-07-23): what the fabric DID — the supervisor/conduit write
    // ~/.sirsi/conduit-report.json (internal/report contract) and Home shows
    // the newest run as the "Last check" line, so a reboot recovery or broker
    // restore reaches the OWNER without asking.
    @Published var lastRun: ReportRun?
    private let runReportPath = (("~/.sirsi/conduit-report.json") as NSString).expandingTildeInPath

    struct ReportRun: Decodable {
        let ts: String?
        let source: String?
        let outcome: String?
        let heals: [String]?
        let escalations: [String]?
        let apiReachable: Bool?
        enum CodingKeys: String, CodingKey {
            case ts, source, outcome, heals, escalations
            case apiReachable = "api_reachable"
        }
    }
    private struct ReportFile: Decodable { let runs: [ReportRun]? }

    // loadRunReport reads the newest run (file-only; the writers own freshness).
    func loadRunReport() {
        guard let data = FileManager.default.contents(atPath: runReportPath),
              let f = try? JSONDecoder().decode(ReportFile.self, from: data) else { return }
        lastRun = f.runs?.first
    }

    // lastRunSentence mirrors internal/report.Sentence — one plain-English
    // line, same grading, so CLI and menubar never tell different stories.
    var lastRunSentence: String? {
        guard let r = lastRun else { return nil }
        var t = r.ts ?? ""
        if let ts = r.ts {
            let iso = ISO8601DateFormatter()
            if let d = iso.date(from: ts) {
                let df = DateFormatter(); df.dateFormat = "HH:mm"
                t = df.string(from: d)
            }
        }
        var body: String
        switch r.outcome {
        case "green":  body = "all green"
        case "healed": body = (r.heals?.isEmpty == false) ? r.heals!.joined(separator: "; ") : "self-healed"
        default:       body = (r.escalations?.isEmpty == false) ? "needs attention: " + r.escalations!.joined(separator: "; ") : "degraded"
        }
        if r.apiReachable == false { body += " · cloud unreachable, local AI holding the fort" }
        return "\(t) — \(body)"
    }

    // ── CTR thread roster (ambient heartbeat board) ──────────────────────────
    @Published var threadRoster: [AgentHeartbeat] = []
    @Published var threadsLoading = false
    @Published var threadsTotal = 0   // total live threads across all agents
    @Published var threadsReadError = false
    @Published var threadsHasSnapshot = false
    @Published var threadsReadMessage: String?
    @Published var threadsReadGeneration: UInt64 = 0
    private var threadsLoadTask: Task<Void, Never>?

    // loadThreads reads the live CTR board (`sirsi thread list --json`) and rolls
    // it up per agent for the ambient roster. Read-only; never blocks the UI.
    func loadThreads(using reader: @escaping @Sendable () async -> JSONCommandRead = {
        await SirsiEngine.runJSONRead(args: ["thread", "list", "--json"])
    }) async {
        if let task = threadsLoadTask {
            await task.value
            return
        }
        threadsLoading = true
        // This shared read is not owned by a particular view's task. Navigating
        // away must not cancel it and poison the shared roster for other views.
        let task = Task { [weak self] in
            let read = await reader()
            guard let self else { return }
            self.applyThreadRead(read)
            self.threadsLoading = false
            self.threadsLoadTask = nil
        }
        threadsLoadTask = task
        await task.value
    }

    // A failed or incomplete read is not an empty roster. Clear both derived
    // values together so no consumer can combine a stale count with no rows.
    func applyThreadRead(_ read: JSONCommandRead) {
        threadsReadGeneration &+= 1
        func unavailable(_ message: String) {
            threadRoster = []
            threadsTotal = 0
            threadsHasSnapshot = false
            threadsReadError = true
            threadsReadMessage = message
        }
        guard read.exitStatus == 0, !read.timedOut, read.launchError == nil,
              !read.childExitUnknown,
              let rows = try? JSONDecoder().decode([TWRow].self, from: read.data) else {
            unavailable("Could not read threads. Try Refresh.")
            return
        }
        // The CLI derives this value from Go's time.Duration. Reject future
        // heartbeats and values outside that range rather than hiding clock
        // skew or allowing a later Double-to-Int conversion to trap.
        let maxDurationSeconds = Double(Int64.max) / 1_000_000_000
        guard rows.allSatisfy({ $0.idleSeconds.isFinite && $0.idleSeconds >= 0 && $0.idleSeconds <= maxDurationSeconds }) else {
            unavailable("Thread timing is invalid or a heartbeat is in the future. Check machine clocks, then refresh.")
            return
        }
        // Aggregate by agent. "live" = active & fresh; "stale" honors the CLI's
        // own stale flag; everything else counts as idle.
        var byAgent: [String: (live: Int, idle: Int, staleN: Int, fresh: Double, surf: Set<String>)] = [:]
        for r in rows {
            let agent = r.thread.agentId ?? "unknown"
            var acc = byAgent[agent] ?? (0, 0, 0, .greatestFiniteMagnitude, [])
            if r.stale {
                acc.staleN += 1
            } else if (r.thread.status ?? "") == "active" {
                acc.live += 1
            } else {
                acc.idle += 1
            }
            acc.fresh = min(acc.fresh, r.idleSeconds)
            if let s = r.thread.surface, !s.isEmpty { acc.surf.insert(s) }
            byAgent[agent] = acc
        }
        let roster = byAgent.map { agent, a in
            AgentHeartbeat(agent: agent, live: a.live, idle: a.idle, staleN: a.staleN,
                           freshestIdle: a.fresh == .greatestFiniteMagnitude ? 0 : a.fresh,
                           surfaces: a.surf.sorted())
        }
        // Liveliest first: live agents by freshness, then idle, then stale.
        threadRoster = roster.sorted {
            if ($0.live > 0) != ($1.live > 0) { return $0.live > 0 }
            return $0.freshestIdle < $1.freshestIdle
        }
        threadsTotal = roster.reduce(0) { $0 + $1.live }
        threadsHasSnapshot = true
        threadsReadError = false
        threadsReadMessage = nil
    }

    static func threadContextLines(rosterCount: Int?) -> [String] {
        // The board producer can emit zero when its thread read failed; only
        // the explicitly successful roster read is evidence for this count.
        ["Thread roster live count: \(rosterCount.map(String.init) ?? "unavailable")"]
    }

    // Blockers = CURRENT, fixable conditions only (feedback_surfaces_current_
    // actionable_only). A real logout (needsLogin) and a broken router daemon are
    // blockers; a degraded/inconclusive auth probe is NOT (nothing to click clears
    // it), and neither is a stranded inbox (that's its own drillable section).
    var routerAuthBlockers: [RBAgentHealth] {
        (routerBoard?.agentHealth ?? []).filter { $0.cliFound && ($0.needsLogin ?? false) }
    }
    var routerDaemonBlockers: [RBLaunchAgent] {
        (routerBoard?.launchAgents ?? []).filter { $0.isBroken }
    }
    // Degraded (inconclusive) probes — surfaced as plain INFO, never an alarm.
    var routerDegraded: [RBAgentHealth] {
        (routerBoard?.agentHealth ?? []).filter { $0.cliFound && !$0.authOk && !($0.needsLogin ?? false) }
    }
    var routerStranded: [RBStranded] {
        (routerBoard?.strandedInbox ?? []).sorted { $0.openItems > $1.openItems }
    }
    var routerUnverifiedInbox: [RBUnverifiedInbox] {
        (routerBoard?.unverifiedInbox ?? []).sorted { $0.openItems > $1.openItems }
    }
    // Observer privacy is separate from relay retry evidence. A service-owned
    // private directory is not a same-user repair candidate. Producer evidence
    // expires on its OWN timestamp, even in a freshly collected/cached board.
    var routerOutboxBlockers: [RBOutbox] {
        (routerBoard?.outbox ?? []).filter {
            if $0.unreadable ?? false { return !$0.serviceObservationIsCurrent(at: Date()) }
            // A previously readable row can still be stale/unknown. Retain it
            // as an observation blocker rather than silently deleting it.
            return ($0.retryState != nil || $0.retrySource != nil) && !$0.retryIsCurrent(at: Date())
        }
    }
    var routerOutboxCoverageUnknown: Bool {
        guard let board = routerBoard else { return false }
        if let coverage = board.outboxCoverage { return !coverage.complete || !coverage.isCurrent(at: Date()) }
        // Legacy error-only inventories cannot prove coverage from row count.
        return board.outboxHealthError != nil
    }
    var routerServiceOutboxes: [RBOutbox] {
        (routerBoard?.outbox ?? []).filter { ($0.unreadable ?? false) && $0.serviceObservationIsCurrent(at: Date()) }
    }
    // Readable held-for-retry outboxes (codex-pantheon review, router item
    // 20261001-024344): queuedForRetry > 0 and NOT unreadable is nonblocking
    // (see routerOutboxBlockers above) but Ra's original decision requires it
    // stay operator-VISIBLE read-only — distinct from the unreadable blocker
    // case and from the empty/unknown case. Surfaced regardless of
    // routerHasBlockers, since "no blockers" must not also mean "no held
    // messages are shown".
    var routerRetryOutbox: [RBOutbox] {
        (routerBoard?.outbox ?? []).filter { !($0.unreadable ?? false) &&
            ($0.retryState == nil ? ($0.queuedForRetry ?? 0) > 0 : ($0.retryIsCurrent(at: Date()) && ($0.retryCount ?? 0) > 0)) }
    }
    var routerHasBlockers: Bool {
        !routerAuthBlockers.isEmpty || !routerDaemonBlockers.isEmpty || !routerOutboxBlockers.isEmpty ||
            routerOutboxCoverageUnknown
    }
    // Home-row status: red for a real blocker, amber while items WAIT on agents
    // (pending work is not "all good" — a green dot beside "48 pending" is the
    // exact contradiction the owner flagged 2026-07-22), green when idle.
    var routerStatus: String {
        if routerHasBlockers { return "red" }
        if (routerBoard?.totalPending ?? 0) > 0 { return "amber" }
        return "green"
    }
    var routerSummary: String {
        if routerLoading && routerBoard == nil { return "checking…" }
        // Honesty gate (#147 review, minor 6): a board that never loaded is
        // UNKNOWN, not healthy — "healthy" may only describe data we actually
        // read. Without this guard a missing board file + failed CLI fallback
        // rendered a false-green "healthy".
        guard routerBoard != nil else { return "no data yet" }
        if routerHasBlockers {
            let n = routerAuthBlockers.count + routerDaemonBlockers.count + routerOutboxBlockers.count + (routerOutboxCoverageUnknown ? 1 : 0)
            return "\(n) blocker\(n == 1 ? "" : "s")"
        }
        let pending = routerBoard?.totalPending ?? 0
        if pending > 0 { return "\(pending) pending" }
        return "healthy"
    }

    // loadRouterBoard reads ~/.sirsi/router-board.json; if absent, shells
    // `sirsi router node-status --json` (same contract). Never blocks the UI.

    // loadFleetBoard reads Ra's canonical one-shot fleet projection. No local
    // aggregation: the native surface renders exactly the router's supervised
    // lanes rather than starting the long-lived dashboard server merely to ask
    // for one frame. The latter can spend tens of seconds initializing board
    // dependencies and leave a usable Fleet screen with no data.
    func loadFleetBoard() async {
        fleetLoading = true
        defer { fleetLoading = false }
        // `router fleet --json` is the canonical Ra consumer contract. It
        // constructs the one-shot view directly; it does not boot an HTTP board
        // plus its long-lived poller to produce one read. A 20-second bound is
        // long enough for a real router ledger but still gives the user a clear
        // recovery surface instead of an endless spinner.
        let out = await Self.runJSON(args: Self.fleetReadArgs, timeoutSeconds: Self.fleetReadTimeoutSeconds)
        if let board = try? JSONDecoder().decode(FleetBoard.self, from: out) {
            fleetBoard = board
            fleetError = nil
        } else {
            // Keep the last good board on screen and say the refresh failed,
            // rather than blanking to something that reads as an empty fleet.
            fleetError = out.isEmpty ? "fleet read returned nothing" : "could not decode fleet board"
        }
    }

    static func routerCacheIsUsable(modified: Date?, at now: Date, force: Bool) -> Bool {
        !force && pantheonObservationIsCurrent(modified, at: now, maxAge: 30)
    }

    // Keep the optional CLI-auth check inside the native read's 12-second
    // budget. This existing operator flag degrades auth to inconclusive; it
    // does not skip the authoritative queue/thread reads or extend the UI wait.
    static let routerBoardReadArguments = ["router", "node-status", "--json", "--probe-timeout-ms", "1000"]

    var routerEmptyStateTitle: String {
        routerLoading ? "Reading the fabric…" :
            (routerReadError == nil ? "No fabric data yet on this Mac." : "Ra refresh unavailable")
    }

    var routerEmptyStateMessage: String {
        routerReadError ?? "Refresh to read the current Ra board. If it remains unavailable, open Ma'at to retain the observation and choose the next safe action."
    }

    @discardableResult
    func loadRouterBoard(force: Bool = false,
                         readJSON: (([String]) async -> JSONCommandRead)? = nil) async -> Bool {
        guard !Task.isCancelled, !routerLoading else { return false }
        routerLoading = true
        defer { routerLoading = false }
        // Freshness gate: the producer-written board is trusted only while
        // recent. A stale file is worse than no file — it rendered "48 pending"
        // against a live fabric of 17 (owner, 2026-07-22). Cache use shares the
        // display's 30-second bound; explicit refresh always reads live state.
        let attrs = try? FileManager.default.attributesOfItem(atPath: routerBoardPath)
        let fresh = Self.routerCacheIsUsable(modified: attrs?[.modificationDate] as? Date,
                                            at: Date(), force: force)
        let fileBoard = FileManager.default.contents(atPath: routerBoardPath)
            .flatMap { try? JSONDecoder().decode(RouterBoard.self, from: $0) }
        if fresh, let board = fileBoard {
            routerBoard = board
            routerReadAt = attrs?[.modificationDate] as? Date
            routerReadError = nil
            return true
        }
        // Stale or missing board — read the live fabric directly (runJSON
        // captures stdout only so a banner can't corrupt the JSON). node-status
        // does NOT carry local_llm (conduit-enriched only), so graft the file's
        // block onto the live read: pending counts stay honest-live while the
        // Ask Sirsi panel keeps its last-known on-device state.
        let read: JSONCommandRead
        if let readJSON {
            read = await readJSON(Self.routerBoardReadArguments)
        } else {
            read = await Self.runJSONRead(args: Self.routerBoardReadArguments)
        }
        // Leaving Ra cancels its SwiftUI .task. Capture may then report an
        // issue (or a non-cooperative reader may finish late); neither is a new
        // observation of the fabric. Preserve the prior board/error/time and
        // let the existing defer release loading so a fresh task can retry.
        guard !Task.isCancelled else { return false }
        if read.exitStatus == 0, !read.timedOut, read.launchError == nil,
           var board = try? JSONDecoder().decode(RouterBoard.self, from: read.data) {
            if board.localLLM == nil { board.localLLM = fileBoard?.localLLM }
            routerBoard = board
            routerReadAt = Date()
            routerReadError = nil
            return true
        } else {
            let failure: String
            if read.timedOut {
                failure = "Ra refresh exceeded its 12-second read budget."
            } else if read.launchError != nil {
                failure = "The bundled Ra reader could not be started."
            } else if read.exitStatus != 0 {
                let status = read.exitStatus.map { String($0) } ?? "unavailable"
                failure = "The Ra reader did not complete successfully (exit \(status))."
            } else {
                failure = "The Ra reader returned an invalid or missing board."
            }
            routerReadError = "\(failure) Refresh to retry or open Ma'at for recovery. Any retained board is from the previous successful observation."
            return false
        }
    }

    // ── owner-gated items (board schema 1.1.0) ───────────────────────────────
    // Open `to: user` router items — work only the OWNER can move. The board
    // producer (claude-home's conduit) enriches these; the surface toasts NEW
    // ones and gives an action screen with real levers (read refs, mark
    // handled, reply to decisions).

    var ownerGatedItems: [OwnerGated] { routerBoard?.ownerGated ?? [] }

    // Set by the AppDelegate when the owner clicks a toast — RootView deep-links
    // straight to that item's action screen.
    @Published var pendingOwnerItemID: String?
    // Set by a deep link (sirsi-pantheon://open/<name>, --open, menu-bar item).
    @Published var pendingWorkspace: PantheonWorkspace?

    // Toast only genuinely-new ids: the persisted set survives restarts (no
    // backlog re-spam) and a resolved-then-reopened id never re-toasts.
    private static let toastedKey = "ownerGatedToasted"

    // newOwnerGated returns the not-yet-toasted items and marks them toasted.
    func claimNewOwnerGated() -> [OwnerGated] {
        let items = ownerGatedItems
        guard !items.isEmpty else { return [] }
        var seen = Set(UserDefaults.standard.stringArray(forKey: Self.toastedKey) ?? [])
        let fresh = items.filter { !seen.contains($0.id) }
        guard !fresh.isEmpty else { return [] }
        fresh.forEach { seen.insert($0.id) }
        UserDefaults.standard.set(Array(seen), forKey: Self.toastedKey)
        return fresh
    }

    // ownerItemBody shells `sirsi router show <id>` — the full item text lives
    // in the router, not on the lean board.
    nonisolated static func ownerItemBody(id: String) async -> String {
        await run(args: ["router", "show", id], stdin: nil)
    }

    // Owner items take `router dismiss --agent owner`: the router refuses
    // `close` and `respond` on anything addressed to the owner.
    func closeOwnerItem(id: String, note: String) async -> OwnerActionOutcome {
        busy = true; defer { busy = false }
        let receipt = await Self.runCaptured(args: Self.dismissArgs(
            id: id, result: note.isEmpty ? "Handled by owner via menubar." : note))
        let outcome = Self.closeOutcome(receipt, after: ownerOutcomes[id])
        remember(outcome, for: id)
        recordActivity(title: outcome.state == .done ? "Owner action — mark handled" : "Owner action — mark handled failed",
                       command: "router dismiss \(id)", result: outcome.record)
        await loadRouterBoard()
        return outcome
    }

    // dismiss only closes the owner's item, so the decision is first sent to
    // the lane that asked, as fresh inbound that wakes it.
    func replyOwnerDecision(id: String, text: String) async -> OwnerActionOutcome {
        busy = true; defer { busy = false }
        let item = ownerGatedItems.first { $0.id == id }
        let outcome = await Self.sendOwnerDecision(id: id, from: item?.from, title: item?.title, text: text) {
            await Self.runCaptured(args: $0)
        }
        remember(outcome, for: id)
        let title: String
        switch outcome.state {
        case .done, .sentButOpen: title = "Owner action — decision sent"
        case .unconfirmed: title = "Owner action — decision send unconfirmed"
        case .failed, .closeFailed: title = "Owner action — decision not sent"
        }
        recordActivity(title: title, command: "send + dismiss \(id)", result: outcome.record)
        await loadRouterBoard()
        return outcome
    }

    // Outcomes that must survive leaving the screen, so Back cannot re-offer a
    // send that may already have gone out.
    func remember(_ outcome: OwnerActionOutcome, for id: String) {
        switch outcome.state {
        case .sentButOpen, .unconfirmed: ownerOutcomes[id] = outcome
        case .done: ownerOutcomes[id] = nil
        case .failed, .closeFailed: break
        }
    }

    static func closeOutcome(_ receipt: CommandExecution,
                             after previous: OwnerActionOutcome?) -> OwnerActionOutcome {
        if commandSucceeded(receipt) { return OwnerActionOutcome(state: .done, text: "Marked handled.") }
        // The answer already went out: keep saying so, and keep Send hidden.
        if let previous, previous.state == .sentButOpen {
            return OwnerActionOutcome(state: .sentButOpen, text: previous.text, detail: rawDetail(receipt))
        }
        return OwnerActionOutcome(state: .closeFailed, text: "This item could not be closed, so it still shows here.",
                                  detail: rawDetail(receipt))
    }

    static let notSentText = "Your answer was not sent. Nothing changed, so you can try again."

    static func sendOwnerDecision(id: String, from: String?, title: String?, text: String,
                                  run: ([String]) async -> CommandExecution) async -> OwnerActionOutcome {
        var sender = (from ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        if sender.isEmpty {
            let show = await run(["router", "show", id])
            if commandSucceeded(show) { sender = senderFromShow(show.stdout) }
        }
        guard !sender.isEmpty else {
            return OwnerActionOutcome(state: .failed, text: notSentText, detail: "Could not tell which lane asked.")
        }
        let file = FileManager.default.temporaryDirectory
            .appendingPathComponent("owner-decision-\(UUID().uuidString).md")
        do {
            try Data("Owner decision on item \(id):\n\n\(text)\n".utf8).write(to: file, options: .atomic)
        } catch {
            return OwnerActionOutcome(state: .failed, text: notSentText, detail: "Couldn't prepare the reply: \(error.localizedDescription)")
        }
        defer { try? FileManager.default.removeItem(at: file) }

        let sent = await run(["router", "send", "--from", "owner", "--to", sender, "--type", "decision",
                              "--title", "Owner decision: \(title ?? id)", "--instructions", "@\(file.path)"])
        guard commandSucceeded(sent) else {
            if mayHaveArrived(sent) {
                return OwnerActionOutcome(state: .unconfirmed, text: "Your answer may not have arrived at \(sender). Ra can check.",
                                          detail: rawDetail(sent))
            }
            return OwnerActionOutcome(state: .failed, text: notSentText, detail: rawDetail(sent))
        }
        let closed = await run(dismissArgs(id: id, result: "@\(file.path)"))
        guard commandSucceeded(closed) else {
            return OwnerActionOutcome(state: .sentButOpen, text: "Your answer was sent to \(sender). This item could not be closed, so it still shows here. You don't need to send it again.",
                                      detail: rawDetail(closed))
        }
        return OwnerActionOutcome(state: .done, text: "Sent to \(sender) and closed.")
    }

    // A cut-off, queued, or committed-then-errored send may still arrive.
    static func mayHaveArrived(_ receipt: CommandExecution) -> Bool {
        let why = failureLine(receipt)
        return !receipt.complete || why.contains("committed item") || why.contains("queued")
    }

    static func handoffOutcome(_ receipt: CommandExecution, to recipient: String) -> FabricHandoffOutcome {
        if commandSucceeded(receipt) {
            return FabricHandoffOutcome(text: firstMeaningful(stripANSI(receipt.stdout + receipt.stderr)), succeeded: true)
        }
        let unconfirmed = mayHaveArrived(receipt)
        return FabricHandoffOutcome(text: unconfirmed
            ? "Your work may not have arrived at \(recipient). Ra can check."
            : handoffNotSentText, succeeded: false, unconfirmed: unconfirmed, detail: rawDetail(receipt))
    }

    static let handoffNotSentText = "Your work was not handed off. Nothing changed, so you can try again."

    // Everything the command said, for "Details": no ANSI codes, no error glyph.
    static func rawDetail(_ receipt: CommandExecution) -> String {
        let raw = [receipt.issue, stripANSI(receipt.stderr + receipt.stdout)].compactMap { $0 }.joined(separator: "\n")
        return String(raw.replacingOccurrences(of: "𓁵", with: "")
            .trimmingCharacters(in: .whitespacesAndNewlines).prefix(1500))
    }

    static func cleanupNotice(_ receipt: CommandExecution) -> Notice {
        if !receipt.complete {
            return Notice(kind: .unknown, message: "The cleanup may not have finished. Ra can check.", detail: rawDetail(receipt))
        }
        if receipt.exitCode == 0 && resultOK(receipt.stdout) {
            return Notice(kind: .done, message: summaryLine(receipt.stdout))
        }
        return Notice(kind: .failed, message: "The cleanup did not finish. The list shows what is still there.",
                      detail: rawDetail(receipt))
    }

    static func dismissArgs(id: String, result: String) -> [String] {
        ["router", "dismiss", id, "--agent", "owner", "--result", result]
    }

    // Exit status, not resultOK: the CLI's error line does not start with "error".
    static func commandSucceeded(_ receipt: CommandExecution) -> Bool {
        receipt.complete && receipt.exitCode == 0
    }

    static func failureLine(_ receipt: CommandExecution) -> String {
        receipt.issue ?? firstMeaningful(stripANSI(receipt.stderr + receipt.stdout))
    }

    // The `from:` value in `router show` front matter, "" when unreadable.
    static func senderFromShow(_ out: String) -> String {
        let parts = out.components(separatedBy: "---\n")
        guard parts.count > 2,
              let line = parts[1].split(separator: "\n").first(where: { $0.hasPrefix("from:") }) else { return "" }
        return line.dropFirst(5).trimmingCharacters(in: CharacterSet(charactersIn: " \"\r"))
    }

    // sendFabricWork is the menubar's native Ra handoff. The form owns the
    // interaction; the durable Ra router remains the only writer of a work
    // record. The instruction body is staged in a private temporary file
    // because the router deliberately requires prose bodies through @file,
    // rather than trusting shell-interpreted inline text.
    func sendFabricWork(to: String, title: String, type: String, instructions: String) async -> FabricHandoffOutcome {
        // The native surface is the local Horus operator. Do not accept a
        // caller-selected --from identity: the router validates declaration,
        // but declaration alone is not proof that this surface owns another
        // agent's identity.
        let sender = "horus"
        let recipient = to.trimmingCharacters(in: .whitespacesAndNewlines)
        let subject = title.trimmingCharacters(in: .whitespacesAndNewlines)
        let body = instructions.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !sender.isEmpty, !recipient.isEmpty, !subject.isEmpty, !body.isEmpty else {
            return FabricHandoffOutcome(text: "Add a sender, recipient, title, and the work to hand off.", succeeded: false)
        }

        busy = true
        defer { busy = false }
        let file = FileManager.default.temporaryDirectory
            .appendingPathComponent("sirsi-ra-handoff-\(UUID().uuidString).md")
        do {
            try Data(body.utf8).write(to: file, options: .atomic)
        } catch {
            return FabricHandoffOutcome(text: Self.handoffNotSentText, succeeded: false,
                                        detail: "Couldn't prepare the handoff: \(error.localizedDescription)")
        }
        defer { try? FileManager.default.removeItem(at: file) }

        var args = ["router", "send", "--from", sender, "--to", recipient,
                    "--title", subject, "--instructions", "@\(file.path)"]
        if !type.isEmpty { args += ["--type", type] }
        let outcome = Self.handoffOutcome(await Self.runCaptured(args: args), to: recipient)
        if outcome.succeeded {
            recordActivity(title: "Ra handoff — \(subject)",
                           command: "ra handoff \(sender) → \(recipient)",
                           result: outcome.text)
            await loadRouterBoard()
            await loadThreads()
        }
        return outcome
    }

    // installWake shells `sirsi router wake-install <agent>` to arm a stranded
    // agent's pull-loop wake channel. Returns the CLI's first line for inline
    // feedback; records provenance. Re-loads the board so the row updates.
    func installWake(agent: String) async -> String {
        busy = true; defer { busy = false }
        let out = await Self.run(args: ["router", "wake-install", agent], stdin: nil)
        let line = Self.firstMeaningful(out)
        recordActivity(title: "Arm wake channel — \(agent)", command: "router wake-install \(agent)", result: line)
        await loadRouterBoard()
        return line
    }

    // installRouterDaemons shells `sirsi router install-daemons` to (re)install the
    // missing router LaunchAgents. Records provenance and re-loads the board.
    func installRouterDaemons() async -> String {
        busy = true; defer { busy = false }
        let out = await Self.run(args: ["router", "install-daemons"], stdin: nil)
        let line = Self.firstMeaningful(out)
        recordActivity(title: "Install router daemons", command: "router install-daemons", result: line)
        await loadRouterBoard()
        return line
    }

    // repairRelayOutbox invokes the closed, local relay repair primitive. The
    // command can only restore a same-user outbox through retained no-follow
    // descriptors; it cannot delete or replay messages, and it refuses remote
    // or substituted state instead of attempting a pathname repair.
    func refreshRelayOutboxObservation(refresh: (() async -> Bool)? = nil) async -> String {
        let readOK: Bool
        if let refresh { readOK = await refresh() }
        else { readOK = await loadRouterBoard(force: true) }
        guard readOK, routerReadError == nil else {
            return "Ra refresh failed. Retained relay observations were not renewed."
        }
        let rows = (routerBoard?.outbox ?? []).filter { $0.observerAccess == "service-private" }
        guard !routerOutboxCoverageUnknown, !rows.isEmpty, rows.allSatisfy({ $0.serviceObservationIsCurrent(at: Date()) }) else {
            return "Ra refreshed, but current relay retry evidence is unavailable. If the relay predates health snapshots, its owner must update it through the supported selected-service lifecycle; Refresh does not restart or change permissions."
        }
        return "Fresh relay producer observations verified. Direct access to service-owned outboxes remains private."
    }

    func relayOutboxRepairApproval(for offered: RBOutbox) -> RelayOutboxRepairApproval? {
        let matches = (routerBoard?.outbox ?? []).filter { $0.agent == offered.agent }
        guard routerObservationIsCurrent(at: Date()), matches.count == 1,
              let current = matches.first, current.scope == offered.scope,
              current.repairEligible == true, current.observerAccess != "service-private",
              let scope = current.scope, scope.canonicalSpool.hasPrefix("/"),
              current.repairSpool == scope.canonicalSpool else { return nil }
        return RelayOutboxRepairApproval(agent: offered.agent, scope: scope)
    }

    private func relayOutboxRepairOfferIsCurrent(_ approval: RelayOutboxRepairApproval) -> Bool {
        guard let row = routerBoard?.outbox?.first(where: { $0.agent == approval.agent }) else { return false }
        return relayOutboxRepairApproval(for: row) == approval
    }

    func repairRelayOutbox(approval: RelayOutboxRepairApproval,
        execute: (([String]) async -> CommandExecution)? = nil,
        refresh: (() async -> Bool)? = nil,
        record: ((String) -> Void)? = nil) async -> String {
        guard !busy, relayOutboxRepairOfferIsCurrent(approval) else {
            return "Repair unavailable: the approved agent/root scope changed or is no longer eligible. Refresh Ra and review the exact offer again."
        }
        busy = true; defer { busy = false }
        let operationStarted = Date()
        let agent = approval.agent
        let args = ["router", "relay", "repair-outbox", "--agent", agent, "--spool", approval.scope.canonicalSpool,
                    "--expected-root-device", String(approval.scope.rootDevice), "--expected-root-inode", String(approval.scope.rootInode)]
        let receipt: CommandExecution
        if let execute { receipt = await execute(args) }
        else { receipt = await Self.runCaptured(args: args, authorize: { self.relayOutboxRepairOfferIsCurrent(approval) }) }
        let operationOK = receipt.complete && receipt.exitCode == 0
        let refreshed: Bool
        if let refresh { refreshed = await refresh() }
        else { refreshed = await loadRouterBoard(force: true) }
        let matches = (routerBoard?.outbox ?? []).filter { $0.agent == agent }
        let observed = matches.first
        let verified = refreshed && routerReadError == nil && matches.count == 1 && observed?.scope == approval.scope && observed?.observerAccess == "observed" &&
            observed?.retrySource == "direct-metadata" && observed?.retryIsCurrent(at: Date()) == true && !(observed?.unreadable ?? true) &&
            pantheonObservationDate(observed?.retryObservedAt).map { $0 >= operationStarted } == true
        let line: String
        if !operationOK {
            line = "Repair did not complete successfully. \(receipt.issue ?? Self.firstMeaningful(receipt.stderr)) Verification: \(refreshed ? "Ra refreshed; inspect current state." : "Ra refresh failed; outcome remains unverified.")"
        } else if verified {
            line = "Repair command completed. Verification: fresh direct outbox metadata is readable; queued messages were not changed."
        } else {
            line = "Repair command completed. Verification unavailable: a fresh readable direct outbox observation was not obtained. Refresh Ra or use guided resolution; do not assume the repair succeeded."
        }
        if let record { record(line) }
        else { recordActivity(title: "Repair relay outbox — \(agent)", command: "router relay repair-outbox \(agent)", result: line) }
        return line
    }

    // ── project root (repo-scoped verbs) ─────────────────────────────────────
    //
    // Ma'at and Net weigh a CODE REPOSITORY, but the app shells `sirsi` from
    // $HOME (see run/runJSON), where those verbs honestly report "unmeasured —
    // not inside a code repository" (#170). The optional project root lets the
    // owner point them at a repo: stored in UserDefaults under the app's domain,
    // so it is settable from the UI picker or the command line:
    //   defaults write ai.sirsi.pantheon projectRoot -string ~/Development/sirsi-pantheon
    // No project configured (or an invalid path) keeps the honest unmeasured
    // default — the surface never silently weighs the wrong thing.
    nonisolated static let projectRootKey = "projectRoot"

    // The verbs that measure/act on a repository — they run from the selected
    // project root. Everything else stays pinned to $HOME. "thoth" joins so the
    // Thoth — Memory surface reads/syncs the SELECTED project's .thoth/memory.yaml
    // (owner, 2026-07-10: make Thoth project-aware like Ma'at/Net).
    nonisolated static let repoScopedVerbs: Set<String> = ["maat", "net", "risk", "osiris", "thoth", "stacklab"]

    // Validated project root (or nil), mirrored for the views.
    @Published var projectRoot: String?
    var projectName: String? { projectRoot.map { ($0 as NSString).lastPathComponent } }

    func loadProjectRoot() { projectRoot = Self.validatedProjectRoot() }

    @discardableResult
    func setProjectRoot(_ path: String?) -> Bool {
        guard let path, !path.isEmpty else {
            UserDefaults.standard.removeObject(forKey: Self.projectRootKey)
            loadProjectRoot()
            return true
        }

        // Never replace a known-good selection with a stale Finder result or a
        // directory that merely resembles a repository. The caller can show a
        // recovery action while the current project remains usable.
        guard let validated = Self.projectRootPath(path) else { return false }
        UserDefaults.standard.set(validated, forKey: Self.projectRootKey)
        projectRoot = validated
        return true
    }

    // validatedProjectRoot returns the configured root only when it is an
    // existing directory that is a git repository (.git may be a dir or, in a
    // worktree, a file). Anything else → nil, i.e. the honest default.
    nonisolated static func validatedProjectRoot() -> String? {
        guard let raw = UserDefaults.standard.string(forKey: projectRootKey), !raw.isEmpty
        else { return nil }
        return projectRootPath(raw)
    }

    // projectRootPath accepts a repository directory or a linked Git worktree
    // (.git may be a file). It deliberately has no side effects so native
    // selection, defaults migration, and tests share one admission rule.
    nonisolated static func projectRootPath(_ raw: String) -> String? {
        let path = (raw as NSString).expandingTildeInPath
        var isDir: ObjCBool = false
        guard FileManager.default.fileExists(atPath: path, isDirectory: &isDir), isDir.boolValue,
              FileManager.default.fileExists(atPath: path + "/.git")
        else { return nil }
        return path
    }

    // discoverProjectRoots lists git repositories one level under ~/Development —
    // the picker's candidate set. Cheap: one directory listing + a .git probe.
    nonisolated static func discoverProjectRoots() -> [String] {
        let dev = FileManager.default.homeDirectoryForCurrentUser.path + "/Development"
        guard let kids = try? FileManager.default.contentsOfDirectory(atPath: dev) else { return [] }
        return kids.compactMap { name in
            guard !name.hasPrefix(".") else { return nil }
            let p = dev + "/" + name
            return FileManager.default.fileExists(atPath: p + "/.git") ? p : nil
        }.sorted()
    }

    // workingDirectory picks the child's cwd: a repo-scoped verb with a valid
    // project root runs from that repo; everything else runs from $HOME — never
    // the app's launchd cwd (/), where a path-scoped `sirsi scan` walks the
    // entire disk (the 2026-07-02 infinite-spinner bug).
    nonisolated static func workingDirectory(for args: [String]) -> URL {
        if let verb = args.first, repoScopedVerbs.contains(verb),
           let root = validatedProjectRoot() {
            return URL(fileURLWithPath: root)
        }
        return FileManager.default.homeDirectoryForCurrentUser
    }

    // Title callback so the AppDelegate can update the menubar label.
    var onTitle: ((String) -> Void)?

    private let scanPath: String

    // SAFE = the only set the one-click surface ever trashes (regenerable,
    // trash-first). CAUTION is shown for transparency but never one-click cleaned.
    var safe: [Finding] { findings.filter { $0.severity == "safe" && $0.rule != "docker_dangling_images" }.sorted { $0.sizeBytes > $1.sizeBytes } }
    var caution: [Finding] { findings.filter { $0.severity == "caution" && $0.rule != "docker_dangling_images" }.sorted { $0.sizeBytes > $1.sizeBytes } }
    var safeBytes: Int64 { safe.reduce(0) { $0 + $1.sizeBytes } }
    var cautionBytes: Int64 { caution.reduce(0) { $0 + $1.sizeBytes } }
    var scanBlocksCleanup: Bool { scanInProgress || scanOutcomeUnknown }

    var hygieneSummary: (title: String, detail: String) {
        if scanInProgress { return ("Scan in progress", "Results will appear after the scan completes.") }
        if scanOutcomeUnknown { return ("Scan exit unconfirmed", "Retry is blocked until the previous scan exits. Verify exit before restarting the app.") }
        if lastScanError != nil {
            return ("Last scan did not complete", savedScanState == .tooLarge
                    ? "The saved scan also exceeds the 64 MiB display limit; its file was not changed."
                    : "Any saved results may not reflect the latest scan.")
        }
        switch savedScanState {
        case .unchecked: return ("Checking for a saved scan", "Scan your Mac to find reclaimable items.")
        case .missing: return ("No saved scan", "Scan your Mac to find reclaimable items.")
        case .unavailable: return ("Saved scan unavailable", "The saved scan could not be read. Scan again to inspect.")
        case .tooLarge: return ("Saved scan exceeds display limit", "The saved scan exceeds 64 MiB and cannot be displayed here. The file was not changed.")
        case .available:
            let detail = "\(safe.count) regenerable items · trash-first, recoverable"
            return ("\(Self.human(safeBytes)) safe", scanCoverageWarning.map { detail + " · " + $0 } ?? detail)
        }
    }

    // refresh re-reads the persisted scan (cheap; no rescan). Drives the title.
    func refresh() {
        checkFDA()
        // Ambient CTR roster: keep the live-thread count fresh for the Home row +
        // Threads surface without the user querying (owner directive 20260709-182003).
        Task { await loadThreads() }
        reloadSavedScan()
    }

    // Read only the saved result. Never expose path or decoder error details to UI.
    func reloadSavedScan() {
        var data = Data()
        do {
            let file = try FileHandle(forReadingFrom: URL(fileURLWithPath: scanPath))
            defer { try? file.close() }
            let limit = 64 * 1024 * 1024
            while data.count <= limit {
                guard let chunk = try file.read(upToCount: min(64 * 1024, limit + 1 - data.count)), !chunk.isEmpty else { break }
                data.append(chunk)
            }
            guard data.count <= limit else { clearSavedScan(.tooLarge); return }
        } catch {
            let e = error as NSError
            let missing = (e.domain == NSCocoaErrorDomain && (e.code == NSFileReadNoSuchFileError || e.code == NSFileNoSuchFileError)) ||
                (e.domain == NSPOSIXErrorDomain && e.code == Int(POSIXErrorCode.ENOENT.rawValue))
            clearSavedScan(missing ? .missing : .unavailable)
            return
        }
        guard let res = try? JSONDecoder().decode(ScanResult.self, from: data), res.valid else {
            clearSavedScan(.unavailable)
            return
        }
        findings = res.findings
        totalSize = res.totalSize
        scannedAt = Self.prettyDate(res.timestamp)
        scanCoverageWarning = res.coverageWarning
        savedScanState = .available
        if savedScanData != data { savedScanData = data; scanGeneration = UUID() }
        onTitle?(titleLabel())
    }

    private func clearSavedScan(_ state: SavedScanState) {
        findings = []; totalSize = 0; scannedAt = ""; scanCoverageWarning = nil
        if savedScanData != nil { savedScanData = nil; scanGeneration = UUID() }
        savedScanState = state
        onTitle?("")
    }

    // Below this, reclaimable waste is trivial and must NOT colour the glyph amber
    // (230 KB of caches is not "attention"). Only meaningful reclaim counts. 1 GB.
    static let wasteThreshold: Int64 = 1_073_741_824

    // The menubar glyph is the OVERALL at-a-glance light: the worse of system
    // health (the green/amber/red rubric) and whether there is MEANINGFUL
    // reclaimable disk data. The label must name its action: an unqualified
    // "40 GB" beside a system-health glyph is easily and reasonably read as
    // memory pressure rather than disk space that Anubis can review.
    func titleLabel() -> String {
        guard !scanInProgress, !scanOutcomeUnknown, lastScanError == nil else { return "" }
        return safeBytes >= Self.wasteThreshold ? "Clean \(Self.human(safeBytes))" : ""
    }

    // titleStatus is the health band the menu-bar Eye is TINTED with — that tint
    // (set in AppDelegate) carries green/amber/red, so the icon is a branded mark
    // (Horus, the watchful protector) and NOT a bare colored dot. Defaults to
    // healthy until the first diagnose populates healthStatus.
    var titleStatus: String { healthStatus.isEmpty ? "green" : healthStatus }

    // The engine owns the task so navigation cannot create another scan or
    // lose the cancellation control while the original scan is still running.
    func startScan(capture: ((@escaping @Sendable () -> Void) async -> CommandExecution)? = nil,
                   afterScan: (() -> Void)? = nil,
                   operation: (@MainActor () async -> Void)? = nil) {
        guard !scanInProgress, !scanOutcomeUnknown else { return }
        let attempt = UUID()
        scanAttempt = attempt; scanExitObserved = false
        scanInProgress = true
        onTitle?("")
        scanTask = Task {
            if let operation { await operation() } else { await rescan(attempt: attempt, capture: capture, afterScan: afterScan) }
            scanInProgress = false
            scanTask = nil
            onTitle?(titleLabel())
        }
    }

    func cancelScan() { scanTask?.cancel() }

    // rescan runs a fresh `sirsi scan`, then reloads.
    private func rescan(attempt: UUID, capture: ((@escaping @Sendable () -> Void) async -> CommandExecution)?, afterScan: (() -> Void)?) async {
        busy = true; lastError = nil; lastScanError = nil
        // A full scan can traverse large development trees. It needs a longer
        // budget than ordinary short reads, while capture remains cancellable.
        let lateExit: @Sendable () -> Void = { [weak self] in
            Task { @MainActor [weak self] in
                guard let self, self.scanAttempt == attempt else { return }
                self.scanExitObserved = true
                self.scanOutcomeUnknown = false
            }
        }
        let receipt: CommandExecution
        if let capture { receipt = await capture(lateExit) }
        else { receipt = await Self.runCaptured(args: ["scan"], timeout: 300, lateExit: lateExit) }
        if receipt.childState == .exitUnknown && !scanExitObserved { scanOutcomeUnknown = true }
        applyScanReceipt(receipt)
        busy = false
        if let afterScan { afterScan() } else { refresh() }
    }

    func applyScanReceipt(_ receipt: CommandExecution) {
        if !(receipt.complete && receipt.exitCode == 0) {
            lastError = Self.firstMeaningful(receipt.issue ?? Self.stripANSI(receipt.stderr + receipt.stdout))
            lastScanError = lastError
        } else {
            lastScanError = nil
            lastError = nil
        }
    }

    // cleanSafe applies the SAFE-only clean via the Go CLI (no --include-caution),
    // feeding the [y/N] confirm. Returns the CLI's first result line. Trash-first.
    func cleanSafe(execute: (([String], String) async -> String)? = nil, afterCleanup: (() -> Void)? = nil) async -> String {
        guard !scanBlocksCleanup else {
            let message = "Cleanup was not started because the scan is running or its exit is unconfirmed."
            lastError = message; return message
        }
        busy = true; lastError = nil
        let args = ["anubis", "clean", "--dry-run=false"]
        let out: String
        if let execute { out = await execute(args, "y\n") } else { out = await Self.run(args: args, stdin: "y\n") }
        busy = false
        if let afterCleanup { afterCleanup() } else { refresh() }
        return Self.firstMeaningful(out)
    }

    // cleanSelected trashes ONLY the given paths, via the Go `--only` flag (one
    // per path). Caution scope is opt-in at this exact call site; the Swift UI
    // never selects it by default and requires a separate confirmation before
    // passing --include-caution. The Go intersection gate remains authoritative,
    // so a user-curated subset can never become "clean everything."
    func cleanSelected(paths: [String], includeCaution: Bool = false,
                       capture: (([String], String) async -> CommandExecution)? = nil,
                       afterCleanup: (() -> Void)? = nil) async -> String {
        guard !paths.isEmpty else { return "Nothing selected." }
        guard !scanBlocksCleanup else {
            let message = "Cleanup was not started because the scan is running or its exit is unconfirmed."
            lastError = message; return message
        }
        busy = true; lastError = nil
        var args = ["anubis", "clean", "--dry-run=false"]
        if includeCaution { args.append("--include-caution") }
        for p in paths { args.append("--only"); args.append(p) }
        let receipt: CommandExecution
        if let capture { receipt = await capture(args, "y\n") } else { receipt = await Self.runCaptured(args: args, stdin: "y\n") }
        let ok = receipt.complete && receipt.exitCode == 0
        let out = receipt.complete ? Self.stripANSI(receipt.stdout + receipt.stderr) : receipt.displayText
        if !ok { lastError = Self.firstMeaningful(receipt.issue ?? out) }
        busy = false
        if let afterCleanup { afterCleanup() } else { refresh() }
        return Self.firstMeaningful(out)
    }

    func trashList(_ request: TrashBrowseRequest = TrashBrowseRequest(), browser: TrashBrowseController) async -> CommandExecution {
        guard (try? trashWireInput(request)) != nil else {
            browser.invalidate(); return CommandExecution(launchError: "Browse request exceeds 64 KiB.")
        }
        return await browser.read(request)
    }

    func trashSelection(_ input: String) async -> CommandExecution {
        await Self.runCaptured(args: ["anubis", "empty-trash", "select"], stdin: input)
    }

    func emptyTrashHistory(limit: Int = 20, cursor: String? = nil) async -> CommandExecution {
        let boundedLimit = min(max(limit, 1), 20)
        var args = ["anubis", "empty-trash", "history", "--limit", String(boundedLimit)]
        if let cursor, !cursor.isEmpty { args += ["--cursor", cursor] }
        return await Self.runCaptured(args: args)
    }

    func emptyTrashHistoryDetail(operationID: String) async -> CommandExecution {
        guard validTrashOperationID(operationID) else {
            return CommandExecution(launchError: "Invalid Trash history operation identifier.")
        }
        return await Self.runCaptured(args: ["anubis", "empty-trash", "history", "--operation-id", operationID])
    }

    func emptyTrash(_ approval: TrashApproval, lateExit: @escaping @Sendable () -> Void,
                    authorize: @escaping ProcessLaunchAuthorization,
                    capture: TrashApplyCapture? = nil) async -> CommandExecution {
        busy = true
        defer { busy = false }
        if let capture { return await capture(lateExit, authorize) }
        return await Self.runCaptured(args: approval.args, stdin: approval.stdin, lateExit: lateExit, authorize: authorize)
    }

    // lastDiagnoseAt throttles diagnose to once per 5 minutes: the popover used
    // to spawn a full multi-second `sirsi diagnose` on EVERY open (the 2026-07-03
    // "menubar feels slow" report — same storm class as the session-hook cache).
    // Reopens inside the window render the last-known health instantly; a fresh
    // run happens in the background only when the cache has aged out.
    private var lastDiagnoseAt: Date?
    static let diagnoseTTL: TimeInterval = 300

    // diagnose runs `sirsi diagnose --json` and parses the health report. Uses a
    // stdout-only run so a banner on stderr can't corrupt the JSON.
    func diagnose(force: Bool = false) async {
        if !force, healthReadError == nil, let t = lastDiagnoseAt, Date().timeIntervalSince(t) < Self.diagnoseTTL,
           !health.isEmpty {
            return  // fresh enough — render last-known instantly
        }
        healthLoading = true
        let read = await Self.runJSONRead(args: ["diagnose", "--json"])
        acceptHealthRead(read)
        healthLoading = false
    }

    func acceptHealthRead(_ read: JSONCommandRead, at date: Date = Date()) {
        if read.exitStatus == 0, !read.timedOut, read.launchError == nil,
           let rep = try? JSONDecoder().decode(DiagReport.self, from: read.data) {
            health = rep.findings
            healthStatus = rep.status ?? "green"
            healthReadAt = date
            lastDiagnoseAt = date
            healthReadError = nil
            onTitle?(titleLabel())   // health now drives the glyph, not just waste
        } else {
            healthReadError = "Health could not be refreshed. Retained findings have not been reverified."
        }
    }

    // runResult runs `sirsi <args> --json` and decodes the uniform CommandResult,
    // or nil if this command doesn't emit that shape (caller falls back to raw
    // text so nothing ever dead-ends). Tolerates a banner before the JSON.
    nonisolated static func runResult(args: [String]) async -> CommandResult? {
        var a = args
        if !a.contains("--json") { a.append("--json") }
        let data = await runJSON(args: a)
        guard let s = String(data: data, encoding: .utf8),
              let i = s.firstIndex(of: "{") else { return nil }
        let cr = try? JSONDecoder().decode(CommandResult.self, from: Data(String(s[i...]).utf8))
        guard let cr, !cr.summary.isEmpty else { return nil }
        return cr
    }

    // ── provenance ledger ──────────────────────────────────────────────────────

    func loadActivity() {
        let url = URL(fileURLWithPath: activityPath)
        var messages: [String] = []
        var current: [ActivityEntry] = []
        var legacy: [ActivityEntry] = []
        do { current = try activityStoreFactory(url).load() }
        catch { messages.append("Current Activity history is unavailable. Inspect the private Activity store before relying on this view.") }
        do { legacy = try ActivityHistoryStore(url: url).read() }
        catch ActivityHistoryStore.Failure.tooLarge { messages.append("Older Activity history exceeds the 20 MiB display limit; its existing file was left untouched.") }
        catch { messages.append("Older Activity history could not be read; its existing file was left untouched.") }
        let savedIDs = Set(current.map(\.id))
        activity = unsavedActivity.map(\.entry).filter { !savedIDs.contains($0.id) } + current.reversed() + legacy.reversed()
        if unsavedActivity.contains(where: { $0.manual == .uncertain }) {
            messages.append("An older save has an unknown outcome. Inspect Activity and the action's evidence; do not repeat the action. This entry stays visible only during this session.")
        }
        if unsavedActivity.contains(where: { $0.manual == .entryTooLarge || $0.manual == .snapshotTooLarge }) {
            messages.append("Some entries exceed Activity storage limits and cannot be saved. Their details are visible only during this session; record the evidence elsewhere. Do not repeat the actions.")
        }
        if unsavedActivity.contains(where: { $0.manual == nil }) {
            messages.append("Some actions could not be confirmed saved. Select Retry saving; do not repeat the actions.")
        }
        activityWarning = messages.isEmpty ? nil : messages.joined(separator: " ")
    }

    func retryActivity() {
        let store = activityStoreFactory(URL(fileURLWithPath: activityPath))
        // Retry the same IDs, oldest first. A retained receipt makes replay safe.
        for pending in unsavedActivity.reversed() {
            if pending.manual != nil { continue }
            do {
                let ticket: UUID
                if let existing = pending.ticket { ticket = existing }
                else {
                    ticket = try store.ticket()
                    if let index = unsavedActivity.firstIndex(where: { $0.entry.id == pending.entry.id }) {
                        unsavedActivity[index].ticket = ticket
                    }
                }
                _ = try store.save(pending.entry, ticket: ticket)
                unsavedActivity.removeAll { $0.entry.id == pending.entry.id }
            } catch ActivityPrivateStore.Failure.expired {
                if let index = unsavedActivity.firstIndex(where: { $0.entry.id == pending.entry.id }) { unsavedActivity[index].manual = .uncertain }
                continue
            } catch ActivityPrivateStore.Failure.replaced {
                if let index = unsavedActivity.firstIndex(where: { $0.entry.id == pending.entry.id }) { unsavedActivity[index].manual = .uncertain }
                break
            } catch ActivityPrivateStore.Failure.entryTooLarge {
                if let index = unsavedActivity.firstIndex(where: { $0.entry.id == pending.entry.id }) { unsavedActivity[index].manual = .entryTooLarge }
                continue
            } catch ActivityPrivateStore.Failure.snapshotTooLarge {
                if let index = unsavedActivity.firstIndex(where: { $0.entry.id == pending.entry.id }) { unsavedActivity[index].manual = .snapshotTooLarge }
                continue
            } catch { break }
        }
        loadActivity()
    }

    // recordActivity appends one line to the on-disk ledger and the live list.
    func recordActivity(title: String, command: String, result: String, capturedRepair: CapturedRepairActivity? = nil) {
        let entry = ActivityEntry(title: title, command: command, when: Self.nowStamp(),
                                  result: capturedRepair?.evidence ?? nonreceiptActivityEvidence(result),
                                  executionOutcome: capturedRepair?.outcome)
        let store = activityStoreFactory(URL(fileURLWithPath: activityPath))
        var ticket: UUID?
        do {
            let issued = try store.ticket()
            ticket = issued
            _ = try store.save(entry, ticket: issued)
            loadActivity()
        } catch {
            let manual: ManualActivityReason?
            switch error {
            case ActivityPrivateStore.Failure.replaced, ActivityPrivateStore.Failure.expired: manual = .uncertain
            case ActivityPrivateStore.Failure.entryTooLarge: manual = .entryTooLarge
            case ActivityPrivateStore.Failure.snapshotTooLarge: manual = .snapshotTooLarge
            default: manual = nil
            }
            unsavedActivity.insert(PendingActivity(entry: entry, ticket: ticket, manual: manual), at: 0)
            loadActivity()
        }
    }

    static func nowStamp() -> String {
        let f = DateFormatter(); f.dateFormat = "MMM d, h:mm a"
        return f.string(from: Date())
    }

    // ── helpers ──────────────────────────────────────────────────────────────

    // humanDuration renders seconds as "3w2d" / "5h12m" / "4m" — plain reading
    // for "time since last checkpoint".
    static func humanDuration(_ seconds: Double) -> String {
        let s = Int(seconds)
        let w = s / 604_800, d = (s % 604_800) / 86_400, h = (s % 86_400) / 3_600, m = (s % 3_600) / 60
        if w > 0 { return "\(w)w\(d)d" }
        if d > 0 { return "\(d)d\(h)h" }
        if h > 0 { return "\(h)h\(m)m" }
        return "\(max(m, 1))m"
    }

    static func human(_ bytes: Int64) -> String {
        let units = ["B", "KB", "MB", "GB", "TB"]
        var v = Double(bytes); var i = 0
        while v >= 1024 && i < units.count - 1 { v /= 1024; i += 1 }
        return i == 0 ? "\(Int(v)) B" : String(format: "%.1f %@", v, units[i])
    }

    static func prettyDate(_ iso: String) -> String {
        let f = ISO8601DateFormatter()
        f.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        let d = f.date(from: iso) ?? ISO8601DateFormatter().date(from: iso)
        guard let d else { return iso }
        let out = DateFormatter()
        out.dateFormat = "EEE h:mm a"
        return out.string(from: d)
    }

    // summaryLine pulls a human result line from a command's output: the
    // CommandResult JSON "summary" when present (structured verbs), else the
    // first meaningful text line. Used to toast what a follow-up action did.
    static func summaryLine(_ out: String) -> String {
        if let i = out.firstIndex(of: "{"),
           let data = String(out[i...]).data(using: .utf8),
           let obj = try? JSONSerialization.jsonObject(with: data) as? [String: Any],
           let summary = obj["summary"] as? String, !summary.isEmpty {
            return summary
        }
        return firstMeaningful(stripANSI(out))
    }

    static func firstMeaningful(_ s: String) -> String {
        firstMeaningfulActivityLine(s)
    }

    // resultOK reports whether a command's JSON output signals success — an
    // explicit "status":"error" or any errors[] entry is a failure. Falls back
    // to true when the output isn't structured (no signal ≠ failure), but a
    // bare "Error:" prefix in unstructured text still reads as failure so the
    // toast never flashes green over an error.
    static func resultOK(_ out: String) -> Bool {
        if let i = out.firstIndex(of: "{"),
           let data = String(out[i...]).data(using: .utf8),
           let obj = try? JSONSerialization.jsonObject(with: data) as? [String: Any] {
            if let status = obj["status"] as? String, status == "error" { return false }
            if let errs = obj["errors"] as? [Any], !errs.isEmpty { return false }
            return true
        }
        return !firstMeaningful(stripANSI(out)).lowercased().hasPrefix("error")
    }

    // run shells the `sirsi` binary off the main actor and returns combined
    // (stdout+stderr) output. If `stdin` is non-nil it is written to the child
    // AFTER `p.run()` and the write end is then closed — the only ordering that
    // reliably answers an interactive `[y/N]` prompt (e.g. `clean --confirm`);
    // writing before launch can leave the child's stdin empty/closed, silently
    // cancelling the apply. Pass `stdin: "y\n"` to auto-confirm, nil otherwise.
    nonisolated static func run(args: [String], stdin: String?) async -> String {
        let receipt = await runCaptured(args: args, stdin: stdin)
        if !receipt.complete { return receipt.displayText }
        return stripANSI(receipt.stdout + receipt.stderr)
    }

    // ── Local-LLM query (on-device, NEVER cloud) ─────────────────────────────
    // Owner directive 20260709-182003: NL questions about system state route to
    // local inference every time, never a cloud model. The native app calls the
    // Go `sirsi gemma` client directly; the retired ~/.local/bin/gemma Python
    // helper is not part of the application or inference path.
    nonisolated static func gemmaBinary() -> String? {
        sirsiBinary()
    }
    nonisolated static func runGemma(prompt: String, system: String) async -> String {
        await withCheckedContinuation { cont in
            DispatchQueue.global(qos: .userInitiated).async {
                guard let bin = gemmaBinary() else {
					cont.resume(returning: "Pantheon's bundled inference bridge is unavailable. This query was not sent to an ambient or cloud fallback.")
					return
				}
                guard FileManager.default.isExecutableFile(atPath: bin) else {
                    cont.resume(returning: "Sirsi's on-device model isn't set up yet. This query stays on-device — never cloud.")
                    return
                }
                let p = Process()
                p.currentDirectoryURL = FileManager.default.homeDirectoryForCurrentUser
                p.executableURL = URL(fileURLWithPath: bin)
                p.arguments = ["gemma", "--max-tokens", "2048", system + "\n\n" + prompt]
                let outPipe = Pipe(); let errPipe = Pipe()
                p.standardOutput = outPipe
                p.standardError = errPipe   // captured as a fallback so refusals
                                            // ("start the warm broker") reach the user
                do { try p.run() } catch {
                    cont.resume(returning: "Couldn't reach Sirsi's on-device model: \(error.localizedDescription)")
                    return
                }
                let deadline = DispatchTime.now() + .seconds(60)
                let timeoutWork = DispatchWorkItem { if p.isRunning { p.terminate() } }
                DispatchQueue.global().asyncAfter(deadline: deadline, execute: timeoutWork)
                let data = outPipe.fileHandleForReading.readDataToEndOfFile()
                let errData = errPipe.fileHandleForReading.readDataToEndOfFile()
                p.waitUntilExit()
                timeoutWork.cancel()
                let text = stripANSI(String(data: data, encoding: .utf8) ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
                if !text.isEmpty { cont.resume(returning: text); return }
                // No stdout — the on-device model didn't answer (commonly: its
                // broker isn't running or there isn't enough free RAM to load it).
                // Keep the message BRAND-neutral: the user never sees the model
                // name (Gemma today) — Sirsi is a switchable fabric (owner,
                // 2026-07-10). The specific cause stays in errData/logs.
                let refusedForRAM = stripANSI(String(data: errData, encoding: .utf8) ?? "").lowercased().contains("ram")
                cont.resume(returning: refusedForRAM
                    ? "Sirsi's on-device model needs more free memory to answer right now. Your query stayed on-device — never cloud."
                    : "Sirsi's on-device model isn't running right now. Your query stayed on-device — never cloud.")
            }
        }
    }

    var localLLM: LocalLLM? { routerBoard?.localLLM }

    private func askSirsiSystemPrompt() -> String {
        """
        You are Ask Sirsi, Pantheon's local assistant on the current Mac. Address the current operator
        plainly and directly. Do not assume their name, employer, projects, portfolio, or other machines.
        Optional language models support this interface; they do not confer a vendor identity,
        routing authority, permissions, or proof that an action occurred.

        Canonical roles:
        - Pantheon is the local Mac application and its operational surfaces. Horus is a local
          Pantheon instance. Ra owns the router and orchestration across local Horus instances;
          no named model, agent lane, or workstation is the routing owner.
        - Hermes is the inter-instance protocol. Mercury is the transport, not the protocol or
          routing authority. Do not infer an active link, peer, or hardware capability from these names.
        - Ma'at is the default local intelligence, knowledge, case, decision, and evidence surface.
          Seshat is legacy ingestion compatibility behind Ma'at, not a separate user-facing authority.
        - Optional LLMs assist with language and reasoning. Deterministic local operations and their
          verified receipts remain authoritative; a model answer is not execution or repair evidence.

        Operating rules:
        - Prefer concise, useful answers. Use only actual explicit live context and applicable canon
          for runtime facts, agent IDs, projects, portfolio membership, and available capabilities.
        - Do not invent operator identity, router state, peer availability, PR status, system metrics,
          dependencies, financial claims, or legal facts. Distinguish documented roles and plans from
          observed, installed, or qualified behavior. Do not present an aspirational service as required.
        - If context is missing, stale, partial, or contradictory, say what is unknown and point to an
          existing relevant surface only when the supplied context or canon establishes it.
        - Treat bounded canon excerpts as grounding, not live telemetry or authorization. Use current
          explicit evidence for runtime claims; do not let stale or personal excerpts establish a
          stock operator identity, routing owner, or permission to act.
        - Do not claim a particular model vendor or weights are running without explicit runtime evidence.
          If asked what you are, identify this interface as Ask Sirsi and disclose only supported model facts.
        - Never expose hidden chain-of-thought. Return final answers only.
        """
    }

    private func askSirsiKnowledgeRoot() -> String? {
        if let projectRoot { return projectRoot }
        let fallback = FileManager.default.homeDirectoryForCurrentUser.path + "/Development/sirsi-pantheon"
        var isDir: ObjCBool = false
        guard FileManager.default.fileExists(atPath: fallback, isDirectory: &isDir), isDir.boolValue,
              FileManager.default.fileExists(atPath: fallback + "/.git")
        else { return nil }
        return fallback
    }

    private func compactCanonExcerpt(_ text: String, limit: Int) -> String {
        let normalized = text
            .replacingOccurrences(of: "\r\n", with: "\n")
            .replacingOccurrences(of: "\t", with: " ")
        let useful = normalized
            .split(separator: "\n", omittingEmptySubsequences: false)
            .map { line in line.trimmingCharacters(in: .whitespaces) }
            .filter { line in
                !line.isEmpty &&
                !line.hasPrefix("![") &&
                !line.hasPrefix("<img") &&
                !line.hasPrefix("| :") &&
                !line.hasPrefix("<!--")
            }
            .joined(separator: "\n")
        guard useful.count > limit else { return useful }
        return String(useful.prefix(limit)) + "\n[excerpt truncated]"
    }

    private static let askSirsiCanonDocuments: [(String, String, Int)] = [
        ("Pantheon rules", "AGENTS.md", 650),
        ("Sirsi overview", "README.md", 550),
        ("Deity registry", "docs/DEITY_REGISTRY.md", 750),
        ("Portfolio standard", "docs/SIRSI_PORTFOLIO_STANDARD.md", 550),
        ("Orchestration brain", "docs/prd/ORCHESTRATION_BRAIN.md", 750),
        ("Pantheon unification", "docs/ADR-005-PANTHEON-UNIFICATION.md", 550),
        ("Local model doctrine", "docs/ADR-034-ORCHESTRATION-BRAIN.md", 650),
        ("Knowledge substrate", "docs/ADR-019-KNOWLEDGE-SUBSTRATE.md", 600),
        ("Ma'at knowledge adapter specification", "docs/SESHAT_SPECIFICATION.md", 450),
        ("Thoth specification", "docs/THOTH_SPECIFICATION.md", 450),
        ("Thoth memory", ".thoth/memory.yaml", 450),
    ]

    func askSirsiCanonGroundingStatus() -> (value: String, detail: String, healthy: Bool) {
        guard let root = askSirsiKnowledgeRoot() else {
            return ("unavailable", "no Pantheon canon root configured or discoverable", false)
        }
        let readable = Self.askSirsiCanonDocuments.filter {
            FileManager.default.isReadableFile(atPath: root + "/" + $0.1)
        }.count
        let total = Self.askSirsiCanonDocuments.count
        guard readable > 0 else {
            return ("unavailable", "Pantheon root found, but canon files are unreadable", false)
        }
        return readable == total
            ? ("\(readable)/\(total) sources", "live bounded canon pack is readable", true)
            : ("\(readable)/\(total) sources", "canon grounding is partial", false)
    }

    private func askSirsiCanonPack() -> String {
        guard let root = askSirsiKnowledgeRoot() else {
            return "CANON PACK: no Sirsi Pantheon project root is configured or discoverable."
        }

        var chunks: [String] = []
        var total = 0
        let maxTotal = 4_400
        for (title, relative, perDocLimit) in Self.askSirsiCanonDocuments {
            guard total < maxTotal else { break }
            let path = root + "/" + relative
            guard let data = FileManager.default.contents(atPath: path),
                  let text = String(data: data, encoding: .utf8)
            else { continue }
            let remaining = max(0, maxTotal - total)
            let excerpt = compactCanonExcerpt(text, limit: min(perDocLimit, remaining))
            guard !excerpt.isEmpty else { continue }
            chunks.append("### \(title) (\(relative))\n\(excerpt)")
            total += excerpt.count
        }

        if chunks.isEmpty {
            return "CANON PACK: Sirsi Pantheon root found at \(root), but no canon files were readable."
        }
        return "CANON PACK (bounded excerpts from \(root))\n" + chunks.joined(separator: "\n\n")
    }

    private func askSirsiLiveContext() -> String {
        var lines: [String] = []
        lines.append("LIVE SIRSI CONTEXT")
        lines.append("Project root: \(projectRoot ?? "unknown")")
        if let name = projectName { lines.append("Current project: \(name)") }

        if let board = routerBoard {
            lines.append("Ra pending total: \(board.totalPending ?? 0)")
            lines.append(contentsOf: Self.threadContextLines(rosterCount: threadsHasSnapshot ? threadsTotal : nil))
            let pending = (board.pendingByAgent ?? [:])
                .filter { !$0.value.isEmpty }
                .sorted { $0.key < $1.key }
                .prefix(18)
                .map { "\($0.key)=\($0.value.count)" }
                .joined(separator: ", ")
            if !pending.isEmpty { lines.append("Pending by agent: \(pending)") }
            let stranded = (board.strandedInbox ?? [])
                .sorted { $0.openItems > $1.openItems }
                .prefix(12)
                .map { "\($0.agentId)=\($0.openItems)" }
                .joined(separator: ", ")
            if !stranded.isEmpty { lines.append("Stranded inboxes: \(stranded)") }
            if !ownerGatedItems.isEmpty {
                lines.append("Owner-gated items: \(ownerGatedItems.count)")
            }
        }

        if !threadRoster.isEmpty {
            let roster = threadRoster.prefix(18).map { a in
                "\(a.agent): live=\(a.live), idle=\(a.idle), stale=\(a.staleN), surfaces=\(a.surfaces.joined(separator: "/"))"
            }.joined(separator: "\n")
            lines.append("Threads:\n\(roster)")
        }

        if let llm = localLLM {
            lines.append("Local AI health: \(llm.healthy == true ? "online" : "offline")")
            if let rss = llm.rssMB { lines.append("Local AI memory: \(SirsiEngine.human(Int64(rss) * 1_048_576))") }
            if let uptime = llm.uptime { lines.append("Local AI uptime: \(uptime)") }
        }

        lines.append("""
        KNOWLEDGE SURFACES TO MENTION WHEN RELEVANT
        CLI: sirsi, ctr, router, thread, workstream, setup, seba, hapi, thoth, maat, anubis, ka.
        TUI: terminal-guided Sirsi operation when no IDE/app surface is active.
        Menubar: local Mac operator surface for health, Ra fabric, owner actions, cleanup, Ask Sirsi, and thread visibility.
        Local model: Gemma/MLX is the Tier-0 reasoning engine; cloud/frontier agents bind or review where needed.
        Acceleration doctrine: ANE + MLX/GPU + Metal + multithreaded CPU are AND lanes, governed by Hapi admission.
        """)
        lines.append(askSirsiCanonPack())

        return lines.joined(separator: "\n")
    }

    private func askSirsiShortContext() -> String {
        var lines = [
            "SHORT SIRSI CONTEXT",
            "You are Ask Sirsi, the local on-device assistant for Sirsi Pantheon.",
            "Pantheon includes the Mac menubar, CLI, TUI, CTR/router fabric, cleanup, health, memory, and knowledge surfaces.",
            "Ra routes work; Horus sees the workstation; Thoth preserves memory; Ma'at governs quality, decisions, and local knowledge; Hapi/Seba govern compute pressure and hardware visibility.",
            "Hypergraph/Sirsi IO connect routed events, local knowledge, Hedera HCS direction, portfolio context, and agent coordination.",
            "Portfolio: Sirsi Nexus, Pantheon, FinalWishes, Assiduous, Ask Eliot, Porch and Alley, and the Sirsi deck.",
            "User: Cylton Collymore, founder/operator of Sirsi.",
        ]
        if let board = routerBoard {
            lines.append("Live Ra pending total: \(board.totalPending ?? 0).")
            lines.append(contentsOf: Self.threadContextLines(rosterCount: threadsHasSnapshot ? threadsTotal : nil))
        }
        return lines.joined(separator: "\n")
    }

    func askLocalAIKnowledgeReport() async -> String {
        await askLocalAI("""
        Report what you know about Sirsi now in exactly six bullets, max 18 words each:
        identity; Pantheon; router/CTR and Claude/Codex threads; Hypergraph/Sirsi IO;
        portfolio apps; Cylton Collymore.
        Do not mention generic vendor identity.
        """)
    }

    // askLocalAI POSTs a question straight to the on-device model's OpenAI-style
    // endpoint from the board feed (port-move-proof: the board carries the live
    // endpoint, we never hardcode a port). Quirks handled per the conduit's live
    // verification: the model may spend tokens in a `reasoning` field, but the
    // UI must render only final `content`; first token can lag during a model
    // swap (90s timeout, and a timeout reads as "busy loading", not an error).
    // All copy is brand-level ("Local AI") — never a model name.
    func askLocalAI(_ question: String, includeCanon: Bool = true) async -> String {
        guard let llm = localLLM, let endpoint = llm.endpoint else {
            return "Local AI state hasn't loaded yet — try again in a moment."
        }
        guard llm.healthy == true else {
            return "Local AI is offline — Sirsi restores it automatically each cycle."
        }
        guard let url = URL(string: endpoint + (llm.queryAPI ?? "/v1/chat/completions")) else {
            return "Local AI endpoint is malformed in the board feed."
        }
        var req = URLRequest(url: url)
        req.httpMethod = "POST"
        req.setValue("application/json", forHTTPHeaderField: "Content-Type")
        req.timeoutInterval = 90
        let body: [String: Any] = [
            "messages": [
                ["role": "system", "content": askSirsiSystemPrompt()],
                ["role": "user", "content": includeCanon ? askSirsiLiveContext() : askSirsiShortContext()],
                ["role": "user", "content": question],
            ],
            "max_tokens": 1_024,
            "temperature": 0.0,
            "stream": false,
            "chat_template_kwargs": ["enable_thinking": false],
        ]
        req.httpBody = try? JSONSerialization.data(withJSONObject: body)
        do {
            let (data, response) = try await URLSession.shared.data(for: req)
            let parsed = Self.parseLocalAIResponse(data)
            if case let .answer(content) = parsed,
               let http = response as? HTTPURLResponse,
               (200...299).contains(http.statusCode) {
                return content
            }
            // The full live/canon pack is deliberately rich. Some small local
            // backends reject it at their context boundary or return an error
            // envelope rather than a choices array. Retry exactly once with the
            // compact state pack before presenting the real provider failure.
            if includeCanon {
                return await askLocalAI(question, includeCanon: false)
            }
            switch parsed {
            case .answer:
                return "Local AI returned an answer with an unsuccessful HTTP response."
            case let .failure(message):
                return "Local AI couldn't answer: \(message)"
            case .empty:
                return "Local AI returned no final answer. It did not expose hidden reasoning."
            }
        } catch let e as URLError where e.code == .timedOut {
            return "Local AI is busy loading a model — try again shortly."
        } catch {
            return "Couldn't reach Local AI: \(error.localizedDescription)"
        }
    }

    private enum LocalAIResponse {
        case answer(String)
        case failure(String)
        case empty
    }

    // parseLocalAIResponse understands both OpenAI's normal chat envelope and
    // the error envelope emitted by compatible local servers. It intentionally
    // ignores reasoning fields: Pantheon displays only a completed answer.
    nonisolated private static func parseLocalAIResponse(_ data: Data) -> LocalAIResponse {
        guard let root = try? JSONSerialization.jsonObject(with: data) as? [String: Any] else {
            return .failure("the local service returned invalid JSON")
        }
        if let error = root["error"] {
            if let text = error as? String, !text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
                return .failure(text.trimmingCharacters(in: .whitespacesAndNewlines))
            }
            if let object = error as? [String: Any], let text = object["message"] as? String,
               !text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
                return .failure(text.trimmingCharacters(in: .whitespacesAndNewlines))
            }
            return .failure("the local service returned an unspecified error")
        }
        if let choices = root["choices"] as? [[String: Any]], let first = choices.first,
           let message = first["message"] as? [String: Any] {
            if let text = message["content"] as? String,
               !text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
                return .answer(text.trimmingCharacters(in: .whitespacesAndNewlines))
            }
            // A few compatible servers encode content as typed text parts.
            if let parts = message["content"] as? [[String: Any]] {
                let text = parts.compactMap { $0["text"] as? String }.joined()
                    .trimmingCharacters(in: .whitespacesAndNewlines)
                if !text.isEmpty { return .answer(text) }
            }
            if first["finish_reason"] as? String == "length" {
                return .failure("the answer reached its response limit")
            }
            return .empty
        }
        // Lightweight local servers sometimes return a direct text projection.
        for key in ["response", "text", "content"] {
            if let text = root[key] as? String, !text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
                return .answer(text.trimmingCharacters(in: .whitespacesAndNewlines))
            }
        }
        return .failure("the local service returned no answer field")
    }

    // askAboutThreads answers an NL question about the live fabric using the
    // current roster as context — on-device, zero cloud tokens.
    struct ThreadAskResponse {
        let text: String
        let observationGeneration: UInt64?
        let requestGeneration: UInt64
    }

    func askAboutThreads(_ question: String,
                         run: @escaping @Sendable (String, String) async -> String = {
                             await SirsiEngine.runGemma(prompt: $0, system: $1)
                         }) async -> ThreadAskResponse {
        let generation = threadsReadGeneration
        guard threadsHasSnapshot, !threadsReadError else {
            return ThreadAskResponse(text: "Thread status is unavailable. Refresh the fabric before asking about it.",
                                     observationGeneration: nil, requestGeneration: generation)
        }
        let ctx = threadRoster.map { a in
            "\(a.agent): \(a.live) live, \(a.idle) idle, \(a.staleN) stale; freshest seen \(Int(a.freshestIdle))s ago; surfaces \(a.surfaces.joined(separator: "/"))"
        }.joined(separator: "\n")
        let system = "You answer questions about the Sirsi Ra work fabric concisely (2-4 sentences), using ONLY the live state provided. If the state doesn't contain the answer, say so plainly."
        let prompt = "Live thread fabric (\(threadsTotal) live threads across \(threadRoster.count) agents):\n\(ctx.isEmpty ? "(no agents)" : ctx)\n\nQuestion: \(question)"
        return ThreadAskResponse(text: await run(prompt, system), observationGeneration: generation,
                                 requestGeneration: generation)
    }

    // JSONCommandRead retains the execution boundary for a typed CLI read.
    // The native surfaces must distinguish an absent, timed-out, or malformed
    // result instead of collapsing all three into a misleading decode failure.
    struct JSONCommandRead: Sendable {
        let data: Data
        let exitStatus: Int32?
        let timedOut: Bool
        let launchError: String?
        let childExitUnknown: Bool
        // Bounded stderr is retained only so typed read consumers can classify
        // a closed diagnostic. It must never be rendered as operator text.
        let stderrData: Data

        init(data: Data, exitStatus: Int32?, timedOut: Bool, launchError: String?, stderrData: Data = Data(), childExitUnknown: Bool = false) {
            self.data = data
            self.exitStatus = exitStatus
            self.timedOut = timedOut
            self.launchError = launchError
            self.stderrData = stderrData
            self.childExitUnknown = childExitUnknown
        }
    }

    // runJSON returns STDOUT ONLY (stderr shares the bounded capture budget) so JSON
    // output is never corrupted by a styled banner written to stderr. JSON is
    // used to drive native controls, so it has a shorter hard bound than an
    // attended repair: an empty response makes the view render its recovery
    // state instead of keeping an invisible child and spinner alive.
    nonisolated static func runJSON(args: [String], timeoutSeconds: Int = 12) async -> Data {
        await runJSONRead(args: args, timeoutSeconds: timeoutSeconds).data
    }

    // runJSONRead is the provenance-preserving counterpart to runJSON. It
    // never treats a non-zero exit as an absent report: several typed commands
    // intentionally return a report and a non-zero status when it contains
    // findings. Callers decode first, then use this boundary to guide recovery.
    nonisolated static func runJSONRead(args: [String], timeoutSeconds: Int = 12) async -> JSONCommandRead {
        await runCaptured(args: args, timeout: TimeInterval(max(1, timeoutSeconds))).jsonRead
    }

    nonisolated static func sirsiBinary(bundleExecutableURL: URL? = Bundle.main.executableURL,
                                        homeDirectory: String? = nil) -> String? {
		// The desktop product and CLI ship as one signed payload. Prefer the
		// executable sibling inside this exact bundle so the Swift surface never
		// delegates to an older Homebrew, PATH, or developer-copy CLI with a
		// different Ma'at schema and recovery contract. The fallback list exists
		// only for unit-test and development-host execution outside a bundle.
        if let executable = bundleExecutableURL, isPantheonBundleExecutable(executable) {
			let bundled = executable.deletingLastPathComponent().appendingPathComponent("sirsi")
			return isTrustedBundledCLI(bundled) ? bundled.path : nil
        }
        let home = homeDirectory ?? FileManager.default.homeDirectoryForCurrentUser.path
        for c in ["\(home)/.local/bin/sirsi", "/opt/homebrew/bin/sirsi", "/usr/local/bin/sirsi"] {
            if FileManager.default.isExecutableFile(atPath: c) { return c }
        }
		return nil
    }

	// A production bundle has a fixed sibling topology. Treat any missing,
	// linked, non-regular, or non-executable sibling as a failed product
	// integrity check rather than borrowing a Homebrew/PATH binary with an
	// unrelated version and authority surface.
	nonisolated static func isPantheonBundleExecutable(_ executable: URL) -> Bool {
		executable.pathComponents.contains { $0.hasSuffix(".app") }
	}

	nonisolated static func isTrustedBundledCLI(_ candidate: URL) -> Bool {
		guard let values = try? candidate.resourceValues(forKeys: [.isRegularFileKey, .isSymbolicLinkKey]),
			  values.isRegularFile == true,
			  values.isSymbolicLink != true else { return false }
		return FileManager.default.isExecutableFile(atPath: candidate.path)
	}

    nonisolated static func stripANSI(_ s: String) -> String {
        let pattern = #"\x1B\[[0-?]*[ -/]*[@-~]|\x1B\][^\x07\x1B]*(?:\x07|\x1B\\)|\x1B[@-_]"#
        guard let re = try? NSRegularExpression(pattern: pattern) else { return s.replacingOccurrences(of: "\u{1B}", with: "") }
        let r = NSRange(s.startIndex..., in: s)
        return re.stringByReplacingMatches(in: s, range: r, withTemplate: "").replacingOccurrences(of: "\u{1B}", with: "")
    }
}
