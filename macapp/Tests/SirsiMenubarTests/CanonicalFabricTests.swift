import SwiftUI
import XCTest
import Combine
@testable import SirsiMenubar

@MainActor final class CanonicalFabricTests: XCTestCase {
    private let at = "2026-10-25T12:00:00Z"
    private func fixture() -> [String:Any] {
        ["work":["done":0,"open":0,"in_progress":0,"assigned_not_started":0,"stalled":0,"blocked":0,"total":0],
         "messages":["open":0,"stranded":0,"oldest_age_seconds":0],"lanes":[],
         "health":["ram_pct":NSNull(),"swap":NSNull(),"total_ram":NSNull(),"cpu_cores":NSNull(),"git_dirty":NSNull(),"engine":"unknown","engine_state":"unavailable","issues":[]],
         "activity":[],"activity_seeded":false,"runtime_available":true,"build":"fixture","generated_at":at]
    }
    private func reply(_ object: [String:Any], exit: Int32 = 0) throws -> SirsiEngine.JSONCommandRead {
        .init(data:try JSONSerialization.data(withJSONObject:object),exitStatus:exit,timedOut:false,launchError:nil)
    }
    func testKnownEmptyAndUnavailableRetainDistinctTruthAndLastGood() async throws {
        let good = try reply(fixture()), failed = try reply(fixture(),exit:1)
        var calls = 0
        let store = FabricProjectionStore {args in
            XCTAssertEqual(args,["router","fabric","--json"]); calls += 1
            return calls == 1 ? good : failed
        }
        await store.load()
        XCTAssertEqual(store.board?.work.total,0); XCTAssertNil(store.board?.health.swap)
        XCTAssertNil(store.board?.health.ram_pct); XCTAssertNil(store.error)
        XCTAssertTrue(store.current(at:try XCTUnwrap(pantheonObservationDate(at)).addingTimeInterval(1)))
        XCTAssertFalse(store.board?.activity_seeded ?? true)
        await store.load()
        XCTAssertNotNil(store.error); XCTAssertEqual(store.board?.generated_at,at)
        XCTAssertFalse(store.current(at:try XCTUnwrap(pantheonObservationDate(at)).addingTimeInterval(1)))
        XCTAssertEqual(calls,2); XCTAssertFalse(store.loading)
    }
    func testMalformedOrIncompleteProjectionIsUnavailableNotEmpty() async throws {
        var object = fixture(); object.removeValue(forKey:"messages")
        let bad = try reply(object)
        let store = FabricProjectionStore {_ in bad}
        await store.load(); XCTAssertNil(store.board); XCTAssertNotNil(store.error)
        object = fixture(); object["work"] = ["total":-1]
        let malformed = try reply(object)
        let other = FabricProjectionStore {_ in malformed};await other.load()
        XCTAssertNil(other.board);XCTAssertNotNil(other.error)
    }
    func testInitialReadIsLoadingRatherThanAnUnavailableVerdict() async throws {
        let failed = try reply(fixture(), exit: 1)
        var held: CheckedContinuation<SirsiEngine.JSONCommandRead, Never>?
        let store = FabricProjectionStore { _ in await withCheckedContinuation { held = $0 } }
        XCTAssertTrue(store.awaitingFirstObservation)
        XCTAssertEqual(store.presentation(compact: false, at: Date()).attention, ["No fabric observation received yet"])
        let task = Task { @MainActor in await store.load() }
        for _ in 0..<1000 where held == nil { await Task.yield() }
        guard let continuation = held else {
            task.cancel()
            XCTFail("Fabric reader did not start")
            return
        }
        XCTAssertTrue(store.initialReadInProgress)
        XCTAssertEqual(store.presentation(compact: false, at: Date()).attention,
                       ["Reading fabric — no observation received yet"])
        continuation.resume(returning: failed); held = nil; await task.value
        XCTAssertFalse(store.initialReadInProgress)
        XCTAssertFalse(store.awaitingFirstObservation)
        XCTAssertNotNil(store.error)
        XCTAssertTrue(store.presentation(compact: false, at: Date()).attention.contains { $0.contains("unavailable") })
    }
    private func waitUntil(_ condition: () -> Bool) async -> Bool {
        for _ in 0..<1000 {
            if condition() { return true }
            await Task.yield()
        }
        return condition()
    }
    func testCancellationBeforePublicationCannotPublishBoardOrError() async throws {
        let good = try reply(fixture()), failed = try reply(fixture(), exit: 1)
        for result in [good, failed] {
            var gate: CheckedContinuation<Void, Never>?
            let store = FabricProjectionStore(read: { _ in result }, beforePublication: {
                await withCheckedContinuation { gate = $0 }
            })
            let caller = Task { @MainActor in await store.load() }
            guard await waitUntil({ gate != nil }), let continuation = gate else {
                caller.cancel(); if let pending = gate {gate = nil; pending.resume()}
                XCTFail("publication gate not reached"); return
            }
            await Task.detached {caller.cancel()}.value
            await caller.value
            gate = nil; continuation.resume()
            let settled = await waitUntil({ !store.loading })
            XCTAssertTrue(settled)
            XCTAssertNil(store.board)
            XCTAssertNil(store.error)
            XCTAssertEqual(store.waitingReadCount, 0)
        }
    }
    func testSurvivingCallerStillReceivesResultAtPublicationBoundary() async throws {
        let good = try reply(fixture())
        var gate: CheckedContinuation<Void, Never>?
        var reads = 0
        let store = FabricProjectionStore(read: { _ in reads += 1; return good }, beforePublication: {
            await withCheckedContinuation { gate = $0 }
        })
        let owner = Task { @MainActor in await store.load() }
        guard await waitUntil({ gate != nil }), let continuation = gate else {
            owner.cancel(); if let pending = gate {gate = nil; pending.resume()}
            XCTFail("publication gate not reached"); return
        }
        let survivor = Task { @MainActor in await store.load() }
        guard await waitUntil({ store.waitingReadCount == 2 }) else {
            owner.cancel(); survivor.cancel(); gate = nil; continuation.resume()
            XCTFail("survivor did not join"); return
        }
        await Task.detached {owner.cancel()}.value
        await owner.value
        gate = nil; continuation.resume()
        await survivor.value
        XCTAssertEqual(reads, 1)
        XCTAssertEqual(store.board?.generated_at, at)
        XCTAssertNil(store.error)
        XCTAssertEqual(store.waitingReadCount, 0)
    }
    func testObserverCanCancelBeforePublicationWithoutDeadlock() async throws {
        let good = try reply(fixture())
        var gate: CheckedContinuation<Void, Never>?
        let store = FabricProjectionStore(read: { _ in good }, beforePublication: {
            await withCheckedContinuation { gate = $0 }
        })
        var armed = false
        var caller: Task<Void, Never>?
        let observation = store.objectWillChange.sink { _ in
            MainActor.assumeIsolated { if armed {caller?.cancel()} }
        }
        caller = Task { @MainActor in await store.load() }
        guard await waitUntil({ gate != nil }), let continuation = gate else {
            caller?.cancel(); if let pending = gate {gate = nil; pending.resume()}
            XCTFail("publication gate not reached"); return
        }
        armed = true
        gate = nil; continuation.resume()
        await caller?.value
        let settled = await waitUntil({ !store.loading })
        XCTAssertTrue(settled)
        XCTAssertNil(store.board); XCTAssertNil(store.error)
        withExtendedLifetime(observation) {}
    }
    func testCancelledReadCannotPublishLateFabricOrLeaveLoading() async throws {
        let good = try reply(fixture())
        var held: CheckedContinuation<SirsiEngine.JSONCommandRead, Never>?
        var reads = 0
        let store = FabricProjectionStore { _ in
            reads += 1
            return await withCheckedContinuation { held = $0 }
        }
        let owner = Task { @MainActor in await store.load() }
        guard await waitUntil({ held != nil }) else {owner.cancel(); XCTFail("reader did not start"); return}
        owner.cancel(); await owner.value
        XCTAssertEqual(store.waitingReadCount, 0)
        XCTAssertTrue(store.loading, "the store owns the one bounded read until it settles")
        guard let continuation = held else {XCTFail("missing read"); return}
        held = nil; continuation.resume(returning: good)
        let settled = await waitUntil({ !store.loading })
        XCTAssertTrue(settled)
        XCTAssertEqual(reads, 1)
        XCTAssertNil(store.board); XCTAssertNil(store.error)
        XCTAssertTrue(store.awaitingFirstObservation)
    }
    func testSurvivingCallerReceivesSingleReadAfterOwnerIsCancelled() async throws {
        let good = try reply(fixture())
        var held: CheckedContinuation<SirsiEngine.JSONCommandRead, Never>?
        var reads = 0
        let store = FabricProjectionStore { _ in
            reads += 1
            return await withCheckedContinuation { held = $0 }
        }
        let owner = Task { @MainActor in await store.load() }
        guard await waitUntil({ held != nil }) else {owner.cancel(); XCTFail("reader did not start"); return}
        let survivor = Task { @MainActor in await store.load() }
        guard await waitUntil({ store.waitingReadCount == 2 }), let continuation = held else {
            survivor.cancel(); owner.cancel(); if let pending = held {held = nil; pending.resume(returning: good)}
            XCTFail("survivor did not join"); return
        }
        owner.cancel(); await owner.value
        XCTAssertEqual(store.waitingReadCount, 1)
        XCTAssertNil(store.board)
        held = nil; continuation.resume(returning: good)
        await survivor.value
        XCTAssertEqual(reads, 1)
        XCTAssertEqual(store.board?.generated_at, at)
        XCTAssertNil(store.error); XCTAssertFalse(store.loading)
        XCTAssertEqual(store.waitingReadCount, 0)
    }
    func testMultipleSurvivorsShareOneRead() async throws {
        let good = try reply(fixture())
        var held: CheckedContinuation<SirsiEngine.JSONCommandRead, Never>?
        var reads = 0
        let store = FabricProjectionStore { _ in
            reads += 1
            return await withCheckedContinuation { held = $0 }
        }
        let owner = Task { @MainActor in await store.load() }
        guard await waitUntil({ held != nil }) else {owner.cancel(); XCTFail("reader did not start"); return}
        let first = Task { @MainActor in await store.load() }
        let second = Task { @MainActor in await store.load() }
        guard await waitUntil({ store.waitingReadCount == 3 }), let continuation = held else {
            first.cancel(); second.cancel(); owner.cancel(); if let pending = held {held = nil; pending.resume(returning: good)}
            XCTFail("survivors did not join"); return
        }
        owner.cancel(); await owner.value
        XCTAssertEqual(store.waitingReadCount, 2)
        held = nil; continuation.resume(returning: good)
        await first.value; await second.value
        XCTAssertEqual(reads, 1)
        XCTAssertEqual(store.board?.generated_at, at)
        XCTAssertEqual(store.waitingReadCount, 0); XCTAssertFalse(store.loading)
    }
    func testNewCallerJoinsReadAfterSoleCallerCancels() async throws {
        let good = try reply(fixture())
        var held: CheckedContinuation<SirsiEngine.JSONCommandRead, Never>?
        var reads = 0
        let store = FabricProjectionStore { _ in
            reads += 1
            return await withCheckedContinuation { held = $0 }
        }
        let owner = Task { @MainActor in await store.load() }
        guard await waitUntil({ held != nil }), let continuation = held else {owner.cancel(); XCTFail("reader did not start"); return}
        owner.cancel(); await owner.value
        XCTAssertTrue(store.loading)
        let newcomer = Task { @MainActor in await store.load() }
        guard await waitUntil({ store.waitingReadCount == 1 }) else {
            newcomer.cancel(); held = nil; continuation.resume(returning: good)
            XCTFail("new caller did not join the in-flight read"); return
        }
        held = nil; continuation.resume(returning: good)
        await newcomer.value
        XCTAssertEqual(reads, 1); XCTAssertEqual(store.board?.generated_at, at)
        XCTAssertEqual(store.waitingReadCount, 0); XCTAssertFalse(store.loading)
    }
    func testCancelledWaiterDoesNotCancelOwnerOrLeak() async throws {
        let good = try reply(fixture())
        var held: CheckedContinuation<SirsiEngine.JSONCommandRead, Never>?
        var reads = 0
        let store = FabricProjectionStore { _ in
            reads += 1
            return await withCheckedContinuation { held = $0 }
        }
        let owner = Task { @MainActor in await store.load() }
        guard await waitUntil({ held != nil }) else {owner.cancel(); XCTFail("reader did not start"); return}
        let waiter = Task { @MainActor in await store.load() }
        guard await waitUntil({ store.waitingReadCount == 2 }), let continuation = held else {
            waiter.cancel(); owner.cancel(); if let pending = held {held = nil; pending.resume(returning: good)}
            XCTFail("waiter did not join"); return
        }
        waiter.cancel(); await waiter.value
        XCTAssertEqual(store.waitingReadCount, 1); XCTAssertTrue(store.loading)
        held = nil; continuation.resume(returning: good); await owner.value
        XCTAssertEqual(reads, 1); XCTAssertEqual(store.board?.generated_at, at)
    }
    func testConcurrentFailureIsSharedWithoutRetry() async throws {
        let failed = try reply(fixture(), exit: 1)
        var held: CheckedContinuation<SirsiEngine.JSONCommandRead, Never>?
        var reads = 0
        let store = FabricProjectionStore { _ in
            reads += 1
            return await withCheckedContinuation { held = $0 }
        }
        let owner = Task { @MainActor in await store.load() }
        guard await waitUntil({ held != nil }) else {owner.cancel(); XCTFail("reader did not start"); return}
        let waiter = Task { @MainActor in await store.load() }
        guard await waitUntil({ store.waitingReadCount == 2 }), let continuation = held else {
            waiter.cancel(); owner.cancel(); if let pending = held {held = nil; pending.resume(returning: failed)}
            XCTFail("waiter did not join"); return
        }
        held = nil; continuation.resume(returning: failed)
        await owner.value; await waiter.value
        XCTAssertEqual(reads, 1); XCTAssertNil(store.board); XCTAssertNotNil(store.error)
        XCTAssertEqual(store.waitingReadCount, 0); XCTAssertFalse(store.loading)
    }
    func testCancelledOwnerFailureRetainsEarlierBoard() async throws {
        let good = try reply(fixture()), failed = try reply(fixture(), exit: 1)
        var reads = 0
        var held: CheckedContinuation<SirsiEngine.JSONCommandRead, Never>?
        let store = FabricProjectionStore { _ in
            reads += 1
            if reads == 1 { return good }
            return await withCheckedContinuation { held = $0 }
        }
        await store.load()
        let owner = Task { @MainActor in await store.load() }
        guard await waitUntil({ held != nil }) else {owner.cancel(); XCTFail("refresh did not start"); return}
        let survivor = Task { @MainActor in await store.load() }
        guard await waitUntil({ store.waitingReadCount == 2 }), let continuation = held else {
            survivor.cancel(); owner.cancel(); if let pending = held {held = nil; pending.resume(returning: good)}
            XCTFail("survivor did not join"); return
        }
        owner.cancel(); await owner.value
        held = nil; continuation.resume(returning: failed)
        await survivor.value
        XCTAssertEqual(reads, 2); XCTAssertEqual(store.board?.generated_at, at); XCTAssertNotNil(store.error)
        XCTAssertTrue(store.presentation(compact: true, at: Date()).attention.contains { $0.contains("Retained observation") })
        XCTAssertEqual(store.waitingReadCount, 0); XCTAssertFalse(store.loading)
    }
    func testUnknownChildExitBlocksFurtherReadsAfterCancellation() async throws {
        let unknown = SirsiEngine.JSONCommandRead(data: Data(), exitStatus: nil, timedOut: true,
                                                   launchError: "unknown exit", childExitUnknown: true)
        var held: CheckedContinuation<SirsiEngine.JSONCommandRead, Never>?
        var reads = 0
        let store = FabricProjectionStore { _ in
            reads += 1
            return await withCheckedContinuation { held = $0 }
        }
        let owner = Task { @MainActor in await store.load() }
        guard await waitUntil({ held != nil }), let continuation = held else {owner.cancel(); XCTFail("reader did not start"); return}
        owner.cancel(); await owner.value
        held = nil; continuation.resume(returning: unknown)
        let settled = await waitUntil({ !store.loading })
        XCTAssertTrue(settled)
        XCTAssertNil(store.board); XCTAssertNil(store.error)
        await store.load()
        XCTAssertEqual(reads, 1); XCTAssertFalse(store.canRefresh)
        XCTAssertTrue(store.presentation(compact: true, at: Date()).attention.contains { $0.contains("may still be running") })
    }
    func testJSONReadPreservesUnknownChildExit() {
        XCTAssertTrue(CommandExecution(timedOut: true, childState: .exitUnknown).jsonRead.childExitUnknown)
        XCTAssertFalse(CommandExecution(exitCode: 0, childState: .exitConfirmed).jsonRead.childExitUnknown)
    }
    func testUnknownExitMakesEarlierBoardRetainedEvenWithoutWaiters() async throws {
        let good = try reply(fixture())
        let unknown = SirsiEngine.JSONCommandRead(data: Data(), exitStatus: nil, timedOut: true,
                                                   launchError: "unknown exit", childExitUnknown: true)
        var held: CheckedContinuation<SirsiEngine.JSONCommandRead, Never>?
        var reads = 0
        let store = FabricProjectionStore { _ in
            reads += 1
            if reads == 1 {return good}
            return await withCheckedContinuation {held = $0}
        }
        await store.load()
        let now = try XCTUnwrap(pantheonObservationDate(at)).addingTimeInterval(1)
        XCTAssertTrue(store.current(at: now))
        let owner = Task { @MainActor in await store.load() }
        guard await waitUntil({ held != nil }), let continuation = held else {owner.cancel(); XCTFail("reader did not start"); return}
        owner.cancel(); await owner.value
        held = nil; continuation.resume(returning: unknown)
        let settled = await waitUntil({ !store.loading })
        XCTAssertTrue(settled)
        XCTAssertEqual(store.board?.generated_at, at)
        XCTAssertFalse(store.current(at: now))
        XCTAssertTrue(store.presentation(compact: true, at: now).attention.contains { $0.contains("may still be running") })
        XCTAssertFalse(store.canRefresh)
        XCTAssertEqual(reads, 2)
    }
    func testEngineOwnsOneCanonicalProjectionForCompactAndFullNativeViews() throws {
        var reads=0
        let store=FabricProjectionStore {_ in reads+=1;return .init(data:Data(),exitStatus:1,timedOut:false,launchError:nil)}
        let engine=SirsiEngine(fabricProjection:store)
        let compact=CanonicalFabricView(store:engine.fabricProjection,compact:true)
        let full=CanonicalFabricView(store:engine.fabricProjection)
        let fleet=FleetView(engine:engine)
        XCTAssertTrue(compact.store === store);XCTAssertTrue(full.store === store)
        XCTAssertTrue(fleet.engine.fabricProjection === store);XCTAssertEqual(reads,0,"Constructing projections must not run the CLI")
    }
    func testActualGoEndpointFabricWireFeedsNativeWithoutReaggregation() async throws {
        guard let path=ProcessInfo.processInfo.environment["PANTHEON_TEST_FABRIC_WIRE_OUTPUT"] else {
            throw XCTSkip("Main must supply actual Go endpoint fixture output")
        }
        let data=try Data(contentsOf:URL(fileURLWithPath:path));XCTAssertLessThanOrEqual(data.count,8*1024*1024)
        let store=FabricProjectionStore {_ in .init(data:data,exitStatus:0,timedOut:false,launchError:nil)}
        await store.load();let board=try XCTUnwrap(store.board)
        XCTAssertEqual(board.work.total,2);XCTAssertEqual(board.messages.open,1)
        XCTAssertEqual(board.headlineLines,["Completed / in flight: 1 / 1 tasks","In progress / assigned: 1 / 0 tasks","Stalled / blocked: 0 / 0 tasks","Messages pending: 1 inbox messages · 0 stranded"])
        XCTAssertEqual(board.health.swap,0);XCTAssertEqual(board.health.engine,"inert-engine")
        XCTAssertEqual(board.activity.count,1);XCTAssertEqual(board.activity[0].from,"pending");XCTAssertEqual(board.activity[0].to,"in-progress")
        XCTAssertEqual(board.lanes.first?.state,"IDLE_WITH_WORK");XCTAssertEqual(board.lanes.first?.state_label,"IDLE with work")
        XCTAssertEqual(board.lanes.first?.role,"warn")
        XCTAssertEqual(board.headlineRoleTokens.compactMap{$0},["ok","gold","warn","ink2"])
        let raw = try XCTUnwrap(JSONSerialization.jsonObject(with:data) as? [String:Any])
        let presentation = try XCTUnwrap(raw["presentation"] as? [String:Any])
        let palette = try XCTUnwrap(presentation["palette"] as? [String:[String:String]])
        XCTAssertEqual(board.roleHex("ok",dark:true),palette["ok"]?["dark"])
        XCTAssertEqual(board.roleHex("warn",dark:false),palette["warn"]?["light"])
        XCTAssertTrue(board.activity_seeded);XCTAssertTrue(board.runtime_available)
    }
    func testCompactUsesVisibleBoundedAttentionAndSameStoreDetail() async throws {
        var object = fixture()
        object["runtime_available"] = false
        var health = try XCTUnwrap(object["health"] as? [String:Any])
        health["issues"] = ["swap observation unavailable"]
        object["health"] = health
        let good = try reply(object), failed = try reply(object,exit:1)
        var calls = 0
        let store = FabricProjectionStore {_ in calls += 1;return calls == 1 ? good : failed}
        let now = try XCTUnwrap(pantheonObservationDate(at))
        await store.load()
        let compact = store.presentation(compact:true,at:now)
        XCTAssertTrue(compact.attention.contains("Runtime classification unavailable"))
        XCTAssertTrue(compact.attention.contains("swap observation unavailable"))
        XCTAssertFalse(compact.showsDetails);XCTAssertTrue(compact.offersDetail)
        XCTAssertTrue(store.presentation(compact:false,at:now).showsDetails)
        await store.load()
        let retained = store.presentation(compact:true,at:now)
        XCTAssertTrue(retained.attention.contains { $0.contains("refresh unavailable") })
        XCTAssertTrue(retained.attention.contains { $0.contains("Retained observation") })
        XCTAssertEqual(store.board?.generated_at,at)
        let emptyReply = try reply(fixture())
        let empty = FabricProjectionStore {_ in emptyReply};await empty.load()
        XCTAssertEqual(empty.presentation(compact:true,at:now).attention,["No attention entries supplied; absence is not a host-health verdict"])
        XCTAssertFalse(empty.presentation(compact:true,at:now).showsDetails)
    }

