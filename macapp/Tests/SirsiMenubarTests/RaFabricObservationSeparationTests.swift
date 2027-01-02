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

    func testRaLabelsSeparateIndependentObservationFreshness() async throws {
        let now = try XCTUnwrap(pantheonObservationDate("2027-01-02T03:00:00Z"))
        let staleReply = try fabricReply(generated:"2027-01-02T02:29:00Z")
        var requested: [[String]] = []
        let staleStore = FabricProjectionStore {args in requested.append(args); return staleReply}
        await staleStore.load()
        let engine = SirsiEngine(fabricProjection:staleStore)
        engine.routerBoard = try JSONDecoder().decode(RouterBoard.self,from:Data(#"{"schema_version":"1.0.0","total_pending":7,"live_thread_count":2}"#.utf8))
        engine.routerReadAt = now.addingTimeInterval(-120)
        engine.routerReadError = "Ra refresh exceeded its 12-second read budget."
        XCTAssertFalse(engine.routerObservationIsCurrent(at:now))
        // Model a later successful router read; the separate FabricBoard stays untouched.
        engine.routerReadAt = now
        engine.routerReadError = nil
        XCTAssertEqual(requested, [["router","fabric","--json"]])
        XCTAssertNotEqual(FabricProjectionStore.arguments, SirsiEngine.routerBoardReadArguments)
        XCTAssertFalse(staleStore.current(at:now))
        XCTAssertEqual(staleStore.board?.generated_at, "2027-01-02T02:29:00Z")
        XCTAssertTrue(engine.routerObservationIsCurrent(at:now))
        XCTAssertTrue(staleStore.presentation(compact:true,at:now).attention.contains { $0.contains("Retained observation") })
        XCTAssertEqual(RaFabricView.routerSectionTitle(current:engine.routerObservationIsCurrent(at:now)), "ROUTER AND RELAY STATUS — CURRENT")
        XCTAssertTrue(RaFabricView.snapshotExplanation.contains("independently"))
        XCTAssertEqual(RaFabricView.routerRefreshLabel, "Refresh router and relay status")
        XCTAssertTrue(RaFabricView(engine:engine).engine.fabricProjection === staleStore)

        let freshReply = try fabricReply(generated:"2027-01-02T03:00:00Z")
        let freshStore = FabricProjectionStore {_ in freshReply}
        await freshStore.load()
        engine.routerReadAt = now.addingTimeInterval(-120)
        XCTAssertTrue(freshStore.current(at:now))
        XCTAssertFalse(engine.routerObservationIsCurrent(at:now))
        XCTAssertEqual(RaFabricView.routerSectionTitle(current:engine.routerObservationIsCurrent(at:now)), "ROUTER AND RELAY STATUS — LAST OBSERVATION")
    }
}
