import Combine
import Foundation

// Owns the lifetime of release-record requests across SwiftUI view changes.
// The supplied store must have an independently retained directory authority.
@MainActor
final class MaatReleaseRecordCoordinator: ObservableObject {
    typealias Receipt = MaatReleaseRecordReceipt

    struct RepairSelection {
        let observationName: String
        let observationPath: String
        let manifestPath: String
        let attested: Bool

        var valid: Bool {
            attested && !observationName.isEmpty && observationName != "." && observationName != ".." &&
            !observationName.contains("/") && !observationName.contains("\0") &&
            observationPath.hasPrefix("/") && manifestPath.hasPrefix("/") &&
            !observationPath.contains("\0") && !manifestPath.contains("\0")
        }
        var arguments: [String] {
            ["--repair-observation-name", observationName, "--retained-repair-observation", observationPath,
             "--retained-repair-manifest", manifestPath]
        }
    }

    enum Phase: Equatable { case prepared, running, recorded(Receipt), uncertain }
    enum StartResult { case started(MaatReleasePendingIntent), existing(MaatReleasePendingIntent), unavailable }
    @Published private(set) var phases: [String: Phase] = [:]
    @Published private(set) var repairedAttempts = Set<String>()
    @Published private(set) var issue: String?
    @Published private(set) var intents: [MaatReleasePendingIntent] = []
    @Published private(set) var retainedStateVerified = false
    @Published private(set) var emptySetupNeedsReview = false
    @Published private(set) var partialCredentialFiles: [String] = []
    private var store: MaatReleasePendingIntentStore?
    private let makeStore: () throws -> MaatReleasePendingIntentStore
    private let findStore: () throws -> MaatReleasePendingIntentStore?
    private let run: ([String]) async -> SirsiEngine.JSONCommandRead
    private var runningKeys = Set<String>()
    private let credential: Bool

    init(store: MaatReleasePendingIntentStore? = nil, credential: Bool = false,
         makeStore: @escaping () throws -> MaatReleasePendingIntentStore = {
             let paths = try MaatReleaseIntentProvisioner.forCurrentAccount()
             let store = MaatReleasePendingIntentStore(directory: paths.directory, anchor: paths.anchor)
             if paths.createdNow { try store.initializeEmptyAfterReview() }
             return store
         },
         findStore: @escaping () throws -> MaatReleasePendingIntentStore? = {
             guard let paths = try MaatReleaseIntentProvisioner.existingForCurrentAccount() else { return nil }
             return MaatReleasePendingIntentStore(directory: paths.directory, anchor: paths.anchor)
         },
         run: @escaping ([String]) async -> SirsiEngine.JSONCommandRead = { await SirsiEngine.runJSONRead(args: $0) }) {
        self.store = store
        self.credential = credential
        self.makeStore = makeStore
        self.findStore = findStore
        self.run = run
    }

    private func resolvedStore() throws -> MaatReleasePendingIntentStore {
        if let store { return store }
        let next = try makeStore()
        store = next
        return next
    }

    private func existingStore() throws -> MaatReleasePendingIntentStore? {
        if let store { return store }
        let found = try findStore()
        store = found
        return found
    }

    // Every retained intent is kept until an explicit future reconciliation or
    // archival protocol exists. Unknown results must never generate a new ID.
    func retained() throws -> [MaatReleasePendingIntent] {
        guard let existing = try existingStore() else { return [] }
        let entries = try existing.enumerateExisting()
        var found: [MaatReleasePendingIntent] = []
        for entry in entries {
            switch entry {
            case .intent(let intent): if intent.schema == (credential ? 2 : 1) { found.append(intent) }
            case .issue: throw StoreIssue.unreadableIntent
            }
        }
        return found
    }

