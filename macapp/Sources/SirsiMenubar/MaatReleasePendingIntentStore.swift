import Darwin
import Foundation

// Local recovery evidence only. The caller owns a stable private directory and
// must retain an existing private anchor outside the directory and protect both
// ancestries and entries with cooperative writers and appropriate ACLs. Losing
// both anchor and directory defeats this binding; never reinitialize lost state.
// No operation here deletes an intent, including after an uncertain outcome.
struct MaatReleasePendingIntent: Codable, Equatable {
    let schema: Int
    let attemptID: String
    let root: String
    let reviewDigest: String
    let directoryDevice: Int64
    let directoryInode: UInt64
    let fileDevice: Int64
    let fileInode: UInt64
}

struct MaatReleaseRecordReceipt: Codable, Equatable {
    let root: String?
    let attemptID: String
    let reviewDigest: String
    let decisionEvidence: String
    let recordedAt: String
    let screenCount: Int
    let screenAmbiguous: Bool
    let replayed: Bool?
    var repairReconciled: Bool? = nil
    var historyContinuityUnverified: Bool? = nil
    enum CodingKeys: String, CodingKey {
        case root
        case attemptID = "attempt_id"
        case reviewDigest = "review_digest"
        case decisionEvidence = "decision_evidence"
        case recordedAt = "recorded_at"
        case screenCount = "screen_count"
        case screenAmbiguous = "screen_ambiguous"
        case replayed
        case repairReconciled = "repair_reconciled"
        case historyContinuityUnverified = "history_continuity_unverified"
    }
    var credentialStatusText: String {
        replayed == true ? "Original record recovered without a new identity observation; current readiness is not established." : "Matching public metadata observation recorded at the retained time; current readiness is not established."
    }
    func matches(_ intent: MaatReleasePendingIntent) -> Bool {
        let prefix = "maat-system-one:sha256="
        let suffix = decisionEvidence.hasPrefix(prefix) ? String(decisionEvidence.dropFirst(prefix.count)) : ""
        let validEvidence = suffix.utf8.count == 64 && suffix.utf8.allSatisfy { (48...57).contains($0) || (97...102).contains($0) }
        let fractional = ISO8601DateFormatter()
        fractional.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        let standard = ISO8601DateFormatter()
        let validRepair = (repairReconciled == nil && historyContinuityUnverified == nil) ||
            (repairReconciled != nil && repairReconciled == historyContinuityUnverified)
        return validRepair && (intent.schema == 1 ? root == intent.root : root == nil && replayed != nil) && attemptID == intent.attemptID && reviewDigest == intent.reviewDigest &&
            validEvidence && screenCount > 0 && screenAmbiguous == (screenCount > 1) &&
            (fractional.date(from: recordedAt) != nil || standard.date(from: recordedAt) != nil)
    }
}


struct MaatReleasePendingIntentStore {
    struct Operations {
        var write: (Int32, UnsafeRawPointer, Int) -> Int = { Darwin.write($0, $1, $2) }
        var sync: (Int32) -> Int32 = { Darwin.fsync($0) }
        var authoritySync: (Int32) -> Int32 = { Darwin.fsync($0) }
        var afterAuthoritySync: () -> Void = {}
        var afterCreate: () -> Void = {}
        var afterFileSync: () -> Void = {}
        var entryOpened: () -> Void = {}
        var entryClosed: () -> Void = {}
    }

    enum Failure: Error {
        case invalidIntent, unsafeDirectory, changedDirectory, changedEntry(String)
        case ambiguousIntents
        case io(String, Int32), tooManyEntries
    }

    enum Entry {
        case intent(MaatReleasePendingIntent)
        case issue(name: String, reason: String)
    }

    enum InitializationInspection: Equatable {
        case initialized
        case emptyRequiresReview
        case damagedOrAmbiguous
    }

    enum Preparation {
        case existing(MaatReleasePendingIntent)
        case created(MaatReleasePendingIntent)
    }

    private struct Binding: Codable, Equatable {
        let schema: Int
        let generation: String
        let directoryDevice: Int64
        let directoryInode: UInt64
        let anchorDevice: Int64
        let anchorInode: UInt64
    }

    private struct Completion: Codable {
        let schema: Int
        let intent: MaatReleasePendingIntent
        let receipt: MaatReleaseRecordReceipt
        let fileDevice: Int64
        let fileInode: UInt64
    }

    private let completionPrefix = "credential-completion-"

    private let marker = ".maat-intent-generation-v1"
    private let directory: String
    private let anchor: String
    private let operations: Operations
    private let setupBase: String?
    private let maximumEntries = 256
    private let maximumBytes = 4096

    // The caller provisions and durably retains an initially empty, private regular
    // anchor file. It must never replace or truncate it to recover this store.
    init(directory: URL, anchor: URL, operations: Operations = Operations()) {
        self.directory = directory.standardizedFileURL.path
        self.anchor = anchor.standardizedFileURL.path
        let d = directory.standardizedFileURL
        let a = anchor.standardizedFileURL
        // The provisioner's fixed names opt into mandatory setup verification.
        let canonical = d.lastPathComponent == "maat-release-ui-intents-v1" || a.lastPathComponent == "maat-release-ui-anchor-v1"
        self.setupBase = canonical ? a.deletingLastPathComponent().path : nil
        self.operations = operations
    }

