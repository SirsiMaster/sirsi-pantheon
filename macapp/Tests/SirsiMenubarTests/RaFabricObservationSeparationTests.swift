import Foundation
import XCTest
@testable import SirsiMenubar

@MainActor final class RaFabricObservationSeparationTests: XCTestCase {
    private func fabricReply(generated: String) throws -> SirsiEngine.JSONCommandRead {
        let object: [String:Any] = [
            "work":["done":0,"open":3,"in_progress":0,"assigned_not_started":3,"stalled":0,"blocked":0,"total":3],
            "messages":["open":1,"stranded":0,"oldest_age_seconds":0], "lanes":[],
            "health":["ram_pct":NSNull(),"swap":NSNull(),"total_ram":NSNull(),"cpu_cores":NSNull(),"git_dirty":NSNull(),"engine":"unknown","engine_state":"unavailable","issues":[]],
            "activity":[], "activity_seeded":false, "runtime_available":true,
            "build":"fixture", "generated_at":generated
        ]
        return .init(data:try JSONSerialization.data(withJSONObject:object),exitStatus:0,timedOut:false,launchError:nil)
    }

    func testReadersKeepTheirOwnObservationsAndRelayEvidenceExpires() async throws {
        let now = Date()
        let stamp = ISO8601DateFormatter()
        let oldStamp = stamp.string(from: now.addingTimeInterval(-120))
        let freshStamp = stamp.string(from: now)
        var fabricReads: [[String]] = []
        var fabricResult = try fabricReply(generated: oldStamp)
        let store = FabricProjectionStore { args in
            fabricReads.append(args)
            return fabricResult
        }
        // No reads, even fallback reads, may touch the real host cache.
        let cacheURL = FileManager.default.temporaryDirectory
            .appendingPathComponent(UUID().uuidString).appendingPathComponent("router-board.json")
        let engine = SirsiEngine(fabricProjection: store, routerBoardURL: cacheURL)
        var routerReads: [[String]] = []
        let expiredRelay = """
        {"schema_version":"1.0.0","total_pending":7,"live_thread_count":2,
         "outbox":[{"agent":"fixture","unreadable":true,"observer_access":"service-private",
          "retry_state":"observed","retry_count":2,"retry_source":"relay-producer",
          "retry_started_at":"\(oldStamp)","retry_observed_at":"\(oldStamp)"}],
         "outbox_coverage":{"complete":true,"source":"relay-producer",
          "started_at":"\(oldStamp)","observed_at":"\(oldStamp)"}}
        """
        let routerReply = SirsiEngine.JSONCommandRead(data: Data(expiredRelay.utf8), exitStatus: 0, timedOut: false, launchError: nil)
        await store.load()
        XCTAssertNil(engine.routerBoard)
        XCTAssertNil(engine.routerReadAt)
        let oldFabric = try XCTUnwrap(store.board?.generated_at)
        XCTAssertFalse(store.current(at: now))

        let timedOut = await engine.loadRouterBoard(force: true, readJSON: { args in
            routerReads.append(args)
            return .init(data: Data(), exitStatus: nil, timedOut: true, launchError: nil)
        })
        XCTAssertFalse(timedOut)
        XCTAssertNil(engine.routerBoard)
        XCTAssertNotNil(engine.routerReadError)
        XCTAssertEqual(store.board?.generated_at, oldFabric)
        XCTAssertNil(store.error)

        let succeeded = await engine.loadRouterBoard(force: true, readJSON: { args in
            routerReads.append(args)
            return routerReply
        })
        XCTAssertTrue(succeeded)
        XCTAssertEqual(engine.routerBoard?.totalPending, 7)
        XCTAssertTrue(engine.routerObservationIsCurrent(at: Date()))
        XCTAssertFalse(try XCTUnwrap(engine.routerBoard?.outbox?.first).serviceObservationIsCurrent(at: Date()))
        XCTAssertFalse(try XCTUnwrap(engine.routerBoard?.outboxCoverage).isCurrent(at: Date()))
        XCTAssertTrue(engine.routerOutboxCoverageUnknown)
        XCTAssertEqual(engine.routerOutboxBlockers.count, 1)
        XCTAssertEqual(store.board?.generated_at, oldFabric)
        XCTAssertFalse(store.current(at: Date()))
        XCTAssertTrue(store.presentation(compact: true, at: Date()).attention.contains { $0.contains("Retained observation") })
        XCTAssertEqual(RaFabricView.routerSectionTitle(current: engine.routerObservationIsCurrent(at: Date())), "ROUTER BOARD — CURRENT OBSERVATION")

        let boardAt = try XCTUnwrap(engine.routerReadAt)
        fabricResult = try fabricReply(generated: freshStamp)
        await store.load()
        XCTAssertTrue(store.current(at: Date()))
        XCTAssertEqual(engine.routerReadAt, boardAt)
        XCTAssertEqual(engine.routerBoard?.totalPending, 7)
        XCTAssertNil(engine.routerReadError)
        XCTAssertFalse(try XCTUnwrap(engine.routerBoard?.outboxCoverage).isCurrent(at: Date()))
        let secondFailure = await engine.loadRouterBoard(force: true, readJSON: { args in
            routerReads.append(args)
            return .init(data: Data(), exitStatus: nil, timedOut: true, launchError: nil)
        })
        XCTAssertFalse(secondFailure)
        XCTAssertFalse(engine.routerObservationIsCurrent(at: Date()))
        XCTAssertEqual(engine.routerReadAt, boardAt)
        XCTAssertEqual(engine.routerBoard?.totalPending, 7)
        XCTAssertTrue(store.current(at: Date()))
        XCTAssertEqual(store.board?.generated_at, freshStamp)
        XCTAssertEqual(fabricReads, [FabricProjectionStore.arguments, FabricProjectionStore.arguments])
        XCTAssertEqual(routerReads, [SirsiEngine.routerBoardReadArguments, SirsiEngine.routerBoardReadArguments, SirsiEngine.routerBoardReadArguments])
        XCTAssertNotEqual(FabricProjectionStore.arguments, SirsiEngine.routerBoardReadArguments)
        XCTAssertEqual(RaFabricView.routerSectionTitle(current: false), "ROUTER BOARD — LAST OBSERVATION")
        XCTAssertTrue(RaFabricView.snapshotExplanation.contains("Relay evidence has its own freshness"))
        XCTAssertEqual(RaFabricView.routerRefreshLabel, "Refresh router board")
        XCTAssertTrue(RaFabricView(engine: engine).engine.fabricProjection === store)
    }
}
