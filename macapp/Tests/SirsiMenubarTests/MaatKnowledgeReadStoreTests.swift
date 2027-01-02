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
        await store.load(.search("new"))
        XCTAssertEqual(store.knowledge?.items.map(\.id), ["old"])
        XCTAssertEqual(store.filter, .all)
        XCTAssertNotNil(store.error)
        XCTAssertFalse(store.loading)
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
        await search.value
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
        await search.value
        loader.resolve("|next", page("stale"))
        await old.value
        XCTAssertEqual(store.knowledge?.items.map(\.id), ["new"])
        XCTAssertEqual(store.filter, .search("new"))
        XCTAssertNil(store.error)
    }

    func testSearchSupersedesARefreshAwaitingCompletion() async {
        let loader = Loader()
        let searchStarted = expectation(description: "new search started")
        loader.started = ["new|first": searchStarted]
        let store = MaatKnowledgeReadStore(preloaded: page("old"), loader: loader.fetch)
        let refreshStarted = expectation(description: "refresh started")
        var finishRefresh: CheckedContinuation<Void, Never>?
        let refresh = Task {
            let ticket = store.invalidatePending()
            await withCheckedContinuation { continuation in
                finishRefresh = continuation
                refreshStarted.fulfill()
            }
            await store.reloadIfCurrent(ticket, filter: .all)
        }
        await fulfillment(of: [refreshStarted], timeout: 5)
        let search = Task { await store.load(.search("new")) }
        await fulfillment(of: [searchStarted], timeout: 5)
        loader.resolve("new|first", page("new"))
        await search.value
        finishRefresh?.resume()
        await refresh.value
        XCTAssertEqual(loader.calls, ["new|first"])
        XCTAssertEqual(store.knowledge?.items.map(\.id), ["new"])
        XCTAssertEqual(store.filter, .search("new"))
    }

    func testRefreshInvalidatesPageAndKeepsReloadedProjection() async {
        let loader = Loader()
        let pageStarted = expectation(description: "page started")
        let reloadStarted = expectation(description: "refresh reload started")
        loader.started = ["|next": pageStarted, "|first": reloadStarted]
        let store = MaatKnowledgeReadStore(preloaded: page("old", cursor: "next"), loader: loader.fetch)
        let old = Task { await store.loadNext("next") }
        await fulfillment(of: [pageStarted], timeout: 5)
        let ticket = store.invalidatePending()
        let refresh = Task { await store.reloadIfCurrent(ticket, filter: .all) }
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