    // All writers that require deduplication must use this operation. Locks are
    // nonblocking; a busy result may be retried, never interpreted as absence.
    func prepareOrReuse(root: String, reviewDigest: String, credential: Bool = false) throws -> Preparation {
        try prepareLocked(root: root, reviewDigest: reviewDigest, attemptID: UUID(), reuse: true, credential: credential)
    }

    // Explicit-ID creation remains available for recovery and existing callers;
    // it does not provide the prepareOrReuse uniqueness contract.
    func prepare(root: String, reviewDigest: String, attemptID: UUID = UUID()) throws -> MaatReleasePendingIntent {
        guard case let .created(intent) = try prepareLocked(root: root, reviewDigest: reviewDigest, attemptID: attemptID, reuse: false) else {
            throw Failure.ambiguousIntents
        }
        return intent
    }

    private func prepareLocked(root: String, reviewDigest: String, attemptID: UUID, reuse: Bool, credential: Bool = false) throws -> Preparation {
        let initial = MaatReleasePendingIntent(schema: credential ? 2 : 1, attemptID: attemptID.uuidString.lowercased(), root: root, reviewDigest: reviewDigest, directoryDevice: 0, directoryInode: 0, fileDevice: 0, fileInode: 0)
        guard valid(initial), URL(fileURLWithPath: root).resolvingSymlinksInPath().path == root else { throw Failure.invalidIntent }
        var isDirectory: ObjCBool = false
        guard FileManager.default.fileExists(atPath: root, isDirectory: &isDirectory), isDirectory.boolValue else { throw Failure.invalidIntent }
        return try withLocks { dir, anchorFD in
        try bind(dir, anchorFD: anchorFD, initialize: setupBase == nil)
        try verifyDirectory(dir)
        let currentNames = try names(dir).sorted()
        let scanned = try entries(dir, names: currentNames)
        let credentialState = try credentialCompletionState(dir, listed: currentNames, scanned: scanned)
        let partialIDs = Set(credentialState.partials.map(\.attemptID))
        let pendingCredentials = scanned.reduce(into: 0) { count, entry in
            if case .intent(let intent) = entry, intent.schema == 2,
               credentialState.completions[intent.attemptID] == nil || partialIDs.contains(intent.attemptID) { count += 1 }
        }
        if reuse {
            var match: MaatReleasePendingIntent?
            for entry in scanned {
                switch entry {
                case .issue:
                    throw Failure.changedEntry("invalid retained entry")
                case let .intent(intent):
                    if credential && intent.schema == 2 {
                        if credentialState.completions[intent.attemptID] != nil && !partialIDs.contains(intent.attemptID) { continue }
                        if intent.reviewDigest != reviewDigest { throw Failure.ambiguousIntents }
                    }
                    if intent.schema == initial.schema && intent.root == root && intent.reviewDigest == reviewDigest {
                        guard match == nil else { throw Failure.ambiguousIntents }
                        match = intent
                    }
                }
            }
            try bind(dir, anchorFD: anchorFD, initialize: false)
            if let match { return .existing(match) }
        }
        // Reserve a completion and one create-only recovery slot for every
        // unfinished credential, including when a source intent is created.
        guard currentNames.count + 1 + 2 * (pendingCredentials + (credential ? 1 : 0)) <= maximumEntries else { throw Failure.tooManyEntries }
        try verifyDirectory(dir)
        let name = initial.attemptID + ".json"
        let fd = openat(dir, name, O_RDWR | O_CREAT | O_EXCL | O_NOFOLLOW | O_CLOEXEC, mode_t(0o600))
        guard fd >= 0 else { throw Failure.io("create", errno) }
        var open = true
        defer { if open { Darwin.close(fd) } }
        operations.afterCreate()
        let identity = try checkedFile(fd, name: name)
        try verifyEntry(dir, name: name, fd: fd, identity: identity)
        var parentIdentity = stat()
        guard fstat(dir, &parentIdentity) == 0 else { throw Failure.io("stat directory", errno) }
        let intent = MaatReleasePendingIntent(schema: initial.schema, attemptID: initial.attemptID, root: root, reviewDigest: reviewDigest, directoryDevice: Int64(parentIdentity.st_dev), directoryInode: parentIdentity.st_ino, fileDevice: Int64(identity.st_dev), fileInode: identity.st_ino)
        let data = try JSONEncoder().encode(intent)
        guard data.count <= maximumBytes else { throw Failure.invalidIntent }
        try data.withUnsafeBytes { bytes in
            var offset = 0
            while offset < bytes.count {
                let n = operations.write(fd, bytes.baseAddress!.advanced(by: offset), bytes.count - offset)
                guard n > 0, n <= bytes.count - offset else { throw Failure.io("write; outcome requires reconciliation", errno) }
                offset += n
            }
        }
        guard operations.sync(fd) == 0 else { throw Failure.io("sync file; outcome requires reconciliation", errno) }
        operations.afterFileSync()
        var readback = [UInt8](repeating: 0, count: data.count)
        let readCount = readback.withUnsafeMutableBytes { Darwin.pread(fd, $0.baseAddress, $0.count, 0) }
        var afterWrite = stat()
        guard readCount == data.count, fstat(fd, &afterWrite) == 0, afterWrite.st_size == data.count,
              Data(readback) == data else { throw Failure.changedEntry(name) }
        try verifyEntry(dir, name: name, fd: fd, identity: identity)
        try bind(dir, anchorFD: anchorFD, initialize: false)
        guard operations.sync(dir) == 0 else { throw Failure.io("sync directory; outcome requires reconciliation", errno) }
        try verifyEntry(dir, name: name, fd: fd, identity: identity)
        let closeResult = Darwin.close(fd)
        open = false
        guard closeResult == 0 else { throw Failure.io("close file; outcome requires reconciliation", errno) }
        return .created(intent)
        }
    }

