import XCTest
import Darwin
@testable import SirsiMenubar

final class LocalApolloPeerIdentityTests: XCTestCase {
    func testConnectedNonApolloPeerHasTokenButIsRejected() throws {
        var fds: [Int32] = [-1, -1]
        XCTAssertEqual(socketpair(AF_UNIX, SOCK_STREAM, 0, &fds), 0)
        defer { close(fds[0]); close(fds[1]) }
        let token = try XCTUnwrap(LocalApolloPeerIdentity.auditToken(fds[0]))
        XCTAssertEqual(token.count, MemoryLayout<audit_token_t>.size)
        XCTAssertFalse(LocalApolloPeerIdentity.verify(fds[0]))
        XCTAssertTrue(LocalApolloPeerIdentity.verify(fds[0], signature: { _ in true }, servicePID: { getpid() }))
        XCTAssertFalse(LocalApolloPeerIdentity.verify(fds[0], signature: { _ in true }, servicePID: { getpid() + 1 }))
        XCTAssertFalse(LocalApolloPeerIdentity.verify(fds[0], signature: { _ in false }, servicePID: { getpid() }))
    }
    func testInvalidDescriptorFailsClosed() {
        XCTAssertNil(LocalApolloPeerIdentity.auditToken(-1))
        XCTAssertFalse(LocalApolloPeerIdentity.verify(-1))
    }
    func testServicePIDMustBeUnambiguous() {
        XCTAssertEqual(LocalApolloPeerIdentity.parseServicePID("service = {\n\tpid = 1234\n}\n"), 1234)
        XCTAssertNil(LocalApolloPeerIdentity.parseServicePID("service = {\n state = waiting\n}"))
        XCTAssertNil(LocalApolloPeerIdentity.parseServicePID("pid = 1234\npid = 5678\n"))
        XCTAssertNil(LocalApolloPeerIdentity.parseServicePID("pid = 1\n"))
    }
    func testAppChildRequiresSignedStableDirectParent() {
        let child = LocalApolloPeerIdentity.Snapshot(pid:100,parent:200,uid:geteuid(),startedSeconds:10,startedMicroseconds:1)
        let parent = LocalApolloPeerIdentity.Snapshot(pid:200,parent:1,uid:geteuid(),startedSeconds:9,startedMicroseconds:1)
        let stable: (pid_t) -> LocalApolloPeerIdentity.Snapshot? = { $0 == 100 ? child : ($0 == 200 ? parent : nil) }
        XCTAssertTrue(LocalApolloPeerIdentity.appChild(100,snapshot:stable,signedParent:{ $0 == 200 }))
        XCTAssertFalse(LocalApolloPeerIdentity.appChild(100,snapshot:stable,signedParent:{ _ in false }))
        var signatureReads = 0
        XCTAssertFalse(LocalApolloPeerIdentity.appChild(100,snapshot:stable,signedParent:{ _ in
            signatureReads += 1; return signatureReads == 1
        }))
        var reads = 0
        XCTAssertFalse(LocalApolloPeerIdentity.appChild(100,snapshot:{ pid in
            if pid == 100 { reads += 1; return reads == 1 ? child : nil }
            return pid == 200 ? parent : nil
        },signedParent:{ _ in true }))
        let replaced = LocalApolloPeerIdentity.Snapshot(pid:200,parent:1,uid:geteuid(),startedSeconds:11,startedMicroseconds:1)
        var parentReads = 0
        XCTAssertFalse(LocalApolloPeerIdentity.appChild(100,snapshot:{ pid in
            if pid == 100 { return child }
            if pid == 200 { parentReads += 1; return parentReads == 1 ? parent : replaced }
            return nil
        },signedParent:{ _ in true }))
        let otherUser = LocalApolloPeerIdentity.Snapshot(pid:200,parent:1,uid:geteuid()+1,startedSeconds:9,startedMicroseconds:1)
        XCTAssertFalse(LocalApolloPeerIdentity.appChild(100,snapshot:{ $0 == 100 ? child : otherUser },signedParent:{ _ in true }))
    }
}
