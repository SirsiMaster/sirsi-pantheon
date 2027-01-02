import XCTest
@testable import SirsiMenubar

@MainActor
final class LocalApolloAskTests: XCTestCase {
    private let model = "org/local-model"
    private var capability: Data {
        Data(#"{"version":2,"path":"/v1/local-chat/completions","local_only":true,"non_preemptive":true,"models":[{"id":"org/local-model","model":"org/local-model"}]}"#.utf8)
    }
    private func response(_ status: Int) -> HTTPURLResponse {
        HTTPURLResponse(url: URL(string: "http://127.0.0.1:8520")!, statusCode: status, httpVersion: nil, headerFields: [:])!
    }

    func testUnknownCapabilityNeverSubmitsPrompt() async {
        for (status, body) in [(404, Data()), (200, Data(#"{"version":3}"#.utf8)),
                               (200, Data(#"{"version":1,"path":"/v1/local-chat/completions","local_only":true,"non_preemptive":true,"models":[]}"#.utf8)),
                               (200, Data(#"{"version":2,"path":"/v1/local-chat/completions","local_only":false,"non_preemptive":true,"models":[]}"#.utf8)),
                               (200, Data(#"{"version":2,"path":"https://example.test/","local_only":true,"non_preemptive":true,"models":[]}"#.utf8)),
                               (302, Data())] {
            var paths: [String] = []
            let client = LocalApolloAsk { req in paths.append(req.url!.path); return (body, self.response(status)) }
            do { _ = try await client.answer(model: model, messages: [["role":"user", "content":"private"]]); XCTFail("accepted unknown capability") }
            catch { XCTAssertEqual(error as? LocalApolloAsk.Failure, .unsupported) }
            XCTAssertEqual(paths, ["/v1/local-chat/capabilities"])
        }
    }

    func testRedirectDelegateRejectsTheNewDestination() {
        let session = URLSession(configuration: .ephemeral)
        defer { session.invalidateAndCancel() }
        let task = session.dataTask(with: URL(string: "http://127.0.0.1:8520/v1/local-chat/capabilities")!)
        let redirected = URLRequest(url: URL(string: "https://example.test/private")!)
        var called = false
        LocalApolloAsk.NoRedirect().urlSession(session, task: task, willPerformHTTPRedirection: response(302), newRequest: redirected) { request in
            called = true; XCTAssertNil(request)
        }
        XCTAssertTrue(called)
    }

    func testExactLocalModelAndSuccessfulAnswer() async throws {
        var requests: [URLRequest] = []
        let client = LocalApolloAsk { req in
            requests.append(req)
            if req.httpMethod == "POST" {
                let body = try XCTUnwrap(JSONSerialization.jsonObject(with: XCTUnwrap(req.httpBody)) as? [String: Any])
                XCTAssertEqual(body["model"] as? String, self.model)
                XCTAssertEqual(body["stream"] as? Bool, false)
                return (Data(#"{"model":"org/local-model","choices":[{"finish_reason":"stop","message":{"content":"4"}}]}"#.utf8), self.response(200))
            }
            return (self.capability, self.response(200))
        }
        let answer = try await client.answer(model: model, messages: [["role":"user", "content":"2+2"]])
        XCTAssertEqual(answer, "4")
        XCTAssertEqual(requests.map { $0.url!.absoluteString }, ["http://127.0.0.1:8520/v1/local-chat/capabilities", "http://127.0.0.1:8520/v1/local-chat/completions"])
        XCTAssertNil(requests.last?.value(forHTTPHeaderField: "Authorization"))
    }

    func testPeerRefusalAdmissionAndPartialAreNotAnswersOrRetried() async {
        for (status, body, expected) in [
            (409, Data("/private/secret".utf8), LocalApolloAsk.Failure.peer),
            (423, Data("/private/secret".utf8), .resident),
            (503, Data("/private/secret".utf8), .busy),
            (200, Data(#"{"model":"org/local-model","choices":[{"finish_reason":"length","message":{"content":"partial"}}]}"#.utf8), .incomplete),
            (200, Data(#"{"model":"other","choices":[{"finish_reason":"stop","message":{"content":"wrong"}}]}"#.utf8), .invalidResponse),
            (200, Data(#"{"model":"org/local-model","choices":[{"finish_reason":"stop","message":{"content":"fake","tool_calls":[{}]}}]}"#.utf8), .invalidResponse),
            (200, Data(#"{"model":"org/local-model","choices":[{"finish_reason":"stop","message":{"role":"user","content":"fake"}}]}"#.utf8), .invalidResponse),
            (200, Data(#"{"error":{"message":"/private/secret"}}"#.utf8), .invalidResponse),
            (302, Data(), .failed),
        ] {
            var posts = 0
            let client = LocalApolloAsk { req in
                if req.httpMethod == "POST" { posts += 1; return (body, self.response(status)) }
                return (self.capability, self.response(200))
            }
            do { _ = try await client.answer(model: model, messages: []); XCTFail("accepted failure") }
            catch { XCTAssertEqual(error as? LocalApolloAsk.Failure, expected) }
            XCTAssertEqual(posts, 1)
            XCTAssertFalse(expected.message.contains("/private/secret"))
        }
    }

    func testUnavailableOrUnselectedModelDoesNotSubmit() async {
        var posts = 0
        let client = LocalApolloAsk { req in
            if req.httpMethod == "POST" { posts += 1 }
            return (self.capability, self.response(200))
        }
        for id in ["", "org/other@peer"] {
            do { _ = try await client.answer(model: id, messages: []); XCTFail("accepted unselected model") }
            catch { XCTAssertEqual(error as? LocalApolloAsk.Failure, .noModel) }
        }
        XCTAssertEqual(posts, 0)
    }

    func testPostCancellationAndLossDoNotLookUnavailable() async {
        for expected in [LocalApolloAsk.Failure.cancelled, .unknownOutcome] {
            let client = LocalApolloAsk { req in
                if req.httpMethod == "POST" {
                    if expected == .cancelled { throw CancellationError() }
                    throw LocalApolloAsk.Failure.unknownOutcome
                }
                return (self.capability,self.response(200))
            }
            do { _ = try await client.answer(model:model,messages:[]); XCTFail("failure became an answer") }
            catch { XCTAssertEqual(error as? LocalApolloAsk.Failure,expected) }
        }
    }
}