    func enumerate() throws -> [Entry] {
        try enumerate(initialize: true)
    }

    // Viewing retained work must not initialize a missing binding.
    func enumerateExisting() throws -> [Entry] {
        try enumerate(initialize: false)
    }

    private func enumerate(initialize: Bool) throws -> [Entry] {
        return try withLocks { dir, anchorFD in
        try bind(dir, anchorFD: anchorFD, initialize: initialize && setupBase == nil)
        let names = try names(dir).sorted()
        try verifyDirectory(dir)
        let entries = try entries(dir, names: names)
        try verifyDirectory(dir)
        try bind(dir, anchorFD: anchorFD, initialize: false)
        return entries
        }
    }

    // Inspection never initializes or repairs anything. A missing/damaged setup
    // authority or a busy lock throws instead of being interpreted as empty.
    func inspectInitialization() throws -> InitializationInspection {
        guard setupBase != nil else { throw Failure.unsafeDirectory }
        return try withLocks { dir, anchorFD in
            let a = try checkedFile(anchorFD, name: "anchor")
            var markerStat = stat()
            let markerResult = fstatat(dir, marker, &markerStat, AT_SYMLINK_NOFOLLOW)
            let markerMissing = markerResult != 0 && errno == ENOENT
            if a.st_size == 0 && markerMissing {
                return try names(dir).isEmpty ? .emptyRequiresReview : .damagedOrAmbiguous
            }
            do {
                try bind(dir, anchorFD: anchorFD, initialize: false, syncAuthority: false)
                for entry in try entries(dir, names: names(dir)) {
                    if case .issue = entry { return .damagedOrAmbiguous }
                }
                return .initialized
            } catch { return .damagedOrAmbiguous }
        }
    }

    // Explicitly reviewed operation: an empty anchor may reflect lost evidence.
    // The caller must warn the user and obtain confirmation before invoking it.
    func initializeEmptyAfterReview() throws {
        guard setupBase != nil else { throw Failure.unsafeDirectory }
        try withLocks { dir, anchorFD in
            let a = try checkedFile(anchorFD, name: "anchor")
            var markerStat = stat()
            guard a.st_size == 0,
                  fstatat(dir, marker, &markerStat, AT_SYMLINK_NOFOLLOW) != 0, errno == ENOENT,
                  try names(dir).isEmpty else { throw Failure.ambiguousIntents }
            try bind(dir, anchorFD: anchorFD, initialize: true)
        }
    }

    // Re-establish durability before the caller may launch; no execution occurs here.
    func confirmForLaunch(_ intent: MaatReleasePendingIntent) throws -> MaatReleasePendingIntent {
        try withLocks { dir, anchorFD in
            try bind(dir, anchorFD: anchorFD, initialize: setupBase == nil)
            guard valid(intent) else { throw Failure.invalidIntent }
            let name = intent.attemptID + ".json"
            let fd = openat(dir, name, O_RDONLY | O_NOFOLLOW | O_NONBLOCK | O_CLOEXEC)
            guard fd >= 0 else { throw Failure.changedEntry(name) }
            defer { Darwin.close(fd) }
            let identity = try checkedFile(fd, name: name)
            try verifyEntry(dir, name: name, fd: fd, identity: identity, checkSize: true)
            let bytes = try bindingBytes(fd, name: name)
            var parent = stat()
            guard fstat(dir, &parent) == 0,
                  intent.directoryDevice == Int64(parent.st_dev), intent.directoryInode == parent.st_ino,
                  intent.fileDevice == Int64(identity.st_dev), intent.fileInode == identity.st_ino,
                  let decoded = try? JSONDecoder().decode(MaatReleasePendingIntent.self, from: bytes), decoded == intent else { throw Failure.changedEntry(name) }
            guard operations.sync(fd) == 0 else { throw Failure.io("sync intent before launch", errno) }
            guard operations.sync(dir) == 0 else { throw Failure.io("sync directory before launch", errno) }
            try verifyEntry(dir, name: name, fd: fd, identity: identity, checkSize: true)
            guard try bindingBytes(fd, name: name) == bytes else { throw Failure.changedEntry(name) }
            try bind(dir, anchorFD: anchorFD, initialize: false)
            return intent
        }
    }

