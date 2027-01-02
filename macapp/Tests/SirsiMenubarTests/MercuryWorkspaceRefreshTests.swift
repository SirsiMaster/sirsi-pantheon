import XCTest
import AppKit
import SwiftUI
import Vision
@testable import SirsiMenubar

@MainActor final class MercuryWorkspaceRefreshTests: XCTestCase {
    private enum StopPolling: Error { case done }
    private struct Result: Equatable { let data: String; let error: String? }
    @MainActor private final class HeldRead {
        let entered: XCTestExpectation
        private var continuation: CheckedContinuation<Result, Never>?
        private var result: Result?
        init(_ entered: XCTestExpectation) { self.entered = entered }
        func read() async -> Result {
            entered.fulfill()
            return await withCheckedContinuation { continuation in
                if let result { continuation.resume(returning: result) }
                else { self.continuation = continuation }
            }
        }
        func release(_ value: Result) {
            guard result == nil else { return }
            result = value
            let waiting = continuation; continuation = nil
            waiting?.resume(returning: value)
        }
    }

    func testCanceledOlderRefreshCannotClearReplacementLoadingOrPublish() async {
        let owner = MercuryWorkspaceRefresh(loading: false)
        let a = HeldRead(expectation(description: "A pending"))
        let b = HeldRead(expectation(description: "B pending"))
        let prior = Result(data: "retained", error: nil)
        var observed = prior
        let old = Task { @MainActor in
            await owner.run(read: { await a.read() }, publish: { observed = $0 })
        }
        await fulfillment(of: [a.entered], timeout: 2)
        old.cancel()
        let replacement = Task { @MainActor in
            await owner.run(read: { await b.read() }, publish: { observed = $0 })
        }
        await fulfillment(of: [b.entered], timeout: 2)
        a.release(Result(data: "late A", error: "canceled A"))
        await old.value
        XCTAssertTrue(owner.loading, "The actual workspace Refresh button must remain disabled while B owns the read")
        XCTAssertEqual(observed, prior, "A cannot overwrite data/error while B is pending")
        let fresh = Result(data: "B", error: nil)
        b.release(fresh)
        await replacement.value
        XCTAssertFalse(owner.loading)
        XCTAssertEqual(observed, fresh)
    }

    func testOlderCompletionCannotOverwriteFinishedNewerRefresh() async {
        let owner = MercuryWorkspaceRefresh(loading: false)
        let a = HeldRead(expectation(description: "A pending"))
        var observed = Result(data: "retained", error: nil)
        let old = Task { @MainActor in
            await owner.run(read: { await a.read() }, publish: { observed = $0 })
        }
        await fulfillment(of: [a.entered], timeout: 2)
        let fresh = Result(data: "B", error: "B's factual error")
        await owner.run(read: { fresh }, publish: { observed = $0 })
        XCTAssertFalse(owner.loading)
        a.release(Result(data: "stale A", error: nil))
        await old.value
        XCTAssertEqual(observed, fresh)
        XCTAssertFalse(owner.loading)
    }

    func testCurrentCancellationClearsItsOwnLoadingWithoutPublishing() async {
        let owner = MercuryWorkspaceRefresh(loading: false)
        let a = HeldRead(expectation(description: "read pending"))
        var publications = 0
        let read = Task { @MainActor in
            await owner.run(read: { await a.read() }, publish: { _ in publications += 1 })
        }
        await fulfillment(of: [a.entered], timeout: 2)
        XCTAssertTrue(owner.loading)
        read.cancel()
        a.release(Result(data: "canceled", error: "not published"))
        await read.value
        XCTAssertFalse(owner.loading)
        XCTAssertEqual(publications, 0)
        await owner.run(read: { Result(data: "fresh retry", error: nil) }, publish: { _ in publications += 1 })
        XCTAssertEqual(publications, 1)
        XCTAssertFalse(owner.loading)
    }

    func testLiveMonitorPublishesAndPollsWhileDetailsAreHeld() async {
        let details = HeldRead(expectation(description: "diagnostics still pending"))
        let polled = expectation(description: "second monitor snapshot")
        let monitor = MercuryMonitor()
        var reads = 0
        var pauses = 0
        var detailCompleted = false
        let task = Task { @MainActor in
            await mercuryRefreshWhileVisible(details: {
                _ = await details.read()
                detailCompleted = true
            }, monitor: {
                reads += 1
                let message = "snapshot \(reads)"
                await monitor.refresh {
                    SirsiEngine.JSONCommandRead(data: Data("{\"state\":\"ok\",\"message\":\"\(message)\"}".utf8),
                                                exitStatus: 0, timedOut: false, launchError: nil)
                }
                if reads == 2 { polled.fulfill() }
            }, pause: {
                pauses += 1
                if pauses > 1 { throw StopPolling.done }
            })
        }
        await fulfillment(of: [details.entered, polled], timeout: 2)
        XCTAssertFalse(detailCompleted)
        XCTAssertEqual(monitor.projection?.message, "snapshot 2")
        XCTAssertNil(monitor.error)
        details.release(Result(data: "details", error: nil))
        await task.value
        XCTAssertTrue(detailCompleted)
        XCTAssertEqual(reads, 2)
    }

    func testFirstSnapshotIsNotPresentedAsAReadFailure() {
        let waiting = mercuryHealthSummary(nil, readFailed: false, readCompletedAt: nil, elapsed: nil)
        XCTAssertEqual(waiting.title, "Reading Mercury…")
        XCTAssertFalse(waiting.healthy)
        let failure = mercuryHealthSummary(nil, readFailed: true, readCompletedAt: nil, elapsed: nil)
        XCTAssertEqual(failure.title, "Mercury is not answering")
    }

    func testRenderedWorkspaceShowsSnapshotWhileDetailsAreLoading() throws {
        _ = NSApplication.shared
        let projection = try JSONDecoder().decode(MercuryMonitorProjection.self,
            from: Data(#"{"state":"offline","message":"Fixture monitor offline"}"#.utf8))
        let engine = SirsiEngine()
        engine.workspaceVisible = false
        let view = MercuryWorkspaceView(engine: engine, preloadedMonitor: projection)
            .environmentObject(Nav())
            .environment(\.snapshotMode, true)
            .frame(width: 1000, height: 700)
        let renderer = ImageRenderer(content: view)
        renderer.scale = 2
        let image = try XCTUnwrap(renderer.cgImage)
        let request = VNRecognizeTextRequest()
        request.recognitionLevel = .accurate
        try VNImageRequestHandler(cgImage: image).perform([request])
        let text = (request.results ?? []).compactMap { $0.topCandidates(1).first?.string }.joined(separator: " ").lowercased()
        XCTAssertTrue(text.contains("fixture monitor offline"), "The snapshot status must be visible while supporting details are pending: \(text)")
    }

    func testCanceledVisibleLoopDoesNotPollAgain() async {
        let details = HeldRead(expectation(description: "diagnostics pending"))
        let paused = expectation(description: "poll sleeping")
        var reads = 0
        let task = Task { @MainActor in
            await mercuryRefreshWhileVisible(details: { _ = await details.read() }, monitor: { reads += 1 }, pause: {
                paused.fulfill()
                try await Task.sleep(nanoseconds: 60_000_000_000)
            })
        }
        await fulfillment(of: [details.entered, paused], timeout: 2)
        task.cancel()
        details.release(Result(data: "done", error: nil))
        await task.value
        XCTAssertEqual(reads, 1)
    }
}
