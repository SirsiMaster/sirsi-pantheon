import Foundation
import XCTest
@testable import SirsiMenubar

@MainActor final class IntegratedAnubisTrashTests: XCTestCase {
    private func fixture() throws -> (URL, URL, URL, URL) {
        let root = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try FileManager.default.createDirectory(at: root, withIntermediateDirectories: true)
        let script = root.appendingPathComponent("child.sh"), ready = root.appendingPathComponent("ready"), release = root.appendingPathComponent("release")
        try Data("trap '' TERM\nprintf ready > \"$1\"\nwhile [ ! -f \"$2\" ]; do /bin/sleep 0.05; done\n".utf8).write(to: script)
        return (root, script, ready, release)
    }

    func testBothInjectedInitializerPathsRemainIndependent() async throws {
        let (root, _, _, _) = try fixture()
        defer { try? FileManager.default.removeItem(at: root) }
        let scan = root.appendingPathComponent("scan.json"), router = root.appendingPathComponent("router.json")
        try Data(#"{"timestamp":"2027-01-01T00:00:00Z","total_size":0,"findings":[]}"#.utf8).write(to: scan)
        let engine = SirsiEngine(scanURL: scan, routerBoardURL: router)
        engine.reloadSavedScan()
        XCTAssertEqual(engine.savedScanState, .available)
        let ok = await engine.loadRouterBoard(force: true, readJSON: { _ in
            .init(data: Data(#"{"schema_version":"1.0.0","total_pending":7,"live_thread_count":2}"#.utf8), exitStatus: 0, timedOut: false, launchError: nil)
        })
        XCTAssertTrue(ok); XCTAssertEqual(engine.routerBoard?.totalPending, 7)
        XCTAssertEqual(engine.savedScanState, .available)
        XCTAssertFalse(FileManager.default.fileExists(atPath: router.path))
    }

    func testScanCaptureFencesUntilExactSyntheticChildExits() async throws {
        let (root, script, ready, release) = try fixture()
        defer { try? Data().write(to: release) }
        let engine = SirsiEngine(scanURL: root.appendingPathComponent("scan.json"), routerBoardURL: root.appendingPathComponent("router.json"))
        var launches = 0
        engine.startScan(capture: { lateExit in
            launches += 1
            return await SirsiEngine.captureProcess(executable: "/bin/sh", args: [script.path, ready.path, release.path], timeout: 10, lateExit: lateExit)
        }, afterScan: { engine.reloadSavedScan() })
        for _ in 0..<300 where !FileManager.default.fileExists(atPath: ready.path) { try await Task.sleep(nanoseconds: 10_000_000) }
        guard FileManager.default.fileExists(atPath: ready.path) else { engine.cancelScan(); XCTFail("Synthetic child did not start"); return }
        engine.cancelScan()
        for _ in 0..<300 where engine.scanInProgress { try await Task.sleep(nanoseconds: 10_000_000) }
        XCTAssertTrue(engine.scanOutcomeUnknown)
        engine.startScan(operation: { launches += 100 })
        var cleanupCalls = 0
        let refused = await engine.cleanSelected(paths: ["/synthetic"], capture: { _, _ in cleanupCalls += 1; return CommandExecution() }, afterCleanup: {})
        XCTAssertTrue(refused.contains("not started")); XCTAssertEqual(cleanupCalls, 0); XCTAssertEqual(launches, 1)
        try Data().write(to: release)
        for _ in 0..<300 where engine.scanOutcomeUnknown { try await Task.sleep(nanoseconds: 10_000_000) }
        XCTAssertFalse(engine.scanOutcomeUnknown)
        engine.startScan(operation: { launches += 1 })
        for _ in 0..<100 where engine.scanInProgress { try await Task.sleep(nanoseconds: 10_000_000) }
        XCTAssertEqual(launches, 2)
        try? FileManager.default.removeItem(at: root)
    }

    func testTrashProductionEntryFencesUntilExactSyntheticChildExits() async throws {
        let (root, script, readyFile, release) = try fixture()
        defer { try? Data().write(to: release) }
        let fence = TrashApplyFence(), first = TrashWorkflow(applyFence: fence), second = TrashWorkflow(applyFence: fence)
        let rootIdentity = TrashIdentity(device: 1, inode: 2, uid: 501, mode: 0o040700, size: 0, mtime_ns: 10, ctime_ns: 10, type: "directory")
        let fileIdentity = TrashIdentity(device: 1, inode: 3, uid: 501, mode: 0o100600, size: 4, mtime_ns: 10, ctime_ns: 10, type: "file")
        let manifest = TrashManifest(schema: "pantheon.trash-manifest.v1", uid: 501, root: rootIdentity, containers: [], entries: [TrashMember(path: "synthetic", identity: fileIdentity)])
        let report = TrashReport(schema: "pantheon.trash-report.v1", status: "ready", preview: manifest, attempted: 0, deleted: [], logical_bytes: 0, errors: [])
        let ready = CommandExecution(stdout: try JSONEncoder().encode(report), exitCode: 0, childState: .exitConfirmed)
        await first.loadPreview { ready }; first.prepareApproval()
        await second.loadPreview { ready }; second.prepareApproval()
        let engine = SirsiEngine(scanURL: root.appendingPathComponent("scan.json"), routerBoardURL: root.appendingPathComponent("router.json"))
        var captures = 0
        let task = Task { await executeReviewedTrash(workflow: first, engine: engine, capture: { lateExit, authorize in
            captures += 1
            return await SirsiEngine.captureProcess(executable: "/bin/sh", args: [script.path, readyFile.path, release.path], timeout: 10, lateExit: lateExit, authorize: authorize)
        }) }
        for _ in 0..<300 where !FileManager.default.fileExists(atPath: readyFile.path) { try await Task.sleep(nanoseconds: 10_000_000) }
        guard FileManager.default.fileExists(atPath: readyFile.path) else { task.cancel(); XCTFail("Synthetic child did not start"); return }
        task.cancel(); await task.value
        XCTAssertEqual(first.execution?.childState, .exitUnknown); XCTAssertTrue(fence.blocked)
        await executeReviewedTrash(workflow: second, engine: engine, capture: { _, _ in captures += 100; return CommandExecution() })
        XCTAssertEqual(captures, 1); XCTAssertNil(second.approval)
        XCTAssertTrue(first.message?.contains("restarting") == true); XCTAssertTrue(first.message?.contains("CLI") == true)
        try Data().write(to: release)
        for _ in 0..<300 where fence.blocked { try await Task.sleep(nanoseconds: 10_000_000) }
        XCTAssertFalse(fence.blocked); XCTAssertEqual(first.execution?.childState, .exitUnknown)
        await second.loadPreview { ready }
        second.prepareApproval(); XCTAssertNotNil(second.approval)
        await executeReviewedTrash(workflow: second, engine: engine, capture: { _, _ in captures += 1; return CommandExecution(launchError: "injected, no deletion") })
        XCTAssertEqual(captures, 2)
        try? FileManager.default.removeItem(at: root)
    }
}
