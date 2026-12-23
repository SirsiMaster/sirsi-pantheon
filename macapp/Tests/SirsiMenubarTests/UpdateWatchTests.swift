import AppKit
import SwiftUI
import XCTest
@testable import SirsiMenubar

final class UpdateWatchTests: XCTestCase {
    private var directory: URL!
    private var path: String { directory.appendingPathComponent("app").path }

    override func setUpWithError() throws {
        directory = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true)
        try install("old")
    }

    override func tearDownWithError() throws { try FileManager.default.removeItem(at: directory) }

    private func install(_ body: String) throws {
        try Data(body.utf8).write(to: URL(fileURLWithPath: path), options: .atomic)
        try FileManager.default.setAttributes([.posixPermissions: 0o755], ofItemAtPath: path)
    }

    private func now() -> ExecutableIdentity? { ExecutableIdentity(path: path) }

    func testReplacedAndIdleRestartsOnce() throws {
        var watch = UpdateWatch(launched: now())
        try install("new version")
        XCTAssertFalse(watch.shouldRestart(now: now(), idle: true), "one sighting may be a half-finished install")
        XCTAssertTrue(watch.shouldRestart(now: now(), idle: true))
        XCTAssertFalse(watch.shouldRestart(now: now(), idle: true))
    }

    func testReplacedAndBusyWaitsUntilFree() throws {
        var watch = UpdateWatch(launched: now())
        try install("new version")
        for _ in 0..<3 { XCTAssertFalse(watch.shouldRestart(now: now(), idle: false)) }
        XCTAssertTrue(watch.shouldRestart(now: now(), idle: true))
    }

    func testUnchangedMissingAndChangingNeverRestart() throws {
        var watch = UpdateWatch(launched: now())
        for _ in 0..<3 { XCTAssertFalse(watch.shouldRestart(now: now(), idle: true)) }
        for body in ["a", "bb", "ccc"] {
            try install(body)
            XCTAssertFalse(watch.shouldRestart(now: now(), idle: true))
        }
        try FileManager.default.removeItem(atPath: path)
        for _ in 0..<3 { XCTAssertFalse(watch.shouldRestart(now: now(), idle: true)) }
    }

    @MainActor func testTypedTextAndRunningCommandCountAsBusy() throws {
        let view = NSView()
        let field = NSTextField(string: "")
        view.addSubview(field)
        XCTAssertFalse(holdsTypedText(view))
        field.stringValue = "half an answer"
        XCTAssertTrue(holdsTypedText(view))

        let child = Process()
        child.executableURL = URL(fileURLWithPath: "/bin/sleep")
        child.arguments = ["5"]
        try child.run()
        defer { child.terminate(); child.waitUntilExit() }
        XCTAssertTrue(hasChildProcess())
    }

    // The check relies on SwiftUI using native text views underneath.
    @MainActor func testSwiftUITextInputsAreSeen() {
        for view in [AnyView(TextField("t", text: .constant("typed"))), AnyView(TextEditor(text: .constant("typed")))] {
            let window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 300, height: 200),
                                  styleMask: [.titled], backing: .buffered, defer: false)
            window.isReleasedWhenClosed = false
            let host = NSHostingView(rootView: view.frame(width: 300, height: 200))
            window.contentView = host
            host.layoutSubtreeIfNeeded()
            RunLoop.main.run(until: Date().addingTimeInterval(0.1))
            XCTAssertTrue(holdsTypedText(host))
            window.close()
        }
    }
}
