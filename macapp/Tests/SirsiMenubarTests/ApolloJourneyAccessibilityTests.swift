import AppKit
import SwiftUI
import WebKit
import XCTest
@testable import SirsiMenubar

@MainActor
final class ApolloJourneyAccessibilityTests: XCTestCase {
    func testLibraryApolloOpensChatAndKeepsPlannerEntry() throws {
        guard ProcessInfo.processInfo.environment["PANTHEON_TEST_APOLLO_AX"] == "1" else {
            throw XCTSkip("Set PANTHEON_TEST_APOLLO_AX=1 to run the native window fixture")
        }
        _ = NSApplication.shared
        guard let screen = NSScreen.main else { throw XCTSkip("A display is needed for native accessibility") }
        let engine = SirsiEngine()
        engine.workspaceVisible = false
        let nav = Nav()
        var opened = 0
        let host = NSHostingView(rootView: VStack {
            Button("Fixture accessibility control") {}
            PantheonLibraryView(engine: engine)
                .environmentObject(nav)
                .environment(\.openApollo, { opened += 1 })
        })
        let panel = NSPanel(contentRect: NSRect(x: screen.visibleFrame.minX, y: screen.visibleFrame.minY,
                                                width: 600, height: 700),
                            styleMask: [.titled, .nonactivatingPanel], backing: .buffered, defer: false)
        panel.isReleasedWhenClosed = false
        panel.becomesKeyOnlyIfNeeded = true
        panel.contentView = host
        panel.orderFront(nil)
        defer { panel.close() }
        guard panel.isVisible, !panel.isKeyWindow else { throw XCTSkip("Nonactivating fixture unavailable") }

        var chat: (any NSAccessibilityProtocol)?
        var plannerFound = false
        var oracleFound = false
        for _ in 0..<600 {
            panel.contentView?.layoutSubtreeIfNeeded()
            RunLoop.main.run(until: Date().addingTimeInterval(0.03))
            var pending: [Any] = [panel]
            var seen = Set<ObjectIdentifier>()
            while let next = pending.popLast() {
                guard let object = next as? NSObject, seen.insert(ObjectIdentifier(object)).inserted,
                      let element = object as? any NSAccessibilityProtocol else { continue }
                let label = element.accessibilityTitle() ?? element.accessibilityLabel()
                if element.accessibilityRole() == .button, label == "Apollo" { chat = element }
                if element.accessibilityRole() == .button, label == "Apollo run planner" { plannerFound = true }
                if element.accessibilityRole() == .button, label == "Fixture accessibility control" { oracleFound = true }
                pending.append(contentsOf: element.accessibilityChildren() ?? [])
            }
            if chat != nil && plannerFound && oracleFound { break }
        }
        guard oracleFound else { throw XCTSkip("Native SwiftUI accessibility fixture unavailable") }
        let button = try XCTUnwrap(chat, "Apollo chat entry must be available")
        XCTAssertTrue(plannerFound, "the run planner must remain separately available")
        XCTAssertTrue(button.accessibilityPerformPress())
        XCTAssertEqual(opened, 1)
        XCTAssertTrue(nav.atRoot, "opening Apollo must use the workspace's shared controller")
    }

    func testVisibleBackReturnsToPriorFrame() throws {
        guard ProcessInfo.processInfo.environment["PANTHEON_TEST_APOLLO_AX"] == "1" else {
            throw XCTSkip("Set PANTHEON_TEST_APOLLO_AX=1 to run the native window fixture")
        }
        _ = NSApplication.shared
        guard let screen = NSScreen.main else { throw XCTSkip("A display is needed for native accessibility") }
        let engine = SirsiEngine()
        engine.workspaceVisible = false // The fixture must not contact Apollo.
        let controller = ApolloWebController(makeDataStore: { .nonPersistent() })
        let nav = Nav()
        nav.push(Text("Planner fixture"))
        let prior = nav.stack.last?.id
        nav.push(Text("Journey fixture"))
        let view = VStack {
            Button("Fixture accessibility control") {}
            ApolloJourneyView(controller: controller, engine: engine).environmentObject(nav)
        }
        let host = NSHostingView(rootView: view)
        let panel = NSPanel(contentRect: NSRect(x: screen.visibleFrame.minX, y: screen.visibleFrame.minY,
                                                width: 600, height: 400),
                            styleMask: [.titled, .nonactivatingPanel], backing: .buffered, defer: false)
        panel.isReleasedWhenClosed = false
        panel.becomesKeyOnlyIfNeeded = true
        panel.contentView = host
        panel.orderFront(nil)
        defer { panel.close() }
        guard panel.isVisible, !panel.isKeyWindow else { throw XCTSkip("Nonactivating fixture unavailable") }

        var button: (any NSAccessibilityProtocol)?
        var oracleFound = false
        var observed: [String] = []
        for _ in 0..<600 {
            panel.contentView?.layoutSubtreeIfNeeded()
            RunLoop.main.run(until: Date().addingTimeInterval(0.03))
            var pending: [Any] = [panel]
            var seen = Set<ObjectIdentifier>()
            while let next = pending.popLast() {
                guard let object = next as? NSObject, seen.insert(ObjectIdentifier(object)).inserted,
                      let element = object as? any NSAccessibilityProtocol else { continue }
                let label = element.accessibilityTitle() ?? element.accessibilityLabel()
                if let label { observed.append(label) }
                if element.accessibilityRole() == .button, label == "Back" { button = element }
                if element.accessibilityRole() == .button, label == "Fixture accessibility control" { oracleFound = true }
                pending.append(contentsOf: element.accessibilityChildren() ?? [])
            }
            if button != nil && oracleFound { break }
        }
        guard oracleFound else { throw XCTSkip("Native SwiftUI accessibility fixture unavailable") }
        let back = try XCTUnwrap(button, "Apollo journey must expose a visible Back button; labels: \(observed.prefix(40))")
        XCTAssertTrue(back.accessibilityPerformPress())
        XCTAssertEqual(nav.stack.last?.id, prior)
    }
}
