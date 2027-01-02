import AppKit
import SwiftUI
import XCTest
@testable import SirsiMenubar

@MainActor final class MercuryLocalControlsTests: XCTestCase {
    func testRenderingDoesNotOpenAnythingAndActionUsesOnlyFixedLocalPage() throws {
        _ = NSApplication.shared
        var opened: [URL] = []
        let view = MercuryLocalControlsSection { opened.append($0) }
        let renderer = ImageRenderer(content: view.frame(width: 800, height: 240))
        XCTAssertNotNil(renderer.cgImage)
        XCTAssertTrue(opened.isEmpty, "Rendering the workspace must not open the browser")
        view.openPage()
        XCTAssertEqual(opened.map(\.absoluteString), ["http://127.0.0.1:8099/"])
    }
}
