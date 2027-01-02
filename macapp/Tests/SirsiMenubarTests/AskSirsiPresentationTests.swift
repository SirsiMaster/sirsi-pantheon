import Foundation
import XCTest
@testable import SirsiMenubar

final class AskSirsiPresentationTests: XCTestCase {
    func testFailureAndAnswerUseDifferentPresentationContracts() {
        let failure = LocalAIResult.failure("Couldn't reach Local AI: connection refused")
        XCTAssertEqual(failure.heading, "Local AI could not answer")
        XCTAssertEqual(failure.message, "Couldn't reach Local AI: connection refused")
        XCTAssertTrue(failure.recovery?.contains("Refresh status") == true)
        XCTAssertFalse(failure.recovery?.contains("Generated locally") ?? false)
        let answer = LocalAIResult.answer("4")
        XCTAssertEqual(answer.heading, "Sirsi's answer")
        XCTAssertEqual(answer.message, "4")
        XCTAssertNil(answer.recovery)
    }

    func testAskViewUsesTypedResultAndNeverLabelsAnErrorAsGenerated() throws {
        let testURL = URL(fileURLWithPath: #filePath)
        let package = testURL.deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
        let sourceURL = package.appendingPathComponent("Sources/SirsiMenubar/Views.swift")
        let source = try String(contentsOf: sourceURL, encoding: .utf8)
        let start = try XCTUnwrap(source.range(of: "struct AskSirsiView: View {"))
        let end = try XCTUnwrap(source.range(of: "struct ThreadsView: View {", range: start.upperBound..<source.endIndex))
        let view = String(source[start.lowerBound..<end.lowerBound])
        XCTAssertTrue(view.contains("Label(result.heading, systemImage: result.symbol)"))
        XCTAssertTrue(view.contains("Text(result.message)"))
        XCTAssertTrue(view.contains("if let recovery = result.recovery"))
        XCTAssertFalse(view.contains("Generated locally on this Mac"))
    }
}
