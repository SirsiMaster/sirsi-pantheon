import XCTest
@testable import SirsiMenubar

final class MenubarPeerNoticeTests: XCTestCase {
    func testObservedPeersAreReportedAsPossibleAndPreserved() {
        for count in [1, 2, 100] {
            var observations = 0
            var notices: [String] = []
            MenubarPeerNotice.report(observe: { observations += 1; return count }, write: { notices.append($0) })
            XCTAssertEqual(observations, 1)
            XCTAssertEqual(notices.count, 1)
            XCTAssertTrue(notices[0].contains("possible"))
            XCTAssertTrue(notices[0].contains("left running"))
            XCTAssertTrue(notices[0].contains("may be incomplete"))
        }
    }

    func testNoObservationDoesNotClaimNoPeerExists() {
        var notices: [String] = []
        MenubarPeerNotice.report(observe: { 0 }, write: { notices.append($0) })
        XCTAssertTrue(notices.isEmpty)
    }
}