    // The completion is create-only and retains the validated receipt alongside
    // the exact inode-bound intent. Incomplete files remain for reconciliation.
    func completeCredential(_ intent: MaatReleasePendingIntent, receipt: MaatReleaseRecordReceipt) throws -> MaatReleaseRecordReceipt {
        guard intent.schema == 2, receipt.matches(intent) else { throw Failure.invalidIntent }
        return try withLocks { dir, anchorFD in
            try bind(dir, anchorFD: anchorFD, initialize: false)
            guard case .intent(let current) = readEntry(dir, name: intent.attemptID + ".json"), current == intent else { throw Failure.changedEntry(intent.attemptID) }
            if let old = try readCompletion(dir, intent: intent, sync: true) {
                guard old.decisionEvidence == receipt.decisionEvidence, old.recordedAt == receipt.recordedAt else { throw Failure.ambiguousIntents }
                if old.repairReconciled == true { return old }
                if receipt.repairReconciled != true { return receipt }
                // Retain a separate create-only completion carrying the repair qualification.
            }
            let existingNames = try names(dir)
            guard existingNames.count < maximumEntries else { throw Failure.tooManyEntries }
            let canonical = completionPrefix + intent.attemptID + ".json"
            let name = existingNames.contains(canonical) ? completionPrefix + intent.attemptID + "-" + UUID().uuidString.lowercased() + ".json" : canonical
            let fd = openat(dir, name, O_RDWR | O_CREAT | O_EXCL | O_NOFOLLOW | O_CLOEXEC, mode_t(0o600))
            guard fd >= 0 else { throw Failure.io("create completion; reconciliation required", errno) }
            var isOpen = true
            defer { if isOpen { Darwin.close(fd) } }
            operations.afterCreate()
            let identity = try checkedFile(fd, name: name)
            try verifyEntry(dir, name: name, fd: fd, identity: identity)
            let value = Completion(schema: 1, intent: intent, receipt: receipt, fileDevice: Int64(identity.st_dev), fileInode: identity.st_ino)
            let bytes = try JSONEncoder().encode(value)
            guard bytes.count <= maximumBytes else { throw Failure.invalidIntent }
            try bytes.withUnsafeBytes { raw in
                var offset = 0
                while offset < raw.count {
                    let n = operations.write(fd, raw.baseAddress!.advanced(by: offset), raw.count - offset)
                    guard n > 0, n <= raw.count - offset else { throw Failure.io("write completion; reconciliation required", errno) }
                    offset += n
                }
            }
            guard operations.sync(fd) == 0 else { throw Failure.io("sync completion; reconciliation required", errno) }
            operations.afterFileSync()
            let written = try checkedFile(fd, name: name)
            try verifyEntry(dir, name: name, fd: fd, identity: written, checkSize: true)
            guard try bindingBytes(fd, name: name) == bytes else { throw Failure.changedEntry(name) }
            try bind(dir, anchorFD: anchorFD, initialize: false)
            guard operations.sync(dir) == 0 else { throw Failure.io("sync completion directory; reconciliation required", errno) }
            try verifyEntry(dir, name: name, fd: fd, identity: written, checkSize: true)
            guard try bindingBytes(fd, name: name) == bytes else { throw Failure.changedEntry(name) }
            let result = Darwin.close(fd)
            isOpen = false
            guard result == 0 else { throw Failure.io("close completion; reconciliation required", errno) }
            return receipt
        }
    }

    struct CredentialPartialCompletion: Equatable {
        let name: String
        let attemptID: String
    }

    struct CredentialCompletionState {
        let completions: [String: MaatReleaseRecordReceipt]
        let partials: [CredentialPartialCompletion]
    }

    // Associate partials only after validating the entire filename and the
    // corresponding inode-bound credential intent under the same store lock.
    func credentialCompletionState() throws -> CredentialCompletionState {
        try withLocks { dir, anchorFD in
            try bind(dir, anchorFD: anchorFD, initialize: false)
            let listed = try names(dir).sorted()
            let result = try credentialCompletionState(dir, listed: listed, scanned: entries(dir, names: listed))
            try bind(dir, anchorFD: anchorFD, initialize: false)
            return result
        }
    }

    // Caller holds the store lock; admission and the displayed state use the
    // same validated snapshot, including unfinished completion writes.
    private func credentialCompletionState(_ dir: Int32, listed: [String], scanned: [Entry]) throws -> CredentialCompletionState {
        var intents: [String: MaatReleasePendingIntent] = [:]
        for entry in scanned {
            switch entry {
            case .issue: throw Failure.changedEntry("invalid retained entry")
            case .intent(let intent): if intent.schema == 2 { intents[intent.attemptID] = intent }
            }
        }
        var completions: [String: MaatReleaseRecordReceipt] = [:]
        for intent in intents.values {
            if let receipt = try readCompletion(dir, intent: intent, sync: true) { completions[intent.attemptID] = receipt }
        }
        var partials: [CredentialPartialCompletion] = []
        for name in listed where name.hasPrefix(completionPrefix) {
            guard let id = completionAttemptID(name), let intent = intents[id] else { throw Failure.changedEntry(name) }
            if try readCompletionFile(dir, name: name, intent: intent, sync: false) == nil {
                partials.append(CredentialPartialCompletion(name: name, attemptID: id))
            }
        }
        return CredentialCompletionState(completions: completions, partials: partials)
    }

