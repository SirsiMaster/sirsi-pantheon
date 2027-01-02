import XCTest
@testable import SirsiMenubar

final class GhostReviewTests: XCTestCase {
    private let id = String(repeating: "a", count: 64)

    private func report(_ reviewID: String? = String(repeating: "a", count: 64), path: String = "/synthetic/reviewed") -> GhostReport {
        GhostReport(summary: "Synthetic", ghostCount: 1, totalWaste: "3 B",
                    ghosts: [GhostApp(appName: "Example", bundleID: "com.synthetic.app", totalSizeBytes: 3,
                                      totalFiles: 1, residuals: [GhostResidual(path: path, type: "Preferences", sizeBytes: 3, members: [])])],
                    reviewID: reviewID)
    }

    func testApprovalFreezesReviewedIdentifierAndRejectsUnboundReports() throws {
        let approved = try XCTUnwrap(GhostReviewApproval.prepare(report()))
        XCTAssertEqual(approved.args, ["ghosts", "clean", "--confirm", "--review-id", id, "--json"])
        XCTAssertNil(GhostReviewApproval.prepare(report(nil)))
        XCTAssertNil(GhostReviewApproval.prepare(report(String(repeating: "A", count: 64))))
        XCTAssertNil(GhostReviewApproval.prepare(report(id, path: "relative")))
        let legacy = GhostReport(summary: "Old scanner", ghostCount: 1, totalWaste: "3 B",
                                 ghosts: [GhostApp(appName: "Example", bundleID: "com.synthetic.app", totalSizeBytes: 3,
                                                   totalFiles: 1, residuals: [GhostResidual(path: "/synthetic/old", type: "Preferences", sizeBytes: 3)])],
                                 reviewID: id)
        XCTAssertNil(GhostReviewApproval.prepare(legacy), "an omitted member list cannot authorize cleanup")
        let newer = try XCTUnwrap(GhostReviewApproval.prepare(report(String(repeating: "b", count: 64), path: "/synthetic/new")))
        XCTAssertNotEqual(approved, newer)
        XCTAssertEqual(approved.reviewID, id, "a later report must not replace an already confirmed review")
    }

    func testDecodedReportPresentsAllReviewMembers() throws {
        let text = """
        {"summary":"Synthetic","ghost_count":1,"total_waste":"3 B","review_id":"\(id)",
         "ghosts":[{"app_name":"Example","bundle_id":"com.synthetic.app","total_size_bytes":3,"total_files":1,
                    "residuals":[{"path":"/synthetic/root","type":"Application Support","size_bytes":3,
                                  "members":["/synthetic/root/nested","/synthetic/root/nested/item"]}]}]}
        """
        let read = SirsiEngine.JSONCommandRead(data: Data(text.utf8), exitStatus: 0, timedOut: false, launchError: nil)
        let decoded = try XCTUnwrap(decodeGhostReport(read))
        XCTAssertEqual(decoded.ghosts.first?.residuals.first?.members, ["/synthetic/root/nested", "/synthetic/root/nested/item"])
        XCTAssertNotNil(GhostReviewApproval.prepare(decoded))
    }

    func testChangedNoticeRequiresACompleteDefiniteRefusal() {
        let marker = Data("ghost review changed; no cleanup attempted; refresh and review again".utf8)
        let refused = CommandExecution(stderr: marker, exitCode: 1, childState: .exitConfirmed)
        XCTAssertTrue(ghostReviewChangedNotice(refused)?.message.contains("This cleanup moved nothing") == true)
        let unknown = CommandExecution(stderr: marker, timedOut: true, childState: .exitUnknown)
        XCTAssertNil(ghostReviewChangedNotice(unknown), "an unknown child cannot be presented as a no-move refusal")
    }

    @MainActor func testPartialResultDoesNotClaimNothingMoved() {
        let receipt = CommandExecution(stdout: Data("{\"status\":\"error\",\"summary\":\"Moved 1 item\"}".utf8),
                                       stderr: Data("ghost cleanup incomplete".utf8), exitCode: 1, childState: .exitConfirmed)
        let notice = ghostCleanupNotice(receipt)
        XCTAssertEqual(notice.kind, .failed)
        XCTAssertFalse(notice.message.lowercased().contains("nothing"))
        XCTAssertTrue(notice.message.contains("rescan"))
    }

