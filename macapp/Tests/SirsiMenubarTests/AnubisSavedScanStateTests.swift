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
        // Older producers omitted coverage and included warning/ghost findings
        // in total_size; all severities remain part of the consistency check.
        let legacy = #"{"timestamp":"2025-05-01T12:30:00-04:00","total_size":12,"findings":[{"path":"/synthetic/cache","size_bytes":2,"severity":"safe","description":"cache"},{"path":"/synthetic/ghost","size_bytes":3,"severity":"caution","description":"ghost","rule":"ka_ghost"},{"path":"/synthetic/data","size_bytes":7,"severity":"warning","description":"data"}]}"#
        try Data(legacy.utf8).write(to: file)
        engine.reloadSavedScan()
        XCTAssertEqual(engine.savedScanState, .available)
        XCTAssertEqual(engine.safeBytes, 2)
        XCTAssertEqual(engine.cautionBytes, 3)
        XCTAssertNotNil(engine.scanCoverageWarning)
    }

    func testFailedAndRunningScanDoNotShowCurrentZero() async throws {
        let engine = SirsiEngine(scanURL: FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString))
        engine.reloadSavedScan()
        engine.applyScanReceipt(CommandExecution(timedOut: true, childState: .exitUnknown))
        XCTAssertEqual(engine.hygieneSummary.title, "Last scan did not complete")
        engine.startScan(operation: { try? await Task.sleep(nanoseconds: 5_000_000_000) })
        XCTAssertEqual(engine.hygieneSummary.title, "Scan in progress")
        engine.cancelScan()
        for _ in 0..<100 where engine.scanInProgress { try await Task.sleep(nanoseconds: 10_000_000) }
        XCTAssertFalse(engine.scanInProgress)
        XCTAssertEqual(engine.hygieneSummary.title, "Last scan did not complete")
    }

    func testMalformedSemanticScansClearPriorObservation() throws {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: dir) }
        let file = dir.appendingPathComponent("scan.json")
        let engine = SirsiEngine(scanURL: file)
        let row = #"{"path":"/synthetic/a","size_bytes":1,"severity":"safe","description":"a"}"#
        let valid = #"{"timestamp":"2027-01-01T00:00:00.123456789+00:00","total_size":1,"findings":["# + row + "]}"
        let corrupt = [
            #"{"timestamp":"not-a-date","total_size":0,"findings":[]}"#,
            #"{"timestamp":"2027-01-01T00:00:00Z","total_size":-1,"findings":[]}"#,
            #"{"timestamp":"2027-01-01T00:00:00Z","total_size":0,"findings":["# + row + "]}",
            #"{"timestamp":"2027-01-01T00:00:00Z","total_size":0,"findings":[{"path":"/synthetic/a","size_bytes":-1,"severity":"safe","description":"a"}]}"#,
            #"{"timestamp":"2027-01-01T00:00:00Z","total_size":1,"findings":[{"path":"/synthetic/a","size_bytes":1,"severity":"safee","description":"a"}]}"#,
            #"{"timestamp":"2027-01-01T00:00:00Z","total_size":9223372036854775807,"findings":[{"path":"/synthetic/a","size_bytes":9223372036854775807,"severity":"safe","description":"a"},"# + row + "]}",
            #"{"timestamp":"2027-01-01T00:00:00Z","total_size":0,"findings":null}"#
        ]
        for bad in corrupt {
            try Data(valid.utf8).write(to: file); engine.reloadSavedScan()
            XCTAssertEqual(engine.savedScanState, .available, "Legacy records without coverage remain readable")
            XCTAssertEqual(engine.safe.count, 1)
            let generation = engine.scanGeneration
            engine.reloadSavedScan()
            XCTAssertEqual(engine.scanGeneration, generation, "Identical reloads must not reset a review")
            try Data(bad.utf8).write(to: file); engine.reloadSavedScan()
            XCTAssertEqual(engine.savedScanState, .unavailable, bad)
            XCTAssertTrue(engine.findings.isEmpty)
            XCTAssertNotEqual(engine.scanGeneration, generation)
            XCTAssertEqual(engine.titleLabel(), "")
        }
    }

    func testSelectionReconcilesAndNothingSelectedIsNotACompletedMove() throws {
        func finding(_ path: String) throws -> Finding {
            try JSONDecoder().decode(Finding.self, from: JSONSerialization.data(withJSONObject: ["path":path,"size_bytes":1,"severity":"safe","description":"fixture"]))
        }
        let a = try finding("/synthetic/a"), b = try finding("/synthetic/b")
        XCTAssertTrue(currentSelectedScanFindings([a.path], findings: [b]).isEmpty, "A stale path cannot enable or count a cleanup while view reconciliation is pending")
        XCTAssertEqual(reconciledScanSelection([a.path], findings: [b]), [])
        XCTAssertEqual(reconciledScanSelection([a.path, b.path], findings: [b]), [b.path])
        XCTAssertEqual(reconciledScanSelection([a.path], findings: []), [])
        XCTAssertEqual(scanCleanupResultDetail("Nothing selected.", failed: false), "No items were moved.")
    }

    func testUnknownOwnedChildFencesRetryUntilItsExitNotification() async throws {
        let engine = SirsiEngine(scanURL: FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString))
        var calls = 0
        var finish: CheckedContinuation<CommandExecution, Never>?
        var lateExit: (@Sendable () -> Void)?
        engine.startScan(capture: { callback in
            calls += 1; lateExit = callback
            return await withCheckedContinuation { finish = $0 }
        }, afterScan: {})
        for _ in 0..<100 where finish == nil { try await Task.sleep(nanoseconds: 10_000_000) }
        XCTAssertEqual(calls, 1)
        engine.startScan(operation: { calls += 100 })
        finish?.resume(returning: CommandExecution(timedOut: true, childState: .exitUnknown))
        for _ in 0..<100 where engine.scanInProgress { try await Task.sleep(nanoseconds: 10_000_000) }
        XCTAssertTrue(engine.scanOutcomeUnknown)
        XCTAssertEqual(engine.hygieneSummary.title, "Scan exit unconfirmed")
        engine.startScan(operation: { calls += 100 })
        XCTAssertEqual(calls, 1)
        try XCTUnwrap(lateExit)()
        for _ in 0..<100 where engine.scanOutcomeUnknown { try await Task.sleep(nanoseconds: 10_000_000) }
        XCTAssertFalse(engine.scanOutcomeUnknown)
        engine.startScan(operation: { calls += 1 })
        for _ in 0..<100 where engine.scanInProgress { try await Task.sleep(nanoseconds: 10_000_000) }
        XCTAssertEqual(calls, 2)
    }

    func testEarlyAndObsoleteExitNotificationsCannotReleaseTheWrongAttempt() async throws {
        let engine = SirsiEngine(scanURL: FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString))
        var oldExit: (@Sendable () -> Void)?
        engine.startScan(capture: { callback in
            oldExit = callback
            callback()
            await Task.yield()
            return CommandExecution(timedOut: true, childState: .exitUnknown)
        }, afterScan: {})
        for _ in 0..<100 where engine.scanInProgress { try await Task.sleep(nanoseconds: 10_000_000) }
        XCTAssertFalse(engine.scanOutcomeUnknown, "An exit notification arriving before the receipt is retained")
        engine.startScan(capture: { _ in CommandExecution(timedOut: true, childState: .exitUnknown) }, afterScan: {})
        for _ in 0..<100 where engine.scanInProgress { try await Task.sleep(nanoseconds: 10_000_000) }
        XCTAssertTrue(engine.scanOutcomeUnknown)
        try XCTUnwrap(oldExit)()
        try await Task.sleep(nanoseconds: 20_000_000)
        XCTAssertTrue(engine.scanOutcomeUnknown, "The previous child's exit cannot release a newer fence")
    }

    func testScanStartClearsPreviouslyAdvertisedMenuBarAmount() async throws {
        let engine = SirsiEngine()
        let finding = try JSONDecoder().decode(Finding.self, from: Data(#"{"path":"/synthetic/a","size_bytes":1073741824,"severity":"safe","description":"a"}"#.utf8))
        engine.findings = [finding]
        var title = engine.titleLabel()
        XCTAssertFalse(title.isEmpty)
        engine.onTitle = { title = $0 }
        engine.startScan(operation: { try? await Task.sleep(nanoseconds: 5_000_000_000) })
        XCTAssertEqual(title, "")
        XCTAssertEqual(engine.titleLabel(), "")
        engine.cancelScan()
        for _ in 0..<100 where engine.scanInProgress { try await Task.sleep(nanoseconds: 10_000_000) }
    }

    func testLargeValidSavedScanIsPreservedAndClearlyRefused() throws {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: dir) }
        let file = dir.appendingPathComponent("scan.json")
        let json = Data(#"{"timestamp":"2027-01-01T00:00:00Z","total_size":0,"findings":[]}"#.utf8)
        try json.write(to: file)
        let handle = try FileHandle(forWritingTo: file)
        try handle.seekToEnd()
        let spaces = Data(repeating: 0x20, count: 1024 * 1024)
        for _ in 0..<65 { try handle.write(contentsOf: spaces) }
        try handle.close()
        let before = try XCTUnwrap(try FileManager.default.attributesOfItem(atPath: file.path)[.size] as? NSNumber).uint64Value
        let engine = SirsiEngine(scanURL: file)
        engine.reloadSavedScan()
        XCTAssertEqual(engine.savedScanState, .tooLarge)
        XCTAssertTrue(engine.hygieneSummary.detail.contains("64 MiB"))
        XCTAssertTrue(engine.hygieneSummary.detail.contains("not changed"))
        XCTAssertFalse(engine.hygieneSummary.detail.contains(file.path))
        engine.applyScanReceipt(CommandExecution(timedOut: true, childState: .exitConfirmed))
        XCTAssertTrue(engine.hygieneSummary.detail.contains("64 MiB"))
        XCTAssertEqual(try XCTUnwrap(try FileManager.default.attributesOfItem(atPath: file.path)[.size] as? NSNumber).uint64Value, before)
        let prefix = try FileHandle(forReadingFrom: file)
        XCTAssertEqual(try prefix.read(upToCount: json.count), json)
        try prefix.close()
    }

    func testCleanupCannotLaunchWhileScanRunsOrExitIsUnknown() async throws {
        let engine = SirsiEngine(scanURL: FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString))
        var finish: CheckedContinuation<CommandExecution, Never>?
        var lateExit: (@Sendable () -> Void)?
        var launches = 0
        engine.startScan(capture: { callback in
            lateExit = callback
            return await withCheckedContinuation { finish = $0 }
        }, afterScan: {})
        for _ in 0..<100 where finish == nil { try await Task.sleep(nanoseconds: 10_000_000) }
        let capture: ([String], String) async -> CommandExecution = { _, _ in
            launches += 1; return CommandExecution(stdout: Data("Synthetic result".utf8), exitCode: 0, childState: .exitConfirmed)
        }
        let execute: ([String], String) async -> String = { _, _ in launches += 1; return "Synthetic result" }
        let selectedWhileRunning = await engine.cleanSelected(paths: ["/synthetic/item"], capture: capture, afterCleanup: {})
        let safeWhileRunning = await engine.cleanSafe(execute: execute, afterCleanup: {})
        XCTAssertTrue(selectedWhileRunning.contains("not started")); XCTAssertTrue(safeWhileRunning.contains("not started"))
        XCTAssertEqual(launches, 0)
        try XCTUnwrap(finish).resume(returning: CommandExecution(timedOut: true, childState: .exitUnknown))
        for _ in 0..<100 where engine.scanInProgress { try await Task.sleep(nanoseconds: 10_000_000) }
        XCTAssertTrue(engine.scanOutcomeUnknown)
        let selectedWhileUnknown = await engine.cleanSelected(paths: ["/synthetic/item"], capture: capture, afterCleanup: {})
        let safeWhileUnknown = await engine.cleanSafe(execute: execute, afterCleanup: {})
        XCTAssertTrue(selectedWhileUnknown.contains("not started")); XCTAssertTrue(safeWhileUnknown.contains("not started"))
        XCTAssertEqual(launches, 0)
        try XCTUnwrap(lateExit)()
        for _ in 0..<100 where engine.scanOutcomeUnknown { try await Task.sleep(nanoseconds: 10_000_000) }
        XCTAssertFalse(engine.scanOutcomeUnknown)
        _ = await engine.cleanSelected(paths: ["/synthetic/item"], capture: capture, afterCleanup: {})
        _ = await engine.cleanSafe(execute: execute, afterCleanup: {})
        XCTAssertEqual(launches, 2, "Only injected outcomes were executed")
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
