import AppKit
import Darwin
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

    private func started() -> UpdateWatch { UpdateWatch(launched: now(), uptime: -UpdateWatch.settle) }

    func testReplacedAndIdleRestartsAndTheRelaunchDoesNot() throws {
        var watch = started()
        try install("new version")
        XCTAssertFalse(watch.shouldRestart(now: now(), idle: true), "one sighting may be a half-finished install")
        XCTAssertTrue(watch.shouldRestart(now: now(), idle: true))
        var relaunched = started()
        for _ in 0..<3 { XCTAssertFalse(relaunched.shouldRestart(now: now(), idle: true)) }
    }

    func testNoRestartInTheFirstTenMinutes() throws {
        var watch = UpdateWatch(launched: now(), uptime: 0)
        try install("new version")
        for _ in 0..<3 { XCTAssertFalse(watch.shouldRestart(now: now(), idle: true, uptime: 599)) }
        XCTAssertTrue(watch.shouldRestart(now: now(), idle: true, uptime: 600))
    }

    @MainActor func testExitsOnlyUnderLaunchdWithTheFlagWrittenAndStillIdle() {
        let flag = directory.appendingPathComponent("quiet")
        var exits: [Int32] = []
        func perform(_ label: String?, _ url: URL, idle: Bool = true) {
            SelfRestart.perform(label: label, flag: url, idle: { idle }, exit: { exits.append($0) })
        }
        perform(nil, flag)
        perform("application.ai.sirsi.pantheon.1.2", flag)
        perform("ai.sirsi.pantheon", directory.appendingPathComponent("missing/quiet"))
        perform("ai.sirsi.pantheon", flag, idle: false)
        XCTAssertEqual(exits, [])
        XCTAssertFalse(FileManager.default.fileExists(atPath: flag.path))
        perform("ai.sirsi.pantheon-menubar", flag)
        XCTAssertEqual(exits, [75])
        XCTAssertTrue(FileManager.default.fileExists(atPath: flag.path))
    }

    func testQuarantineMarkerMeansExitZero() throws {
        XCTAssertNil(quarantineExitStatus(home: directory.path))
        let state = directory.appendingPathComponent(".sirsi")
        try FileManager.default.createDirectory(at: state, withIntermediateDirectories: true)
        try Data().write(to: state.appendingPathComponent("menubar-quarantine"))
        XCTAssertEqual(quarantineExitStatus(home: directory.path), 0)
    }

    func testQuietStartFlagIsConsumedAndExpires() throws {
        let flag = directory.appendingPathComponent("quiet")
        XCTAssertFalse(SelfRestart.startsQuietly(flag: flag))
        try Data().write(to: flag)
        XCTAssertTrue(SelfRestart.startsQuietly(flag: flag))
        XCTAssertFalse(SelfRestart.startsQuietly(flag: flag), "used once")
        try Data().write(to: flag)
        XCTAssertFalse(SelfRestart.startsQuietly(flag: flag, now: Date().addingTimeInterval(601)))
        XCTAssertFalse(FileManager.default.fileExists(atPath: flag.path))
    }

    func testReplacedAndBusyWaitsUntilFree() throws {
        var watch = started()
        try install("new version")
        for _ in 0..<3 { XCTAssertFalse(watch.shouldRestart(now: now(), idle: false)) }
        XCTAssertTrue(watch.shouldRestart(now: now(), idle: true))
    }

    func testUnchangedMissingAndChangingNeverRestart() throws {
        var watch = started()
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

    func testChildInspectionTreatsErrorsAsBusy() {
        errno = EIO
        XCTAssertFalse(hasChildProcess { _, _, _ in
            XCTAssertEqual(errno, 0, "stale errno was not cleared")
            return 0
        })
        XCTAssertTrue(hasChildProcess { _, _, _ in errno = EFAULT; return 0 })
        XCTAssertTrue(hasChildProcess { _, _, _ in errno = EINTR; return -1 })
        XCTAssertTrue(hasChildProcess { _, _, _ in return 1 })
        XCTAssertTrue(hasChildProcess { _, buffer, _ in
            buffer!.assumingMemoryBound(to: pid_t.self).pointee = 123
            return 0
        }, "a populated buffer must stay busy even with a zero count")
        XCTAssertFalse(hasChildProcess { _, _, _ in return 0 }, "a later successful empty check should recover")
    }

    @MainActor func testUnknownChildInspectionBlocksSelfRestart() throws {
        let root = FileManager.default.temporaryDirectory.appendingPathComponent("updater-child-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: root, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: root) }
        let flag = root.appendingPathComponent("quiet")
        var exited = false
        SelfRestart.perform(label: "ai.sirsi.pantheon", flag: flag, idle: {
            !hasChildProcess { _, _, _ in errno = EFAULT; return 0 }
        }, exit: { _ in exited = true })
        XCTAssertFalse(exited)
        XCTAssertFalse(FileManager.default.fileExists(atPath: flag.path))
        SelfRestart.perform(label: "ai.sirsi.pantheon", flag: flag, idle: {
            !hasChildProcess { _, _, _ in return 0 }
        }, exit: { _ in exited = true })
        XCTAssertTrue(exited, "a later clean check should allow the restart")
        XCTAssertTrue(FileManager.default.fileExists(atPath: flag.path))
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
