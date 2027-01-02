import Foundation
import XCTest
@testable import SirsiMenubar

private actor ThreadReadGate {
    private var started: CheckedContinuation<Void, Never>?
    private var result: CheckedContinuation<SirsiEngine.JSONCommandRead, Never>?
    private(set) var calls = 0

    func read() async -> SirsiEngine.JSONCommandRead {
        calls += 1
        started?.resume()
        started = nil
        return await withCheckedContinuation { result = $0 }
    }

    func waitUntilStarted() async {
        if calls > 0 { return }
        await withCheckedContinuation { started = $0 }
    }

    func finish(_ read: SirsiEngine.JSONCommandRead) {
        result?.resume(returning: read)
        result = nil
    }
}

private actor ThreadAnswerGate {
    private var started: CheckedContinuation<Void, Never>?
    private var result: CheckedContinuation<String, Never>?
    private var didStart = false

    func answer() async -> String {
        didStart = true
        started?.resume()
        started = nil
        return await withCheckedContinuation { result = $0 }
    }
    func waitUntilStarted() async {
        if didStart { return }
        await withCheckedContinuation { started = $0 }
    }
    func finish() { result?.resume(returning: "fixture answer"); result = nil }
}

@MainActor final class ThreadRosterReadTests: XCTestCase {
    private func read(_ text: String, exit: Int32? = 0, timedOut: Bool = false,
                      error: String? = nil, unknown: Bool = false) -> SirsiEngine.JSONCommandRead {
        SirsiEngine.JSONCommandRead(data: Data(text.utf8), exitStatus: exit, timedOut: timedOut,
                                    launchError: error, childExitUnknown: unknown)
    }

    func testFailedReadClearsCountAndRosterAndRecoveryDistinguishesEmpty() async {
        let engine = SirsiEngine()
        let row = #"[{"idle_seconds":5,"stale":false,"thread":{"agent_id":"fixture","surface":"test","status":"active"}}]"#
        XCTAssertFalse(engine.threadsHasSnapshot)
        engine.applyThreadRead(read(row))
        XCTAssertTrue(engine.threadsHasSnapshot)
        XCTAssertFalse(engine.threadsReadError)
        XCTAssertEqual(engine.threadsTotal, 1)
        XCTAssertEqual(engine.threadRoster.map(\.agent), ["fixture"])

        engine.applyThreadRead(read("[]", exit: 1))
        XCTAssertFalse(engine.threadsHasSnapshot)
        XCTAssertTrue(engine.threadsReadError)
        XCTAssertEqual(engine.threadsTotal, 0)
        XCTAssertTrue(engine.threadRoster.isEmpty)
        let answer = await engine.askAboutThreads("status?")
        XCTAssertTrue(answer.text.contains("unavailable"))
        XCTAssertNil(answer.observationGeneration)

        engine.applyThreadRead(read("[]"))
        XCTAssertTrue(engine.threadsHasSnapshot)
        XCTAssertFalse(engine.threadsReadError)
        XCTAssertEqual(engine.threadsTotal, 0)
        XCTAssertTrue(engine.threadRoster.isEmpty)
    }

    func testIncompleteAndMalformedReadsAreUnavailable() {
        for read in [read("not-json"), read("[]", exit: nil, timedOut: true),
                     read("[]", exit: nil, error: "launch failed"),
                     read("[]", exit: 0, unknown: true)] {
            let engine = SirsiEngine()
            engine.applyThreadRead(read)
            XCTAssertFalse(engine.threadsHasSnapshot)
            XCTAssertTrue(engine.threadsReadError)
            XCTAssertEqual(engine.threadsTotal, 0)
        }
    }

    func testThreadTimingRejectsFutureAndOutOfRangeWithoutHidingSkew() async {
        let engine = SirsiEngine()
        func row(_ idle: String) -> String {
            #"[{"idle_seconds":\#(idle),"stale":false,"thread":{"agent_id":"fixture","surface":"test","status":"active"}}]"#
        }
        for value in ["0", "5.25", "9223372036"] {
            engine.applyThreadRead(read(row(value)))
            XCTAssertTrue(engine.threadsHasSnapshot, "valid idle \(value)")
            XCTAssertNil(engine.threadsReadMessage)
        }
        for value in ["-0.25", "1e100", "-1e100", "9223372036.9", "9223372038"] {
            engine.applyThreadRead(read(row(value)))
            XCTAssertFalse(engine.threadsHasSnapshot, "invalid idle \(value)")
            XCTAssertTrue(engine.threadsReadError)
            XCTAssertTrue(engine.threadsReadMessage?.contains("timing") == true)
            XCTAssertEqual(engine.threadsTotal, 0)
            XCTAssertTrue(engine.threadRoster.isEmpty)
            let answer = await engine.askAboutThreads("status?")
            XCTAssertTrue(answer.text.contains("unavailable"))
            XCTAssertNil(answer.observationGeneration)
        }
    }