    func testCompactDetailActionUsesScrollableBackDestinationAndRetainsOrigin() async throws {
        var object = fixture()
        object["lanes"] = (0..<300).map {i in
            ["agent":"fixture-\(i)","state":"UNKNOWN","state_label":"Runtime unavailable",
             "open":0,"active":0,"stalled":0,"blocked":0] as [String:Any]
        }
        let result = try reply(object)
        var reads = 0
        let store = FabricProjectionStore {_ in reads += 1;return result}
        await store.load()
        let compact = CanonicalFabricView(store:store,compact:true)
        let navigation = Nav()
        navigation.push(compact)
        let origin = try XCTUnwrap(navigation.stack.last?.id)
        // Execute the exact handler installed on the compact Button, not a
        // parallel destination. Merely constructing/pushing must not read again.
        let detail = compact.openDetail(in:navigation)
        XCTAssertEqual(navigation.stack.count,2)
        XCTAssertTrue(detail.store === store);XCTAssertTrue(detail.content.store === store)
        XCTAssertFalse(detail.content.compact)
        XCTAssertEqual(detail.content.store.board?.lanes.count,300)
        let structure = String(reflecting:type(of:detail.body))
        XCTAssertTrue(structure.contains("BackBar"),"pushed detail must contain the existing Back control")
        XCTAssertTrue(structure.contains("ScrollView<"),"full content/refresh/provenance must be in the scroll container")
        XCTAssertTrue(structure.contains("CanonicalFabricView"))
        XCTAssertEqual(reads,1)
        // This is the existing BackBar's action on the actual custom Nav stack.
        navigation.pop()
        XCTAssertEqual(navigation.stack.count,1);XCTAssertEqual(navigation.stack.last?.id,origin)
        XCTAssertEqual(store.board?.generated_at,at);XCTAssertEqual(store.board?.lanes.count,300)
        XCTAssertEqual(reads,1)
    }

