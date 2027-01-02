import AppKit
import SwiftUI
import Vision
import XCTest
@testable import SirsiMenubar

@MainActor
final class ApolloTelemetryRenderingTests: XCTestCase {
    func testStaleAndDifferentSessionsDoNotRenderCurrentEstateUse() throws {
        _ = NSApplication.shared
        let plan = ApolloPlan(machineID: "this-mac", engineID: "fixture-engine", residentModel: nil,
                              cpuCores: 1, memoryBytes: 1_073_741_824, swapBytes: 0,
                              chipEstates: ["cpu"], unavailableEstates: nil)
        let engine = SirsiEngine()
        engine.workspaceVisible = false

        func text(emittedAt: Date, engineID: String) throws -> String {
            let payload: [String: Any] = ["state": "active", "telemetry": [
                "emitted_at": ISO8601DateFormatter().string(from: emittedAt),
                "engine_id": engineID, "chip_estates": [["id": "gpu"]]
            ]]
            let read = try JSONDecoder().decode(ApolloTelemetryRead.self,
                                                from: JSONSerialization.data(withJSONObject: payload))
            let view = ApolloTelemetryView(engine: engine, plan: plan, preloadedSession: read)
                .environmentObject(Nav())
                .environment(\.snapshotMode, true)
                .preferredColorScheme(.dark)
                .frame(width: 1100, height: 1400)
            let renderer = ImageRenderer(content: view)
            renderer.scale = 2
            let image = try XCTUnwrap(renderer.cgImage)
            let request = VNRecognizeTextRequest()
            request.recognitionLevel = .accurate
            try VNImageRequestHandler(cgImage: image).perform([request])
            return (request.results ?? []).compactMap { $0.topCandidates(1).first?.string }
                .joined(separator: " ").lowercased()
        }

        let now = Date()
        let stale = try text(emittedAt: now.addingTimeInterval(-60), engineID: "fixture-engine")
        XCTAssertTrue(stale.contains("status is out of date"), "stale status not visible: \(stale)")
        XCTAssertFalse(stale.contains("used by apollo, not in your plan"), "stale usage claim: \(stale)")
        let other = try text(emittedAt: Date(), engineID: "other-engine")
        XCTAssertFalse(other.contains("used by apollo, not in your plan"), "different-session usage claim: \(other)")
        let fresh = try text(emittedAt: Date(), engineID: "fixture-engine")
        XCTAssertTrue(fresh.contains("used by apollo, not in your plan"), "fresh usage missing: \(fresh)")
    }
}