    func testCanceledCallerDoesNotCancelSharedReadOrLoseJoiningRefresh() async {
        let engine = SirsiEngine()
        let gate = ThreadReadGate()
        engine.applyThreadRead(read("[]"))
        let first = Task { await engine.loadThreads(using: { await gate.read() }) }
        await gate.waitUntilStarted()
        var joined = false
        let second = Task {
            joined = true
            await engine.loadThreads(using: { await gate.read() })
        }
        for _ in 0..<1000 {
            if joined { break }
            await Task.yield()
        }
        if !joined {
            await gate.finish(read("[]"))
            XCTFail("second refresh did not start")
            return
        }
        first.cancel()
        await gate.finish(read("[]"))
        await first.value
        await second.value
        let calls = await gate.calls
        XCTAssertEqual(calls, 1)
        XCTAssertTrue(engine.threadsHasSnapshot)
        XCTAssertFalse(engine.threadsReadError)
        XCTAssertFalse(engine.threadsLoading)
    }

    func testAskContextNeverSubstitutesUnverifiedBoardCount() {
        XCTAssertEqual(SirsiEngine.threadContextLines(rosterCount: nil),
                       ["Thread roster live count: unavailable"])
        XCTAssertEqual(SirsiEngine.threadContextLines(rosterCount: 2), ["Thread roster live count: 2"])
    }

    func testThreadAnswerLabelsEarlierObservation() {
        XCTAssertNil(ThreadsView.answerContextLabel(answerGeneration: 3, currentGeneration: 3, answerHadSnapshot: true, hasSnapshot: true))
        XCTAssertTrue(ThreadsView.answerContextLabel(answerGeneration: 3, currentGeneration: 4, answerHadSnapshot: true, hasSnapshot: true)?.contains("checked again") == true)
        XCTAssertTrue(ThreadsView.answerContextLabel(answerGeneration: 3, currentGeneration: 4, answerHadSnapshot: true, hasSnapshot: false)?.contains("unavailable") == true)
        XCTAssertNil(ThreadsView.answerContextLabel(answerGeneration: 3, currentGeneration: 4, answerHadSnapshot: false, hasSnapshot: true))
        XCTAssertEqual(ThreadsView.answerText("old unavailable", answerGeneration: 3, currentGeneration: 4, answerHadSnapshot: false),
                       "Thread status was checked again. Ask again for the latest result.")
        XCTAssertEqual(ThreadsView.answerText("model failure", answerGeneration: 3, currentGeneration: 4, answerHadSnapshot: true), "model failure")
    }

    func testAnswerCarriesSnapshotCapturedAtActualRequest() async {
        let engine = SirsiEngine()
        let gate = ThreadAnswerGate()
        engine.applyThreadRead(read("[]"))
        let firstGeneration = engine.threadsReadGeneration
        let answer = Task { await engine.askAboutThreads("status?", run: { _, _ in await gate.answer() }) }
        await gate.waitUntilStarted()
        engine.applyThreadRead(read("[]", exit: 1))
        await gate.finish()
        let response = await answer.value
        XCTAssertEqual(response.observationGeneration, firstGeneration)
        XCTAssertEqual(response.text, "fixture answer")
        XCTAssertTrue(ThreadsView.answerContextLabel(answerGeneration: response.requestGeneration,
                                                     currentGeneration: engine.threadsReadGeneration,
                                                     answerHadSnapshot: response.observationGeneration != nil,
                                                     hasSnapshot: engine.threadsHasSnapshot)?.contains("unavailable") == true)
        let unavailable = await engine.askAboutThreads("status?")
        XCTAssertNil(unavailable.observationGeneration)
        XCTAssertNil(ThreadsView.answerContextLabel(answerGeneration: unavailable.requestGeneration,
                                                    currentGeneration: engine.threadsReadGeneration,
                                                    answerHadSnapshot: false,
                                                    hasSnapshot: true))
        engine.applyThreadRead(read("[]"))
        XCTAssertEqual(ThreadsView.answerText(unavailable.text, answerGeneration: unavailable.requestGeneration,
                                              currentGeneration: engine.threadsReadGeneration,
                                              answerHadSnapshot: false),
                       "Thread status was checked again. Ask again for the latest result.")
    }
}