    func credentialCompletions() throws -> [String: MaatReleaseRecordReceipt] {
        try credentialCompletionState().completions
    }

    func credentialPartialCompletions() throws -> [String] {
        try credentialCompletionState().partials.map(\.name)
    }

    private func completionAttemptID(_ name: String) -> String? {
        guard name.hasPrefix(completionPrefix) else { return nil }
        let tail = String(name.dropFirst(completionPrefix.count))
        guard tail.hasSuffix(".json"), tail.count >= 41 else { return nil }
        let stem = String(tail.dropLast(5)), id = String(stem.prefix(36))
        let suffix = String(stem.dropFirst(36))
        guard let uuid = UUID(uuidString: id), uuid.uuidString.lowercased() == id,
              suffix.isEmpty || (suffix.hasPrefix("-") && UUID(uuidString: String(suffix.dropFirst()))?.uuidString.lowercased() == String(suffix.dropFirst())) else { return nil }
        return id
    }

    private func entries(_ dir: Int32, names: [String]) throws -> [Entry] {
        var result: [Entry] = []
        for name in names.sorted() {
            if name.hasPrefix(completionPrefix) {
                guard let id = completionAttemptID(name) else {
                    result.append(.issue(name: name, reason: "invalid completion name")); continue
                }
                let intentName = id + ".json"
                guard case .intent(let intent) = readEntry(dir, name: intentName), intent.schema == 2 else {
                    result.append(.issue(name: name, reason: "completion without matching intent")); continue
                }
                do {
                    _ = try readCompletionFile(dir, name: name, intent: intent, sync: false)
                } catch { result.append(.issue(name: name, reason: "invalid completion")) }
            } else { result.append(readEntry(dir, name: name)) }
        }
        return result
    }

    private func readCompletion(_ dir: Int32, intent: MaatReleasePendingIntent, sync: Bool) throws -> MaatReleaseRecordReceipt? {
        let prefix = completionPrefix + intent.attemptID
        var result: MaatReleaseRecordReceipt?
        for name in try names(dir).sorted() where name == prefix + ".json" || (name.hasPrefix(prefix + "-") && name.hasSuffix(".json")) {
            if let receipt = try readCompletionFile(dir, name: name, intent: intent, sync: sync) {
                if let prior = result, (prior.decisionEvidence != receipt.decisionEvidence || prior.recordedAt != receipt.recordedAt) { throw Failure.ambiguousIntents }
                if result == nil || receipt.repairReconciled == true { result = receipt }
            }
        }
        return result
    }

    private func readCompletionFile(_ dir: Int32, name: String, intent: MaatReleasePendingIntent, sync: Bool) throws -> MaatReleaseRecordReceipt? {
        let fd = openat(dir, name, O_RDONLY | O_NOFOLLOW | O_NONBLOCK | O_CLOEXEC)
        guard fd >= 0 else { throw Failure.changedEntry(name) }
        defer { Darwin.close(fd) }
        let identity = try checkedFile(fd, name: name)
        try verifyEntry(dir, name: name, fd: fd, identity: identity, checkSize: true)
        guard identity.st_size <= maximumBytes else { throw Failure.changedEntry(name) }
        if identity.st_size == 0 { return nil }
        let bytes = try bindingBytes(fd, name: name)
        guard let value = try? JSONDecoder().decode(Completion.self, from: bytes) else {
            // A syntactically incomplete write remains custody evidence. A
            // complete but invalid object is damage, never silently ignored.
            if (try? JSONSerialization.jsonObject(with: bytes)) == nil { return nil }
            throw Failure.changedEntry(name)
        }
        guard value.schema == 1,
              value.intent == intent, value.receipt.matches(intent), value.fileDevice == Int64(identity.st_dev), value.fileInode == identity.st_ino else { throw Failure.changedEntry(name) }
        if sync {
            guard operations.sync(fd) == 0, operations.sync(dir) == 0 else { throw Failure.io("sync completion before admission", errno) }
        }
        try verifyEntry(dir, name: name, fd: fd, identity: identity, checkSize: true)
        guard try bindingBytes(fd, name: name) == bytes else { throw Failure.changedEntry(name) }
        return value.receipt
    }

