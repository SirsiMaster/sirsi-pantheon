import XCTest
@testable import SirsiMenubar

@MainActor final class HorusLivenessReadinessTests: XCTestCase {
    private func fixture(initialized: Bool = true) -> MaatDiagnosticCorrelationFixture {
        let fixture = MaatDiagnosticCorrelationFixture(); fixture.initialized = initialized
        fixture.override = { args in
            guard args == MaatDiagnosticRecordModel.inspectArguments else { return nil }
            var status = fixture.ready
            if fixture.initialized { status["journal_readiness"] = "unknown" }
            status["incomplete_attempt"] = false; status["projection_debt"] = false
            return MaatDiagnosticCorrelationFixture.reply(status)
        }
        return fixture
    }

    func testFirstUseRequiresSeparateConfirmationAndFreshReview() async throws {
        let fixture = fixture(initialized: false)
        let memory = fixture.model()
        let review = HorusLivenessReadiness(memory: memory, currentFinding: { true })
        XCTAssertEqual(review.stage, .idle)
        XCTAssertFalse(review.canReviewRepair)
        await review.inspect()
        XCTAssertEqual(review.stage, .firstUse)
        let approval = try XCTUnwrap(review.initializationApproval)
        XCTAssertEqual(fixture.calls, [MaatDiagnosticRecordModel.inspectArguments])
        XCTAssertFalse(review.canReviewRepair)
        await review.initialize(approval)
        XCTAssertEqual(fixture.calls.filter { $0.contains("--initialize-failure-memory") }.count, 1)
        XCTAssertFalse(fixture.calls.contains { $0 == ["maat", "repair", "liveness-watch", "--confirm"] })
        XCTAssertFalse(review.canReviewRepair, "initialization must not open repair review")
        await review.initialize(approval)
        XCTAssertEqual(fixture.calls.filter { $0.contains("--initialize-failure-memory") }.count, 1)
        await review.inspect()
        XCTAssertEqual(review.stage, .ready)
        XCTAssertTrue(review.canReviewRepair)
    }

    func testReadyInspectionNeverInitializesOrRepairsAndSharedReadInvalidatesIt() async {
        let fixture = fixture(), memory = fixture.model()
        let review = HorusLivenessReadiness(memory: memory, currentFinding: { true })
        await review.inspect()
        XCTAssertEqual(review.stage, .ready)
        XCTAssertTrue(review.canReviewRepair)
        XCTAssertNil(review.initializationApproval)
        XCTAssertEqual(fixture.calls, [MaatDiagnosticRecordModel.inspectArguments])
        fixture.initialized = false
        _ = await memory.inspectForManagedAction()
        XCTAssertFalse(review.canReviewRepair, "another shared inspection invalidates the earlier ready decision")
    }

    func testSharedCancellationInvalidatesReadyInspection() async {
        let fixture = fixture(), memory = fixture.model()
        let review = HorusLivenessReadiness(memory: memory, currentFinding: { true })
        await review.inspect()
        XCTAssertTrue(review.canReviewRepair)
        XCTAssertEqual(review.readyGeneration, memory.inspectionGeneration)
        memory.cancel()
        XCTAssertFalse(review.canReviewRepair)
        XCTAssertNil(review.readyGeneration)
    }

    func testIncompleteAndInvalidMemoryNeverOfferInitializationOrRepair() async {
        for object: [String: Any] in [
            ["state":"uninitialized", "journal_readiness":"invalid"],
            ["state":"uninitialized", "journal_readiness":"ready", "incomplete_attempt":true],
            ["state":"uninitialized", "journal_readiness":"ready", "projection_debt":true],
            ["state":"ready", "store_uuid":"b3c515a2-4773-4653-86d1-8a5734c2ee45", "incomplete_attempt":true],
            ["state":"ready", "store_uuid":"b3c515a2-4773-4653-86d1-8a5734c2ee45", "journal_readiness":"invalid", "incomplete_attempt":false, "projection_debt":false],
            ["state":"uninitialized", "journal_readiness":"ready"],
            ["state":"uninitialized", "journal_readiness":"ready", "store_uuid":"b3c515a2-4773-4653-86d1-8a5734c2ee45", "incomplete_attempt":false, "projection_debt":false],
            ["state":"uninitialized", "journal_readiness":"ready", "incomplete_attempt":false, "projection_debt":NSNull()],
            ["state":"ready", "store_uuid":"bad"], ["state":"unknown"]
        ] {
            var calls = [[String]]()
            let model = MaatDiagnosticRecordModel(uid: 501, reader: { args in
                calls.append(args); return MaatDiagnosticCorrelationFixture.reply(object)
            })
            let review = HorusLivenessReadiness(memory: model, currentFinding: { true })
            await review.inspect()
            XCTAssertEqual(review.stage, .unavailable, "\(object)")
            XCTAssertFalse(review.canReviewRepair); XCTAssertNil(review.initializationApproval)
            XCTAssertEqual(calls, [MaatDiagnosticRecordModel.inspectArguments])
        }
    }

