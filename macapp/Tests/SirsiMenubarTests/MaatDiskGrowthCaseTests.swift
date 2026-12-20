import XCTest
@testable import SirsiMenubar

final class MaatDiskGrowthCaseTests: XCTestCase {
    func testKnownAdvisoryRetainsExactMeasurementsAndEvidence() throws {
        let raw = #"""
        {"id":"growth","evidence":"disk-growth:sha256=fixture","disk_growth_alert":{
          "schema":"sirsi.maat.disk-growth-alert.v1",
          "alert_key":"key","before_sha256":"before-hash","after_sha256":"after-hash","report_sha256":"report-hash",
          "before_at":"2026-12-01T00:00:00Z","after_at":"2026-12-02T00:00:00Z",
          "before_allocated_bytes":9007199254740993,"after_allocated_bytes":9007199254741093,
          "bytes_per_day":100,"threshold_bytes_per_day":1,"max_depth":0,"excluded_count":1
        }}
        """#
        let entry = try JSONDecoder().decode(MaatCase.self, from: Data(raw.utf8))
        let alert = try XCTUnwrap(entry.diskGrowthAlert)
        let v1 = try XCTUnwrap(alert.v1)
        XCTAssertEqual(v1.beforeAllocatedBytes, 9_007_199_254_740_993)
        XCTAssertEqual(v1.afterAllocatedBytes, 9_007_199_254_741_093)
        let details = Dictionary(uniqueKeysWithValues: maatDiskGrowthDetails(alert).map { ($0.title, $0.value) })
        XCTAssertEqual(details["Allocated estimates"], "9007199254740993 → 9007199254741093 bytes")
        XCTAssertEqual(details["Observation key"], "key")
        XCTAssertEqual(details["Earlier snapshot SHA-256"], "before-hash")
        XCTAssertEqual(details["Later snapshot SHA-256"], "after-hash")
        XCTAssertEqual(details["Report SHA-256"], "report-hash")
        XCTAssertTrue(alert.disclosure.contains("not guaranteed reclaimable"))
        XCTAssertTrue(alert.disclosure.contains("does not authorize cleanup"))
        XCTAssertTrue(entry.searchText.contains("report-hash"))
    }

    func testOldAndUnknownAdvisorySchemasRemainHonest() throws {
        let old = try JSONDecoder().decode(MaatCase.self, from: Data(#"{"id":"old"}"#.utf8))
        XCTAssertNil(old.diskGrowthAlert)
        let future = try JSONDecoder().decode(MaatCase.self, from: Data(#"{"id":"future","disk_growth_alert":{"schema":"future.v2","new_shape":{"x":1}}}"#.utf8))
        let alert = try XCTUnwrap(future.diskGrowthAlert)
        XCTAssertEqual(alert.schema, "future.v2")
        XCTAssertNil(alert.v1)
        XCTAssertEqual(maatDiskGrowthDetails(alert).map(\.title), ["Advisory format"])
        XCTAssertTrue(alert.disclosure.contains("not supported"))
        let raw = #"[{"id":"before"},{"id":"bad","disk_growth_alert":{"schema":"sirsi.maat.disk-growth-alert.v1"}},{"id":"wrong-shape","disk_growth_alert":42},{"id":"after"}]"#
        let page = try JSONDecoder().decode([MaatCase].self, from: Data(raw.utf8))
        XCTAssertEqual(page.map(\.id), ["before", "bad", "wrong-shape", "after"])
        for entry in page[1...2] {
            let bad = try XCTUnwrap(entry.diskGrowthAlert)
            XCTAssertNil(bad.v1)
            XCTAssertTrue(bad.disclosure.contains("malformed or incomplete"))
        }
    }
}
