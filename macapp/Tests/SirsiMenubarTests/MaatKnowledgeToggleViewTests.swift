import SwiftUI
import XCTest
@testable import SirsiMenubar

@MainActor
final class MaatKnowledgeToggleViewTests: XCTestCase {
    func testFailedWithheldTogglePreservesUnsubmittedDraft() async {
        let projection = MaatKnowledgeProjection(items: [], total: 0, withheld: 0)
        var draft = "synthetic unsubmitted draft"
        var called = false
        let store = MaatKnowledgeReadStore(preloaded: projection) { filter, cursor in
            XCTAssertEqual(filter, .withheld)
            XCTAssertNil(cursor)
            called = true
            return nil
        }
        let control = MaatKnowledgeSearchField(query: Binding(get: { draft }, set: { draft = $0 }),
                                               readStore: store, search: { _ in XCTFail("Search must not run") })
        await control.toggleWithheld() // The same action invoked by the SwiftUI button.
        XCTAssertTrue(called)
        XCTAssertEqual(draft, "synthetic unsubmitted draft")
        XCTAssertEqual(store.filter, .all)
        XCTAssertEqual(store.desiredFilter, .all)
        XCTAssertNotNil(store.error)
    }

    func testSuccessfulWithheldToggleClearsDraft() async {
        let projection = MaatKnowledgeProjection(items: [], total: 0, withheld: 0)
        var draft = "synthetic unsubmitted draft"
        let store = MaatKnowledgeReadStore(preloaded: projection) { filter, _ in
            XCTAssertEqual(filter, .withheld)
            return projection
        }
        let control = MaatKnowledgeSearchField(query: Binding(get: { draft }, set: { draft = $0 }),
                                               readStore: store, search: { _ in XCTFail("Search must not run") })
        await control.toggleWithheld()
        XCTAssertEqual(draft, "")
        XCTAssertEqual(store.filter, .withheld)
        XCTAssertEqual(store.desiredFilter, .withheld)
        XCTAssertNil(store.error)
    }
}
