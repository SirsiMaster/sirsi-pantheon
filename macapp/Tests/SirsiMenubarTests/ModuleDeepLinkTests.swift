import XCTest
@testable import SirsiMenubar

final class ModuleDeepLinkTests: XCTestCase {
    func testDeepLinkNamesAndURLs() throws {
        XCTAssertEqual(PantheonWorkspace(deepLink: "apollo"), .apollo)
        XCTAssertEqual(PantheonWorkspace(deepLink: "Stack-Lab"), .stackLab)
        XCTAssertEqual(PantheonWorkspace(deepLink: "stacklab"), .stackLab)
        XCTAssertNil(PantheonWorkspace(deepLink: "nope"))
        XCTAssertEqual(PantheonWorkspace(url: URL(string: "sirsi-pantheon://open/mercury")!), .mercury)
        XCTAssertEqual(PantheonWorkspace(url: URL(string: "sirsi-pantheon://apollo")!), .apollo)
        XCTAssertNil(PantheonWorkspace(url: URL(string: "https://open/apollo")!))
        XCTAssertEqual(AppDelegate.deepLinkURL(.stackLab)?.absoluteString, "sirsi-pantheon://open/stackLab")
        XCTAssertEqual(PantheonWorkspace(url: AppDelegate.deepLinkURL(.stackLab)!), .stackLab)
    }

    func testOpenArgument() throws {
        XCTAssertEqual(try MenubarCommandParser.parse(["SirsiMenubar", "--open", "apollo"]), .open(.apollo))
        XCTAssertThrowsError(try MenubarCommandParser.parse(["SirsiMenubar", "--open"]))
        XCTAssertThrowsError(try MenubarCommandParser.parse(["SirsiMenubar", "--open", "bogus"]))
    }

    func testMercuryGraceKeepsAFreshReadingCurrentBetweenReads() {
        XCTAssertEqual(mercuryDisplayElapsed(4), 0)
        XCTAssertEqual(mercuryDisplayElapsed(12), 2)
        XCTAssertNil(mercuryDisplayElapsed(nil))
        XCTAssertEqual(mercuryHealthSummary(nil, readFailed: true, current: false).title, "Mercury is not answering")
    }

    func testApolloOverviewDecodesTheCLIShape() throws {
        let json = #"{"schema_version":"apollo-overview/v1","state":"running","headline":"Apollo 2.3.15 is running on this Mac","version":"2.3.15","endpoint":"http://127.0.0.1:8520/v1","default_model":{"id":"sirsi/gemma-4-12B-it-abliterated-8bit","name":"Gemma 4 12B (8-bit)","variant":"abliterated","variant_note":"x"},"default_deployment":{"name":"Apollo 12B Flash","mode":"Flash","state":"standby","self_test_ok":true,"self_test_tokens_per_second":67.9},"modes":[{"id":"plain","name":"Plain","detail":"d","default":false}],"last_answer":{"model":"Gemma 4 12B (8-bit)","mode":"Plain","tokens_per_second":72.6,"ended_at":1795914402},"active_requests":0,"machines":[{"id":"m5","name":"M5 (this Mac)","this_mac":true,"chip":"Apple M5 Max","memory_gb":48,"online":true,"apollo_version":"2.3.15","service_healthy":true,"deployments":[]}],"read_at":"2026-11-29T01:00:00Z","sources":{}}"#
        let o = try JSONDecoder().decode(ApolloOverview.self, from: Data(json.utf8))
        XCTAssertTrue(o.running)
        XCTAssertEqual(o.defaultModel?.name, "Gemma 4 12B (8-bit)")
        XCTAssertEqual(o.lastAnswer?.tokensPerSecond, 72.6)
        XCTAssertEqual(o.machines.first?.thisMac, true)
        XCTAssertEqual(apolloAgo(100, now: Date(timeIntervalSince1970: 400)), "5 min ago")
    }
}
