import Foundation
import AppKit
import SwiftUI
import Vision
import XCTest
@testable import SirsiMenubar

final class MercuryParityTests: XCTestCase {
    private func runProjection(state: String = "partial", generatedAt: Double = 100, updated: Double? = nil,
                               status: String = "Reported run status (state freshness unverified): Publisher sample freshness unverified") throws -> MercuryMonitorProjection {
        var run: [String: Any] = ["phase": "running"]
        if let updated { run["updated"] = updated }
        let raw: [String: Any] = [
            "state": state, "message": "fixture",
            "snapshot": ["generated_at": generatedAt,
                         "run": run, "nodes": [["id": "m1", "name": "M1", "state": "stale", "gpu": [:], "cpu": [:]]], "links": []],
            "headline": ["wire": ["number": "—", "unit": ""], "compressed": ["number": "—", "unit": ""],
                         "gain": ["number": "—", "unit": ""], "context": "fixture",
                         "run_status": status]
        ]
        return try JSONDecoder().decode(MercuryMonitorProjection.self, from: JSONSerialization.data(withJSONObject: raw))
    }

    func testRunStatusUsesSnapshotFreshnessNotAggregateCompleteness() throws {
        let projection = try runProjection()
        XCTAssertFalse(projection.aggregateIsCurrent(readCompletedAt: 100, elapsed: 0))
        XCTAssertEqual(projection.runStatus(readSucceeded: true, readCompletedAt: 100, elapsed: 0),
                       "Reported run status (state freshness unverified): Publisher sample freshness unverified")
        for updated in [nil, 1.0, 100.0, 103.0] as [Double?] {
            for reported in ["Leg 1 of 1 · M1 → M5", "Stopped · Leg 1 of 1"] {
                let label = try runProjection(updated: updated, status: "Reported run status (state freshness unverified): \(reported)")
                    .runStatus(readSucceeded: true, readCompletedAt: 100, elapsed: 0)
                XCTAssertEqual(label, "Reported run status (state freshness unverified): \(reported)")
            }
        }
        XCTAssertNil(projection.runStatus(readSucceeded: false, readCompletedAt: 100, elapsed: 0))
        XCTAssertNil(projection.runStatus(readSucceeded: true, readCompletedAt: 100, elapsed: 7))
        XCTAssertNil(projection.runStatus(readSucceeded: true, readCompletedAt: nil, elapsed: 0))
        XCTAssertNil(try runProjection(state: "stale").runStatus(readSucceeded: true, readCompletedAt: 100, elapsed: 0))
        XCTAssertNil(try runProjection(generatedAt: 103).runStatus(readSucceeded: true, readCompletedAt: 100, elapsed: 0))
    }

    func testReportedRunPhaseRequiresMatchingConductorAndCurrentEnvelope() throws {
        func projection(id: String = "run9", source: String = "conductor", configured: Bool = true,
                        phase: String = "running") throws -> MercuryMonitorProjection {
            let raw: [String: Any] = ["state": "partial", "message": "fixture",
                                      "snapshot": ["generated_at": 100, "nodes": [], "links": [],
                                                   "run": ["phase": phase, "job_id": id, "source": source, "configured": configured]]]
            return try JSONDecoder().decode(MercuryMonitorProjection.self, from: JSONSerialization.data(withJSONObject: raw))
        }
        let p = try projection()
        XCTAssertEqual(p.reportedRunPhase(id: "run9", readSucceeded: true, readCompletedAt: 100, elapsed: 0), "running")
        XCTAssertNil(p.reportedRunPhase(id: "other", readSucceeded: true, readCompletedAt: 100, elapsed: 0))
        XCTAssertNil(p.reportedRunPhase(id: "run9", readSucceeded: false, readCompletedAt: 100, elapsed: 0))
        XCTAssertNil(p.reportedRunPhase(id: "run9", readSucceeded: true, readCompletedAt: 100, elapsed: 7))
        XCTAssertNil(try projection(source: "publishers").reportedRunPhase(id: "run9", readSucceeded: true, readCompletedAt: 100, elapsed: 0))
        XCTAssertNil(try projection(configured: false).reportedRunPhase(id: "run9", readSucceeded: true, readCompletedAt: 100, elapsed: 0))
        XCTAssertNil(try projection(phase: "unexpected").reportedRunPhase(id: "run9", readSucceeded: true, readCompletedAt: 100, elapsed: 0))
        XCTAssertEqual(try projection(phase: "queued").reportedRunPhase(id: "run9", readSucceeded: true, readCompletedAt: 100, elapsed: 0), "queued")
        XCTAssertEqual(try projection(phase: "stop-failed").reportedRunPhase(id: "run9", readSucceeded: true, readCompletedAt: 100, elapsed: 0), "stop not confirmed")
        // Current Mercury producer omits conductor provenance for terminal states.
        for phase in ["done", "failed", "stopped"] {
            XCTAssertNil(try projection(source: "", phase: phase).reportedRunPhase(id: "run9", readSucceeded: true, readCompletedAt: 100, elapsed: 0))
            XCTAssertNil(try projection(phase: phase).reportedRunPhase(id: "run9", readSucceeded: true, readCompletedAt: 100, elapsed: 0))
        }
    }

