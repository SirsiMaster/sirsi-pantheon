import XCTest
@testable import SirsiMenubar

final class MaatKnownFailureCatalogReviewTests: XCTestCase {
    func testOnlyCompleteSuccessfulCatalogReadIsAccepted() throws {
        let digest = String(repeating: "a", count: 64)
        let json = """
        {"schema":"sirsi.maat.known-failures.v1","catalog_sha256":"\(digest)","entries":[{"id":"one","title":"One","signature":"problem","cause":"cause","status":"open"}]}
        """
        let bytes = Data(json.utf8)
        func read(_ data: Data = Data(), status: Int32? = 0, timedOut: Bool = false, unknown: Bool = false) -> SirsiEngine.JSONCommandRead {
            .init(data: data, exitStatus: status, timedOut: timedOut, launchError: nil, childExitUnknown: unknown)
        }
        let catalog = try XCTUnwrap(MaatKnownFailureCatalogReview.decode(read(bytes)))
        XCTAssertEqual(catalog.entries.first?.id, "one")
        XCTAssertEqual(catalog.catalogSHA256, digest)
        XCTAssertNil(MaatKnownFailureCatalogReview.decode(read(bytes, status: 1)))
        XCTAssertNil(MaatKnownFailureCatalogReview.decode(read(bytes, timedOut: true)))
        XCTAssertNil(MaatKnownFailureCatalogReview.decode(read(bytes, unknown: true)))
        XCTAssertNil(MaatKnownFailureCatalogReview.decode(read(Data("{}".utf8))))
    }
}