    func testFailedOrCancelledInspectionOffersNoAction() async {
        for response in [MaatDiagnosticCorrelationFixture.lost,
                         SirsiEngine.JSONCommandRead(data: Data("bad".utf8), exitStatus: 0, timedOut: false, launchError: nil),
                         MaatDiagnosticCorrelationFixture.reply(["state":"uninitialized", "journal_readiness":"ready"], exit: 1)] {
            let memory = MaatDiagnosticRecordModel(uid: 501, reader: { _ in response })
            let review = HorusLivenessReadiness(memory: memory, currentFinding: { true })
            await review.inspect()
            XCTAssertEqual(review.stage, .unavailable)
            XCTAssertFalse(review.canReviewRepair); XCTAssertNil(review.initializationApproval)
        }
        let fixture = fixture(initialized: false)
        let memory = fixture.model(), review = HorusLivenessReadiness(memory: memory, currentFinding: { true })
        await review.inspect()
        let approval = review.initializationApproval
        review.cancel()
        if let approval { await review.initialize(approval) }
        XCTAssertFalse(review.canReviewRepair)
        XCTAssertFalse(fixture.calls.contains { $0.contains("--initialize-failure-memory") })
    }

    func testChangedFindingAndMemoryRefuseBeforeInitialization() async throws {
        let fixture = fixture(initialized: false)
        var current = true
        let memory = fixture.model(), review = HorusLivenessReadiness(memory: memory, currentFinding: { current })
        await review.inspect()
        let approval = try XCTUnwrap(review.initializationApproval)
        current = false
        await review.initialize(approval)
        XCTAssertFalse(review.canReviewRepair)
        XCTAssertFalse(fixture.calls.contains { $0.contains("--initialize-failure-memory") })
        current = true
        await review.inspect()
        let second = try XCTUnwrap(review.initializationApproval)
        fixture.initialized = true
        await review.initialize(second)
        XCTAssertFalse(fixture.calls.contains { $0.contains("--initialize-failure-memory") })
        XCTAssertTrue(review.message.contains("changed"))
    }

    func testFindingChangeDuringConfirmationInspectionBlocksSubmission() async throws {
        let fixture = fixture(initialized: false), previous = fixture.override
        var inspections = 0, current = true
        var release: CheckedContinuation<Void, Never>?
        fixture.override = { args in
            if args == MaatDiagnosticRecordModel.inspectArguments {
                inspections += 1
                if inspections == 2 { await withCheckedContinuation { release = $0 } }
            }
            return await previous?(args)
        }
        let memory = fixture.model(), review = HorusLivenessReadiness(memory: memory, currentFinding: { current })
        await review.inspect()
        let approval = try XCTUnwrap(review.initializationApproval)
        let pending = Task { await review.initialize(approval) }
        for _ in 0..<10_000 where release == nil { await Task.yield() }
        guard let release else { pending.cancel(); XCTFail("confirmation inspection did not start"); return }
        current = false
        release.resume(); await pending.value
        XCTAssertEqual(review.stage, .unavailable)
        XCTAssertTrue(review.message.contains("not submitted"))
        XCTAssertFalse(fixture.calls.contains { $0.contains("--initialize-failure-memory") })
        XCTAssertFalse(fixture.calls.contains { $0 == ["maat", "repair", "liveness-watch", "--confirm"] })
    }

    func testCancellationDuringInspectionCannotPublishLateApproval() async {
        let fixture = fixture(initialized: false)
        var release: CheckedContinuation<Void, Never>?
        fixture.override = { args in
            guard args == MaatDiagnosticRecordModel.inspectArguments else { return nil }
            await withCheckedContinuation { release = $0 }
            return MaatDiagnosticCorrelationFixture.reply(fixture.ready)
        }
        let memory = fixture.model(), review = HorusLivenessReadiness(memory: memory, currentFinding: { true })
        let pending = Task { await review.inspect() }
        for _ in 0..<10_000 where release == nil { await Task.yield() }
        guard let release else { pending.cancel(); XCTFail("inspection did not start"); return }
        review.cancel()
        release.resume(); await pending.value
        XCTAssertEqual(review.stage, .unavailable)
        XCTAssertNil(review.initializationApproval); XCTAssertFalse(review.canReviewRepair)
        XCTAssertFalse(fixture.calls.contains { $0.contains("--initialize-failure-memory") })
    }

