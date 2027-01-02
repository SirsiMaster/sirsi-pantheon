import AppKit
import SwiftUI
import XCTest
@testable import SirsiMenubar

@MainActor
final class MaatKnowledgeToggleViewTests: XCTestCase {
    func testFailedWithheldTogglePreservesUnsubmittedDraft() async throws {
        _ = NSApplication.shared
        let engine = SirsiEngine()
        engine.workspaceVisible = false
        let projection = MaatKnowledgeProjection(items: [], total: 0, withheld: 0)
        var called = false
        let draft = "synthetic unsubmitted draft"
        let view = MaatKnowledgeView(engine: engine, preloaded: projection, showsBackBar: false,
                                     initialQuery: draft, loader: { filter, _ in
            XCTAssertEqual(filter, .withheld)
            called = true
            return nil
        })
            .environmentObject(Nav())
            .environment(\.snapshotMode, false)
            .frame(width: 1100, height: 1000)
        let host = NSHostingView(rootView: view)
        let window = NSPanel(contentRect: NSRect(x: -10000, y: -10000, width: 1100, height: 1000),
                             styleMask: [.borderless, .nonactivatingPanel], backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        window.contentView = host
        defer { window.close() }
        window.orderFront(nil) // Nonactivating and outside every screen.
        host.layoutSubtreeIfNeeded()

        func elements() -> [any NSAccessibilityProtocol] {
            var result: [any NSAccessibilityProtocol] = []
            var pending: [Any] = [window]
            var visited: Set<ObjectIdentifier> = []
            while let object = pending.popLast() as? NSObject {
                guard visited.insert(ObjectIdentifier(object)).inserted,
                      visited.count < 10000, let element = object as? any NSAccessibilityProtocol else { continue }
                result.append(element)
                pending.append(contentsOf: element.accessibilityChildren() ?? [])
            }
            return result
        }

        func element(_ label: String) -> (any NSAccessibilityProtocol)? {
            elements().first { $0.accessibilityLabel() == label || $0.accessibilityTitle() == label }
        }

        for _ in 0..<100 {
            if element("Show withheld items and reasons") != nil { break }
            try await Task.sleep(nanoseconds: 10_000_000)
            host.layoutSubtreeIfNeeded()
        }
        let button = try XCTUnwrap(element("Show withheld items and reasons"))
        let field = try XCTUnwrap(element("Filter Ma'at knowledge"))
        XCTAssertEqual(field.accessibilityValue() as? String, draft)
        XCTAssertTrue(button.accessibilityPerformPress())
        for _ in 0..<100 where !called {
            try await Task.sleep(nanoseconds: 10_000_000)
        }
        XCTAssertTrue(called, "The native toggle must call the synthetic loader")
        func hasReadFailure() -> Bool {
            elements().contains { element in
                [element.accessibilityLabel(), element.accessibilityTitle(), element.accessibilityValue() as? String]
                    .compactMap { $0 }.contains { $0.contains("could not read Ma'at's local knowledge projection") }
            }
        }
        for _ in 0..<100 {
            try await Task.sleep(nanoseconds: 10_000_000)
            host.layoutSubtreeIfNeeded()
            if hasReadFailure() { break }
        }
        XCTAssertTrue(hasReadFailure(), "The synthetic failed read must complete before checking the draft")
        XCTAssertNotNil(element("Show withheld items and reasons"))
        XCTAssertEqual(element("Filter Ma'at knowledge")?.accessibilityValue() as? String, draft)
    }
}