    func refreshRetained() {
        do {
            let found = try retained()
            let state = credential ? try existingStore()?.credentialCompletionState() : nil
            let completions = state?.completions ?? [:]
            let partials = state?.partials ?? []
            guard completions.keys.allSatisfy({ key in found.contains(where: { $0.attemptID == key }) }) else { throw StoreIssue.unreadableIntent }
            intents = found
            partialCredentialFiles = partials.map(\.name)
            if credential {
                phases = phases.filter { key, phase in
                    guard found.contains(where: { $0.attemptID == key }) else { return false }
                    if case .recorded = phase { return false }
                    return true
                }
                for (key, receipt) in completions { phases[key] = .recorded(receipt) }
                for partial in partials { phases[partial.attemptID] = .uncertain }
            }
            retainedStateVerified = true; emptySetupNeedsReview = false; issue = nil
        }
        catch MaatReleaseIntentProvisioner.Failure.incompleteSetup {
            invalidateRetained("Local review-store setup is incomplete. Preserve its files and reconcile them before retrying.")
        }
        catch { noteStoreFailure("Retained attempts could not be read safely; inspect them before retrying.") }
    }

    func isConfirmed(attemptID: String, root: String, digest: String) -> Bool {
        guard retainedStateVerified,
              let intent = intents.first(where: { $0.attemptID == attemptID }),
              intent.root == root, intent.reviewDigest == digest,
              case .some(.recorded(let receipt)) = phases[attemptID] else { return false }
        return receipt.matches(intent)
    }

    private func invalidateRetained(_ message: String) {
        intents = []
        phases = [:]
        repairedAttempts = []
        partialCredentialFiles = []
        retainedStateVerified = false
        emptySetupNeedsReview = false
        issue = message
    }

    private func noteStoreFailure(_ message: String) {
        invalidateRetained(message)
        emptySetupNeedsReview = (try? existingStore()?.inspectInitialization()) == .emptyRequiresReview
        if emptySetupNeedsReview { issue = "Local review-store initialization is incomplete. Review its empty state before initializing." }
    }

    func initializeEmptyStoreAfterReview() {
        guard emptySetupNeedsReview else { return }
        do {
            guard let existing = try existingStore() else { throw StoreIssue.unreadableIntent }
            try existing.initializeEmptyAfterReview()
            refreshRetained()
        } catch { noteStoreFailure("The local review store could not be initialized safely.") }
    }

    func start(root: String, digest: String) async -> StartResult {
        guard !credential || root == "/" else { return .unavailable }
        let key = root + "\u{0}" + digest
        guard !runningKeys.contains(key), !credential || runningKeys.isEmpty else { return .unavailable }
        issue = nil
        runningKeys.insert(key)
        defer { runningKeys.remove(key) }
        do {
            let intent: MaatReleasePendingIntent
            switch try resolvedStore().prepareOrReuse(root: root, reviewDigest: digest, credential: credential) {
            case .existing(let old): intents = try retained(); retainedStateVerified = true; return .existing(old)
            case .created(let new): intent = new
            }
            intents = try retained()
            retainedStateVerified = true
            phases[intent.attemptID] = .prepared
            let confirmed = try resolvedStore().confirmForLaunch(intent)
            await execute(confirmed)
            return .started(intent)
        } catch MaatReleasePendingIntentStore.Failure.ambiguousIntents where credential {
            refreshRetained()
            if retainedStateVerified { issue = "An unfinished credential attempt is retained. Reconcile that attempt before recording another observation." }
            return .unavailable
        } catch MaatReleasePendingIntentStore.Failure.tooManyEntries {
            invalidateRetained("The retained review store has reached its 256-entry capacity or reserved recovery space. Preserve all evidence; recovery may require a future archival protocol.")
            return .unavailable
        } catch MaatReleaseIntentProvisioner.Failure.incompleteSetup {
            invalidateRetained("Local review-store setup is incomplete. Preserve its files and reconcile them before retrying.")
            return .unavailable
        } catch {
            noteStoreFailure("The pending review could not be prepared or read. Inspect retained attempts before retrying.")
            return .unavailable
        }
    }