    func testCancelDoesNotCancelAnotherViewsMemoryInspection() async {
        let fixture = fixture(), previous = fixture.override
        var release: CheckedContinuation<Void, Never>?
        fixture.override = { args in
            if args == MaatDiagnosticRecordModel.inspectArguments {
                await withCheckedContinuation { release = $0 }
            }
            return await previous?(args)
        }
        let memory = fixture.model(), review = HorusLivenessReadiness(memory: memory, currentFinding: { true })
        let other = Task { await memory.inspectForManagedAction() }
        for _ in 0..<10_000 where release == nil { await Task.yield() }
        guard let release else { other.cancel(); XCTFail("other inspection did not start"); return }
        await review.inspect()
        XCTAssertEqual(review.stage, .unavailable)
        review.cancel(); release.resume()
        let status = await other.value
        XCTAssertEqual(status?.state, "ready")
    }

    func testCancellationAfterInitializationSubmissionNeverReplaysOrClaimsOutcome() async throws {
        let fixture = fixture(initialized: false), previous = fixture.override
        var release: CheckedContinuation<Void, Never>?
        fixture.override = { args in
            if args.contains("--initialize-failure-memory") {
                await withCheckedContinuation { release = $0 }
                fixture.initialized = true // the canceled request may still have taken effect
                return MaatDiagnosticCorrelationFixture.reply(["status":"initialized", "store_uuid":fixture.store, "imported_incidents":false])
            }
            return await previous?(args)
        }
        let memory = fixture.model(), review = HorusLivenessReadiness(memory: memory, currentFinding: { true })
        await review.inspect()
        let approval = try XCTUnwrap(review.initializationApproval)
        let pending = Task { await review.initialize(approval) }
        for _ in 0..<10_000 where release == nil { await Task.yield() }
        guard let release else { pending.cancel(); XCTFail("initialization did not start"); return }
        review.cancel(); release.resume(); await pending.value
        XCTAssertEqual(review.stage, .unavailable)
        XCTAssertTrue(review.message.contains("outcome may be unknown"))
        XCTAssertFalse(review.canReviewRepair)
        await review.initialize(approval)
        XCTAssertEqual(fixture.calls.filter { $0.contains("--initialize-failure-memory") }.count, 1)
        XCTAssertFalse(fixture.calls.contains { $0 == ["maat", "repair", "liveness-watch", "--confirm"] })
    }

    func testCommandDisplayStripsColorWithoutChangingRetainedBytes() {
        let stderr = Data("\u{1b}[?25l\u{1b}]0;title\u{7}\u{1b}[31mfirst use required\u{1b}[0m".utf8)
        let receipt = CommandExecution(stderr: stderr, exitCode: 1, childState: .exitConfirmed)
        XCTAssertEqual(receipt.stderrData, stderr)
        XCTAssertTrue(receipt.displayText.contains("first use required"))
        XCTAssertFalse(receipt.displayText.contains("\u{1b}"))
        XCTAssertFalse(receipt.displayText.contains("?25l"))
        XCTAssertFalse(receipt.displayText.contains("0;title"))
    }

    func testStructuredResultDisplayStripsEscapesWithoutChangingReceiptOrCommand() throws {
        let red = "\u{1b}[31m", reset = "\u{1b}[0m"
        let source: [String: Any] = ["summary": red + "summary" + reset,
            "errors": [red + "error" + reset],
            "evidence": [["label": red + "label" + reset, "value": red + "value" + reset]],
            "next_actions": [["label": red + "action" + reset, "description": red + "detail" + reset,
                              "command": "sirsi test --confirm"]]]
        let bytes = try JSONSerialization.data(withJSONObject: source, options: [.sortedKeys])
        XCTAssertTrue(String(decoding: bytes, as: UTF8.self).contains("\\u001b"))
        let receipt = CommandExecution(stdout: bytes, exitCode: 1, childState: .exitConfirmed)
        let result = try XCTUnwrap(receipt.result)
        XCTAssertEqual(result.displaySummary, "summary")
        XCTAssertEqual(result.displayErrors, ["error"])
        XCTAssertEqual(result.evidence.first?.displayLabel, "label")
        XCTAssertEqual(result.evidence.first?.displayValue, "value")
        XCTAssertEqual(result.nextActions.first?.displayLabel, "action")
        XCTAssertEqual(result.nextActions.first?.displayDescription, "detail")
        XCTAssertEqual(result.nextActions.first?.command, "sirsi test --confirm")
        XCTAssertEqual(result.summary, red + "summary" + reset)
        XCTAssertEqual(receipt.stdoutData, bytes)
    }
}