    private func readEntry(_ dir: Int32, name: String) -> Entry {
        let fd = openat(dir, name, O_RDONLY | O_NOFOLLOW | O_NONBLOCK | O_CLOEXEC)
        guard fd >= 0 else { return .issue(name: name, reason: "unreadable or replaced") }
        operations.entryOpened()
        defer { Darwin.close(fd); operations.entryClosed() }
        do {
            let identity = try checkedFile(fd, name: name)
            try verifyEntry(dir, name: name, fd: fd, identity: identity)
            guard identity.st_size > 0, identity.st_size <= maximumBytes else { return .issue(name: name, reason: "empty or oversized") }
            var bytes = [UInt8](repeating: 0, count: Int(identity.st_size))
            var offset = 0
            while offset < bytes.count {
                let remaining = bytes.count - offset
                let n = bytes.withUnsafeMutableBytes { Darwin.read(fd, $0.baseAddress!.advanced(by: offset), remaining) }
                guard n > 0 else { throw Failure.changedEntry(name) }
                offset += n
            }
            try verifyEntry(dir, name: name, fd: fd, identity: identity, checkSize: true)
            guard let intent = try? JSONDecoder().decode(MaatReleasePendingIntent.self, from: Data(bytes)),
                  valid(intent), name == intent.attemptID + ".json" else { return .issue(name: name, reason: "malformed or incomplete") }
            var parentIdentity = stat()
            guard fstat(dir, &parentIdentity) == 0,
                  intent.directoryDevice == Int64(parentIdentity.st_dev), intent.directoryInode == parentIdentity.st_ino,
                  intent.fileDevice == Int64(identity.st_dev), intent.fileInode == identity.st_ino else { return .issue(name: name, reason: "directory or file identity changed") }
            return .intent(intent)
        } catch {
            return .issue(name: name, reason: "invalid or changed")
        }
    }

    private func valid(_ intent: MaatReleasePendingIntent) -> Bool {
        guard (intent.schema == 1 || (intent.schema == 2 && intent.root == "/")), let uuid = UUID(uuidString: intent.attemptID), uuid.uuidString.lowercased() == intent.attemptID,
              intent.root.hasPrefix("/"), !intent.root.utf8.contains(0),
              URL(fileURLWithPath: intent.root).standardizedFileURL.path == intent.root,
              intent.reviewDigest.hasPrefix("sha256="), intent.reviewDigest.utf8.count == 71 else { return false }
        return intent.reviewDigest.dropFirst(7).utf8.allSatisfy { (48...57).contains($0) || (97...102).contains($0) }
    }

    private func names(_ dir: Int32) throws -> [String] {
        let scanFD = openat(dir, ".", O_RDONLY | O_DIRECTORY | O_CLOEXEC)
        guard scanFD >= 0 else { throw Failure.io("open directory scan", errno) }
        guard let stream = fdopendir(scanFD) else { let code = errno; Darwin.close(scanFD); throw Failure.io("scan directory", code) }
        defer { closedir(stream) }
        var result: [String] = []
        while true {
            errno = 0
            guard let entry = readdir(stream) else {
                if errno != 0 { throw Failure.io("read directory", errno) }
                return result
            }
            let name = withUnsafePointer(to: &entry.pointee.d_name) {
                $0.withMemoryRebound(to: CChar.self, capacity: Int(MAXNAMLEN) + 1) { String(cString: $0) }
            }
            if name == "." || name == ".." || name == marker || (setupBase != nil && name == ".maat-release-ui-setup-id-v1") { continue }
            result.append(name)
            if result.count > maximumEntries { throw Failure.tooManyEntries }
        }
    }

    private struct SetupBinding: Decodable {
        let schema: Int
        let generation: String
        let anchorDevice: Int64
        let anchorInode: UInt64
        let directoryDevice: Int64
        let directoryInode: UInt64
    }

    // Match the provisioner's base -> anchor -> directory lock order.
    private func withLocks<T>(_ body: (Int32, Int32) throws -> T) throws -> T {
        var baseFD: Int32 = -1
        if let base = setupBase {
            guard directory == base + "/maat-release-ui-intents-v1", anchor == base + "/maat-release-ui-anchor-v1" else { throw Failure.unsafeDirectory }
            baseFD = Darwin.open(base, O_RDONLY | O_DIRECTORY | O_NOFOLLOW | O_CLOEXEC)
            guard baseFD >= 0 else { throw Failure.io("open setup base", errno) }
            guard flock(baseFD, LOCK_EX | LOCK_NB) == 0 else { let code = errno; Darwin.close(baseFD); throw Failure.io("lock setup base", code) }
        }
        defer { if baseFD >= 0 { _ = flock(baseFD, LOCK_UN); Darwin.close(baseFD) } }
        let a = try openAnchor()
        defer { Darwin.close(a) }
        guard flock(a, LOCK_EX | LOCK_NB) == 0 else { throw Failure.io("lock anchor", errno) }
        defer { _ = flock(a, LOCK_UN) }
        let d = try openDirectory()
        defer { Darwin.close(d) }
        guard flock(d, LOCK_EX | LOCK_NB) == 0 else { throw Failure.io("lock directory", errno) }
        defer { _ = flock(d, LOCK_UN) }
        if baseFD >= 0 { try verifySetup(baseFD, dir: d, anchorFD: a) }
        let result = try body(d, a)
        if baseFD >= 0 { try verifySetup(baseFD, dir: d, anchorFD: a) }
        return result
    }