    func testFabricSemanticRolesUseSuppliedBrandPaletteAndRejectUnknownColor() throws {
        var object=fixture()
        let supplied: [String:Any] = ["headlines":["completed":"ok","progress":"gold","stalled":"warn","messages":"ink2"],
                                     "palette":["ok":["dark":"#2bd29b","light":"#0f7a54"],"warn":["dark":"#e0913a","light":"#9a5f14"]]]
        object["presentation"]=supplied
        let data=try JSONSerialization.data(withJSONObject:object)
        let board=try JSONDecoder().decode(CanonicalFabricBoard.self,from:data)
        XCTAssertEqual(board.headlineRoleTokens.compactMap{$0},["ok","gold","warn","ink2"])
        XCTAssertEqual(board.roleHex("ok",dark:true),"#2bd29b")
        XCTAssertEqual(board.roleHex("ok",dark:false),"#0f7a54")
        XCTAssertNil(board.roleHex("unrecognized",dark:true))
        let bad: [String:Any] = ["headlines":[String:String](),"palette":["ok":["dark":"garbage","light":"#0f7a54"]]]
        object["presentation"]=bad
        let invalid=try JSONDecoder().decode(CanonicalFabricBoard.self,from:JSONSerialization.data(withJSONObject:object))
        XCTAssertNil(invalid.roleHex("ok",dark:true))
    }

    func testOlderFabricWireDoesNotInventRuntimeSemanticColor() throws {
        let board=try JSONDecoder().decode(CanonicalFabricBoard.self,from:JSONSerialization.data(withJSONObject:fixture()))
        XCTAssertTrue(board.valid)
        XCTAssertEqual(board.headlineRoleTokens.count,4)
        XCTAssertTrue(board.headlineRoleTokens.allSatisfy{$0 == nil})
        XCTAssertNil(board.roleHex(nil,dark:true))
        XCTAssertNil(board.roleHex("ok",dark:true))
    }

}
