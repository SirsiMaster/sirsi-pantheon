import XCTest
import CryptoKit
@testable import SirsiMenubar

@MainActor final class MaatKnownFailureCatalogReviewTests: XCTestCase {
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
        for replacement in [
            json.replacingOccurrences(of: "\"id\":\"one\"", with: "\"id\":\"\""),
            json.replacingOccurrences(of: "\"signature\":\"problem\"", with: "\"signature\":\" \""),
            json.replacingOccurrences(of: "\"cause\":\"cause\"", with: "\"cause\":\"\""),
            json.replacingOccurrences(of: "\"status\":\"open\"", with: "\"status\":\"unknown\""),
            json.replacingOccurrences(of: "]}", with: ", {\"id\":\"one\",\"title\":\"Another\",\"signature\":\"x\",\"cause\":\"y\",\"status\":\"open\"}]}")
        ] {
            XCTAssertNil(MaatKnownFailureCatalogReview.decode(read(Data(replacement.utf8))))
        }
        let unresolvedFix = json.replacingOccurrences(of: "\"status\":\"open\"", with: "\"status\":\"resolved\"")
        XCTAssertNil(MaatKnownFailureCatalogReview.decode(read(Data(unresolvedFix.utf8))))
        let resolved = json.replacingOccurrences(of: "\"status\":\"open\"", with: "\"status\":\"resolved\",\"fix\":{\"text\":\"repair\",\"fixed_in\":\"1.0\",\"ref\":\"PR 1\"},\"guard\":{\"kind\":\"test\",\"ref\":\"TestFix\"}")
        XCTAssertEqual(MaatKnownFailureCatalogReview.decode(read(Data(resolved.utf8)))?.entries.first?.guardRecord?.ref, "TestFix")
    }

    func testTitledProposalStillShowsItsID() {
        let proposal = MaatKnownFailureProposal(schema: "schema", id: "distinct-id", title: "A title", signature: "x", cause: "y", status: "proposed", createdAtUTC: "now", catalogSHA256: "hash", catalogRelation: nil)
        XCTAssertEqual(proposal.titleOrID, "A title")
        XCTAssertEqual(MaatKnownFailureCatalogReview.identityLabel(proposal), "ID: distinct-id")
    }

    func testInstalledSourceCatalogShapeCanBeRead() throws {
        let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
        let bytes = try Data(contentsOf: root.appendingPathComponent("internal/maat/knownfail/catalog.json"))
        var json = try XCTUnwrap(JSONSerialization.jsonObject(with: bytes) as? [String: Any])
        json["catalog_sha256"] = SHA256.hash(data: bytes).map { String(format: "%02x", $0) }.joined()
        let projected = try JSONSerialization.data(withJSONObject: json)
        let result = SirsiEngine.JSONCommandRead(data: projected, exitStatus: 0, timedOut: false, launchError: nil)
        let catalog = try XCTUnwrap(MaatKnownFailureCatalogReview.decode(result))
        XCTAssertFalse(catalog.entries.isEmpty)
    }

    func testSourceBuiltCLICatalogCanBeDecoded() throws {
        guard let path = ProcessInfo.processInfo.environment["PANTHEON_CATALOG_FIXTURE"] else {
            throw XCTSkip("No source-built CLI output was supplied")
        }
        let bytes = try Data(contentsOf: URL(fileURLWithPath: path))
        let result = SirsiEngine.JSONCommandRead(data: bytes, exitStatus: 0, timedOut: false, launchError: nil)
        let catalog = try XCTUnwrap(MaatKnownFailureCatalogReview.decode(result))
        XCTAssertFalse(catalog.entries.isEmpty)
    }

    func testOlderOrDismissedReadsCannotReplaceCurrentResult() throws {
        let bytes = Data("{\"schema\":\"sirsi.maat.known-failures.v1\",\"catalog_sha256\":\"\(String(repeating: "a", count: 64))\",\"entries\":[]}".utf8)
        let good = SirsiEngine.JSONCommandRead(data: bytes, exitStatus: 0, timedOut: false, launchError: nil)
        let failure = SirsiEngine.JSONCommandRead(data: Data(), exitStatus: 1, timedOut: false, launchError: nil)
        let model = MaatKnownFailureCatalogModel()
        let old = model.begin()
        let newer = model.begin()
        model.finish(newer, result: good, cancelled: false)
        model.finish(old, result: failure, cancelled: false)
        XCTAssertNotNil(model.catalog)
        XCTAssertFalse(model.loading)
        let dismissed = model.begin()
        model.invalidate()
        model.finish(dismissed, result: failure, cancelled: false)
        XCTAssertNotNil(model.catalog)
        let canceled = model.begin()
        model.finish(canceled, result: failure, cancelled: true)
        XCTAssertNotNil(model.catalog)
    }
}
