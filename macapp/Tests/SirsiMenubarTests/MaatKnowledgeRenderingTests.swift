import AppKit
import SwiftUI
import Vision
import XCTest
@testable import SirsiMenubar

@MainActor
final class MaatKnowledgeRenderingTests: XCTestCase {
    func testFilteredEmptyAndWithheldDoNotClaimAnEmptyLibrary() throws {
        _ = NSApplication.shared
        let engine = SirsiEngine()
        engine.workspaceVisible = false

        func text(filter: MaatKnowledgeFilter, total: Int, withheld: Int) throws -> String {
            let projection = MaatKnowledgeProjection(items: [], total: total, withheld: withheld)
            let view = MaatKnowledgeView(engine: engine, preloaded: projection, showsBackBar: false, initialFilter: filter)
                .environmentObject(Nav())
                .environment(\.snapshotMode, true)
                .preferredColorScheme(.dark)
                .frame(width: 1100, height: 1400)
            let renderer = ImageRenderer(content: view)
            renderer.scale = 2
            let request = VNRecognizeTextRequest()
            request.recognitionLevel = .accurate
            try VNImageRequestHandler(cgImage: try XCTUnwrap(renderer.cgImage)).perform([request])
            return (request.results ?? []).compactMap { $0.topCandidates(1).first?.string }
                .joined(separator: " ").lowercased()
        }

        let filtered = try text(filter: .search("synthetic-nonexistent"), total: 0, withheld: 2)
        XCTAssertTrue(filtered.contains("0 matching items"), filtered)
        XCTAssertTrue(filtered.contains("no matching knowledge"), filtered)
        XCTAssertTrue(filtered.contains("withheld from searchable knowledge"), filtered)
        XCTAssertFalse(filtered.contains("no local knowledge has been ingested"), filtered)
        let all = try text(filter: .all, total: 1969, withheld: 0)
        XCTAssertTrue(all.contains("1969 searchable retained items"), all)
        let withheld = try text(filter: .withheld, total: 0, withheld: 0)
        XCTAssertTrue(withheld.contains("0 withheld items"), withheld)
        XCTAssertTrue(withheld.contains("no withheld items"), withheld)
        XCTAssertFalse(withheld.contains("no local knowledge has been ingested"), withheld)
    }
}