    private func verifySetup(_ baseFD: Int32, dir: Int32, anchorFD: Int32) throws {
        guard let base = setupBase else { throw Failure.unsafeDirectory }
        var actual = stat(), named = stat(), a = stat(), d = stat()
        guard fstat(baseFD, &actual) == 0, lstat(base, &named) == 0,
              actual.st_dev == named.st_dev, actual.st_ino == named.st_ino,
              actual.st_mode & mode_t(S_IFMT) == mode_t(S_IFDIR), named.st_mode & mode_t(S_IFMT) == mode_t(S_IFDIR),
              actual.st_uid == geteuid(), actual.st_mode & 0o022 == 0,
              fstat(anchorFD, &a) == 0, fstat(dir, &d) == 0 else { throw Failure.unsafeDirectory }
        for (name, identity) in [("maat-release-ui-anchor-v1", a), ("maat-release-ui-intents-v1", d)] {
            var entry = stat()
            guard fstatat(baseFD, name, &entry, AT_SYMLINK_NOFOLLOW) == 0, entry.st_dev == identity.st_dev, entry.st_ino == identity.st_ino else { throw Failure.changedEntry(name) }
        }
        let markerName = ".maat-release-ui-setup-v1", generationName = ".maat-release-ui-setup-id-v1"
        let markerFD = openat(baseFD, markerName, O_RDONLY | O_NONBLOCK | O_NOFOLLOW | O_CLOEXEC)
        guard markerFD >= 0 else { throw Failure.changedEntry(markerName) }
        defer { Darwin.close(markerFD) }
        let generationFD = openat(dir, generationName, O_RDONLY | O_NONBLOCK | O_NOFOLLOW | O_CLOEXEC)
        guard generationFD >= 0 else { throw Failure.changedEntry(generationName) }
        defer { Darwin.close(generationFD) }
        let m = try checkedFile(markerFD, name: markerName), g = try checkedFile(generationFD, name: generationName)
        let bytes = try bindingBytes(markerFD, name: markerName)
        guard let binding = try? JSONDecoder().decode(SetupBinding.self, from: bytes), binding.schema == 1,
              let uuid = UUID(uuidString: binding.generation), uuid.uuidString.lowercased() == binding.generation,
              binding.anchorDevice == Int64(a.st_dev), binding.anchorInode == a.st_ino,
              binding.directoryDevice == Int64(d.st_dev), binding.directoryInode == d.st_ino,
              try bindingBytes(generationFD, name: generationName) == bytes else { throw Failure.changedEntry(generationName) }
        for (parent, name, identity) in [(baseFD, markerName, m), (dir, generationName, g)] {
            var entry = stat()
            guard fstatat(parent, name, &entry, AT_SYMLINK_NOFOLLOW) == 0, entry.st_dev == identity.st_dev, entry.st_ino == identity.st_ino else { throw Failure.changedEntry(name) }
        }
        guard try bindingBytes(markerFD, name: markerName) == bytes, try bindingBytes(generationFD, name: generationName) == bytes else { throw Failure.changedEntry(markerName) }
    }

    private func openAnchor() throws -> Int32 {
        // Anchor cannot be a child of the intent directory.
        guard anchor != directory, !anchor.hasPrefix(directory + "/") else { throw Failure.unsafeDirectory }
        let fd = Darwin.open(anchor, O_RDWR | O_NOFOLLOW | O_CLOEXEC)
        guard fd >= 0 else { throw Failure.io("open anchor", errno) }
        do { _ = try checkedFile(fd, name: "anchor"); return fd }
        catch { Darwin.close(fd); throw error }
    }

    private func bindingBytes(_ fd: Int32, name: String) throws -> Data {
        let identity = try checkedFile(fd, name: name)
        guard identity.st_size > 0, identity.st_size <= maximumBytes else { throw Failure.changedEntry(name) }
        var bytes = [UInt8](repeating: 0, count: Int(identity.st_size))
        let n = bytes.withUnsafeMutableBytes { Darwin.pread(fd, $0.baseAddress, $0.count, 0) }
        guard n == bytes.count else { throw Failure.changedEntry(name) }
        return Data(bytes)
    }