    @MainActor func testPartialSnapshotRendersRunStatusWithoutCompleteRates() throws {
        _ = NSApplication.shared
        let projection = try runProjection(generatedAt: Date().timeIntervalSince1970)
        let monitor = MercuryMonitor(preloaded: projection)
        let renderer = ImageRenderer(content: MercuryLiveMachinesView(monitor: monitor).frame(width: 800, height: 300))
        renderer.scale = 2
        let request = VNRecognizeTextRequest()
        request.recognitionLevel = .accurate
        try VNImageRequestHandler(cgImage: try XCTUnwrap(renderer.cgImage)).perform([request])
        let text = (request.results ?? []).compactMap { $0.topCandidates(1).first?.string }.joined(separator: " ").lowercased()
        XCTAssertTrue(text.contains("publisher sample"), "Run status must be visible in a partial snapshot: \(text)")
    }

    func testUnknownTransportAndHistoricalCableLabels() {
        XCTAssertEqual(mercuryTransportSentence([]), "No active transport indicator reported.")
        XCTAssertEqual(mercuryCableStateLabel("up", current: true), "up")
        XCTAssertEqual(mercuryCableStateLabel("up", current: false), "Last reported: up")
    }
    private func summaryProjection(state: String = "ok", number: String = "12", cables: Int = 1, reportedLinks: String = "") throws -> MercuryMonitorProjection {
        let json = """
        {"state":"\(state)","message":"fixture",
         "snapshot":{"generated_at":100,"source":{"host":"a","build":"fixture"},
           "nodes":[{"id":"a","name":"A","state":"live","observed_at":100,"age_s":0,"freshness_s":3,"gpu":{},"cpu":{}},
                    {"id":"b","name":"B","state":"live","observed_at":100,"age_s":0,"freshness_s":3,"gpu":{},"cpu":{}}],
           "links":[{"id":"c","state":"up","directions":[{"from":"a","to":"b","wire_gbs":0.012,"observed_at":100},{"from":"b","to":"a","wire_gbs":0.012,"observed_at":100}]}]},
         "scene":{"cables":[{"id":"c","state":"up","iface":"en1","directions":[{"from":"a","to":"b","rate":"12 MB/s"},{"from":"b","to":"a","rate":"12 MB/s"}]}]},
         "headline":{"wire":{"number":"\(number)","unit":"MB/s"},"compressed":{"number":"—","unit":""},"gain":{"number":"—","unit":""},"context":"fixture","cables":\(cables)\(reportedLinks)}}
        """
        return try JSONDecoder().decode(MercuryMonitorProjection.self, from: Data(json.utf8))
    }

    func testReportedLinkCountIsSeparateFromRateAndExpires() throws {
        XCTAssertEqual(mercuryReportedLinksLabel(1), "1 link reported in snapshot")
        XCTAssertEqual(mercuryReportedLinksLabel(4), "4 links reported in snapshot")
        XCTAssertEqual(mercuryReportedLinksLabel(nil), "Link count not available yet")
        let quiet = try summaryProjection(number: "—", cables: 0, reportedLinks: ",\"reported_links\":1")
        XCTAssertEqual(quiet.reportedLinkCount(readSucceeded: true, readCompletedAt: 100, elapsed: 0), 1)
        XCTAssertNil(quiet.reportedLinkCount(readSucceeded: false, readCompletedAt: 100, elapsed: 0))
        XCTAssertNil(quiet.reportedLinkCount(readSucceeded: true, readCompletedAt: 100, elapsed: 60))
        XCTAssertNil(try summaryProjection().reportedLinkCount(readSucceeded: true, readCompletedAt: 100, elapsed: 0))
        XCTAssertNil(try summaryProjection(reportedLinks: ",\"reported_links\":0").reportedLinkCount(readSucceeded: true, readCompletedAt: 100, elapsed: 0))
        for linksField in ["", ",\"links\":null"] {
            let data = Data("""
            {"state":"ok","message":"fixture","snapshot":{"generated_at":100,"nodes":[]\(linksField)},
             "headline":{"wire":{"number":"—","unit":""},"compressed":{"number":"—","unit":""},
             "gain":{"number":"—","unit":""},"context":"fixture","reported_links":0}}
            """.utf8)
            let missing = try JSONDecoder().decode(MercuryMonitorProjection.self, from: data)
            XCTAssertNil(missing.reportedLinkCount(readSucceeded: true, readCompletedAt: 100, elapsed: 0))
        }
    }

