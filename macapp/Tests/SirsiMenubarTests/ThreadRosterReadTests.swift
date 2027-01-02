import Foundation
import XCTest
@testable import SirsiMenubar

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
        XCTAssertTrue(answer.contains("unavailable"))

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
}
