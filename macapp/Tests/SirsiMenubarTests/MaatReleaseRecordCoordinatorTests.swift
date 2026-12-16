import Darwin
import Foundation
import XCTest
@testable import SirsiMenubar

@MainActor
final class MaatReleaseRecordCoordinatorTests: XCTestCase {
    private func fixture() throws -> URL {
        let url = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString, isDirectory: true)
        try FileManager.default.createDirectory(at: url, withIntermediateDirectories: false, attributes: [.posixPermissions: 0o700])
        addTeardownBlock { try? FileManager.default.removeItem(at: url) }
        let directory = url.appendingPathComponent("intents", isDirectory: true)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: false, attributes: [.posixPermissions: 0o700])
        XCTAssertTrue(FileManager.default.createFile(atPath: url.appendingPathComponent("anchor").path, contents: Data(), attributes: [.posixPermissions: 0o600]))
        return directory.resolvingSymlinksInPath()
    }
    private let digest = "sha256=" + String(repeating: "a", count: 64)

    private func credentialReceipt(_ args: [String], replayed: Bool? = true) throws -> Data {
        func value(_ key: String) throws -> String {
            guard let i = args.firstIndex(of: key), i + 1 < args.count else { throw FixtureError.missing }
            return args[i + 1]
        }
        var object: [String: Any] = ["attempt_id": try value("--attempt-id"), "review_digest": try value("--expected-review-digest"),
            "decision_evidence": "maat-system-one:sha256=" + String(repeating: "b", count: 64),
            "recorded_at": "2026-12-16T12:00:00Z", "screen_count": 1, "screen_ambiguous": false]
        if let replayed { object["replayed"] = replayed }
        return try JSONSerialization.data(withJSONObject: object)
    }

    func testPreparedCredentialRecoveryUsesRetainedBinding() async throws {
        let directory = try fixture()
        let store = MaatReleasePendingIntentStore(directory: directory, anchor: directory.deletingLastPathComponent().appendingPathComponent("anchor"))
        _ = try store.enumerate()
        guard case .created(let intent) = try store.prepareOrReuse(root: "/", reviewDigest: digest, credential: true) else { return XCTFail("intent") }
        var received: [String] = []
        let model = MaatReleaseRecordCoordinator(store: store, credential: true, run: { args in
            received = args
            return SirsiEngine.JSONCommandRead(data: (try? self.credentialReceipt(args)) ?? Data(), exitStatus: 0, timedOut: false, launchError: nil)
        })
        await model.reconcile(intent, recoverPrepared: true)
        XCTAssertTrue(received.contains("--recover-prepared"))
        XCTAssertTrue(received.contains(intent.attemptID))
        XCTAssertTrue(received.contains(intent.reviewDigest))
        XCTAssertTrue(model.isConfirmed(attemptID: intent.attemptID, root: "/", digest: digest))
    }

    func testCredentialUncertaintyRestartAndDomainIsolation() async throws {
        let directory = try fixture()
        let store = MaatReleasePendingIntentStore(directory: directory, anchor: directory.deletingLastPathComponent().appendingPathComponent("anchor"))
        let legacy = try store.prepare(root: "/", reviewDigest: digest)
        var firstArgs: [String] = []
        let first = MaatReleaseRecordCoordinator(store: store, credential: true, run: { args in
            firstArgs = args
            return SirsiEngine.JSONCommandRead(data: Data(), exitStatus: nil, timedOut: true, launchError: nil)
        })
        guard case .started(let intent) = await first.start(root: "/", digest: digest) else { return XCTFail("credential attempt not started") }
        XCTAssertNotEqual(intent.attemptID, legacy.attemptID)
        XCTAssertEqual(intent.schema, 2)
        XCTAssertEqual(first.phases[intent.attemptID], .uncertain)
        XCTAssertEqual(Array(firstArgs.prefix(3)), ["maat", "preflight", "credentials"])
        XCTAssertFalse(firstArgs.contains("--root"))
        let source = MaatReleaseRecordCoordinator(store: store)
        XCTAssertEqual(try source.retained(), [legacy])
        var secondArgs: [String] = []
        let restarted = MaatReleaseRecordCoordinator(store: store, credential: true, run: { args in
            secondArgs = args
            return SirsiEngine.JSONCommandRead(data: (try? self.credentialReceipt(args)) ?? Data(), exitStatus: 0, timedOut: false, launchError: nil)
        })
        XCTAssertEqual(try restarted.retained(), [intent])
        guard case .existing(let existing) = await restarted.start(root: "/", digest: digest) else { return XCTFail("fresh retry admitted") }
        XCTAssertEqual(existing, intent)
        XCTAssertTrue(secondArgs.isEmpty)
        guard case .unavailable = await restarted.start(root: "/", digest: "sha256=" + String(repeating: "c", count: 64)) else { return XCTFail("different review admitted before reconciliation") }
        await restarted.reconcile(legacy)
        XCTAssertTrue(secondArgs.isEmpty)
        await restarted.reconcile(intent)
        XCTAssertEqual(firstArgs, secondArgs)
        guard case .recorded(let receipt) = restarted.phases[intent.attemptID] else { return XCTFail("not reconciled") }
        XCTAssertEqual(receipt.replayed, true)
        XCTAssertTrue(receipt.credentialStatusText.contains("without a new identity observation"))
        XCTAssertTrue(receipt.credentialStatusText.contains("current readiness is not established"))
        XCTAssertTrue(restarted.isConfirmed(attemptID: intent.attemptID, root: "/", digest: digest))
        guard case .created(let next) = try store.prepareOrReuse(root: "/", reviewDigest: "sha256=" + String(repeating: "c", count: 64), credential: true) else { return XCTFail("completed attempt blocked next observation") }
        XCTAssertNotEqual(next.attemptID, intent.attemptID)
    }

    func testCredentialReceiptRequiresReplayFlagAndMatchingIdentity() async throws {
        for mutation in ["missingReplay", "wrongID", "wrongDigest", "badEvidence", "fresh"] {
            let directory = try fixture()
            let store = MaatReleasePendingIntentStore(directory: directory, anchor: directory.deletingLastPathComponent().appendingPathComponent("anchor"))
            _ = try store.enumerate()
            let model = MaatReleaseRecordCoordinator(store: store, credential: true, run: { args in
                var object = (try? JSONSerialization.jsonObject(with: self.credentialReceipt(args, replayed: mutation == "missingReplay" ? nil : false))) as? [String: Any] ?? [:]
                if mutation == "wrongID" { object["attempt_id"] = UUID().uuidString.lowercased() }
                if mutation == "wrongDigest" { object["review_digest"] = "sha256=" + String(repeating: "d", count: 64) }
                if mutation == "badEvidence" { object["decision_evidence"] = "invalid" }
                return SirsiEngine.JSONCommandRead(data: (try? JSONSerialization.data(withJSONObject: object)) ?? Data(), exitStatus: 0, timedOut: false, launchError: nil)
            })
            guard case .started(let intent) = await model.start(root: "/", digest: digest) else { return XCTFail(mutation) }
            if mutation == "fresh" {
                guard case .recorded(let receipt) = model.phases[intent.attemptID] else { return XCTFail("fresh receipt rejected") }
                XCTAssertEqual(receipt.replayed, false)
                XCTAssertTrue(receipt.credentialStatusText.contains("observation recorded"))
            } else { XCTAssertEqual(model.phases[intent.attemptID], .uncertain, mutation) }
        }
    }

    func testCredentialCompletionSurvivesRestartAndAllowsNextObservation() async throws {
        let directory = try fixture()
        let store = MaatReleasePendingIntentStore(directory: directory, anchor: directory.deletingLastPathComponent().appendingPathComponent("anchor"))
        _ = try store.enumerate()
        let first = MaatReleaseRecordCoordinator(store: store, credential: true, run: { args in
            SirsiEngine.JSONCommandRead(data: (try? self.credentialReceipt(args, replayed: false)) ?? Data(), exitStatus: 0, timedOut: false, launchError: nil)
        })
        guard case .started(let old) = await first.start(root: "/", digest: digest) else { return XCTFail("first") }
        let restarted = MaatReleaseRecordCoordinator(store: store, credential: true, run: { args in
            SirsiEngine.JSONCommandRead(data: (try? self.credentialReceipt(args, replayed: false)) ?? Data(), exitStatus: 0, timedOut: false, launchError: nil)
        })
        restarted.refreshRetained()
        XCTAssertTrue(restarted.isConfirmed(attemptID: old.attemptID, root: "/", digest: digest))
        let conflicting = MaatReleaseRecordReceipt(root: nil, attemptID: old.attemptID, reviewDigest: digest, decisionEvidence: "maat-system-one:sha256=" + String(repeating: "e", count: 64), recordedAt: "2026-12-16T12:00:00Z", screenCount: 1, screenAmbiguous: false, replayed: true)
        XCTAssertThrowsError(try store.completeCredential(old, receipt: conflicting))
        let replayArgs = ["--attempt-id", old.attemptID, "--expected-review-digest", digest]
        let replay = try JSONDecoder().decode(MaatReleaseRecordReceipt.self, from: credentialReceipt(replayArgs, replayed: true))
        XCTAssertEqual(try store.completeCredential(old, receipt: replay).replayed, true)
        XCTAssertEqual(try store.credentialCompletions()[old.attemptID]?.replayed, false)
        guard case .started(let next) = await restarted.start(root: "/", digest: "sha256=" + String(repeating: "c", count: 64)) else { return XCTFail("next") }
        XCTAssertNotEqual(old.attemptID, next.attemptID)
        XCTAssertEqual(try store.enumerate().count, 2)
        XCTAssertEqual(try store.credentialCompletions().count, 2)
    }

    func testCompletionWriteAndSyncFailuresPreserveCustodyAndFenceAdmission() throws {
        for failure in 0...2 {
            let directory = try fixture()
            let anchor = directory.deletingLastPathComponent().appendingPathComponent("anchor")
            let store = MaatReleasePendingIntentStore(directory: directory, anchor: anchor)
            _ = try store.enumerate()
            guard case .created(let intent) = try store.prepareOrReuse(root: "/", reviewDigest: digest, credential: true) else { return XCTFail("prepare") }
            let args = ["--attempt-id", intent.attemptID, "--expected-review-digest", digest]
            let receipt = try JSONDecoder().decode(MaatReleaseRecordReceipt.self, from: credentialReceipt(args, replayed: false))
            let original = try Data(contentsOf: directory.appendingPathComponent(intent.attemptID + ".json"))
            var ops = MaatReleasePendingIntentStore.Operations()
            var syncs = 0
            if failure == 0 { ops.write = { _, _, _ in errno = EIO; return -1 } }
            else { ops.sync = { fd in syncs += 1; if syncs == failure { errno = EIO; return -1 }; return Darwin.fsync(fd) } }
            let broken = MaatReleasePendingIntentStore(directory: directory, anchor: anchor, operations: ops)
            XCTAssertThrowsError(try broken.completeCredential(intent, receipt: receipt))
            let sidecar = directory.appendingPathComponent("credential-completion-" + intent.attemptID + ".json")
            XCTAssertTrue(FileManager.default.fileExists(atPath: sidecar.path))
            XCTAssertEqual(try Data(contentsOf: directory.appendingPathComponent(intent.attemptID + ".json")), original)
            let newDigest = "sha256=" + String(repeating: "d", count: 64)
            if failure == 0 {
                let partial = try Data(contentsOf: sidecar)
                XCTAssertThrowsError(try store.prepareOrReuse(root: "/", reviewDigest: newDigest, credential: true))
                XCTAssertEqual(try store.credentialPartialCompletions(), [sidecar.lastPathComponent])
                _ = try store.completeCredential(intent, receipt: receipt)
                XCTAssertEqual(try Data(contentsOf: sidecar), partial)
                guard case .created = try store.prepareOrReuse(root: "/", reviewDigest: newDigest, credential: true) else { return XCTFail("recovery did not settle attempt") }
            } else {
                var failAgain = MaatReleasePendingIntentStore.Operations()
                failAgain.sync = { _ in errno = EIO; return -1 }
                XCTAssertThrowsError(try MaatReleasePendingIntentStore(directory: directory, anchor: anchor, operations: failAgain).prepareOrReuse(root: "/", reviewDigest: newDigest, credential: true))
                guard case .created = try store.prepareOrReuse(root: "/", reviewDigest: newDigest, credential: true) else { return XCTFail("resync did not recover complete receipt") }
            }
        }
    }

    func testRepeatedIncompleteCompletionsReconcileSameAttempt() async throws {
        let directory = try fixture()
        let anchor = directory.deletingLastPathComponent().appendingPathComponent("anchor")
        let store = MaatReleasePendingIntentStore(directory: directory, anchor: anchor)
        _ = try store.enumerate()
        guard case .created(let intent) = try store.prepareOrReuse(root: "/", reviewDigest: digest, credential: true) else { return XCTFail("prepare") }
        let args = ["--attempt-id", intent.attemptID, "--expected-review-digest", digest]
        let receipt = try JSONDecoder().decode(MaatReleaseRecordReceipt.self, from: credentialReceipt(args))
        for _ in 0..<3 {
            var ops = MaatReleasePendingIntentStore.Operations()
            var calls = 0
            ops.write = { fd, pointer, count in
                calls += 1
                if calls == 1 { return Darwin.write(fd, pointer, max(1, count / 2)) }
                errno = EIO; return -1
            }
            let broken = MaatReleasePendingIntentStore(directory: directory, anchor: anchor, operations: ops)
            XCTAssertThrowsError(try broken.completeCredential(intent, receipt: receipt))
        }
        let partials = try store.credentialPartialCompletions()
        XCTAssertEqual(partials.count, 3)
        let bytes = try partials.map { try Data(contentsOf: directory.appendingPathComponent($0)) }
        XCTAssertTrue(bytes.allSatisfy { !$0.isEmpty })
        let model = MaatReleaseRecordCoordinator(store: store, credential: true, run: { args in
            XCTAssertEqual(args[args.firstIndex(of: "--attempt-id")! + 1], intent.attemptID)
            return SirsiEngine.JSONCommandRead(data: (try? self.credentialReceipt(args)) ?? Data(), exitStatus: 0, timedOut: false, launchError: nil)
        })
        model.refreshRetained()
        XCTAssertEqual(model.partialCredentialFiles, partials)
        guard case .unavailable = await model.start(root: "/", digest: "sha256=" + String(repeating: "d", count: 64)) else { return XCTFail("different attempt admitted") }
        await model.reconcile(intent)
        XCTAssertTrue(model.isConfirmed(attemptID: intent.attemptID, root: "/", digest: digest))
        XCTAssertEqual(model.partialCredentialFiles, partials)
        XCTAssertEqual(try partials.map { try Data(contentsOf: directory.appendingPathComponent($0)) }, bytes)
    }

    func testCompletionReadMustSyncBeforeDisplayingSuccess() async throws {
        let directory = try fixture()
        let anchor = directory.deletingLastPathComponent().appendingPathComponent("anchor")
        let store = MaatReleasePendingIntentStore(directory: directory, anchor: anchor)
        _ = try store.enumerate()
        guard case .created(let intent) = try store.prepareOrReuse(root: "/", reviewDigest: digest, credential: true) else { return XCTFail("prepare") }
        let receipt = try JSONDecoder().decode(MaatReleaseRecordReceipt.self, from: credentialReceipt(["--attempt-id", intent.attemptID, "--expected-review-digest", digest]))
        _ = try store.completeCredential(intent, receipt: receipt)
        var ops = MaatReleasePendingIntentStore.Operations()
        ops.sync = { _ in errno = EIO; return -1 }
        let broken = MaatReleasePendingIntentStore(directory: directory, anchor: anchor, operations: ops)
        XCTAssertThrowsError(try broken.credentialCompletions())
        let model = MaatReleaseRecordCoordinator(store: broken, credential: true)
        model.refreshRetained()
        XCTAssertFalse(model.retainedStateVerified)
        XCTAssertFalse(model.isConfirmed(attemptID: intent.attemptID, root: "/", digest: digest))
    }

    private func receipt(_ args: [String], timestamp: String = "2026-12-16T12:00:00Z", ambiguous: Bool = false) throws -> Data {
        func argument(_ key: String) throws -> String {
            guard let index = args.firstIndex(of: key), index + 1 < args.count else { throw FixtureError.missing }
            return args[index + 1]
        }
        return try JSONSerialization.data(withJSONObject: [
            "root": argument("--root"), "attempt_id": argument("--attempt-id"),
            "review_digest": argument("--expected-review-digest"),
            "decision_evidence": "maat-system-one:sha256=" + String(repeating: "b", count: 64),
            "recorded_at": timestamp, "screen_count": ambiguous ? 2 : 1, "screen_ambiguous": ambiguous,
        ])
    }

    func testUnknownResultSurvivesRestartAndReusesAttempt() async throws {
        let directory = try fixture()
        let store = MaatReleasePendingIntentStore(directory: directory, anchor: directory.deletingLastPathComponent().appendingPathComponent("anchor"))
        var firstArgs: [String] = []
        let first = MaatReleaseRecordCoordinator(store: store, run: { args in
            firstArgs = args
            return SirsiEngine.JSONCommandRead(data: Data(), exitStatus: nil, timedOut: true, launchError: nil)
        })
        guard case .started = await first.start(root: directory.path, digest: digest) else { return XCTFail("attempt did not start") }
        let retained = try first.retained()
        XCTAssertEqual(retained.count, 1)
        XCTAssertEqual(first.phases[retained[0].attemptID], .uncertain)
        var secondArgs: [String] = []
        let restarted = MaatReleaseRecordCoordinator(store: store, run: { args in
            secondArgs = args
            return SirsiEngine.JSONCommandRead(data: (try? self.receipt(args, ambiguous: true)) ?? Data(), exitStatus: 0, timedOut: false, launchError: nil)
        })
        let recovered = try restarted.retained()
        XCTAssertEqual(recovered, retained)
        await restarted.reconcile(recovered[0])
        XCTAssertEqual(firstArgs, secondArgs)
        guard case .recorded(let value) = restarted.phases[recovered[0].attemptID] else { return XCTFail("receipt not recorded") }
        XCTAssertTrue(value.screenAmbiguous)
        XCTAssertEqual(value.recordedAt, "2026-12-16T12:00:00Z")
        XCTAssertEqual(try restarted.retained().count, 1)
    }

    func testPreparedSourceRecoveryUsesRetainedBinding() async throws {
        let directory = try fixture()
        let store = MaatReleasePendingIntentStore(directory: directory, anchor: directory.deletingLastPathComponent().appendingPathComponent("anchor"))
        let intent = try store.prepare(root: directory.path, reviewDigest: digest)
        var received: [String] = []
        let model = MaatReleaseRecordCoordinator(store: store, run: { args in
            received = args
            return SirsiEngine.JSONCommandRead(data: (try? self.receipt(args)) ?? Data(), exitStatus: 0, timedOut: false, launchError: nil)
        })
        await model.reconcile(intent, recoverPrepared: true)
        XCTAssertTrue(received.contains("--recover-prepared"))
        XCTAssertTrue(received.contains(intent.root))
        XCTAssertTrue(received.contains(intent.attemptID))
        XCTAssertTrue(received.contains(intent.reviewDigest))
        XCTAssertTrue(model.isConfirmed(attemptID: intent.attemptID, root: intent.root, digest: digest))
    }

    func testExistingAttemptRequiresExplicitReconciliation() async throws {
        let directory = try fixture()
        let store = MaatReleasePendingIntentStore(directory: directory, anchor: directory.deletingLastPathComponent().appendingPathComponent("anchor"))
        let original = try store.prepare(root: directory.path, reviewDigest: digest)
        var calls = 0
        let model = MaatReleaseRecordCoordinator(store: store, run: { _ in
            calls += 1
            return SirsiEngine.JSONCommandRead(data: Data(), exitStatus: nil, timedOut: true, launchError: nil)
        })
        guard case .existing(let result) = await model.start(root: directory.path, digest: digest) else { return XCTFail("existing attempt not surfaced") }
        XCTAssertEqual(result, original)
        XCTAssertEqual(calls, 0)
        XCTAssertEqual(try model.retained().count, 1)
    }

    func testMalformedReceiptDoesNotBecomeSuccess() async throws {
        let directory = try fixture()
        let store = MaatReleasePendingIntentStore(directory: directory, anchor: directory.deletingLastPathComponent().appendingPathComponent("anchor"))
        let model = MaatReleaseRecordCoordinator(store: store, run: { args in
            var object = (try? JSONSerialization.jsonObject(with: self.receipt(args))) as? [String: Any] ?? [:]
            object["root"] = "/different"
            let data = (try? JSONSerialization.data(withJSONObject: object)) ?? Data()
            return SirsiEngine.JSONCommandRead(data: data, exitStatus: 0, timedOut: false, launchError: nil)
        })
        guard case .started = await model.start(root: directory.path, digest: digest) else { return XCTFail("attempt did not start") }
        let retained = try model.retained()
        XCTAssertEqual(model.phases[retained[0].attemptID], .uncertain)
    }

    func testConcurrentSameReviewDoesNotStartTwice() async throws {
        let directory = try fixture()
        let store = MaatReleasePendingIntentStore(directory: directory, anchor: directory.deletingLastPathComponent().appendingPathComponent("anchor"))
        var suspended: CheckedContinuation<SirsiEngine.JSONCommandRead, Never>?
        var calls = 0
        let model = MaatReleaseRecordCoordinator(store: store, run: { _ in
            calls += 1
            return await withCheckedContinuation { suspended = $0 }
        })
        let first = Task { await model.start(root: directory.path, digest: digest) }
        for _ in 0..<1_000 where suspended == nil { await Task.yield() }
        guard let pending = suspended else { first.cancel(); return XCTFail("first request did not reach runner") }
        guard case .unavailable = await model.start(root: directory.path, digest: digest) else {
            pending.resume(returning: SirsiEngine.JSONCommandRead(data: Data(), exitStatus: nil, timedOut: true, launchError: nil))
            _ = await first.value
            return XCTFail("concurrent request was admitted")
        }
        pending.resume(returning: SirsiEngine.JSONCommandRead(data: Data(), exitStatus: nil, timedOut: true, launchError: nil))
        _ = await first.value
        XCTAssertEqual(calls, 1)
        XCTAssertEqual(try model.retained().count, 1)
    }

    func testReconciliationRequiresDurableIntentBeforeLaunch() async throws {
        let directory = try fixture()
        let anchor = directory.deletingLastPathComponent().appendingPathComponent("anchor")
        var createOps = MaatReleasePendingIntentStore.Operations()
        createOps.sync = { _ in errno = EIO; return -1 }
        let failingCreate = MaatReleasePendingIntentStore(directory: directory, anchor: anchor, operations: createOps)
        XCTAssertThrowsError(try failingCreate.prepare(root: directory.path, reviewDigest: digest))
        let retained = try MaatReleasePendingIntentStore(directory: directory, anchor: anchor).enumerate().compactMap { entry -> MaatReleasePendingIntent? in
            if case let .intent(value) = entry { return value }; return nil
        }
        XCTAssertEqual(retained.count, 1)
        var verifyOps = MaatReleasePendingIntentStore.Operations()
        verifyOps.sync = { _ in errno = EIO; return -1 }
        var calls = 0
        let failed = MaatReleaseRecordCoordinator(store: MaatReleasePendingIntentStore(directory: directory, anchor: anchor, operations: verifyOps), run: { _ in
            calls += 1
            return SirsiEngine.JSONCommandRead(data: Data(), exitStatus: nil, timedOut: true, launchError: nil)
        })
        await failed.reconcile(retained[0])
        XCTAssertEqual(calls, 0)
        let successful = MaatReleaseRecordCoordinator(store: MaatReleasePendingIntentStore(directory: directory, anchor: anchor), run: { args in
            calls += 1
            return SirsiEngine.JSONCommandRead(data: (try? self.receipt(args)) ?? Data(), exitStatus: 0, timedOut: false, launchError: nil)
        })
        await successful.reconcile(retained[0])
        XCTAssertEqual(calls, 1)
        guard case .recorded = successful.phases[retained[0].attemptID] else { return XCTFail("same attempt did not reconcile") }
    }

    func testLateResultIsKeptOnItsOwnAttempt() async throws {
        let directory = try fixture()
        let store = MaatReleasePendingIntentStore(directory: directory, anchor: directory.deletingLastPathComponent().appendingPathComponent("anchor"))
        let rootA = directory.path
        let rootB = directory.deletingLastPathComponent().path
        var pending: [String: ([String], CheckedContinuation<SirsiEngine.JSONCommandRead, Never>)] = [:]
        let model = MaatReleaseRecordCoordinator(store: store, run: { args in
            let index = args.firstIndex(of: "--root")!
            return await withCheckedContinuation { pending[args[index + 1]] = (args, $0) }
        })
        let first = Task { await model.start(root: rootA, digest: digest) }
        let second = Task { await model.start(root: rootB, digest: digest) }
        for _ in 0..<1_000 where pending.count < 2 { await Task.yield() }
        guard let a = pending[rootA], let b = pending[rootB] else {
            for (_, value) in pending { value.1.resume(returning: SirsiEngine.JSONCommandRead(data: Data(), exitStatus: nil, timedOut: true, launchError: nil)) }
            first.cancel(); second.cancel()
            return XCTFail("requests did not reach runner")
        }
        b.1.resume(returning: SirsiEngine.JSONCommandRead(data: try receipt(b.0), exitStatus: 0, timedOut: false, launchError: nil))
        guard case .started(let attemptB) = await second.value else {
            a.1.resume(returning: SirsiEngine.JSONCommandRead(data: Data(), exitStatus: nil, timedOut: true, launchError: nil))
            _ = await first.value
            return XCTFail("B did not start")
        }
        a.1.resume(returning: SirsiEngine.JSONCommandRead(data: Data(), exitStatus: nil, timedOut: true, launchError: nil))
        guard case .started(let attemptA) = await first.value else { return XCTFail("A did not start") }
        XCTAssertEqual(model.phases[attemptA.attemptID], .uncertain)
        guard case .recorded(let value) = model.phases[attemptB.attemptID] else { return XCTFail("B result was lost") }
        XCTAssertEqual(value.root, rootB)
    }

    func testDiscoveryDoesNotProvisionAnAbsentStore() throws {
        let base = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString, isDirectory: true)
        try FileManager.default.createDirectory(at: base, withIntermediateDirectories: false, attributes: [.posixPermissions: 0o700])
        addTeardownBlock { try? FileManager.default.removeItem(at: base) }
        var created = false
        let model = MaatReleaseRecordCoordinator(makeStore: {
            created = true
            let paths = try MaatReleaseIntentProvisioner(base: base).provision()
            return MaatReleasePendingIntentStore(directory: paths.directory, anchor: paths.anchor)
        }, findStore: {
            guard let paths = try MaatReleaseIntentProvisioner(base: base).existing() else { return nil }
            return MaatReleasePendingIntentStore(directory: paths.directory, anchor: paths.anchor)
        })
        model.refreshRetained()
        XCTAssertFalse(created)
        XCTAssertTrue(model.intents.isEmpty)
        XCTAssertNil(model.issue)
        XCTAssertTrue(try FileManager.default.contentsOfDirectory(atPath: base.path).isEmpty)
    }

    func testFailedRefreshDoesNotDisplayStaleSuccess() async throws {
        let directory = try fixture()
        let store = MaatReleasePendingIntentStore(directory: directory, anchor: directory.deletingLastPathComponent().appendingPathComponent("anchor"))
        let model = MaatReleaseRecordCoordinator(store: store, run: { args in
            SirsiEngine.JSONCommandRead(data: (try? self.receipt(args)) ?? Data(), exitStatus: 0, timedOut: false, launchError: nil)
        })
        guard case .started(let intent) = await model.start(root: directory.path, digest: digest) else { return XCTFail("attempt did not start") }
        guard case .recorded = model.phases[intent.attemptID] else { return XCTFail("record was not confirmed") }
        XCTAssertTrue(model.isConfirmed(attemptID: intent.attemptID, root: intent.root, digest: intent.reviewDigest))
        try FileManager.default.moveItem(at: directory, to: directory.deletingLastPathComponent().appendingPathComponent("displaced"))
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: false, attributes: [.posixPermissions: 0o700])
        model.refreshRetained()
        XCTAssertTrue(model.intents.isEmpty)
        XCTAssertTrue(model.phases.isEmpty)
        XCTAssertFalse(model.retainedStateVerified)
        XCTAssertFalse(model.isConfirmed(attemptID: intent.attemptID, root: intent.root, digest: intent.reviewDigest))
        XCTAssertNotNil(model.issue)
        try FileManager.default.removeItem(at: directory)
        try FileManager.default.moveItem(at: directory.deletingLastPathComponent().appendingPathComponent("displaced"), to: directory)
        model.refreshRetained()
        XCTAssertTrue(model.retainedStateVerified)
        XCTAssertFalse(model.isConfirmed(attemptID: intent.attemptID, root: intent.root, digest: intent.reviewDigest))
        await model.reconcile(intent)
        XCTAssertTrue(model.isConfirmed(attemptID: intent.attemptID, root: intent.root, digest: intent.reviewDigest))
    }

    func testReceiptAcceptsNanosecondTimestamp() async throws {
        let directory = try fixture()
        let store = MaatReleasePendingIntentStore(directory: directory, anchor: directory.deletingLastPathComponent().appendingPathComponent("anchor"))
        let model = MaatReleaseRecordCoordinator(store: store, run: { args in
            SirsiEngine.JSONCommandRead(data: (try? self.receipt(args, timestamp: "2026-12-16T12:00:00.123456789Z")) ?? Data(), exitStatus: 0, timedOut: false, launchError: nil)
        })
        guard case .started(let intent) = await model.start(root: directory.path, digest: digest),
              case .recorded(let value) = model.phases[intent.attemptID] else { return XCTFail("valid nanosecond receipt rejected") }
        XCTAssertEqual(value.recordedAt, "2026-12-16T12:00:00.123456789Z")
    }

    func testFailedReconcileInvalidatesPreviouslyVerifiedViewState() async throws {
        let directory = try fixture()
        let store = MaatReleasePendingIntentStore(directory: directory, anchor: directory.deletingLastPathComponent().appendingPathComponent("anchor"))
        var calls = 0
        let model = MaatReleaseRecordCoordinator(store: store, run: { args in
            calls += 1
            return SirsiEngine.JSONCommandRead(data: (try? self.receipt(args)) ?? Data(), exitStatus: 0, timedOut: false, launchError: nil)
        })
        guard case .started(let intent) = await model.start(root: directory.path, digest: digest) else { return XCTFail("attempt did not start") }
        XCTAssertTrue(model.retainedStateVerified)
        try FileManager.default.moveItem(at: directory, to: directory.deletingLastPathComponent().appendingPathComponent("displaced"))
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: false, attributes: [.posixPermissions: 0o700])
        await model.reconcile(intent)
        XCTAssertEqual(calls, 1)
        XCTAssertFalse(model.retainedStateVerified)
        XCTAssertTrue(model.intents.isEmpty)
        XCTAssertTrue(model.phases.isEmpty)
        XCTAssertFalse(model.isConfirmed(attemptID: intent.attemptID, root: intent.root, digest: intent.reviewDigest))
    }

    func testSuccessfulRefreshWithoutAttemptDoesNotRestoreSuccess() async throws {
        let directory = try fixture()
        let store = MaatReleasePendingIntentStore(directory: directory, anchor: directory.deletingLastPathComponent().appendingPathComponent("anchor"))
        let model = MaatReleaseRecordCoordinator(store: store, run: { args in
            SirsiEngine.JSONCommandRead(data: (try? self.receipt(args)) ?? Data(), exitStatus: 0, timedOut: false, launchError: nil)
        })
        guard case .started(let intent) = await model.start(root: directory.path, digest: digest) else { return XCTFail("attempt did not start") }
        XCTAssertTrue(model.isConfirmed(attemptID: intent.attemptID, root: intent.root, digest: intent.reviewDigest))
        try FileManager.default.removeItem(at: directory.appendingPathComponent(intent.attemptID + ".json"))
        model.refreshRetained()
        XCTAssertTrue(model.retainedStateVerified)
        XCTAssertTrue(model.intents.isEmpty)
        XCTAssertFalse(model.isConfirmed(attemptID: intent.attemptID, root: intent.root, digest: intent.reviewDigest))
    }

    func testInterruptedInitialSetupRequiresReviewedInitialization() throws {
        let base = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString, isDirectory: true)
        try FileManager.default.createDirectory(at: base, withIntermediateDirectories: false, attributes: [.posixPermissions: 0o700])
        addTeardownBlock { try? FileManager.default.removeItem(at: base) }
        let paths = try MaatReleaseIntentProvisioner(base: base).provision()
        XCTAssertTrue(paths.createdNow)
        let store = MaatReleasePendingIntentStore(directory: paths.directory, anchor: paths.anchor)
        let model = MaatReleaseRecordCoordinator(store: store)
        model.refreshRetained()
        XCTAssertTrue(model.emptySetupNeedsReview)
        XCTAssertFalse(model.retainedStateVerified)
        XCTAssertEqual(try Data(contentsOf: paths.anchor).count, 0)
        model.initializeEmptyStoreAfterReview()
        XCTAssertFalse(model.emptySetupNeedsReview)
        XCTAssertTrue(model.retainedStateVerified)
        XCTAssertTrue(model.intents.isEmpty)
    }

    func testFirstConfirmedActionInitializesNewStore() async throws {
        let raw = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString, isDirectory: true)
        try FileManager.default.createDirectory(at: raw, withIntermediateDirectories: false, attributes: [.posixPermissions: 0o700])
        addTeardownBlock { try? FileManager.default.removeItem(at: raw) }
        let base = raw.resolvingSymlinksInPath()
        let model = MaatReleaseRecordCoordinator(makeStore: {
            let paths = try MaatReleaseIntentProvisioner(base: base).provision()
            let store = MaatReleasePendingIntentStore(directory: paths.directory, anchor: paths.anchor)
            if paths.createdNow { try store.initializeEmptyAfterReview() }
            return store
        }, findStore: {
            guard let paths = try MaatReleaseIntentProvisioner(base: base).existing() else { return nil }
            return MaatReleasePendingIntentStore(directory: paths.directory, anchor: paths.anchor)
        }, run: { args in
            SirsiEngine.JSONCommandRead(data: (try? self.receipt(args)) ?? Data(), exitStatus: 0, timedOut: false, launchError: nil)
        })
        model.refreshRetained()
        XCTAssertTrue(try FileManager.default.contentsOfDirectory(atPath: base.path).isEmpty)
        guard case .started(let intent) = await model.start(root: base.path, digest: digest),
              case .recorded = model.phases[intent.attemptID] else { return XCTFail("first action did not record") }
        XCTAssertTrue(model.isConfirmed(attemptID: intent.attemptID, root: intent.root, digest: intent.reviewDigest))
    }

    func testPartialProvisioningIsReportedWithoutReinitialization() throws {
        let base = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString, isDirectory: true)
        try FileManager.default.createDirectory(at: base, withIntermediateDirectories: false, attributes: [.posixPermissions: 0o700])
        addTeardownBlock { try? FileManager.default.removeItem(at: base) }
        let anchor = base.appendingPathComponent("maat-release-ui-anchor-v1")
        XCTAssertTrue(FileManager.default.createFile(atPath: anchor.path, contents: Data(), attributes: [.posixPermissions: 0o600]))
        let model = MaatReleaseRecordCoordinator(findStore: {
            guard let paths = try MaatReleaseIntentProvisioner(base: base).existing() else { return nil }
            return MaatReleasePendingIntentStore(directory: paths.directory, anchor: paths.anchor)
        })
        model.refreshRetained()
        XCTAssertFalse(model.retainedStateVerified)
        XCTAssertFalse(model.emptySetupNeedsReview)
        XCTAssertTrue(model.issue?.contains("incomplete") == true)
        XCTAssertFalse(FileManager.default.fileExists(atPath: base.appendingPathComponent("maat-release-ui-intents-v1").path))
    }

    private enum FixtureError: Error { case missing }
}
