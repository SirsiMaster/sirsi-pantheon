import XCTest
@testable import SirsiMenubar

@MainActor
final class MaatKnowledgeReadStoreTests: XCTestCase {
    private final class Loader {
        var pending: [String: CheckedContinuation<MaatKnowledgeProjection?, Never>] = [:]
        var started: [String: XCTestExpectation] = [:]
        var calls: [String] = []

        func fetch(_ filter: MaatKnowledgeFilter, _ cursor: String?) async -> MaatKnowledgeProjection? {
            let key = "\(filter.query)|\(cursor ?? "first")"
            calls.append(key)
            return await withCheckedContinuation { continuation in
                pending[key] = continuation
                started[key]?.fulfill()
            }
        }

        func resolve(_ key: String, _ projection: MaatKnowledgeProjection?) {
            guard let continuation = pending.removeValue(forKey: key) else {
                XCTFail("Missing fixture request: \(key)")
                return
            }
            continuation.resume(returning: projection)
        }
    }

    private func page(_ id: String, cursor: String? = nil) -> MaatKnowledgeProjection {
        MaatKnowledgeProjection(items: [MaatKnowledgeItem(id: id, title: id, summary: "", references: [])],
                                total: 1, withheld: 0, nextCursor: cursor)
    }

    func testFailedSearchRetainsThePreviousProjectionAndFilter() async {
        let store = MaatKnowledgeReadStore(preloaded: page("old"), loader: { _, _ in nil })
        let outcome = await store.load(.search("new"))
        XCTAssertEqual(outcome, .failed)
        XCTAssertEqual(store.knowledge?.items.map(\.id), ["old"])
        XCTAssertEqual(store.filter, .all)
        XCTAssertEqual(store.desiredFilter, .all)
        XCTAssertNotNil(store.error)
        XCTAssertFalse(store.loading)
    }

    func testSupersededReadIsDistinctFromAppliedAndFailed() async {
        let loader = Loader()
        let oldStarted = expectation(description: "old search started")
        let newStarted = expectation(description: "new search started")
        loader.started = ["old|first": oldStarted, "new|first": newStarted]
        let store = MaatKnowledgeReadStore(preloaded: page("initial"), loader: loader.fetch)
        let old = Task { await store.load(.search("old")) }
        await fulfillment(of: [oldStarted], timeout: 5)
        let new = Task { await store.load(.search("new")) }
        await fulfillment(of: [newStarted], timeout: 5)
        loader.resolve("new|first", page("new"))
        let applied = await new.value
        loader.resolve("old|first", nil)
        let superseded = await old.value
        XCTAssertEqual(applied, .applied)
        XCTAssertEqual(superseded, .superseded)
        XCTAssertEqual(store.filter, .search("new"))
        XCTAssertNil(store.error)
    }

    func testOldPageCannotOverwriteNewSearchOrItsLoadingState() async {
        let loader = Loader()
        let pageStarted = expectation(description: "old page started")
        let searchStarted = expectation(description: "new search started")
        loader.started = ["|next": pageStarted, "new|first": searchStarted]
        let store = MaatKnowledgeReadStore(preloaded: page("old", cursor: "next"), loader: loader.fetch)
        let old = Task { await store.loadNext("next") }
        await fulfillment(of: [pageStarted], timeout: 5)
        let search = Task { await store.load(.search("new")) }
        await fulfillment(of: [searchStarted], timeout: 5)
        loader.resolve("|next", nil)
        await old.value
        XCTAssertTrue(store.loading)
        XCTAssertNil(store.error)
        loader.resolve("new|first", page("new"))
        _ = await search.value
        XCTAssertEqual(store.knowledge?.items.map(\.id), ["new"])
        XCTAssertEqual(store.filter, .search("new"))
        XCTAssertFalse(store.loading)
    }

