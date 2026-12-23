import XCTest
@testable import SirsiMenubar

final class OwnerDecisionTests: XCTestCase {
    private func exit(_ code: Int32, stdout: String = "", stderr: String = "") -> CommandExecution {
        CommandExecution(stdout: Data(stdout.utf8), stderr: Data(stderr.utf8), exitCode: code, childState: .exitConfirmed)
    }

    @MainActor private func reply(from: String?, _ results: [CommandExecution]) async -> (OwnerActionOutcome, [[String]], [String]) {
        var queue = results
        var calls: [[String]] = []
        var bodies: [String] = []
        let outcome = await SirsiEngine.sendOwnerDecision(id: "item-1", from: from, title: "Pick one", text: "A") { args in
            calls.append(args)
            if let file = args.last, file.hasPrefix("@") {
                bodies.append((try? String(contentsOfFile: String(file.dropFirst()), encoding: .utf8)) ?? "")
            }
            return queue.removeFirst()
        }
        return (outcome, calls, bodies)
    }

    @MainActor func testFailedHandoffIsReportedFailed() {
        let refused = SirsiEngine.handoffOutcome(exit(1, stderr: "  𓁵 routerstore: no audience\n"), to: "ra")
        XCTAssertFalse(refused.succeeded)
        XCTAssertEqual(refused.text, "Not sent: 𓁵 routerstore: no audience")
        let cut = SirsiEngine.handoffOutcome(CommandExecution(timedOut: true), to: "ra")
        XCTAssertFalse(cut.succeeded)
        XCTAssertTrue(cut.text.hasPrefix("May have arrived at ra; check before sending again."))
        XCTAssertTrue(SirsiEngine.handoffOutcome(exit(0, stdout: "  Sent horus → ra: id\n"), to: "ra").succeeded)
    }

    @MainActor func testSendThenDismissAsOwner() async {
        let (outcome, calls, bodies) = await reply(from: "ra", [exit(0), exit(0)])
        XCTAssertEqual(outcome.state, .done)
        XCTAssertEqual(calls.count, 2)
        let file = calls[0].last ?? ""
        XCTAssertTrue(file.hasPrefix("@"))
        XCTAssertEqual(calls[0], ["router", "send", "--from", "owner", "--to", "ra", "--type", "decision",
                                  "--title", "Owner decision: Pick one", "--instructions", file])
        XCTAssertEqual(calls[1], ["router", "dismiss", "item-1", "--agent", "owner", "--result", file])
        XCTAssertEqual(bodies, Array(repeating: "Owner decision on item item-1:\n\nA\n", count: 2))
    }

    @MainActor func testFailedSendNeverDismisses() async {
        // The CLI's real error line does not start with "error".
        let (outcome, calls, _) = await reply(from: "ra", [exit(1, stderr: "routerstore: no audience")])
        XCTAssertEqual(outcome.state, .failed)
        XCTAssertEqual(outcome.text, "Not sent: routerstore: no audience Nothing was closed.")
        XCTAssertEqual(calls.count, 1)
    }

    @MainActor func testCutOffSendIsNotCalledUnsent() async {
        let (outcome, calls, _) = await reply(from: "ra", [CommandExecution(timedOut: true)])
        XCTAssertEqual(outcome.state, .unconfirmed)
        XCTAssertEqual(calls.count, 1)
    }

    @MainActor func testSentButStillOpen() async {
        let (outcome, _, _) = await reply(from: "ra", [exit(0), exit(1, stderr: "refused")])
        XCTAssertEqual(outcome.state, .sentButOpen)
        XCTAssertTrue(outcome.text.contains("but the item is still open. Do not send it again."))
    }

    @MainActor func testSenderComesFromShowWhenTheRecordHasNone() async {
        let shown = "---\nfrom: \"ra\"\nto: \"owner\"\n---\n\nfrom: someone-else\n"
        let (outcome, calls, _) = await reply(from: "", [exit(0, stdout: shown), exit(0), exit(0)])
        XCTAssertEqual(outcome.state, .done)
        XCTAssertEqual(calls[0], ["router", "show", "item-1"])
        XCTAssertEqual(calls[1][5], "ra")
    }

    @MainActor func testUnreadableSenderSendsNothing() async {
        let (outcome, calls, _) = await reply(from: nil, [exit(0, stdout: "no front matter")])
        XCTAssertEqual(outcome.state, .failed)
        XCTAssertEqual(calls, [["router", "show", "item-1"]])
    }
}