    @MainActor func testEmptyNodeViewShowsFreshReportedLinksButWithholdsStaleCount() async throws {
        _ = NSApplication.shared
        func renderedText(age: Double, failedRead: Bool = false) async throws -> String {
            let links: [[String: Any]] = (0..<4).map { ["id": "link-\($0)", "state": "up", "directions": []] }
            let raw: [String: Any] = [
                "state": "partial", "message": "fixture",
                "snapshot": ["generated_at": Date().timeIntervalSince1970 - age, "nodes": [], "links": links],
                "headline": ["wire": ["number": "—", "unit": ""], "compressed": ["number": "—", "unit": ""],
                             "gain": ["number": "—", "unit": ""], "context": "fixture", "reported_links": 4]
            ]
            let projection = try JSONDecoder().decode(MercuryMonitorProjection.self, from: JSONSerialization.data(withJSONObject: raw))
            let monitor = MercuryMonitor(preloaded: projection)
            if failedRead {
                await monitor.refresh { .init(data: Data(), exitStatus: 1, timedOut: false, launchError: nil) }
            }
            let renderer = ImageRenderer(content: MercuryLiveMachinesView(monitor: monitor)
                .environment(\.colorScheme, .dark).frame(width: 900, height: 320))
            renderer.scale = 3
            let request = VNRecognizeTextRequest()
            request.recognitionLevel = .accurate
            try VNImageRequestHandler(cgImage: try XCTUnwrap(renderer.cgImage)).perform([request])
            return (request.results ?? []).compactMap { $0.topCandidates(1).first?.string }.joined(separator: " ").lowercased()
        }
        let fresh = try await renderedText(age: 0)
        XCTAssertTrue(fresh.contains("4 links reported in snapshot"), fresh)
        let stale = try await renderedText(age: 120)
        XCTAssertTrue(stale.contains("link count not available yet"), stale)
        XCTAssertFalse(stale.contains("4 links reported in snapshot"), stale)
        let failed = try await renderedText(age: 0, failedRead: true)
        XCTAssertTrue(failed.contains("link count not available yet"), failed)
        XCTAssertFalse(failed.contains("4 links reported in snapshot"), failed)
    }

    func testSummaryRequiresCompleteFreshActivity() throws {
        let good = try summaryProjection()
        XCTAssertTrue(mercuryHealthSummary(good, readFailed: false, readCompletedAt: 100, elapsed: 2.9).healthy)
        for elapsed in [3.1, 11.0] {
            let summary = mercuryHealthSummary(good, readFailed: false, readCompletedAt: 100, elapsed: mercuryDisplayElapsed(elapsed))
            XCTAssertFalse(summary.healthy)
            XCTAssertEqual(summary.title, "Waiting for a fresh reading")
        }
        XCTAssertFalse(mercuryHealthSummary(good, readFailed: false, readCompletedAt: nil, elapsed: 0).healthy)
        XCTAssertFalse(mercuryHealthSummary(good, readFailed: false, readCompletedAt: 97, elapsed: 0).healthy)
        XCTAssertFalse(mercuryHealthSummary(good, readFailed: true, readCompletedAt: 100, elapsed: 0).healthy)
        for projection in [try summaryProjection(state: "partial"), try summaryProjection(number: "—"),
                           try summaryProjection(number: "0"), try summaryProjection(cables: 0)] {
            let summary = mercuryHealthSummary(projection, readFailed: false, readCompletedAt: 100, elapsed: 0)
            XCTAssertFalse(summary.healthy)
            XCTAssertEqual(summary.title, "Activity unavailable")
        }
        let offline = mercuryHealthSummary(try summaryProjection(state: "offline"), readFailed: false, readCompletedAt: 100, elapsed: 0)
        XCTAssertFalse(offline.healthy)
        XCTAssertTrue(offline.detail.contains("configured monitor"))
    }