    private func bind(_ dir: Int32, anchorFD: Int32, initialize: Bool = true, syncAuthority: Bool = true) throws {
        try verifyDirectory(dir)
        let a = try checkedFile(anchorFD, name: "anchor")
        var named = stat(), d = stat()
        guard lstat(anchor, &named) == 0, a.st_dev == named.st_dev, a.st_ino == named.st_ino,
              fstat(dir, &d) == 0 else { throw Failure.changedEntry("anchor") }
        if a.st_size == 0 {
            guard initialize else { throw Failure.changedEntry("anchor") }
            var markerStat = stat()
            guard fstatat(dir, marker, &markerStat, AT_SYMLINK_NOFOLLOW) != 0, errno == ENOENT else { throw Failure.changedEntry(marker) }
            let value = Binding(schema: 1, generation: UUID().uuidString.lowercased(), directoryDevice: Int64(d.st_dev), directoryInode: d.st_ino, anchorDevice: Int64(a.st_dev), anchorInode: a.st_ino)
            let data = try JSONEncoder().encode(value)
            let count = data.withUnsafeBytes { Darwin.pwrite(anchorFD, $0.baseAddress, $0.count, 0) }
            guard count == data.count, operations.authoritySync(anchorFD) == 0 else { throw Failure.io("persist anchor; reconciliation required", errno) }
            operations.afterAuthoritySync()
            let fd = openat(dir, marker, O_WRONLY | O_CREAT | O_EXCL | O_NOFOLLOW | O_CLOEXEC, mode_t(0o600))
            guard fd >= 0 else { throw Failure.io("create generation; reconciliation required", errno) }
            defer { Darwin.close(fd) }
            let written = data.withUnsafeBytes { Darwin.write(fd, $0.baseAddress, $0.count) }
            guard written == data.count, operations.authoritySync(fd) == 0, operations.authoritySync(dir) == 0 else { throw Failure.io("persist generation; reconciliation required", errno) }
        }
        let anchorData = try bindingBytes(anchorFD, name: "anchor")
        guard let value = try? JSONDecoder().decode(Binding.self, from: anchorData), value.schema == 1,
              let uuid = UUID(uuidString: value.generation), uuid.uuidString.lowercased() == value.generation,
              value.anchorDevice == Int64(a.st_dev), value.anchorInode == a.st_ino,
              value.directoryDevice == Int64(d.st_dev), value.directoryInode == d.st_ino else { throw Failure.changedEntry("anchor") }
        let fd = openat(dir, marker, O_RDONLY | O_NOFOLLOW | O_NONBLOCK | O_CLOEXEC)
        guard fd >= 0 else { throw Failure.changedEntry(marker) }
        defer { Darwin.close(fd) }
        let markerIdentity = try checkedFile(fd, name: marker)
        try verifyEntry(dir, name: marker, fd: fd, identity: markerIdentity, checkSize: true)
        guard try bindingBytes(fd, name: marker) == anchorData else { throw Failure.changedEntry(marker) }
        if syncAuthority && setupBase != nil {
            guard operations.authoritySync(anchorFD) == 0, operations.authoritySync(fd) == 0, operations.authoritySync(dir) == 0 else { throw Failure.io("sync authority; reconciliation required", errno) }
            try verifyEntry(dir, name: marker, fd: fd, identity: markerIdentity, checkSize: true)
            guard try bindingBytes(fd, name: marker) == anchorData else { throw Failure.changedEntry(marker) }
        }
        let anchorAfter = try checkedFile(anchorFD, name: "anchor")
        guard lstat(anchor, &named) == 0, anchorAfter.st_dev == named.st_dev, anchorAfter.st_ino == named.st_ino,
              anchorAfter.st_dev == a.st_dev, anchorAfter.st_ino == a.st_ino,
              try bindingBytes(anchorFD, name: "anchor") == anchorData else { throw Failure.changedEntry("anchor") }
    }

    private func openDirectory() throws -> Int32 {
        let fd = Darwin.open(directory, O_RDONLY | O_DIRECTORY | O_NOFOLLOW | O_CLOEXEC)
        guard fd >= 0 else { throw Failure.io("open directory", errno) }
        var st = stat()
        guard fstat(fd, &st) == 0, st.st_uid == geteuid(), st.st_mode & 0o077 == 0 else {
            Darwin.close(fd); throw Failure.unsafeDirectory
        }
        return fd
    }

    private func verifyDirectory(_ fd: Int32) throws {
        var actual = stat(), named = stat()
        guard fstat(fd, &actual) == 0, lstat(directory, &named) == 0,
              actual.st_dev == named.st_dev, actual.st_ino == named.st_ino,
              actual.st_uid == geteuid(), actual.st_mode & 0o077 == 0,
              named.st_mode & mode_t(S_IFMT) == mode_t(S_IFDIR) else { throw Failure.changedDirectory }
    }

    private func checkedFile(_ fd: Int32, name: String) throws -> stat {
        var st = stat()
        guard fstat(fd, &st) == 0, st.st_mode & mode_t(S_IFMT) == mode_t(S_IFREG),
              st.st_uid == geteuid(), st.st_mode & 0o077 == 0, st.st_nlink == 1 else { throw Failure.changedEntry(name) }
        return st
    }

    private func verifyEntry(_ dir: Int32, name: String, fd: Int32, identity: stat, checkSize: Bool = false) throws {
        try verifyDirectory(dir)
        let actual = try checkedFile(fd, name: name)
        var named = stat()
        guard fstatat(dir, name, &named, AT_SYMLINK_NOFOLLOW) == 0,
              actual.st_dev == identity.st_dev, actual.st_ino == identity.st_ino,
              actual.st_dev == named.st_dev, actual.st_ino == named.st_ino,
              (!checkSize || (actual.st_size == identity.st_size && actual.st_mtimespec.tv_sec == identity.st_mtimespec.tv_sec && actual.st_mtimespec.tv_nsec == identity.st_mtimespec.tv_nsec && actual.st_ctimespec.tv_sec == identity.st_ctimespec.tv_sec && actual.st_ctimespec.tv_nsec == identity.st_ctimespec.tv_nsec)) else { throw Failure.changedEntry(name) }
    }
}
