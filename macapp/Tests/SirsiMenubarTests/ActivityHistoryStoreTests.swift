import Foundation
import Darwin
import XCTest
@testable import SirsiMenubar

final class ActivityHistoryStoreTests: XCTestCase {
    private func fixtureDirectory() throws -> URL {
        let resolved = try XCTUnwrap(realpath(FileManager.default.temporaryDirectory.path, nil))
        defer { free(resolved) }
        let dir = URL(fileURLWithPath: String(cString: resolved)).appendingPathComponent(UUID().uuidString, isDirectory: true)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: false)
        return dir
    }

    private func entry(_ title: String) -> ActivityEntry {
        ActivityEntry(title: title, command: "fixture", when: "now", result: "fixture")
    }

    func testEntryIdentitySurvivesRoundTripAndOldRowsDecode() throws {
        let original = entry("new")
        let decoded = try JSONDecoder().decode(ActivityEntry.self, from: JSONEncoder().encode(original))
        XCTAssertEqual(decoded.id, original.id)
        let old = Data(#"{"title":"old","command":"fixture","when":"now","result":"fixture"}"#.utf8)
        XCTAssertEqual(try JSONDecoder().decode(ActivityEntry.self, from: old).title, "old")
        let invalidID = Data(#"{"id":"not-a-uuid","title":"old","command":"fixture","when":"now","result":"fixture"}"#.utf8)
        XCTAssertThrowsError(try JSONDecoder().decode(ActivityEntry.self, from: invalidID))
    }

    func testAppendReadsExistingHistoryAndPreservesPrivatePermissions() throws {
        let dir = try fixtureDirectory()
        defer { try? FileManager.default.removeItem(at: dir) }
        let url = dir.appendingPathComponent("activity.json")
        let store = ActivityPrivateStore(legacyURL: url)
        XCTAssertTrue(try store.load().isEmpty)
        XCTAssertEqual(try store.save(entry("first"), ticket: store.ticket()).map(\.title), ["first"])
        let initialPermissions = try XCTUnwrap(FileManager.default.attributesOfItem(atPath: dir.appendingPathComponent("activity-v2/history.json").path)[.posixPermissions] as? NSNumber)
        XCTAssertEqual(initialPermissions.intValue & 0o077, 0, "new activity history must be private")
        try FileManager.default.setAttributes([.posixPermissions: 0o600], ofItemAtPath: dir.appendingPathComponent("activity-v2/history.json").path)
        XCTAssertEqual(try store.save(entry("second"), ticket: store.ticket()).map(\.title), ["first", "second"])
        XCTAssertEqual(try store.load().map(\.title), ["first", "second"])
        let permissions = try XCTUnwrap(FileManager.default.attributesOfItem(atPath: dir.appendingPathComponent("activity-v2/history.json").path)[.posixPermissions] as? NSNumber)
        XCTAssertEqual(permissions.intValue & 0o777, 0o600)
    }

    func testExistingEntryIdentitySurvivesSubsequentAppend() throws {
        let dir = try fixtureDirectory()
        defer { try? FileManager.default.removeItem(at: dir) }
        let store = ActivityPrivateStore(legacyURL: dir.appendingPathComponent("activity.json"))
        let first = entry("first")
        _ = try store.save(first, ticket: store.ticket())
        _ = try store.save(entry("second"), ticket: store.ticket())
        XCTAssertEqual(try store.load().first?.id, first.id)
    }

    func testMalformedHistoryIsNotOverwritten() throws {
        let dir = try fixtureDirectory()
        defer { try? FileManager.default.removeItem(at: dir) }
        let url = dir.appendingPathComponent("activity.json")
        let original = Data("{unfinished evidence".utf8)
        try original.write(to: url)
        let store = ActivityHistoryStore(url: url)
        XCTAssertThrowsError(try store.read())
        XCTAssertEqual(try Data(contentsOf: url), original)
    }

    func testLegacySizeBoundaryAndOversizedBytesArePreserved() throws {
        let dir = try fixtureDirectory()
        defer { try? FileManager.default.removeItem(at: dir) }
        let url = dir.appendingPathComponent("activity.json")
        var bytes = Data("[]".utf8)
        bytes.append(Data(repeating: 0x20, count: ActivityHistoryStore.maximumBytes - bytes.count))
        try bytes.write(to: url)
        XCTAssertTrue(try ActivityHistoryStore(url: url).read().isEmpty)
        bytes.append(0x20)
        try bytes.write(to: url)
        XCTAssertThrowsError(try ActivityHistoryStore(url: url).read()) { error in
            guard case ActivityHistoryStore.Failure.tooLarge = error else { return XCTFail("expected tooLarge, got \(error)") }
        }
        XCTAssertEqual(try Data(contentsOf: url), bytes)
    }

    func testLegacyGrowthAfterStatIsBoundedAndPreserved() throws {
        let dir = try fixtureDirectory()
        defer { try? FileManager.default.removeItem(at: dir) }
        let url = dir.appendingPathComponent("activity.json")
        try Data("[]".utf8).write(to: url)
        let suffix = Data(repeating: 0x20, count: ActivityHistoryStore.maximumBytes)
        var writeError: Error?
        let store = ActivityHistoryStore(url: url, afterStat: {
            do {
                let handle = try FileHandle(forWritingTo: url)
                defer { try? handle.close() }
                try handle.seekToEnd()
                try handle.write(contentsOf: suffix)
            } catch { writeError = error }
        })
        XCTAssertThrowsError(try store.read()) { error in
            guard case ActivityHistoryStore.Failure.tooLarge = error else { return XCTFail("expected tooLarge, got \(error)") }
        }
        XCTAssertNil(writeError)
        var expected = Data("[]".utf8)
        expected.append(suffix)
        XCTAssertEqual(try Data(contentsOf: url), expected)
    }

    @MainActor func testOversizedLegacyWarnsButCurrentHistoryRemainsUsable() throws {
        let dir = try fixtureDirectory()
        defer { try? FileManager.default.removeItem(at: dir) }
        let url = dir.appendingPathComponent("activity.json")
        let bytes = Data(repeating: 0x20, count: ActivityHistoryStore.maximumBytes + 1)
        try bytes.write(to: url)
        let engine = SirsiEngine(activityURL: url)
        engine.loadActivity()
        XCTAssertTrue(engine.activityWarning?.contains("20 MiB") == true)
        engine.recordActivity(title: "new", command: "fixture", result: "fixture")
        XCTAssertEqual(engine.activity.map(\.title), ["new"])
        XCTAssertTrue(engine.activityWarning?.contains("20 MiB") == true)
        XCTAssertEqual(try Data(contentsOf: url), bytes)
        XCTAssertEqual(try ActivityPrivateStore(legacyURL: url).load().map(\.title), ["new"])
    }

    func testSymlinkAndDirectoryAreNotTreatedAsMissing() throws {
        let dir = try fixtureDirectory()
        defer { try? FileManager.default.removeItem(at: dir) }
        let link = dir.appendingPathComponent("activity.json")
        try FileManager.default.createSymbolicLink(atPath: link.path, withDestinationPath: "missing")
        XCTAssertThrowsError(try ActivityHistoryStore(url: link).read())
        XCTAssertEqual(try FileManager.default.destinationOfSymbolicLink(atPath: link.path), "missing")
        XCTAssertThrowsError(try ActivityHistoryStore(url: dir).read())
    }

    func testSymlinkToValidHistoryIsNotFollowed() throws {
        let dir = try fixtureDirectory()
        defer { try? FileManager.default.removeItem(at: dir) }
        let target = dir.appendingPathComponent("target.json")
        let link = dir.appendingPathComponent("activity.json")
        let original = Data("[]".utf8)
        try original.write(to: target)
        try FileManager.default.createSymbolicLink(atPath: link.path, withDestinationPath: target.path)
        let store = ActivityHistoryStore(url: link)
        XCTAssertThrowsError(try store.read())
        XCTAssertEqual(try Data(contentsOf: target), original)
    }

    func testReadUsesOpenedFileWhenPathIsReplaced() throws {
        let dir = try fixtureDirectory()
        defer { try? FileManager.default.removeItem(at: dir) }
        let url = dir.appendingPathComponent("activity.json")
        let original = dir.appendingPathComponent("original.json")
        let other = dir.appendingPathComponent("other.json")
        try JSONEncoder().encode([entry("original")]).write(to: url)
        try JSONEncoder().encode([entry("other")]).write(to: other)
        var replacementError: Error?
        let store = ActivityHistoryStore(url: url, afterOpen: {
            do {
                try FileManager.default.moveItem(at: url, to: original)
                try FileManager.default.createSymbolicLink(atPath: url.path, withDestinationPath: other.path)
            } catch { replacementError = error }
        })
        XCTAssertEqual(try store.read().map(\.title), ["original"])
        XCTAssertNil(replacementError)
        XCTAssertEqual(try FileManager.default.destinationOfSymbolicLink(atPath: url.path), other.path)
    }

    @MainActor func testMalformedLegacyIsPreservedAndNewEntryIsSaved() throws {
        let dir = try fixtureDirectory()
        defer { try? FileManager.default.removeItem(at: dir) }
        let url = dir.appendingPathComponent("activity.json")
        let original = Data("{unfinished evidence".utf8)
        try original.write(to: url)
        let engine = SirsiEngine(activityURL: url)
        engine.loadActivity()
        engine.recordActivity(title: "new", command: "fixture", result: "fixture")
        XCTAssertEqual(try Data(contentsOf: url), original)
        XCTAssertEqual(engine.activity.map(\.title), ["new"])
        XCTAssertNotNil(engine.activityWarning)
        XCTAssertEqual(try ActivityPrivateStore(legacyURL: url).load().map(\.title), ["new"])
    }
}