    private func projection(_ state: String) throws -> MercuryMonitorProjection {
        try JSONDecoder().decode(MercuryMonitorProjection.self, from: JSONSerialization.data(withJSONObject: [
            "state": state, "message": "fixture", "snapshot": ["generated_at": 100, "nodes": [], "links": []]
        ]))
    }

    func testReadStatesAreNotAllRenamedStale() throws {
        for state in ["offline", "invalid", "permission_required", "unconfigured", "empty", "stale"] {
            XCTAssertEqual(try projection(state).displayState(readSucceeded: true, readCompletedAt: 100, elapsed: 0), state.uppercased())
        }
        XCTAssertEqual(try projection("partial").displayState(readSucceeded: true, readCompletedAt: 100, elapsed: 0), "PARTIAL")
        XCTAssertEqual(try projection("partial").displayState(readSucceeded: true, readCompletedAt: 100, elapsed: 7), "STALE")
        XCTAssertEqual(try projection("ok").displayState(readSucceeded: false, readCompletedAt: 100, elapsed: 0), "READ FAILED")
    }

    // Request-start plus enclosing duration is a completion bound, not a new
    // producer timestamp or a claim that the request measured the hardware.
    func testCompletionBoundIncludesRequestLatencyAndDoesNotTrustBehindDisplayClock() throws {
        let start = "1970-01-01T00:01:40Z"
        XCTAssertEqual(try XCTUnwrap(mercuryReadCompletionBound(readAt: start, wallCompletion: 98, requestElapsed: 2)), 102.001, accuracy: 0.00001)
        XCTAssertEqual(mercuryReadCompletionBound(readAt: start, wallCompletion: 105, requestElapsed: 2), 105)
        XCTAssertNil(mercuryReadCompletionBound(readAt: nil, wallCompletion: 100, requestElapsed: 0))
        XCTAssertNil(mercuryReadCompletionBound(readAt: "invalid", wallCompletion: 100, requestElapsed: 0))
        XCTAssertNil(mercuryReadCompletionBound(readAt: start, wallCompletion: 100, requestElapsed: -1))
    }

    // Main exports this file with TestExportMixedFreshnessParityFixture, then
    // supplies the exact bytes to Swift. No hand-authored projected substitute.
    func testActualGoMixedFreshnessWireKeepsEligibleDirectionsAndUnknownAggregates() throws {
        guard let path = ProcessInfo.processInfo.environment["PANTHEON_TEST_MERCURY_MIXED_JSON"] else {
            throw XCTSkip("Supply the actual Go mixed-freshness export for cross-language wire qualification")
        }
        XCTAssertTrue(path.hasPrefix("/"))
        let data = try Data(contentsOf: URL(fileURLWithPath: path))
        XCTAssertLessThanOrEqual(data.count, 1024 * 1024)
        let p = try JSONDecoder().decode(MercuryMonitorProjection.self, from: data)
        let snapshot = try XCTUnwrap(p.snapshot), completedAt = try XCTUnwrap(snapshot.generated_at)
        XCTAssertGreaterThan(snapshot.links.count, 0)
        XCTAssertEqual(p.reportedLinkCount(readSucceeded: true, readCompletedAt: completedAt, elapsed: 0), snapshot.links.count)
        XCTAssertNil(p.reportedLinkCount(readSucceeded: true, readCompletedAt: completedAt, elapsed: 60))
        XCTAssertEqual(p.state, "partial")
        XCTAssertEqual(p.displayState(readSucceeded: true, readCompletedAt: completedAt, elapsed: 0), "PARTIAL")
        XCTAssertEqual(p.runStatus(readSucceeded: true, readCompletedAt: completedAt, elapsed: 0),
                       "Reported run status (state freshness unverified): Publisher-reported activity · M5 → M5-Studio · sample freshness unverified")
        XCTAssertNil(p.runStatus(readSucceeded: true, readCompletedAt: completedAt, elapsed: 7))
        XCTAssertNil(p.runStatus(readSucceeded: false, readCompletedAt: completedAt, elapsed: 0))
        let freshNodes = snapshot.nodes.filter { $0.state == "live" }
        XCTAssertFalse(freshNodes.isEmpty)
        for node in freshNodes {
            XCTAssertTrue(p.isCurrent(node, readCompletedAt: completedAt, elapsed: 0))
            XCTAssertEqual(p.cpuBusy(for: node, readSucceeded: true, readCompletedAt: completedAt, elapsed: 0), node.cpu.busy_pct)
            XCTAssertEqual(p.gpuWork(for: node, readSucceeded: true, readCompletedAt: completedAt, elapsed: 0), node.gpu.work_pct)
        }
        let cable = try XCTUnwrap(p.scene?.cables.first { c in
            c.directions.contains { $0.rate == "— MB/s" } && c.directions.contains { $0.rate != "— MB/s" }
        })
        let withheld = try XCTUnwrap(cable.directions.first { $0.rate == "— MB/s" })
        let eligible = try XCTUnwrap(cable.directions.first { $0.rate != "— MB/s" })
        XCTAssertEqual(p.currentRate(for: withheld, cable: cable, readSucceeded: true, readCompletedAt: completedAt, elapsed: 0), "Unknown")
        XCTAssertEqual(p.currentRate(for: eligible, cable: cable, readSucceeded: true, readCompletedAt: completedAt, elapsed: 0), eligible.rate)
        XCTAssertEqual(p.currentRate(for: eligible, cable: cable, readSucceeded: true, readCompletedAt: completedAt, elapsed: 7), "Unknown")
        XCTAssertEqual(p.currentRate(for: eligible, cable: cable, readSucceeded: false, readCompletedAt: completedAt, elapsed: 0), "Unknown")
        let raw = try XCTUnwrap(JSONSerialization.jsonObject(with: data) as? [String: Any])
        XCTAssertTrue(raw["total_gbs"] is NSNull)
        XCTAssertTrue(raw["incoming_gbs"] is NSNull)
        let headline = try XCTUnwrap(raw["headline"] as? [String: Any])
        XCTAssertEqual((headline["wire"] as? [String: Any])?["number"] as? String, "—")
        XCTAssertEqual((headline["compressed"] as? [String: Any])?["number"] as? String, "—")
        XCTAssertEqual((headline["gain"] as? [String: Any])?["number"] as? String, "—")
        let scene = try XCTUnwrap(raw["scene"] as? [String: Any])
        let cables = try XCTUnwrap(scene["cables"] as? [[String: Any]])
        let mixed = try XCTUnwrap(cables.first { $0["id"] as? String == cable.id })
        XCTAssertEqual((mixed["rate"] as? [String: Any])?["number"] as? String, "—")
    }