    func reconcile(_ intent: MaatReleasePendingIntent, recoverPrepared: Bool = false) async {
        guard intent.schema == (credential ? 2 : 1) else { return }
        let key = intent.root + "\u{0}" + intent.reviewDigest
        guard !runningKeys.contains(key), !credential || runningKeys.isEmpty else { return }
        issue = nil
        runningKeys.insert(key)
        defer { runningKeys.remove(key) }
        do {
            let matches = try retained().filter { $0.attemptID == intent.attemptID }
            guard matches.count == 1, matches[0] == intent else { invalidateRetained("The retained attempt changed; inspect it before retrying."); return }
            guard let existing = try existingStore() else { invalidateRetained("The retained attempt store is unavailable."); return }
            let confirmed = try existing.confirmForLaunch(intent)
            await execute(confirmed, recoverPrepared: recoverPrepared)
        } catch {
            invalidateRetained("Retained attempts could not be read safely; inspect them before retrying.")
        }
    }

    // The caller supplies reviewed selections; this method never reads or discovers repair files.
    func reconcileRepair(_ intent: MaatReleasePendingIntent, selection: RepairSelection?) async {
        guard let selection, selection.valid, !Task.isCancelled,
              intent.schema == (credential ? 2 : 1) else { return }
        let key = intent.root + "\u{0}" + intent.reviewDigest
        guard !runningKeys.contains(key), !credential || runningKeys.isEmpty else { return }
        issue = nil
        runningKeys.insert(key)
        defer { runningKeys.remove(key) }
        do {
            let matches = try retained().filter { $0.attemptID == intent.attemptID }
            guard matches.count == 1, matches[0] == intent else { invalidateRetained("The retained attempt changed; inspect it before reconciliation."); return }
            guard let existing = try existingStore() else { invalidateRetained("The retained attempt store is unavailable."); return }
            let confirmed = try existing.confirmForLaunch(intent)
            guard !Task.isCancelled else { return }
            await execute(confirmed, repair: selection)
        } catch {
            invalidateRetained("Retained attempts could not be read safely; inspect them before reconciliation.")
        }
    }

    private func execute(_ intent: MaatReleasePendingIntent, recoverPrepared: Bool = false, repair: RepairSelection? = nil) async {
        issue = nil
        repairedAttempts.remove(intent.attemptID)
        phases[intent.attemptID] = .running
        let command = credential ? ["maat", "preflight", "credentials"] : ["maat", "preflight", "release", "--root", intent.root]
        let result = await run(command + ["--confirm", "--expected-review-digest", intent.reviewDigest, "--attempt-id", intent.attemptID, "--json"] + (recoverPrepared ? ["--recover-prepared"] : []) + (repair?.arguments ?? []))
        guard result.exitStatus == 0, !result.timedOut, result.launchError == nil,
              let receipt = try? JSONDecoder().decode(Receipt.self, from: result.data), receipt.matches(intent),
              repair == nil || (receipt.repairReconciled == true && receipt.historyContinuityUnverified == true) else {
            phases[intent.attemptID] = .uncertain
            return
        }
        do {
            guard let existing = try existingStore(), try existing.confirmForLaunch(intent) == intent else {
                invalidateRetained("The retained attempt could not be revalidated after the response.")
                return
            }
            let storedReceipt = credential ? try existing.completeCredential(intent, receipt: receipt) : receipt
            let refreshed = try retained()
            guard refreshed.contains(intent) else { invalidateRetained("The retained attempt is missing after the response."); return }
            intents = refreshed
            if credential {
                let state = try existing.credentialCompletionState()
                partialCredentialFiles = state.partials.map(\.name)
                if state.partials.contains(where: { $0.attemptID == intent.attemptID }) {
                    retainedStateVerified = true
                    phases[intent.attemptID] = .uncertain
                    return
                }
            }
            retainedStateVerified = true
            phases[intent.attemptID] = .recorded(storedReceipt)
            if repair != nil { repairedAttempts.insert(intent.attemptID) }
        } catch MaatReleasePendingIntentStore.Failure.tooManyEntries {
            invalidateRetained("The retained review store has reached its 256-entry capacity. Preserve all evidence; same-attempt recovery requires available space or a future archival protocol.")
        } catch {
            invalidateRetained("The retained attempt could not be revalidated after the response.")
            return
        }
    }

    private enum StoreIssue: Error { case unreadableIntent }
}