    func testLatePageSuccessCannotReplaceCompletedSearch() async {
        let loader = Loader()
        let pageStarted = expectation(description: "old page started")
        let searchStarted = expectation(description: "new search started")
        loader.started = ["|next": pageStarted, "new|first": searchStarted]
        let store = MaatKnowledgeReadStore(preloaded: page("old", cursor: "next"), loader: loader.fetch)
        let old = Task { await store.loadNext("next") }
        await fulfillment(of: [pageStarted], timeout: 5)
        let search = Task { await store.load(.search("new")) }
        await fulfillment(of: [searchStarted], timeout: 5)
        loader.resolve("new|first", page("new"))
        _ = await search.value
        loader.resolve("|next", page("stale"))
        await old.value
        XCTAssertEqual(store.knowledge?.items.map(\.id), ["new"])
        XCTAssertEqual(store.filter, .search("new"))
        XCTAssertNil(store.error)
    }

    private func checkCommitReloadsLatestSearch(_ operation: String) async {
        let loader = Loader()
        let searchStarted = expectation(description: "new search started")
        let reloadStarted = expectation(description: "post-commit reload started")
        loader.started = ["new|first": searchStarted]
        let store = MaatKnowledgeReadStore(preloaded: page("old"), loader: loader.fetch)
        let operationStarted = expectation(description: "\(operation) started")
        var finishOperation: CheckedContinuation<Void, Never>?
        let mutation = Task {
            store.invalidatePending()
            await withCheckedContinuation { continuation in
                finishOperation = continuation
                operationStarted.fulfill()
            }
            await store.reloadLatest()
        }
        await fulfillment(of: [operationStarted], timeout: 5)
        let search = Task { await store.load(.search("new")) }
        await fulfillment(of: [searchStarted], timeout: 5)
        loader.resolve("new|first", page("before-commit"))
        _ = await search.value
        loader.started["new|first"] = reloadStarted
        finishOperation?.resume()
        await fulfillment(of: [reloadStarted], timeout: 5)
        loader.resolve("new|first", page("after-commit"))
        await mutation.value
        XCTAssertEqual(loader.calls, ["new|first", "new|first"])
        XCTAssertEqual(store.knowledge?.items.map(\.id), ["after-commit"])
        XCTAssertEqual(store.filter, .search("new"))
    }

    func testRefreshCompletionReloadsTheLatestSearch() async {
        await checkCommitReloadsLatestSearch("refresh")
    }

    func testReconciliationCompletionReloadsTheLatestSearch() async {
        await checkCommitReloadsLatestSearch("reconciliation")
    }

    func testFailedWithheldToggleRestoresTheDisplayedMode() async {
        let searchable = MaatKnowledgeReadStore(preloaded: page("visible"), loader: { _, _ in nil })
        await searchable.load(.withheld)
        XCTAssertEqual(searchable.filter, .all)
        XCTAssertEqual(searchable.desiredFilter, .all)
        XCTAssertEqual(searchable.knowledge?.items.map(\.id), ["visible"])
        XCTAssertNotNil(searchable.error)

        let withheld = MaatKnowledgeReadStore(preloaded: page("placeholder"), filter: .withheld, loader: { _, _ in nil })
        await withheld.load(.all)
        XCTAssertEqual(withheld.filter, .withheld)
        XCTAssertEqual(withheld.desiredFilter, .withheld)
        XCTAssertEqual(withheld.knowledge?.items.map(\.id), ["placeholder"])
        XCTAssertNotNil(withheld.error)
    }

    func testRefreshInvalidatesPageAndKeepsReloadedProjection() async {
        let loader = Loader()
        let pageStarted = expectation(description: "page started")
        let reloadStarted = expectation(description: "refresh reload started")
        loader.started = ["|next": pageStarted, "|first": reloadStarted]
        let store = MaatKnowledgeReadStore(preloaded: page("old", cursor: "next"), loader: loader.fetch)
        let old = Task { await store.loadNext("next") }
        await fulfillment(of: [pageStarted], timeout: 5)
        store.invalidatePending()
        let refresh = Task { await store.reloadLatest() }
        await fulfillment(of: [reloadStarted], timeout: 5)
        loader.resolve("|first", page("refreshed"))
        await refresh.value
        loader.resolve("|next", page("stale"))
        await old.value
        XCTAssertEqual(store.knowledge?.items.map(\.id), ["refreshed"])
        XCTAssertEqual(store.filter, .all)
        XCTAssertNil(store.error)
    }
}
