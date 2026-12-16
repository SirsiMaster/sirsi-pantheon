import Darwin
import Foundation
import XCTest
@testable import SirsiMenubar

final class MaatReleasePendingIntentStoreTests: XCTestCase {
    private func fixture() throws -> URL {
        let url = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString, isDirectory: true)
        try FileManager.default.createDirectory(at: url, withIntermediateDirectories: false, attributes: [.posixPermissions: 0o700])
        addTeardownBlock { try? FileManager.default.removeItem(at: url) }
        let directory = url.appendingPathComponent("intents")
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: false, attributes: [.posixPermissions: 0o700])
        XCTAssertTrue(FileManager.default.createFile(atPath: url.appendingPathComponent("anchor").path, contents: Data(), attributes: [.posixPermissions: 0o600]))
        return directory.resolvingSymlinksInPath()
    }

    private func anchor(_ directory: URL) -> URL { directory.deletingLastPathComponent().appendingPathComponent("anchor") }

    private let digest = "sha256=" + String(repeating: "a", count: 64)

    func testBusyDirectoryReturnsWithoutWaiting() throws {
        let directory = try fixture()
        let fd = Darwin.open(directory.path, O_RDONLY | O_DIRECTORY | O_CLOEXEC)
        XCTAssertGreaterThanOrEqual(fd, 0)
        defer { _ = flock(fd, LOCK_UN); Darwin.close(fd) }
        XCTAssertEqual(flock(fd, LOCK_EX | LOCK_NB), 0)
        XCTAssertThrowsError(try MaatReleasePendingIntentStore(directory: directory, anchor: anchor(directory)).enumerate())
    }

    func testPersistenceAndDistinctAttempts() throws {
        let directory = try fixture()
        let root = directory.path
        let first = try MaatReleasePendingIntentStore(directory: directory, anchor: anchor(directory)).prepare(root: root, reviewDigest: digest)
        let second = try MaatReleasePendingIntentStore(directory: directory, anchor: anchor(directory)).prepare(root: root, reviewDigest: digest)
        XCTAssertNotEqual(first.attemptID, second.attemptID)
        let entries = try MaatReleasePendingIntentStore(directory: directory, anchor: anchor(directory)).enumerate()
        let intents = entries.compactMap { entry -> MaatReleasePendingIntent? in if case let .intent(value) = entry { return value }; return nil }
        XCTAssertEqual(Set(intents.map(\.attemptID)), Set([first.attemptID, second.attemptID]))
    }

    func testConcurrentDuplicateIsExclusive() throws {
        let directory = try fixture()
        let id = UUID()
        let queue = DispatchQueue(label: "intent-test", attributes: .concurrent)
        let group = DispatchGroup()
        let lock = NSLock()
        var successes = 0
        for _ in 0..<2 {
            group.enter()
            queue.async {
                defer { group.leave() }
                if (try? MaatReleasePendingIntentStore(directory: directory, anchor: self.anchor(directory)).prepare(root: directory.path, reviewDigest: self.digest, attemptID: id)) != nil {
                    lock.lock(); successes += 1; lock.unlock()
                }
            }
        }
        group.wait()
        XCTAssertEqual(successes, 1)
        XCTAssertEqual(try MaatReleasePendingIntentStore(directory: directory, anchor: anchor(directory)).enumerate().count, 1)
    }

    func testAtomicPrepareReusesExactMatchAndSeparatesOtherDigests() throws {
        let directory = try fixture()
        let store = MaatReleasePendingIntentStore(directory: directory, anchor: anchor(directory))
        guard case let .created(first) = try store.prepareOrReuse(root: directory.path, reviewDigest: digest),
              case let .existing(second) = try store.prepareOrReuse(root: directory.path, reviewDigest: digest) else {
            return XCTFail("expected created then existing")
        }
        XCTAssertEqual(first, second)
        let other = "sha256=" + String(repeating: "b", count: 64)
        guard case .created = try store.prepareOrReuse(root: directory.path, reviewDigest: other) else { return XCTFail("different digest was reused") }
        XCTAssertEqual(try store.enumerate().count, 2)
    }

    func testAtomicPrepareRejectsMalformedAndDuplicateMatchesWithoutCreating() throws {
        let directory = try fixture()
        let store = MaatReleasePendingIntentStore(directory: directory, anchor: anchor(directory))
        let first = try store.prepare(root: directory.path, reviewDigest: digest)
        let bad = directory.appendingPathComponent("unknown")
        XCTAssertTrue(FileManager.default.createFile(atPath: bad.path, contents: Data("bad".utf8), attributes: [.posixPermissions: 0o600]))
        XCTAssertThrowsError(try store.prepareOrReuse(root: directory.path, reviewDigest: digest))
        XCTAssertEqual(try String(contentsOf: bad), "bad")
        try FileManager.default.removeItem(at: bad) // disposable fixture only
        let second = try store.prepare(root: directory.path, reviewDigest: digest)
        XCTAssertNotEqual(first.attemptID, second.attemptID)
        XCTAssertThrowsError(try store.prepareOrReuse(root: directory.path, reviewDigest: digest))
        XCTAssertEqual(try store.enumerate().count, 2)
    }

    func testProvisionerSetupNameExcludedButSimilarUnknownEntryFailsClosed() throws {
        let base = try fixture()
        let paths = try MaatReleaseIntentProvisioner(base: base).provision()
        let directory = paths.directory
        let reserved = directory.appendingPathComponent(".maat-release-ui-setup-id-v1")
        let before = try Data(contentsOf: reserved)
        let store = MaatReleasePendingIntentStore(directory: directory, anchor: paths.anchor)
        try store.initializeEmptyAfterReview()
        XCTAssertTrue(try store.enumerate().isEmpty)
        guard case let .created(first) = try store.prepareOrReuse(root: directory.path, reviewDigest: digest),
              case let .existing(second) = try store.prepareOrReuse(root: directory.path, reviewDigest: digest) else {
            return XCTFail("expected created then existing")
        }
        XCTAssertEqual(first, second)
        let unknown = directory.appendingPathComponent(".maat-release-ui-setup-id-v1.extra")
        XCTAssertTrue(FileManager.default.createFile(atPath: unknown.path, contents: Data("unknown".utf8), attributes: [.posixPermissions: 0o600]))
        XCTAssertThrowsError(try store.prepareOrReuse(root: directory.path, reviewDigest: digest))
        let entries = try store.enumerate()
        XCTAssertEqual(entries.count, 2)
        XCTAssertTrue(entries.contains { if case let .issue(name, _) = $0 { return name == unknown.lastPathComponent }; return false })
        XCTAssertEqual(try Data(contentsOf: reserved), before)
    }

    func testProvisionedStoreRejectsMissingSymlinkAndAlteredSetup() throws {
        for mutation in 0..<4 {
            let base = try fixture()
            let paths = try MaatReleaseIntentProvisioner(base: base).provision()
            let store = MaatReleasePendingIntentStore(directory: paths.directory, anchor: paths.anchor)
            try store.initializeEmptyAfterReview()
            guard case let .created(intent) = try store.prepareOrReuse(root: paths.directory.path, reviewDigest: digest) else { return XCTFail("expected intent") }
            let target = mutation == 3 ? base.appendingPathComponent(".maat-release-ui-setup-v1") : paths.directory.appendingPathComponent(".maat-release-ui-setup-id-v1")
            if mutation == 0 || mutation == 3 { try FileManager.default.removeItem(at: target) }
            else if mutation == 1 {
                try FileManager.default.removeItem(at: target)
                try FileManager.default.createSymbolicLink(atPath: target.path, withDestinationPath: "/dev/null")
            } else { try Data("altered".utf8).write(to: target) }
            XCTAssertThrowsError(try store.enumerate())
            XCTAssertThrowsError(try store.prepareOrReuse(root: paths.directory.path, reviewDigest: digest))
            XCTAssertThrowsError(try store.confirmForLaunch(intent))
        }
    }

    func testConfirmForLaunchRequiresBothSyncsAndExactEntry() throws {
        let directory = try fixture()
        let baseStore = MaatReleasePendingIntentStore(directory: directory, anchor: anchor(directory))
        _ = try baseStore.enumerate()
        var failedWrite = MaatReleasePendingIntentStore.Operations()
        var writes = 0
        failedWrite.sync = { fd in writes += 1; return writes == 2 ? -1 : Darwin.fsync(fd) }
        XCTAssertThrowsError(try MaatReleasePendingIntentStore(directory: directory, anchor: anchor(directory), operations: failedWrite).prepare(root: directory.path, reviewDigest: digest))
        guard case let .existing(intent) = try baseStore.prepareOrReuse(root: directory.path, reviewDigest: digest) else { return XCTFail("expected retained uncertain intent") }
        for failedSync in 1...2 {
            var ops = MaatReleasePendingIntentStore.Operations()
            var calls = 0
            ops.sync = { fd in calls += 1; return calls == failedSync ? -1 : Darwin.fsync(fd) }
            XCTAssertThrowsError(try MaatReleasePendingIntentStore(directory: directory, anchor: anchor(directory), operations: ops).confirmForLaunch(intent))
            XCTAssertEqual(calls, failedSync)
        }
        XCTAssertEqual(try baseStore.confirmForLaunch(intent), intent)
        let path = directory.appendingPathComponent(intent.attemptID + ".json")
        try Data("altered".utf8).write(to: path)
        XCTAssertThrowsError(try baseStore.confirmForLaunch(intent))
    }

    func testStandaloneStoreDoesNotIgnoreUnconfiguredSetupName() throws {
        let directory = try fixture()
        let name = ".maat-release-ui-setup-id-v1"
        XCTAssertTrue(FileManager.default.createFile(atPath: directory.appendingPathComponent(name).path, contents: Data("unknown".utf8), attributes: [.posixPermissions: 0o600]))
        let store = MaatReleasePendingIntentStore(directory: directory, anchor: anchor(directory))
        XCTAssertThrowsError(try store.prepareOrReuse(root: directory.path, reviewDigest: digest))
        XCTAssertEqual(try store.enumerate().count, 1)
    }

    func testProvisionedEmptyInspectionAndReviewedRecovery() throws {
        let base = try fixture()
        let paths = try MaatReleaseIntentProvisioner(base: base).provision()
        let store = MaatReleasePendingIntentStore(directory: paths.directory, anchor: paths.anchor)
        let before = try FileManager.default.contentsOfDirectory(atPath: paths.directory.path).sorted()
        let anchorBytes = try Data(contentsOf: paths.anchor)
        XCTAssertEqual(try store.inspectInitialization(), .emptyRequiresReview)
        XCTAssertEqual(try store.inspectInitialization(), .emptyRequiresReview)
        XCTAssertEqual(try FileManager.default.contentsOfDirectory(atPath: paths.directory.path).sorted(), before)
        XCTAssertEqual(try Data(contentsOf: paths.anchor), anchorBytes)
        XCTAssertThrowsError(try store.enumerate())
        XCTAssertThrowsError(try store.prepareOrReuse(root: paths.directory.path, reviewDigest: digest))
        try store.initializeEmptyAfterReview()
        XCTAssertEqual(try store.inspectInitialization(), .initialized)
        XCTAssertTrue(try store.enumerate().isEmpty)
        XCTAssertThrowsError(try store.initializeEmptyAfterReview())
    }

    func testReviewedRecoveryRefusesUnknownAndPartialState() throws {
        for partial in [false, true] {
            let base = try fixture()
            let paths = try MaatReleaseIntentProvisioner(base: base).provision()
            let store = MaatReleasePendingIntentStore(directory: paths.directory, anchor: paths.anchor)
            let entry = paths.directory.appendingPathComponent(partial ? ".maat-intent-generation-v1" : "unknown")
            let bytes = Data("retained".utf8)
            XCTAssertTrue(FileManager.default.createFile(atPath: entry.path, contents: bytes, attributes: [.posixPermissions: 0o600]))
            XCTAssertEqual(try store.inspectInitialization(), .damagedOrAmbiguous)
            XCTAssertThrowsError(try store.initializeEmptyAfterReview())
            XCTAssertEqual(try Data(contentsOf: entry), bytes)
            XCTAssertEqual(try Data(contentsOf: paths.anchor), Data())
        }
    }

    func testReviewedRecoverySyncFailuresRetainAmbiguousState() throws {
        for failure in 1...3 {
            let base = try fixture()
            let paths = try MaatReleaseIntentProvisioner(base: base).provision()
            var ops = MaatReleasePendingIntentStore.Operations()
            var calls = 0
            ops.authoritySync = { fd in calls += 1; return calls == failure ? -1 : Darwin.fsync(fd) }
            let failing = MaatReleasePendingIntentStore(directory: paths.directory, anchor: paths.anchor, operations: ops)
            XCTAssertThrowsError(try failing.initializeEmptyAfterReview())
            XCTAssertEqual(calls, failure)
            let store = MaatReleasePendingIntentStore(directory: paths.directory, anchor: paths.anchor)
            // A failed final directory sync may leave a complete-looking binding;
            // it must not be silently retried or overwritten.
            XCTAssertThrowsError(try store.initializeEmptyAfterReview())
            XCTAssertFalse(try Data(contentsOf: paths.anchor).isEmpty)
        }
    }

    func testAtomicPrepareConcurrentProcesses() throws {
        let directory = try fixture()
        let parent = directory.deletingLastPathComponent()
        let helperSource = parent.appendingPathComponent("main.swift")
        let helper = parent.appendingPathComponent("worker")
        let storeSource = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent().appendingPathComponent("Sources/SirsiMenubar/MaatReleasePendingIntentStore.swift")
        let program = #"""
        import Darwin
        import Foundation
        let store = MaatReleasePendingIntentStore(directory: URL(fileURLWithPath: CommandLine.arguments[1]), anchor: URL(fileURLWithPath: CommandLine.arguments[2]))
        for _ in 0..<5000 {
            do {
                switch try store.prepareOrReuse(root: CommandLine.arguments[1], reviewDigest: CommandLine.arguments[3]) {
                case let .created(value): print("created " + value.attemptID)
                case let .existing(value): print("existing " + value.attemptID)
                }
                exit(0)
            } catch MaatReleasePendingIntentStore.Failure.io(_, let code) where code == EWOULDBLOCK || code == EAGAIN {
                usleep(1000)
            } catch { fputs("unexpected error: \(error)\n", stderr); exit(2) }
        }
        exit(3)
        """#
        try Data(program.utf8).write(to: helperSource)
        let compiler = Process()
        compiler.executableURL = URL(fileURLWithPath: "/usr/bin/swiftc")
        compiler.arguments = [storeSource.path, helperSource.path, "-o", helper.path]
        try compiler.run()
        compiler.waitUntilExit()
        XCTAssertEqual(compiler.terminationStatus, 0)
        guard compiler.terminationStatus == 0 else { return }
        var children: [(Process, Pipe)] = []
        for _ in 0..<4 {
            let child = Process(), output = Pipe()
            child.executableURL = helper
            child.arguments = [directory.path, anchor(directory).path, digest]
            child.standardOutput = output
            try child.run()
            children.append((child, output))
        }
        var lines: [String] = []
        for (child, output) in children {
            child.waitUntilExit()
            XCTAssertEqual(child.terminationStatus, 0)
            lines.append(String(decoding: output.fileHandleForReading.readDataToEndOfFile(), as: UTF8.self).trimmingCharacters(in: .whitespacesAndNewlines))
        }
        XCTAssertEqual(lines.filter { $0.hasPrefix("created ") }.count, 1)
        XCTAssertEqual(lines.filter { $0.hasPrefix("existing ") }.count, 3)
        XCTAssertEqual(Set(lines.compactMap { $0.split(separator: " ").last.map(String.init) }).count, 1)
        XCTAssertEqual(try MaatReleasePendingIntentStore(directory: directory, anchor: anchor(directory)).enumerate().count, 1)
    }

    func testCredentialCapacityReservesSpaceAndPreservesRepeatedPartialsAtLimit() throws {
        let directory = try fixture()
        let store = MaatReleasePendingIntentStore(directory: directory, anchor: anchor(directory))
        for _ in 0..<253 { _ = try store.prepare(root: directory.path, reviewDigest: digest) }
        guard case .created(let intent) = try store.prepareOrReuse(root: "/", reviewDigest: digest, credential: true) else { return XCTFail("prepare") }
        XCTAssertThrowsError(try store.prepare(root: directory.path, reviewDigest: digest))
        let receipt = MaatReleaseRecordReceipt(root: nil, attemptID: intent.attemptID, reviewDigest: digest, decisionEvidence: "maat-system-one:sha256=" + String(repeating: "b", count: 64), recordedAt: "2026-12-16T12:00:00Z", screenCount: 1, screenAmbiguous: false, replayed: false)
        var ops = MaatReleasePendingIntentStore.Operations()
        ops.write = { _, _, _ in errno = EIO; return -1 }
        let broken = MaatReleasePendingIntentStore(directory: directory, anchor: anchor(directory), operations: ops)
        for _ in 0..<2 { XCTAssertThrowsError(try broken.completeCredential(intent, receipt: receipt)) }
        let partials = try store.credentialPartialCompletions()
        XCTAssertEqual(partials.count, 2)
        XCTAssertThrowsError(try store.completeCredential(intent, receipt: receipt))
        XCTAssertEqual(try store.credentialPartialCompletions(), partials)
        XCTAssertEqual(try store.enumerate().count, 254)
    }

    func testCredentialAt255ExistingEntriesDoesNotConsumeLastSlot() throws {
        let directory = try fixture()
        let store = MaatReleasePendingIntentStore(directory: directory, anchor: anchor(directory))
        for _ in 0..<255 { _ = try store.prepare(root: directory.path, reviewDigest: digest) }
        XCTAssertThrowsError(try store.prepareOrReuse(root: "/", reviewDigest: digest, credential: true))
        XCTAssertEqual(try store.enumerate().count, 255)
    }

    func testProcessCrashDuringCompletionPreservesAndFencesPartialFile() throws {
        let directory = try fixture()
        let store = MaatReleasePendingIntentStore(directory: directory, anchor: anchor(directory))
        guard case .created(let intent) = try store.prepareOrReuse(root: "/", reviewDigest: digest, credential: true) else { return XCTFail("prepare") }
        let parent = directory.deletingLastPathComponent()
        let source = parent.appendingPathComponent("main.swift"), binary = parent.appendingPathComponent("crash-worker")
        let storeSource = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent().appendingPathComponent("Sources/SirsiMenubar/MaatReleasePendingIntentStore.swift")
        let program = #"""
        import Darwin
        import Foundation
        var ops = MaatReleasePendingIntentStore.Operations()
        ops.afterCreate = { _exit(91) }
        let store = MaatReleasePendingIntentStore(directory: URL(fileURLWithPath: CommandLine.arguments[1]), anchor: URL(fileURLWithPath: CommandLine.arguments[2]), operations: ops)
        guard case .existing(let intent) = try store.prepareOrReuse(root: "/", reviewDigest: CommandLine.arguments[3], credential: true) else { exit(2) }
        let receipt = MaatReleaseRecordReceipt(root: nil, attemptID: intent.attemptID, reviewDigest: intent.reviewDigest, decisionEvidence: "maat-system-one:sha256=" + String(repeating: "b", count: 64), recordedAt: "2026-12-16T12:00:00Z", screenCount: 1, screenAmbiguous: false, replayed: false)
        _ = try store.completeCredential(intent, receipt: receipt)
        exit(3)
        """#
        try Data(program.utf8).write(to: source)
        let compiler = Process()
        compiler.executableURL = URL(fileURLWithPath: "/usr/bin/swiftc")
        compiler.arguments = [storeSource.path, source.path, "-o", binary.path]
        try compiler.run(); compiler.waitUntilExit()
        guard compiler.terminationStatus == 0 else { return XCTFail("worker did not compile") }
        let child = Process()
        child.executableURL = binary
        child.arguments = [directory.path, anchor(directory).path, digest]
        try child.run(); child.waitUntilExit()
        XCTAssertEqual(child.terminationStatus, 91)
        let path = directory.appendingPathComponent("credential-completion-" + intent.attemptID + ".json")
        let partial = try Data(contentsOf: path)
        XCTAssertTrue(partial.isEmpty)
        XCTAssertThrowsError(try store.prepareOrReuse(root: "/", reviewDigest: "sha256=" + String(repeating: "c", count: 64), credential: true))
        XCTAssertEqual(try Data(contentsOf: path), partial)
    }

    func testDifferentCredentialObservationsCompeteAcrossProcesses() throws {
        let directory = try fixture()
        let store = MaatReleasePendingIntentStore(directory: directory, anchor: anchor(directory))
        guard case .created(let old) = try store.prepareOrReuse(root: "/", reviewDigest: digest, credential: true) else { return XCTFail("prepare") }
        let receipt = MaatReleaseRecordReceipt(root: nil, attemptID: old.attemptID, reviewDigest: digest,
            decisionEvidence: "maat-system-one:sha256=" + String(repeating: "b", count: 64), recordedAt: "2026-12-16T12:00:00Z", screenCount: 1, screenAmbiguous: false, replayed: false)
        _ = try store.completeCredential(old, receipt: receipt)
        let parent = directory.deletingLastPathComponent()
        let source = parent.appendingPathComponent("main.swift"), binary = parent.appendingPathComponent("credential-worker")
        let storeSource = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent().appendingPathComponent("Sources/SirsiMenubar/MaatReleasePendingIntentStore.swift")
        let program = #"""
        import Darwin
        import Foundation
        let store = MaatReleasePendingIntentStore(directory: URL(fileURLWithPath: CommandLine.arguments[1]), anchor: URL(fileURLWithPath: CommandLine.arguments[2]))
        for _ in 0..<5000 {
            do {
                switch try store.prepareOrReuse(root: "/", reviewDigest: CommandLine.arguments[3], credential: true) {
                case let .created(i): print("created " + i.attemptID)
                case let .existing(i): print("existing " + i.attemptID)
                }
                exit(0)
            } catch MaatReleasePendingIntentStore.Failure.ambiguousIntents { print("blocked"); exit(0) }
            catch MaatReleasePendingIntentStore.Failure.io(_, let code) where code == EWOULDBLOCK || code == EAGAIN { usleep(1000) }
            catch { fputs("unexpected: \(error)\n", stderr); exit(2) }
        }
        exit(3)
        """#
        try Data(program.utf8).write(to: source)
        let compiler = Process()
        compiler.executableURL = URL(fileURLWithPath: "/usr/bin/swiftc")
        compiler.arguments = [storeSource.path, source.path, "-o", binary.path]
        try compiler.run(); compiler.waitUntilExit()
        guard compiler.terminationStatus == 0 else { return XCTFail("worker did not compile") }
        var children: [(Process, Pipe)] = []
        for digit in ["c", "c", "d", "d"] {
            let child = Process(), output = Pipe()
            child.executableURL = binary
            child.arguments = [directory.path, anchor(directory).path, "sha256=" + String(repeating: digit, count: 64)]
            child.standardOutput = output
            try child.run(); children.append((child, output))
        }
        var lines: [String] = []
        for (child, output) in children {
            child.waitUntilExit(); XCTAssertEqual(child.terminationStatus, 0)
            lines.append(String(decoding: output.fileHandleForReading.readDataToEndOfFile(), as: UTF8.self).trimmingCharacters(in: .whitespacesAndNewlines))
        }
        XCTAssertEqual(lines.filter { $0.hasPrefix("created ") }.count, 1)
        XCTAssertEqual(lines.filter { $0.hasPrefix("existing ") }.count, 1)
        XCTAssertEqual(lines.filter { $0 == "blocked" }.count, 2)
        XCTAssertEqual(Set(lines.filter { $0.contains(" ") }.compactMap { $0.split(separator: " ").last.map(String.init) }).count, 1)
        XCTAssertEqual(try store.enumerate().count, 2)
    }

    func testMalformedAndSymlinkEntriesAreReported() throws {
        let directory = try fixture()
        try Data("{".utf8).write(to: directory.appendingPathComponent("partial.json"))
        try FileManager.default.createSymbolicLink(atPath: directory.appendingPathComponent("link.json").path, withDestinationPath: "/dev/null")
        let entries = try MaatReleasePendingIntentStore(directory: directory, anchor: anchor(directory)).enumerate()
        XCTAssertEqual(entries.count, 2)
        for entry in entries { guard case .issue = entry else { return XCTFail("invalid entry was accepted") } }
    }

    func testCreateRejectsExistingSymlink() throws {
        let directory = try fixture()
        let id = UUID()
        let target = directory.appendingPathComponent("target")
        try Data("unchanged".utf8).write(to: target)
        let name = directory.appendingPathComponent(id.uuidString.lowercased() + ".json")
        try FileManager.default.createSymbolicLink(atPath: name.path, withDestinationPath: target.path)
        XCTAssertThrowsError(try MaatReleasePendingIntentStore(directory: directory, anchor: anchor(directory)).prepare(root: directory.path, reviewDigest: digest, attemptID: id))
        XCTAssertEqual(try String(contentsOf: target), "unchanged")
    }

    func testReplacementDuringCreationIsRejected() throws {
        let directory = try fixture()
        let id = UUID()
        let path = directory.appendingPathComponent(id.uuidString.lowercased() + ".json")
        var ops = MaatReleasePendingIntentStore.Operations()
        ops.afterCreate = {
            try? FileManager.default.moveItem(at: path, to: directory.appendingPathComponent("displaced"))
            _ = FileManager.default.createFile(atPath: path.path, contents: Data("replacement".utf8), attributes: [.posixPermissions: 0o600])
        }
        XCTAssertThrowsError(try MaatReleasePendingIntentStore(directory: directory, anchor: anchor(directory), operations: ops).prepare(root: directory.path, reviewDigest: digest, attemptID: id))
        XCTAssertEqual(try String(contentsOf: path), "replacement")
    }

    func testRestartReportsCopiedReplacement() throws {
        let directory = try fixture()
        let value = try MaatReleasePendingIntentStore(directory: directory, anchor: anchor(directory)).prepare(root: directory.path, reviewDigest: digest)
        let path = directory.appendingPathComponent(value.attemptID + ".json")
        let bytes = try Data(contentsOf: path)
        try FileManager.default.moveItem(at: path, to: directory.appendingPathComponent("displaced"))
        XCTAssertTrue(FileManager.default.createFile(atPath: path.path, contents: bytes, attributes: [.posixPermissions: 0o600]))
        let entries = try MaatReleasePendingIntentStore(directory: directory, anchor: anchor(directory)).enumerate()
        XCTAssertEqual(entries.count, 2)
        for entry in entries { guard case .issue = entry else { return XCTFail("replacement accepted") } }
    }

    func testRestartReportsReplacedDirectory() throws {
        let root = try fixture()
        let directory = root.appendingPathComponent("intents")
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: false, attributes: [.posixPermissions: 0o700])
        XCTAssertTrue(FileManager.default.createFile(atPath: anchor(directory).path, contents: Data(), attributes: [.posixPermissions: 0o600]))
        let value = try MaatReleasePendingIntentStore(directory: directory, anchor: anchor(directory)).prepare(root: root.path, reviewDigest: digest)
        let name = value.attemptID + ".json"
        let bytes = try Data(contentsOf: directory.appendingPathComponent(name))
        try FileManager.default.moveItem(at: directory, to: root.appendingPathComponent("old-intents"))
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: false, attributes: [.posixPermissions: 0o700])
        XCTAssertTrue(FileManager.default.createFile(atPath: directory.appendingPathComponent(name).path, contents: bytes, attributes: [.posixPermissions: 0o600]))
        XCTAssertThrowsError(try MaatReleasePendingIntentStore(directory: directory, anchor: anchor(directory)).enumerate())
    }

    func testEnumerationClosesEachEntryInLargeDirectory() throws {
        let directory = try fixture()
        for index in 0..<200 {
            XCTAssertTrue(FileManager.default.createFile(atPath: directory.appendingPathComponent("invalid-\(index)").path, contents: Data(), attributes: [.posixPermissions: 0o600]))
        }
        var openCount = 0
        var maximumOpen = 0
        var ops = MaatReleasePendingIntentStore.Operations()
        ops.entryOpened = { openCount += 1; maximumOpen = max(maximumOpen, openCount) }
        ops.entryClosed = { openCount -= 1 }
        let entries = try MaatReleasePendingIntentStore(directory: directory, anchor: anchor(directory), operations: ops).enumerate()
        XCTAssertEqual(entries.count, 200)
        XCTAssertEqual(maximumOpen, 1)
        XCTAssertEqual(openCount, 0)
    }

    func testPostSyncContentChangeFailsReadback() throws {
        let directory = try fixture()
        let id = UUID()
        let path = directory.appendingPathComponent(id.uuidString.lowercased() + ".json")
        var ops = MaatReleasePendingIntentStore.Operations()
        ops.afterFileSync = {
            let fd = Darwin.open(path.path, O_WRONLY)
            if fd >= 0 { var byte: UInt8 = 32; _ = Darwin.pwrite(fd, &byte, 1, 0); Darwin.close(fd) }
        }
        XCTAssertThrowsError(try MaatReleasePendingIntentStore(directory: directory, anchor: anchor(directory), operations: ops).prepare(root: directory.path, reviewDigest: digest, attemptID: id))
        XCTAssertTrue(FileManager.default.fileExists(atPath: path.path))
    }

    func testEmptyDirectoryReplacementAndGenerationLossFailClosed() throws {
        let directory = try fixture()
        let store = MaatReleasePendingIntentStore(directory: directory, anchor: anchor(directory))
        _ = try store.prepare(root: directory.path, reviewDigest: digest)
        let parent = directory.deletingLastPathComponent()
        try FileManager.default.moveItem(at: directory, to: parent.appendingPathComponent("retained"))
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: false, attributes: [.posixPermissions: 0o700])
        XCTAssertThrowsError(try store.enumerate())
        XCTAssertThrowsError(try store.prepare(root: directory.path, reviewDigest: digest))
        XCTAssertEqual(try FileManager.default.contentsOfDirectory(atPath: directory.path), [])
    }

    func testInterruptedInitializationAndReplayFailClosed() throws {
        let directory = try fixture()
        var ops = MaatReleasePendingIntentStore.Operations()
        ops.afterAuthoritySync = {
            // Simulate interruption before marker creation by occupying its name.
            _ = FileManager.default.createFile(atPath: directory.appendingPathComponent(".maat-intent-generation-v1").path, contents: Data("unknown".utf8), attributes: [.posixPermissions: 0o600])
        }
        XCTAssertThrowsError(try MaatReleasePendingIntentStore(directory: directory, anchor: anchor(directory), operations: ops).enumerate())
        let store = MaatReleasePendingIntentStore(directory: directory, anchor: anchor(directory))
        XCTAssertThrowsError(try store.enumerate())
        XCTAssertThrowsError(try store.prepare(root: directory.path, reviewDigest: digest))
        XCTAssertEqual(try String(contentsOf: directory.appendingPathComponent(".maat-intent-generation-v1")), "unknown")
    }

    func testMissingAndReplacedAuthorityFailsClosed() throws {
        let directory = try fixture()
        let store = MaatReleasePendingIntentStore(directory: directory, anchor: anchor(directory))
        _ = try store.enumerate()
        let a = anchor(directory)
        let original = try Data(contentsOf: a)
        try FileManager.default.moveItem(at: a, to: a.deletingLastPathComponent().appendingPathComponent("retained-anchor"))
        XCTAssertThrowsError(try store.enumerate())
        XCTAssertTrue(FileManager.default.createFile(atPath: a.path, contents: original, attributes: [.posixPermissions: 0o600]))
        XCTAssertThrowsError(try store.enumerate())
        XCTAssertThrowsError(try store.prepare(root: directory.path, reviewDigest: digest))
    }

    func testMissingGenerationAndTruncatedAnchorFailClosed() throws {
        let directory = try fixture()
        let store = MaatReleasePendingIntentStore(directory: directory, anchor: anchor(directory))
        _ = try store.enumerate()
        let marker = directory.appendingPathComponent(".maat-intent-generation-v1")
        try FileManager.default.moveItem(at: marker, to: directory.appendingPathComponent("retained-marker"))
        XCTAssertThrowsError(try store.enumerate())
        try FileManager.default.moveItem(at: directory.appendingPathComponent("retained-marker"), to: marker)
        try Data().write(to: anchor(directory))
        XCTAssertThrowsError(try store.enumerate())
    }

    func testWriteAndSyncFailureRetainEntry() throws {
        for failure in 0..<3 {
            let directory = try fixture()
            var ops = MaatReleasePendingIntentStore.Operations()
            var syncs = 0
            if failure == 0 { ops.write = { _, _, _ in -1 } }
            else { ops.sync = { fd in syncs += 1; return syncs == failure ? -1 : Darwin.fsync(fd) } }
            _ = try MaatReleasePendingIntentStore(directory: directory, anchor: anchor(directory)).enumerate()
            let store = MaatReleasePendingIntentStore(directory: directory, anchor: anchor(directory), operations: ops)
            XCTAssertThrowsError(try store.prepare(root: directory.path, reviewDigest: digest))
            XCTAssertEqual(try FileManager.default.contentsOfDirectory(atPath: directory.path).count, 2)
        }
    }
}
