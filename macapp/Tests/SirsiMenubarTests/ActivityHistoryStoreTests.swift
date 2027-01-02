import Foundation
import XCTest
@testable import SirsiMenubar

final class ActivityHistoryStoreTests: XCTestCase {
    private func fixtureDirectory() throws -> URL {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString, isDirectory: true)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: false)
        return dir
    }

    private func entry(_ title: String) -> ActivityEntry {
        ActivityEntry(title: title, command: "fixture", when: "now", result: "fixture")
    }

    func testAppendReadsExistingHistoryAndPreservesPrivatePermissions() throws {
        let dir = try fixtureDirectory()
        defer { try? FileManager.default.removeItem(at: dir) }
        let url = dir.appendingPathComponent("activity.json")
        let store = ActivityHistoryStore(url: url)
        XCTAssertTrue(try store.read().isEmpty)
        XCTAssertEqual(try store.append(entry("first")).map(\.title), ["first"])
        let initialPermissions = try XCTUnwrap(FileManager.default.attributesOfItem(atPath: url.path)[.posixPermissions] as? NSNumber)
        XCTAssertEqual(initialPermissions.intValue & 0o077, 0, "new activity history must be private")
        try FileManager.default.setAttributes([.posixPermissions: 0o600], ofItemAtPath: url.path)
        XCTAssertEqual(try store.append(entry("second")).map(\.title), ["first", "second"])
        XCTAssertEqual(try store.read().map(\.title), ["first", "second"])
        let permissions = try XCTUnwrap(FileManager.default.attributesOfItem(atPath: url.path)[.posixPermissions] as? NSNumber)
        XCTAssertEqual(permissions.intValue & 0o777, 0o600)
    }

    func testMalformedHistoryIsNotOverwritten() throws {
        let dir = try fixtureDirectory()
        defer { try? FileManager.default.removeItem(at: dir) }
        let url = dir.appendingPathComponent("activity.json")
        let original = Data("{unfinished evidence".utf8)
        try original.write(to: url)
        let store = ActivityHistoryStore(url: url)
        XCTAssertThrowsError(try store.read())
        XCTAssertThrowsError(try store.append(entry("new")))
        XCTAssertEqual(try Data(contentsOf: url), original)
    }

    func testSymlinkAndDirectoryAreNotTreatedAsMissing() throws {
        let dir = try fixtureDirectory()
        defer { try? FileManager.default.removeItem(at: dir) }
        let link = dir.appendingPathComponent("activity.json")
        try FileManager.default.createSymbolicLink(atPath: link.path, withDestinationPath: "missing")
        XCTAssertThrowsError(try ActivityHistoryStore(url: link).append(entry("new")))
        XCTAssertEqual(try FileManager.default.destinationOfSymbolicLink(atPath: link.path), "missing")
        XCTAssertThrowsError(try ActivityHistoryStore(url: dir).append(entry("new")))
    }

    @MainActor func testUnsavedActionRemainsVisibleWhenHistoryIsUnreadableOrLaterRepaired() throws {
        let dir = try fixtureDirectory()
        defer { try? FileManager.default.removeItem(at: dir) }
        let url = dir.appendingPathComponent("activity.json")
        let original = Data("{unfinished evidence".utf8)
        try original.write(to: url)
        let engine = SirsiEngine(activityURL: url)
        engine.loadActivity()
        XCTAssertNotNil(engine.activityWarning)
        engine.recordActivity(title: "unsaved", command: "fixture", result: "fixture")
        XCTAssertEqual(try Data(contentsOf: url), original)
        XCTAssertEqual(engine.activity.map(\.title), ["unsaved"])
        XCTAssertNotNil(engine.activityWarning)
        try Data("[]".utf8).write(to: url)
        engine.loadActivity()
        XCTAssertEqual(engine.activity.map(\.title), ["unsaved"])
        XCTAssertNotNil(engine.activityWarning)
        engine.recordActivity(title: "later", command: "fixture", result: "fixture")
        XCTAssertEqual(engine.activity.map(\.title), ["later", "unsaved"])
        XCTAssertTrue(try ActivityHistoryStore(url: url).read().isEmpty)
        XCTAssertNotNil(engine.activityWarning)
    }
}
