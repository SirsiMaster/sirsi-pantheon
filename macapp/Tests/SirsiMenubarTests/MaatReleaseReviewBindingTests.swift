import XCTest
@testable import SirsiMenubar

final class MaatReleaseReviewBindingTests: XCTestCase {
    @MainActor private final class ReviewState {
        var binding = MaatReleaseReviewBinding()
        var reviewed: MaatReleaseReviewBinding.Ticket!
        var resume: CheckedContinuation<Void, Never>?
    }

    @MainActor func testReconciliationResponseDoesNotAdoptRenewedReview() async {
        let state = ReviewState()
        state.reviewed = state.binding.begin(root: "/tmp/fixture-a")
        let request = Task { @MainActor in
            let ticket = state.reviewed!
            await withCheckedContinuation { state.resume = $0 }
            return state.reviewed == ticket && state.binding.mayPresent(ticket, selectedRoot: "/tmp/fixture-a", attemptRoot: ticket.root, attemptDigest: "digest", reviewDigest: "digest")
        }
        while state.resume == nil { await Task.yield() }
        state.reviewed = state.binding.begin(root: "/tmp/fixture-b")
        state.reviewed = state.binding.begin(root: "/tmp/fixture-a")
        state.resume?.resume()
        let mayPresent = await request.value
        XCTAssertFalse(mayPresent, "An earlier A response must not use the later A review")
    }

    func testLateObservationAndOpenReviewAreInvalidatedByProjectChange() {
        var binding = MaatReleaseReviewBinding()
        let first = binding.begin(root: "/tmp/fixture-a")
        XCTAssertTrue(binding.isCurrent(first, selectedRoot: "/tmp/fixture-a"))
        XCTAssertTrue(binding.mayPresent(first, selectedRoot: "/tmp/fixture-a", attemptRoot: first.root, attemptDigest: "digest", reviewDigest: "digest"))
        binding.setNotice("A was recorded")
        XCTAssertEqual(binding.visibleNotice(retainedVerified: true), "A was recorded")
        XCTAssertNil(binding.visibleNotice(retainedVerified: false))
        binding.invalidate()
        XCTAssertNil(binding.notice, "A's result must not remain beside another project")
        let second = binding.begin(root: "/tmp/fixture-b")
        XCTAssertFalse(binding.isCurrent(first, selectedRoot: "/tmp/fixture-b"))
        XCTAssertFalse(binding.mayPresent(first, selectedRoot: "/tmp/fixture-b", attemptRoot: first.root, attemptDigest: "digest", reviewDigest: "digest"))
        XCTAssertFalse(binding.isCurrent(first, selectedRoot: "/tmp/fixture-a"), "Returning to A must not revive the old request")
        XCTAssertTrue(binding.isCurrent(second, selectedRoot: "/tmp/fixture-b"))
        XCTAssertFalse(binding.isCurrent(second, selectedRoot: nil))
        let renewedA = binding.begin(root: "/tmp/fixture-a")
        XCTAssertFalse(binding.mayPresent(first, selectedRoot: "/tmp/fixture-a", attemptRoot: first.root, attemptDigest: "digest", reviewDigest: "digest"), "A response started before A → B → A must remain stale even for the same digest")
        XCTAssertTrue(binding.mayPresent(renewedA, selectedRoot: "/tmp/fixture-a", attemptRoot: renewedA.root, attemptDigest: "digest", reviewDigest: "digest"))
    }

    func testReviewDigestRequiresExactLowercaseSHA256() {
        XCTAssertTrue(MaatReleaseReviewBinding.validDigest("sha256=" + String(repeating: "a", count: 64)))
        for bad in ["", "sha256=abc", "sha256=" + String(repeating: "A", count: 64), " sha256=" + String(repeating: "a", count: 64)] {
            XCTAssertFalse(MaatReleaseReviewBinding.validDigest(bad), bad)
        }
    }
}
