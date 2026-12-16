import Darwin
import Foundation
import XCTest
@testable import SirsiMenubar

final class MaatReleaseIntentProvisionerTests: XCTestCase {
    private func fixture() throws -> URL {
        let base = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString, isDirectory: true)
        try FileManager.default.createDirectory(at: base, withIntermediateDirectories: false, attributes: [.posixPermissions: 0o700])
        addTeardownBlock { try? FileManager.default.removeItem(at: base) }
        return base.resolvingSymlinksInPath()
    }
    func testAccountHomeProvisionAndSymlinkRefusal() throws {
        let home = try fixture()
        let paths = try MaatReleaseIntentProvisioner.provisionInHome(home)
        XCTAssertTrue(paths.directory.path.hasPrefix(home.path + "/.sirsi/"))
        let store = MaatReleasePendingIntentStore(directory: paths.directory, anchor: paths.anchor)
        try store.initializeEmptyAfterReview()
        XCTAssertTrue(try store.enumerateExisting().isEmpty)
        let other = try fixture()
        try FileManager.default.createSymbolicLink(atPath: other.appendingPathComponent(".sirsi").path, withDestinationPath: home.appendingPathComponent(".sirsi").path)
        XCTAssertThrowsError(try MaatReleaseIntentProvisioner.provisionInHome(other))
    }
    func testFirstProvisionAndReplay() throws {
        let base = try fixture()
        let first = try MaatReleaseIntentProvisioner(base: base).provision()
        let second = try MaatReleaseIntentProvisioner(base: base).provision()
        XCTAssertEqual(first.anchor, second.anchor)
        XCTAssertEqual(first.directory, second.directory)
        let store = MaatReleasePendingIntentStore(directory: first.directory, anchor: first.anchor)
        try store.initializeEmptyAfterReview()
        XCTAssertTrue(try store.enumerateExisting().isEmpty)
    }
    func testPartialSetupNeverRecreatesAnchor() throws {
        let base = try fixture()
        let anchor = base.appendingPathComponent("maat-release-ui-anchor-v1")
        XCTAssertTrue(FileManager.default.createFile(atPath: anchor.path, contents: Data(), attributes: [.posixPermissions: 0o600]))
        XCTAssertThrowsError(try MaatReleaseIntentProvisioner(base: base).provision())
        XCTAssertFalse(FileManager.default.fileExists(atPath: base.appendingPathComponent("maat-release-ui-intents-v1").path))
    }
    func testLostAnchorDoesNotReinitialize() throws {
        let base = try fixture()
        let paths = try MaatReleaseIntentProvisioner(base: base).provision()
        try MaatReleasePendingIntentStore(directory: paths.directory, anchor: paths.anchor).initializeEmptyAfterReview()
        try FileManager.default.removeItem(at: paths.anchor)
        XCTAssertThrowsError(try MaatReleaseIntentProvisioner(base: base).provision())
        XCTAssertFalse(FileManager.default.fileExists(atPath: paths.anchor.path))
    }
    func testReplacedEmptyDirectoryIsRejectedByStore() throws {
        let base = try fixture()
        let paths = try MaatReleaseIntentProvisioner(base: base).provision()
        try MaatReleasePendingIntentStore(directory: paths.directory, anchor: paths.anchor).initializeEmptyAfterReview()
        try FileManager.default.moveItem(at: paths.directory, to: base.appendingPathComponent("displaced"))
        try FileManager.default.createDirectory(at: paths.directory, withIntermediateDirectories: false, attributes: [.posixPermissions: 0o700])
        XCTAssertThrowsError(try MaatReleaseIntentProvisioner(base: base).provision())
    }
    func testReplacingBothAnchorAndDirectoryIsRejected() throws {
        let base = try fixture()
        let paths = try MaatReleaseIntentProvisioner(base: base).provision()
        let store = MaatReleasePendingIntentStore(directory: paths.directory, anchor: paths.anchor)
        try store.initializeEmptyAfterReview()
        _ = try store.prepare(root: base.path, reviewDigest: "sha256=" + String(repeating: "a", count: 64))
        try FileManager.default.moveItem(at: paths.anchor, to: base.appendingPathComponent("old-anchor"))
        try FileManager.default.moveItem(at: paths.directory, to: base.appendingPathComponent("old-intents"))
        XCTAssertTrue(FileManager.default.createFile(atPath: paths.anchor.path, contents: Data(), attributes: [.posixPermissions: 0o600]))
        try FileManager.default.createDirectory(at: paths.directory, withIntermediateDirectories: false, attributes: [.posixPermissions: 0o700])
        XCTAssertThrowsError(try MaatReleaseIntentProvisioner(base: base).provision())
    }
    func testMarkerSyncFailureRequiresReplayBeforeSuccess() throws {
        let base = try fixture()
        var calls = 0
        var ops = MaatReleaseIntentProvisioner.Operations()
        ops.sync = { fd in calls += 1; if calls == 5 { errno = EIO; return -1 }; return Darwin.fsync(fd) }
        XCTAssertThrowsError(try MaatReleaseIntentProvisioner(base: base, operations: ops).provision())
        XCTAssertEqual(calls, 5)
        let paths = try MaatReleaseIntentProvisioner(base: base).provision()
        let store = MaatReleasePendingIntentStore(directory: paths.directory, anchor: paths.anchor)
        XCTAssertEqual(try store.inspectInitialization(), .emptyRequiresReview)
        try store.initializeEmptyAfterReview()
        XCTAssertTrue(try store.enumerateExisting().isEmpty)
    }
    func testSymlinkedAnchorRejected() throws {
        let base = try fixture()
        let paths = try MaatReleaseIntentProvisioner(base: base).provision()
        try FileManager.default.removeItem(at: paths.anchor)
        try FileManager.default.createSymbolicLink(atPath: paths.anchor.path, withDestinationPath: "/dev/null")
        XCTAssertThrowsError(try MaatReleaseIntentProvisioner(base: base).provision())
    }
}
