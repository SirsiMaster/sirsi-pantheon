import XCTest
@testable import SirsiMenubar

final class NodeAuthPresentationTests: XCTestCase {
    func testRefreshDoesNotClaimAuthenticationWasRepaired() {
        let refreshed = agentAuthRefreshMessage(refreshed: true)
        XCTAssertTrue(refreshed.contains("unverified"))
        XCTAssertFalse(refreshed.lowercased().contains("cleared"))
        let failed = agentAuthRefreshMessage(refreshed: false)
        XCTAssertTrue(failed.contains("could not be refreshed"))
        XCTAssertFalse(failed.lowercased().contains("cleared"))
    }
}
