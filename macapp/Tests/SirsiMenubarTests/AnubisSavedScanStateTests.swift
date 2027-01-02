import Foundation
import AppKit
import SwiftUI
import XCTest
@testable import SirsiMenubar

@MainActor final class AnubisSavedScanStateTests: XCTestCase {
    func testSavedScanTransitionsClearStaleValuesAndRecover() throws {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: dir) }
        let file = dir.appendingPathComponent("private-fixture.json")
        let unreadable = SirsiEngine(scanURL: dir)
        unreadable.reloadSavedScan()
        XCTAssertEqual(unreadable.savedScanState, .unavailable)
        XCTAssertFalse(unreadable.hygieneSummary.detail.contains(dir.path))
        let engine = SirsiEngine(scanURL: file)
        var titles: [String] = []
        engine.onTitle = { titles.append($0) }
        XCTAssertEqual(engine.savedScanState, .unchecked)
        XCTAssertFalse(engine.hygieneSummary.title.contains("0 B"))
        engine.reloadSavedScan()
        XCTAssertEqual(engine.savedScanState, .missing)
        XCTAssertEqual(engine.hygieneSummary.title, "No saved scan")

        let populated = #"{"timestamp":"2027-01-01T00:00:00Z","total_size":1073741824,"coverage":"no_reported_errors","findings":[{"path":"/private/synthetic-secret-path","size_bytes":1073741824,"severity":"safe","description":"Synthetic"}]}"#
        try Data(populated.utf8).write(to: file)
        engine.reloadSavedScan()
        XCTAssertEqual(engine.savedScanState, .available)
        XCTAssertEqual(engine.safe.count, 1)
        XCTAssertFalse(engine.scannedAt.isEmpty)
        XCTAssertFalse(engine.hygieneSummary.detail.contains("synthetic-secret-path"))
        XCTAssertFalse(try XCTUnwrap(titles.last).isEmpty)
        engine.applyScanReceipt(CommandExecution(timedOut: true, childState: .exitUnknown))
        XCTAssertEqual(engine.hygieneSummary.title, "Last scan did not complete")
        XCTAssertEqual(engine.titleLabel(), "")
        XCTAssertEqual(engine.safe.count, 1, "A failed scan may retain saved results for explicit review")
        engine.applyScanReceipt(CommandExecution(exitCode: 0, childState: .exitConfirmed))

        try Data("{invalid /private/synthetic-secret-path".utf8).write(to: file)
        engine.reloadSavedScan()
        XCTAssertEqual(engine.savedScanState, .unavailable)
        XCTAssertEqual(engine.hygieneSummary.title, "Saved scan unavailable")
        XCTAssertFalse(engine.hygieneSummary.detail.contains("synthetic-secret-path"))
        XCTAssertTrue(engine.findings.isEmpty)
        XCTAssertEqual(engine.totalSize, 0)
        XCTAssertTrue(engine.scannedAt.isEmpty)
        XCTAssertNil(engine.scanCoverageWarning)
        XCTAssertEqual(titles.last, "")

        try Data(populated.utf8).write(to: file)
        engine.reloadSavedScan()
        try FileManager.default.removeItem(at: file)
        engine.reloadSavedScan()
        XCTAssertEqual(engine.savedScanState, .missing)
        XCTAssertTrue(engine.findings.isEmpty)
        XCTAssertTrue(engine.scannedAt.isEmpty)
        XCTAssertEqual(titles.last, "")

        try Data(#"{"timestamp":"2027-01-01T00:00:00Z","total_size":0,"coverage":"no_reported_errors","findings":[]}"#.utf8).write(to: file)
        engine.reloadSavedScan()
        XCTAssertEqual(engine.savedScanState, .available)
        XCTAssertEqual(engine.hygieneSummary.title, "0 B safe")
        XCTAssertTrue(engine.hygieneSummary.detail.contains("0 regenerable items"))
        XCTAssertNil(engine.scanCoverageWarning)
    }

    func testPartialAndLegacyEmptyResultsDoNotClaimCompleteCoverage() throws {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: dir) }
        let file = dir.appendingPathComponent("scan.json")
        let engine = SirsiEngine(scanURL: file)
        for extra in [#", "coverage":"partial""#, ""] {
            let json = #"{"timestamp":"2027-01-01T00:00:00Z","total_size":0,"findings":[]"# + extra + "}"
            try Data(json.utf8).write(to: file)
            engine.reloadSavedScan()
            XCTAssertEqual(engine.savedScanState, .available)
            XCTAssertNotNil(engine.scanCoverageWarning)
            XCTAssertTrue(engine.hygieneSummary.detail.contains(try XCTUnwrap(engine.scanCoverageWarning)))
        }
    }

    func testFailedAndRunningScanDoNotShowCurrentZero() async throws {
        let engine = SirsiEngine(scanURL: FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString))
        engine.reloadSavedScan()
        engine.applyScanReceipt(CommandExecution(timedOut: true, childState: .exitUnknown))
        XCTAssertEqual(engine.hygieneSummary.title, "Last scan did not complete")
        engine.startScan { try? await Task.sleep(nanoseconds: 5_000_000_000) }
        XCTAssertEqual(engine.hygieneSummary.title, "Scan in progress")
        engine.cancelScan()
        for _ in 0..<100 where engine.scanInProgress { try await Task.sleep(nanoseconds: 10_000_000) }
        XCTAssertFalse(engine.scanInProgress)
        XCTAssertEqual(engine.hygieneSummary.title, "Last scan did not complete")
    }

    func testSyntheticSummaryRenderingWhenExplicitlyRequested() throws {
        guard ProcessInfo.processInfo.environment["PANTHEON_TEST_ANUBIS_RENDER"] == "1" else {
            throw XCTSkip("Opt-in synthetic rendering fixture")
        }
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: dir) }
        let file = dir.appendingPathComponent("scan.json")
        let engine = SirsiEngine(scanURL: file)
        engine.reloadSavedScan()
        _ = NSApplication.shared
        func render() throws -> Data {
            let view = HygieneSummaryView(engine: engine).padding(16).frame(width: 520, height: 120, alignment: .leading).background(Color.black)
            let renderer = ImageRenderer(content: view)
            renderer.scale = 1
            let image = try XCTUnwrap(renderer.nsImage)
            let bitmap = try XCTUnwrap(NSBitmapImageRep(data: try XCTUnwrap(image.tiffRepresentation)))
            return try XCTUnwrap(bitmap.representation(using: .png, properties: [:]))
        }
        let unscanned = try render()
        try Data(#"{"timestamp":"2027-01-01T00:00:00Z","total_size":0,"coverage":"no_reported_errors","findings":[]}"#.utf8).write(to: file)
        engine.reloadSavedScan()
        let scannedEmpty = try render()
        XCTAssertNotEqual(unscanned, scannedEmpty, "The actual header must render distinct states")
    }
}