    func testFailedReadNeverRecoversOldReport() throws {
        let data = Data("{\"summary\":\"Synthetic\",\"ghost_count\":0,\"total_waste\":\"0 B\",\"ghosts\":[]}".utf8)
        XCTAssertNotNil(decodeGhostReport(.init(data: data, exitStatus: 0, timedOut: false, launchError: nil)))
        XCTAssertNil(decodeGhostReport(.init(data: data, exitStatus: 1, timedOut: false, launchError: nil)))
        XCTAssertNil(decodeGhostReport(.init(data: data, exitStatus: nil, timedOut: true, launchError: nil)))
    }

    @MainActor func testUnknownOwnedChildFencesUntilItsOwnLateExit() async throws {
        let coordinator = GhostCleanupCoordinator()
        let approved = try XCTUnwrap(GhostReviewApproval.prepare(report()))
        var callback: (@Sendable () -> Void)?
        var calls = 0
        let unknown = CommandExecution(timedOut: true, childState: .exitUnknown)
        let first = await coordinator.apply(approved) { args, late in
            calls += 1; callback = late
            XCTAssertEqual(args, approved.args)
            return unknown
        }
        XCTAssertEqual(first, unknown)
        XCTAssertTrue(coordinator.blocked)
        let second = await coordinator.apply(approved) { _, _ in calls += 1; return CommandExecution() }
        XCTAssertNil(second); XCTAssertEqual(calls, 1)
        XCTAssertTrue(GhostCleanupCoordinator.blockedMessage.contains("restarting"))
        XCTAssertTrue(GhostCleanupCoordinator.blockedMessage.contains("CLI"))
        try XCTUnwrap(callback)()
        for _ in 0..<100 where coordinator.blocked { try await Task.sleep(nanoseconds: 10_000_000) }
        XCTAssertFalse(coordinator.blocked)
        XCTAssertEqual(coordinator.exitGeneration, 1)
        XCTAssertEqual(first, unknown, "late exit does not turn an unknown result into success")
    }
    func testDescendantPathsMustBelongToTheReviewedRoot() {
        let root = "/synthetic/reviewed"
        func make(_ members: [String]) -> GhostReport {
            GhostReport(summary: "Synthetic", ghostCount: 1, totalWaste: "3 B",
                        ghosts: [GhostApp(appName: "Example", bundleID: "com.synthetic.app", totalSizeBytes: 3,
                                          totalFiles: 1, residuals: [GhostResidual(path: root, type: "Application Support", sizeBytes: 3, members: members)])],
                        reviewID: id)
        }
        XCTAssertNotNil(GhostReviewApproval.prepare(make([root + "/nested", root + "/nested/file"])))
        XCTAssertNil(GhostReviewApproval.prepare(make(["/synthetic/unreviewed"])))
        XCTAssertNil(GhostReviewApproval.prepare(make([root + "/../outside"])))
        XCTAssertNil(GhostReviewApproval.prepare(make([root + "/same", root + "/same"])))
    }

    @MainActor func testSyntheticOwnedChildExitReleasesGhostFence() async throws {
        let root = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try FileManager.default.createDirectory(at: root, withIntermediateDirectories: true)
        let script = root.appendingPathComponent("child.sh"), ready = root.appendingPathComponent("ready"), release = root.appendingPathComponent("release")
        try Data("trap '' TERM\nprintf ready > \"$1\"\nwhile [ ! -f \"$2\" ]; do /bin/sleep 0.05; done\n".utf8).write(to: script)
        defer { try? Data().write(to: release) }
        let coordinator = GhostCleanupCoordinator()
        let approved = try XCTUnwrap(GhostReviewApproval.prepare(report()))
        var calls = 0
        let task = Task { await coordinator.apply(approved) { _, late in
            calls += 1
            return await SirsiEngine.captureProcess(executable: "/bin/sh", args: [script.path, ready.path, release.path], timeout: 10, lateExit: late)
        } }
        for _ in 0..<300 where !FileManager.default.fileExists(atPath: ready.path) { try await Task.sleep(nanoseconds: 10_000_000) }
        guard FileManager.default.fileExists(atPath: ready.path) else { task.cancel(); XCTFail("Synthetic child did not start"); return }
        task.cancel()
        let first = await task.value
        XCTAssertEqual(first?.childState, .exitUnknown)
        XCTAssertTrue(coordinator.blocked)
        let second = await coordinator.apply(approved) { _, _ in calls += 100; return CommandExecution() }
        XCTAssertNil(second); XCTAssertEqual(calls, 1)
        try Data().write(to: release)
        for _ in 0..<300 where coordinator.blocked { try await Task.sleep(nanoseconds: 10_000_000) }
        XCTAssertFalse(coordinator.blocked)
        XCTAssertEqual(first?.childState, .exitUnknown)
        try? FileManager.default.removeItem(at: root)
    }

}
