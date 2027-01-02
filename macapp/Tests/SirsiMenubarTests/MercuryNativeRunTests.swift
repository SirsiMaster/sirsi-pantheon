import Foundation
import XCTest
@testable import SirsiMenubar

final class MercuryNativeRunTests: XCTestCase {
    func testRoutesUseReportedUpLinksAndEligibleNodes() throws {
        let json = #"{"nodes":[{"id":"M1","name":"M1","state":"live","gpu":{},"cpu":{}},{"id":"M5","name":"M5","state":"live","gpu":{},"cpu":{}}],"links":[{"id":"a","state":"up","directions":[],"ends":[{"node":"M1","iface":"en1"},{"node":"M5","iface":"en5"}]},{"id":"b","state":"up","directions":[],"ends":[{"node":"M1","iface":"en2"},{"node":"M5","iface":"en6"}]},{"id":"down","state":"down","directions":[],"ends":[{"node":"M1","iface":"en3"},{"node":"M5","iface":"en7"}]}]}"#
        let d = try JSONDecoder().decode(MercuryMonitorDashboard.self, from: Data(json.utf8))
        let routes = mercuryNativeRoutes(d, eligibleNodes: ["M1", "M5"])
        XCTAssertEqual(routes, [MercuryNativeRoute(from:"M1",to:"M5",cables:["en1","en2"]), MercuryNativeRoute(from:"M5",to:"M1",cables:["en5","en6"])])
        XCTAssertTrue(mercuryNativeRoutes(d, eligibleNodes:["M1"]).isEmpty, "a stale node cannot be offered")
    }
    @MainActor func testUnknownOutcomeBlocksRepeatAcrossViewsUntilAcknowledged() async {
        var calls = 0
        let action = MercuryNativeRunAction { _ in
            calls += 1
            return SirsiEngine.JSONCommandRead(data: Data(), exitStatus: nil, timedOut: true, launchError: nil)
        }
        let route = MercuryNativeRoute(from: "M1", to: "M5", cables: ["en1"])
        await action.start(route, seconds: 60, transport: "tcp")
        XCTAssertTrue(action.uncertain)
        await action.start(route, seconds: 60, transport: "tcp")
        XCTAssertEqual(calls, 1)
        action.acknowledgeUnknown()
        await action.start(route, seconds: 60, transport: "tcp")
        XCTAssertEqual(calls, 2)
    }
    @MainActor func testInFlightRequestIsNotRepeated() async {
        var calls = 0
        var release: CheckedContinuation<Void, Never>?
        let entered = expectation(description: "request entered")
        let action = MercuryNativeRunAction { _ in
            calls += 1
            entered.fulfill()
            await withCheckedContinuation { release = $0 }
            return SirsiEngine.JSONCommandRead(data: Data(#"{"state":"accepted","message":"accepted","job_id":"run9"}"#.utf8), exitStatus: 0, timedOut: false, launchError: nil)
        }
        let route = MercuryNativeRoute(from: "M1", to: "M5", cables: ["en1"])
        let first = Task { await action.start(route, seconds: 60, transport: "tcp") }
        await fulfillment(of: [entered], timeout: 2)
        XCTAssertTrue(action.starting)
        await action.start(route, seconds: 60, transport: "tcp")
        XCTAssertEqual(calls, 1)
        release?.resume()
        await first.value
        XCTAssertFalse(action.starting)
        XCTAssertFalse(action.uncertain)
        XCTAssertEqual(action.acceptedID, "run9")
        XCTAssertEqual(action.message, "Mercury accepted run run9; it may wait in the queue.")
    }
    @MainActor func testAcceptedResponseWithoutValidRunIDHasUnknownOutcome() async {
        let route = MercuryNativeRoute(from: "M1", to: "M5", cables: ["en1"])
        for json in [#"{"state":"accepted","message":"accepted"}"#,
                     #"{"state":"accepted","message":"accepted","job_id":""}"#,
                     #"{"state":"accepted","message":"accepted","job_id":"run/1"}"#,
                     #"{"state":"accepted","message":"accepted","job_id":"RUN1"}"#,
                     #"{"state":"accepted","message":"accepted","job_id":"12345678901234567"}"#] {
            var calls = 0
            let action = MercuryNativeRunAction { _ in
                calls += 1
                return SirsiEngine.JSONCommandRead(data: Data(json.utf8), exitStatus: 0, timedOut: false, launchError: nil)
            }
            await action.start(route, seconds: 60, transport: "tcp")
            XCTAssertTrue(action.uncertain)
            XCTAssertNil(action.acceptedID)
            XCTAssertFalse(action.message.contains("accepted"))
            await action.start(route, seconds: 60, transport: "tcp")
            XCTAssertEqual(calls, 1)
        }
    }
    @MainActor func testPreviousAcceptedIDSurvivesUnsuccessfulSuccessors() async {
        var calls = 0
        let action = MercuryNativeRunAction { _ in
            calls += 1
            let json: String
            switch calls {
            case 1: json = #"{"state":"accepted","message":"accepted","job_id":"run9"}"#
            case 2: json = #"{"state":"refused","message":"refused"}"#
            case 3: json = #"{"state":"unknown","message":"unknown"}"#
            default: json = #"{"state":"accepted","message":"accepted","job_id":"run10"}"#
            }
            return SirsiEngine.JSONCommandRead(data: Data(json.utf8), exitStatus: 0, timedOut: false, launchError: nil)
        }
        let route = MercuryNativeRoute(from: "M1", to: "M5", cables: ["en1"])
        await action.start(route, seconds: 60, transport: "tcp")
        XCTAssertEqual(action.acceptedID, "run9")
        await action.start(route, seconds: 60, transport: "tcp")
        XCTAssertEqual(action.acceptedID, "run9")
        await action.start(route, seconds: 60, transport: "tcp")
        XCTAssertTrue(action.uncertain)
        XCTAssertEqual(action.acceptedID, "run9")
        action.acknowledgeUnknown()
        await action.start(route, seconds: 60, transport: "tcp")
        XCTAssertEqual(action.acceptedID, "run10")
    }
    @MainActor func testPriorIDRemainsVisibleDuringNextRequest() async {
        var calls = 0
        var release: CheckedContinuation<Void, Never>?
        let entered = expectation(description: "second request entered")
        let action = MercuryNativeRunAction { _ in
            calls += 1
            if calls == 2 {
                entered.fulfill()
                await withCheckedContinuation { release = $0 }
                return SirsiEngine.JSONCommandRead(data: Data(#"{"state":"refused","message":"refused"}"#.utf8), exitStatus: 0, timedOut: false, launchError: nil)
            }
            return SirsiEngine.JSONCommandRead(data: Data(#"{"state":"accepted","message":"accepted","job_id":"run9"}"#.utf8), exitStatus: 0, timedOut: false, launchError: nil)
        }
        let route = MercuryNativeRoute(from: "M1", to: "M5", cables: ["en1"])
        await action.start(route, seconds: 60, transport: "tcp")
        let second = Task { await action.start(route, seconds: 60, transport: "tcp") }
        await fulfillment(of: [entered], timeout: 2)
        XCTAssertTrue(action.starting)
        XCTAssertEqual(action.acceptedID, "run9")
        XCTAssertEqual(action.message, "Sending run request…")
        guard let release else { XCTFail("second request did not suspend"); second.cancel(); return }
        release.resume()
        await second.value
        XCTAssertEqual(action.acceptedID, "run9")
    }
    func testConfirmationRefusesChangedRouteOrOptions() {
        let a = MercuryNativeRoute(from: "M1", to: "M5", cables: ["en1"])
        let b = MercuryNativeRoute(from: "M1", to: "M5", cables: ["en1", "en2"])
        let proposal = MercuryRunProposal(route: a, seconds: 60, transport: "tcp")
        XCTAssertTrue(proposal.stillMatches(route: a, seconds: 60, transport: "tcp"))
        XCTAssertFalse(proposal.stillMatches(route: b, seconds: 60, transport: "tcp"))
        XCTAssertFalse(proposal.stillMatches(route: nil, seconds: 60, transport: "tcp"))
        XCTAssertFalse(proposal.stillMatches(route: a, seconds: 180, transport: "tcp"))
        XCTAssertFalse(proposal.stillMatches(route: a, seconds: 60, transport: "rdma"))
    }
}
