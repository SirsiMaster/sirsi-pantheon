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

        func text(filter: MaatKnowledgeFilter, total: Int, withheld: Int, partial: Bool = false) throws -> String {
            let coverage = partial ? #", "coverage":{"sources":[{"id":1,"source":"synthetic","state":"partial","error_code":"fixture_unavailable"}],"pending_projection_debt":0},"state":"partial""# : ""
            let json = "{\"items\":[],\"total\":\(total),\"withheld\":\(withheld)\(coverage)}"
            let projection = try JSONDecoder().decode(MaatKnowledgeProjection.self, from: Data(json.utf8))
            let view = MaatKnowledgeView(engine: engine, preloaded: projection, showsBackBar: false, initialFilter: filter)
                .environmentObject(Nav())
                .environment(\.snapshotMode, true)
                .environment(\.colorScheme, .dark)
                .frame(width: 1100, height: 1400)
                .background(Color.black)
            let renderer = ImageRenderer(content: view)
            renderer.scale = 2
            let request = VNRecognizeTextRequest()
            request.recognitionLevel = .accurate
            try VNImageRequestHandler(cgImage: try XCTUnwrap(renderer.cgImage)).perform([request])
            return (request.results ?? []).compactMap { $0.topCandidates(1).first?.string }
                .joined(separator: " ").lowercased()
        }

        let filtered = try text(filter: .search("synthetic-nonexistent"), total: 0, withheld: 2)
        XCTAssertTrue(filtered.contains("matching items."), filtered)
        XCTAssertTrue(filtered.contains("no matching knowledge"), filtered)
        XCTAssertTrue(filtered.contains("withheld from searchable knowledge"), filtered)
        XCTAssertFalse(filtered.contains("no local knowledge has been ingested"), filtered)
        let all = try text(filter: .all, total: 1969, withheld: 0)
        XCTAssertTrue(all.contains("1969 searchable retained items"), all)
        XCTAssertTrue(all.contains("no items on this page"), all)
        XCTAssertFalse(all.contains("no searchable knowledge available"), all)
        let withheld = try text(filter: .withheld, total: 0, withheld: 0)
        XCTAssertTrue(withheld.contains("withheld items."), withheld)
        XCTAssertTrue(withheld.contains("no withheld items"), withheld)
        XCTAssertTrue(withheld.contains("search is unavailable while viewing withheld items"), withheld)
        XCTAssertFalse(withheld.contains("no local knowledge has been ingested"), withheld)
        let partial = try text(filter: .all, total: 0, withheld: 1, partial: true)
        XCTAssertTrue(partial.contains("partial"), partial)
        XCTAssertFalse(partial.contains("no local knowledge has been ingested"), partial)
    }
}