    @MainActor func testSupersededReadCannotReplaceNewerFailure() async throws {
        let monitor = MercuryMonitor()
        let good = SirsiEngine.JSONCommandRead(data: Data(#"{"state":"ok","message":"older"}"#.utf8), exitStatus: 0, timedOut: false, launchError: nil)
        let failed = SirsiEngine.JSONCommandRead(data: Data(), exitStatus: 1, timedOut: false, launchError: "new failure")
        await monitor.refresh {
            await monitor.refresh { failed }
            return good
        }
        XCTAssertNil(monitor.projection)
        XCTAssertNotNil(monitor.error)
        XCTAssertFalse(monitor.reading)
    }

    @MainActor func testOwnedCancellationNeverPublishesReadAndRefreshHasOneTaskIdentity() async {
        let monitor = MercuryMonitor()
        let task = Task { @MainActor in
            await monitor.refresh {
                withUnsafeCurrentTask { $0?.cancel() }
                return SirsiEngine.JSONCommandRead(data: Data(#"{"state":"ok","message":"cancelled"}"#.utf8), exitStatus: 0, timedOut: false, launchError: nil)
            }
        }
        await task.value
        XCTAssertNil(monitor.projection)
        XCTAssertFalse(monitor.reading)
        let token = UUID()
        XCTAssertNotEqual(MercuryRefreshIdentity(visible: true, request: token), MercuryRefreshIdentity(visible: false, request: token))
        XCTAssertNotEqual(MercuryRefreshIdentity(visible: true, request: token), MercuryRefreshIdentity(visible: true, request: UUID()))
        let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
        let source = try? String(contentsOf: root.appendingPathComponent("Sources/SirsiMenubar/MercuryWorkspaceView.swift"), encoding: .utf8)
        XCTAssertTrue(source?.contains("Button { refreshRequest = UUID() }") == true)
        XCTAssertTrue(source?.contains(".task(id: MercuryRefreshIdentity(visible: engine.workspaceVisible, request: refreshRequest))") == true)
        XCTAssertTrue(source?.contains("await refreshState.run(read:") == true)
        XCTAssertTrue(source?.contains("private var loading: Bool { refreshState.loading }") == true)
        XCTAssertFalse(source?.contains("Button { Task { await refresh() }") == true)
    }
}
