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
        XCTAssertEqual(refused.text, "Your work was not handed off. Nothing changed, so you can try again.")
        XCTAssertEqual(refused.detail, "routerstore: no audience")
        let cut = SirsiEngine.handoffOutcome(CommandExecution(timedOut: true), to: "ra")
        XCTAssertFalse(cut.succeeded)
        XCTAssertEqual(cut.text, "Your work may not have arrived at ra. Ra can check.")
        XCTAssertTrue(SirsiEngine.handoffOutcome(exit(0, stdout: "  Sent horus → ra: id\n"), to: "ra").succeeded)
    }

    @MainActor func testCleanupAndCloseFailuresArePlain() {
        let failed = SirsiEngine.cleanupNotice(exit(1, stderr: "\u{1B}[31m  𓁵\u{1B}[0m permission denied\n"))
        XCTAssertEqual(failed.kind, .failed)
        XCTAssertEqual(failed.message, "The cleanup did not finish. The list shows what is still there.")
        XCTAssertEqual(failed.detail, "permission denied")
        XCTAssertEqual(SirsiEngine.cleanupNotice(CommandExecution(timedOut: true)).kind, .unknown)
        let close = SirsiEngine.closeOutcome(exit(1, stderr: "refused"), after: nil)
        XCTAssertEqual(close.text, "This item could not be closed, so it still shows here.")
        XCTAssertTrue(close.allowsSend)
        XCTAssertEqual(Set(Notice.Kind.allCases.map(\.symbol)).count, 4)
        XCTAssertEqual(Set(Notice.Kind.allCases.map(\.spokenLabel)).count, 4)
    }

    // A newly built view is what the owner gets after Back.
    @MainActor func testReopenedItemRemembersWhatWentOut() {
        let engine = SirsiEngine()
        engine.remember(OwnerActionOutcome(state: .unconfirmed, text: "u"), for: "lost")
        engine.remember(OwnerActionOutcome(state: .sentButOpen, text: "s"), for: "open")
        let lost = OwnerActionView(engine: engine, itemID: "lost")
        XCTAssertFalse(lost.offersSend)
        XCTAssertNil(lost.closeTitle)
        let open = OwnerActionView(engine: engine, itemID: "open")
        XCTAssertFalse(open.offersSend)
        XCTAssertEqual(open.closeTitle, "Close this item")
        engine.remember(SirsiEngine.closeOutcome(exit(0), after: engine.ownerOutcomes["open"]), for: "open")
        XCTAssertNil(engine.ownerOutcomes["open"])
        engine.remember(OwnerActionOutcome(state: .failed, text: "f"), for: "fresh")
        XCTAssertNil(engine.ownerOutcomes["fresh"])
    }

    @MainActor func testUnconfirmedHandoffStaysLockedUntilEdited() {
        let locked: Set<[String]> = [RaHandoffView.sendKey("ra", "Title", "Do it")]
        XCTAssertTrue(locked.contains(RaHandoffView.sendKey(" ra ", "Title", "Do it\n")))
        XCTAssertFalse(locked.contains(RaHandoffView.sendKey("ra", "Title", "Do it now")))
        XCTAssertFalse(locked.contains(RaHandoffView.sendKey("horus", "Title", "Do it")))
    }

    @MainActor func testSendThenDismissAsOwner() async {
        let (outcome, calls, bodies) = await reply(from: "ra", [exit(0), exit(0)])
        XCTAssertEqual(outcome.state, .done)
        XCTAssertEqual(calls.count, 2)
        XCTAssertFalse(outcome.allowsSend)
        XCTAssertNil(outcome.closeTitle)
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
        XCTAssertEqual(outcome.text, "Your answer was not sent. Nothing changed, so you can try again.")
        XCTAssertEqual(outcome.detail, "routerstore: no audience")
        XCTAssertEqual(calls.count, 1)
        XCTAssertTrue(outcome.allowsSend)
        XCTAssertEqual(outcome.closeTitle, "Mark handled")
    }

    @MainActor func testCutOffSendIsNotCalledUnsent() async {
        let (outcome, calls, _) = await reply(from: "ra", [CommandExecution(timedOut: true)])
        XCTAssertEqual(outcome.state, .unconfirmed)
        XCTAssertEqual(outcome.text, "Your answer may not have arrived at ra. Ra can check.")
        XCTAssertEqual(calls.count, 1)
        XCTAssertFalse(outcome.allowsSend)
        XCTAssertNil(outcome.closeTitle)
    }

    @MainActor func testSentButStillOpen() async {
        let (outcome, _, _) = await reply(from: "ra", [exit(0), exit(1, stderr: "refused")])
        XCTAssertEqual(outcome.state, .sentButOpen)
        XCTAssertEqual(outcome.text, "Your answer was sent to ra. This item could not be closed, so it still shows here. You don't need to send it again.")
        XCTAssertEqual(outcome.detail, "refused")
        XCTAssertFalse(outcome.allowsSend)
        XCTAssertEqual(outcome.closeTitle, "Close this item")
        // A second failed close must not bring Send back.
        let again = SirsiEngine.closeOutcome(exit(1, stderr: "still refused"), after: outcome)
        XCTAssertEqual(again.text, outcome.text)
        XCTAssertFalse(again.allowsSend)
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
