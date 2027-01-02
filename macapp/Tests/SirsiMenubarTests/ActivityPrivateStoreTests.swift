import Darwin
import Foundation
import XCTest
@testable import SirsiMenubar

final class ActivityPrivateStoreTests: XCTestCase {
    private final class FailureCounter: @unchecked Sendable {
        private let lock = NSLock()
        private var count = 0
        func increment() { lock.lock(); defer { lock.unlock() }; count += 1 }
        func value() -> Int { lock.lock(); defer { lock.unlock() }; return count }
    }
    private func fixture() throws -> URL {
        let resolved = try XCTUnwrap(realpath(FileManager.default.temporaryDirectory.path, nil))
        defer { free(resolved) }
        let dir = URL(fileURLWithPath: String(cString: resolved)).appendingPathComponent(UUID().uuidString)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: false, attributes: [.posixPermissions: 0o700])
        return dir
    }
    private func row(_ title: String) -> ActivityEntry {
        ActivityEntry(title: title, command: "fixture", when: "now", result: "fixture")
    }
    func testRetentionReceiptsAndCapacity() throws {
        let dir = try fixture(); defer { try? FileManager.default.removeItem(at: dir) }
        let store = ActivityPrivateStore(legacyURL: dir.appendingPathComponent("legacy.json"), maxEntries: 2, maxReceipts: 3)
        let a = row("a"), b = row("b"), c = row("c")
        let oldTicket = try store.ticket()
        _ = try store.save(a, ticket: store.ticket()); _ = try store.save(b, ticket: store.ticket()); _ = try store.save(c, ticket: store.ticket())
        XCTAssertEqual(try store.load().map(\.title), ["b", "c"])
        XCTAssertEqual(try store.save(a, ticket: store.ticket()).map(\.title), ["b", "c"])
        _ = try store.save(row("overflow"), ticket: store.ticket())
        XCTAssertEqual(try store.load().map(\.title), ["c", "overflow"])
        XCTAssertThrowsError(try store.save(a, ticket: oldTicket)) { error in
            guard case ActivityPrivateStore.Failure.expired = error else { return XCTFail("expected expired ticket, got \(error)") }
        }
        _ = try store.save(row("after rotation"), ticket: store.ticket())
        XCTAssertEqual(try store.load().map(\.title), ["overflow", "after rotation"])
    }
    func testPostRenameSyncFailureReconcilesSameID() throws {
        let dir = try fixture(); defer { try? FileManager.default.removeItem(at: dir) }
        var syncs = 0
        let ops = ActivityPrivateStore.Operations(sync: { fd in
            syncs += 1
            if syncs == 2 { errno = EIO; return -1 }
            return fsync(fd)
        })
        let store = ActivityPrivateStore(legacyURL: dir.appendingPathComponent("legacy"), operations: ops)
        let a = row("a")
        let ticket = try store.ticket()
        XCTAssertThrowsError(try store.save(a, ticket: ticket))
        XCTAssertEqual(try store.save(a, ticket: ticket).map(\.id), [a.id])
        XCTAssertEqual(try store.load().map(\.id), [a.id])
    }
    func testCorruptNewStoreIsNotOverwritten() throws {
        let dir = try fixture(); defer { try? FileManager.default.removeItem(at: dir) }
        let store = ActivityPrivateStore(legacyURL: dir.appendingPathComponent("legacy"))
        _ = try store.save(row("first"), ticket: store.ticket())
        let path = dir.appendingPathComponent("activity-v2/history.json")
        let bad = Data("{broken".utf8)
        try bad.write(to: path)
        XCTAssertThrowsError(try store.save(row("second"), ticket: store.ticket()))
        XCTAssertEqual(try Data(contentsOf: path), bad)
    }
    func testMissingSnapshotAfterInitializationIsNotReset() throws {
        let dir = try fixture(); defer { try? FileManager.default.removeItem(at: dir) }
        let store = ActivityPrivateStore(legacyURL: dir.appendingPathComponent("legacy"))
        _ = try store.ticket()
        try FileManager.default.removeItem(at: dir.appendingPathComponent("activity-v2/history.json"))
        XCTAssertThrowsError(try store.ticket())
        XCTAssertFalse(FileManager.default.fileExists(atPath: dir.appendingPathComponent("activity-v2/history.json").path))
    }
    func testAbandonedStageIsReclaimedAndUnsafeStageIsRefused() throws {
        let dir = try fixture(); defer { try? FileManager.default.removeItem(at: dir) }
        let store = ActivityPrivateStore(legacyURL: dir.appendingPathComponent("legacy"))
        let ticket = try store.ticket()
        let stage = dir.appendingPathComponent("activity-v2/.history.tmp")
        try Data("partial".utf8).write(to: stage)
        try FileManager.default.setAttributes([.posixPermissions: 0o600], ofItemAtPath: stage.path)
        _ = try store.save(row("new"), ticket: ticket)
        XCTAssertFalse(FileManager.default.fileExists(atPath: stage.path))
        try FileManager.default.createSymbolicLink(atPath: stage.path, withDestinationPath: "history.json")
        XCTAssertThrowsError(try store.save(row("other"), ticket: store.ticket()))
        XCTAssertEqual(try store.load().map(\.title), ["new"])
    }
    func testPrivateDirectorySymlinkIsRefused() throws {
        let dir = try fixture(); defer { try? FileManager.default.removeItem(at: dir) }
        try FileManager.default.createSymbolicLink(atPath: dir.appendingPathComponent("activity-v2").path, withDestinationPath: dir.path)
        XCTAssertThrowsError(try ActivityPrivateStore(legacyURL: dir.appendingPathComponent("legacy")).ticket())
    }
    func testDirectoryReplacementAfterRenameIsReportedUncertain() throws {
        let dir = try fixture(); defer { try? FileManager.default.removeItem(at: dir) }
        let active = dir.appendingPathComponent("activity-v2")
        let old = dir.appendingPathComponent("moved")
        var swapError: Error?
        let ops = ActivityPrivateStore.Operations(afterRename: {
            do {
                try FileManager.default.moveItem(at: active, to: old)
                try FileManager.default.createDirectory(at: active, withIntermediateDirectories: false, attributes: [.posixPermissions: 0o700])
            } catch { swapError = error }
        })
        let store = ActivityPrivateStore(legacyURL: dir.appendingPathComponent("legacy"), operations: ops)
        let ticket = try store.ticket()
        XCTAssertThrowsError(try store.save(row("new"), ticket: ticket)) { error in
            guard case ActivityPrivateStore.Failure.replaced = error else { return XCTFail("expected replaced: \(error)") }
        }
        XCTAssertNil(swapError)
        XCTAssertTrue(FileManager.default.fileExists(atPath: old.appendingPathComponent("history.json").path))
        let replacement = ActivityPrivateStore(legacyURL: dir.appendingPathComponent("legacy"))
        XCTAssertThrowsError(try replacement.save(row("other"), ticket: ticket)) { error in
            guard case ActivityPrivateStore.Failure.expired = error else { return XCTFail("expected expired: \(error)") }
        }
    }
    func testAncestorReplacementAfterRenameIsReported() throws {
        let dir = try fixture()
        let moved = URL(fileURLWithPath: dir.path + "-moved")
        defer { try? FileManager.default.removeItem(at: dir); try? FileManager.default.removeItem(at: moved) }
        var swapError: Error?
        let ops = ActivityPrivateStore.Operations(afterRename: {
            do {
                try FileManager.default.moveItem(at: dir, to: moved)
                try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: false, attributes: [.posixPermissions: 0o700])
            } catch { swapError = error }
        })
        let store = ActivityPrivateStore(legacyURL: dir.appendingPathComponent("legacy"), operations: ops)
        let ticket = try store.ticket()
        XCTAssertThrowsError(try store.save(row("new"), ticket: ticket)) { error in
            guard case ActivityPrivateStore.Failure.replaced = error else { return XCTFail("expected replaced: \(error)") }
        }
        XCTAssertNil(swapError)
        XCTAssertTrue(FileManager.default.fileExists(atPath: moved.appendingPathComponent("activity-v2/history.json").path))
    }
    func testActualDirectoryFlockBlocksAndRecovers() throws {
        let dir = try fixture(); defer { try? FileManager.default.removeItem(at: dir) }
        let store = ActivityPrivateStore(legacyURL: dir.appendingPathComponent("legacy"))
        _ = try store.ticket()
        let fd = open(dir.appendingPathComponent("activity-v2").path, O_RDONLY | O_DIRECTORY | O_CLOEXEC)
        XCTAssertGreaterThanOrEqual(fd, 0)
        defer { close(fd) }
        XCTAssertEqual(flock(fd, LOCK_EX | LOCK_NB), 0)
        XCTAssertThrowsError(try store.ticket()) { error in
            guard case ActivityPrivateStore.Failure.busy = error else { return XCTFail("expected busy: \(error)") }
        }
        XCTAssertEqual(flock(fd, LOCK_UN), 0)
        _ = try store.ticket()
    }
    func testAnotherProcessHoldsDirectoryFlock() throws {
        let dir = try fixture(); defer { try? FileManager.default.removeItem(at: dir) }
        let store = ActivityPrivateStore(legacyURL: dir.appendingPathComponent("legacy"))
        _ = try store.ticket()
        let child = Process(), output = Pipe(), input = Pipe()
        child.executableURL = URL(fileURLWithPath: "/usr/bin/python3")
        child.arguments = ["-c", "import os,fcntl,sys; f=os.open(sys.argv[1],os.O_RDONLY); fcntl.flock(f,fcntl.LOCK_EX); sys.stdout.write('x'); sys.stdout.flush(); sys.stdin.read(1)", dir.appendingPathComponent("activity-v2").path]
        child.standardOutput = output
        child.standardInput = input
        try child.run()
        defer { try? input.fileHandleForWriting.close(); child.waitUntilExit() }
        XCTAssertEqual(output.fileHandleForReading.readData(ofLength: 1), Data("x".utf8))
        XCTAssertThrowsError(try store.ticket()) { error in
            guard case ActivityPrivateStore.Failure.busy = error else { return XCTFail("expected busy: \(error)") }
        }
        try input.fileHandleForWriting.close()
        child.waitUntilExit()
        XCTAssertEqual(child.terminationStatus, 0)
        _ = try store.ticket()
    }
    func testInsecureDirectoryAndACLAreRefused() throws {
        let dir = try fixture(); defer { try? FileManager.default.removeItem(at: dir) }
        let store = ActivityPrivateStore(legacyURL: dir.appendingPathComponent("legacy"))
        _ = try store.ticket()
        let path = dir.appendingPathComponent("activity-v2").path
        try FileManager.default.setAttributes([.posixPermissions: 0o755], ofItemAtPath: path)
        XCTAssertThrowsError(try store.ticket())
        try FileManager.default.setAttributes([.posixPermissions: 0o700], ofItemAtPath: path)
        let chmod = Process()
        chmod.executableURL = URL(fileURLWithPath: "/bin/chmod")
        chmod.arguments = ["+a", "everyone allow read", path]
        try chmod.run(); chmod.waitUntilExit()
        XCTAssertEqual(chmod.terminationStatus, 0)
        XCTAssertThrowsError(try store.ticket())
    }
    func testConcurrentCooperatingWritersPreserveEveryEntry() throws {
        let dir = try fixture(); defer { try? FileManager.default.removeItem(at: dir) }
        let legacy = dir.appendingPathComponent("legacy"), entries = (0..<20).map { row("\($0)") }
        _ = try ActivityPrivateStore(legacyURL: legacy).load()
        let failures = FailureCounter()
        DispatchQueue.concurrentPerform(iterations: entries.count) { index in
            var saved = false
            for _ in 0..<500 {
                do { let store = ActivityPrivateStore(legacyURL: legacy); let ticket = try store.ticket(); _ = try store.save(entries[index], ticket: ticket); saved = true; break }
                catch ActivityPrivateStore.Failure.busy { Thread.sleep(forTimeInterval: 0.005) }
                catch { break }
            }
            if !saved { failures.increment() }
        }
        XCTAssertEqual(failures.value(), 0)
        XCTAssertEqual(Set(try ActivityPrivateStore(legacyURL: legacy).load().map(\.id)), Set(entries.map(\.id)))
    }
    func testLegacyWriterCannotReplaceNewHistory() throws {
        let dir = try fixture(); defer { try? FileManager.default.removeItem(at: dir) }
        let legacy = dir.appendingPathComponent("legacy.json")
        let store = ActivityPrivateStore(legacyURL: legacy)
        let group = DispatchGroup()
        group.enter()
        DispatchQueue.global().async {
            defer { group.leave() }
            for _ in 0..<40 { try? Data("[]".utf8).write(to: legacy) }
        }
        for index in 0..<40 {
            let ticket = try store.ticket()
            _ = try store.save(row("new-\(index)"), ticket: ticket)
        }
        group.wait()
        XCTAssertEqual(try store.load().count, 40)
        XCTAssertEqual(try Data(contentsOf: legacy), Data("[]".utf8))
    }
}
