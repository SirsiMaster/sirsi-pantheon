import XCTest
import WebKit
import Network
import Combine
@testable import SirsiMenubar

private final class FixtureHTTPStatus: @unchecked Sendable {
    private let lock = NSLock()
    private var healthy = false

    func status() -> String {
        lock.lock()
        defer { lock.unlock() }
        return healthy ? "200 OK" : "500 Internal Server Error"
    }

    func recover() {
        lock.lock()
        defer { lock.unlock() }
        healthy = true
    }
}

@MainActor private final class FixtureNavigationObserver: NSObject, WKNavigationDelegate {
    let controller: ApolloWebController
    private(set) var mainResponseStatuses: [Int] = []

    init(controller: ApolloWebController) { self.controller = controller }

    func webView(_ webView: WKWebView, decidePolicyFor action: WKNavigationAction,
                 decisionHandler: @escaping @MainActor @Sendable (WKNavigationActionPolicy) -> Void) {
        controller.webView(webView, decidePolicyFor: action, decisionHandler: decisionHandler)
    }

    func webView(_ webView: WKWebView, decidePolicyFor response: WKNavigationResponse,
                 decisionHandler: @escaping @MainActor @Sendable (WKNavigationResponsePolicy) -> Void) {
        if response.isForMainFrame, let http = response.response as? HTTPURLResponse {
            mainResponseStatuses.append(http.statusCode)
        }
        controller.webView(webView, decidePolicyFor: response, decisionHandler: decisionHandler)
    }

    func webView(_ webView: WKWebView, didStartProvisionalNavigation navigation: WKNavigation!) {
        controller.webView(webView, didStartProvisionalNavigation: navigation)
    }

    func webView(_ webView: WKWebView, didFinish navigation: WKNavigation!) {
        controller.webView(webView, didFinish: navigation)
    }

    func webView(_ webView: WKWebView, didFail navigation: WKNavigation!, withError error: Error) {
        controller.webView(webView, didFail: navigation, withError: error)
    }

    func webView(_ webView: WKWebView, didFailProvisionalNavigation navigation: WKNavigation!, withError error: Error) {
        controller.webView(webView, didFailProvisionalNavigation: navigation, withError: error)
    }
}

final class ApolloModuleTests: XCTestCase {
    private func allows(_ s: String) -> Bool { ApolloOrigin.allows(URL(string: s)) }

    func testHTTPFixtureKeepsFailingUntilExplicitRecovery() {
        let fixture = FixtureHTTPStatus()
        XCTAssertEqual(fixture.status(), "500 Internal Server Error")
        XCTAssertEqual(fixture.status(), "500 Internal Server Error")
        fixture.recover()
        XCTAssertEqual(fixture.status(), "200 OK")
    }

    func testOnlyTheExactLoopbackOriginIsAllowed() {
        for ok in ["http://127.0.0.1:8488/", "http://127.0.0.1:8488/?embed=pantheon#chat", "HTTP://127.0.0.1:8488/x",
                   "blob:http://127.0.0.1:8488/6f1c"] { XCTAssertTrue(allows(ok), ok) }
        XCTAssertTrue(ApolloOrigin.allows(ApolloOrigin.pageURL))
        for bad in ["http://127.0.0.1/", "http://127.0.0.1:8489/", "http://127.0.0.1:8520/", "https://127.0.0.1:8488/",
                    "http://localhost:8488/", "http://[::1]:8488/", "http://127.0.0.2:8488/", "http://127.1:8488/",
                    "http://127.0.0.1.:8488/", "http://127.0.0.1.evil.com:8488/", "http://evil-127.0.0.1:8488/",
                    "http://m5.taild727f7.ts.net:8488/", "http://127.0.0.1:8488@evil.com/", "http://evil.com@127.0.0.1:8488/",
                    "http://user:pw@127.0.0.1:8488/", "http://evil.com\\@127.0.0.1:8488/", "http://127.0.0.1:8488 @evil.com/",
                    "file:///etc/passwd", "file://127.0.0.1:8488/x", "data:text/html,hi", "javascript:alert(1)",
                    "about:blank", "blob:null/1", "blob:https://evil.com/1", "blob:blob:http://127.0.0.1:8488/1",
                    "ftp://127.0.0.1:8488/", "//127.0.0.1:8488/", ""] { XCTAssertFalse(allows(bad), bad) }
        XCTAssertFalse(ApolloOrigin.allows(nil))
    }

    func testRedirectsAreJudgedByTheirTarget() {
        // WebKit asks the policy for every redirect hop; an off-origin hop is cancelled.
        XCTAssertFalse(ApolloOrigin.decide(URL(string: "http://evil.com/landing"), clicked: false).allow)
        XCTAssertNil(ApolloOrigin.decide(URL(string: "http://evil.com/landing"), clicked: false).external)
    }

    func testOutsideLinksOpenTheBrowserOnlyAfterAClick() {
        let web = URL(string: "https://example.com/a")!
        XCTAssertEqual(ApolloOrigin.decide(web, clicked: true).external, web)
        XCTAssertNil(ApolloOrigin.decide(web, clicked: false).external)
        XCTAssertFalse(ApolloOrigin.decide(web, clicked: true).allow)
        for scheme in ["file:///etc/hosts", "javascript:alert(1)", "data:text/html,x", "sirsi-pantheon://open/maat"] {
            let d = ApolloOrigin.decide(URL(string: scheme), clicked: true)
            XCTAssertFalse(d.allow, scheme); XCTAssertNil(d.external, scheme)
        }
        let own = ApolloOrigin.decide(URL(string: "http://127.0.0.1:8488/lab"), clicked: true)
        XCTAssertTrue(own.allow); XCTAssertNil(own.external)
    }

    func testStatesInPlainWords() {
        typealias S = ApolloModuleState
        XCTAssertEqual(S.resolve(overview: nil, page: .idle), .checking)
        XCTAssertEqual(S.resolve(overview: "not_installed", page: .failed), .notInstalled)
        XCTAssertEqual(S.resolve(overview: "not_running", page: .failed), .notRunning)
        XCTAssertEqual(S.resolve(overview: "running", page: .loading), .starting)
        XCTAssertEqual(S.resolve(overview: "running", page: .idle), .starting)
        XCTAssertEqual(S.resolve(overview: "running", page: .failed), .unreachable)
        XCTAssertEqual(S.resolve(overview: "unknown", page: .failed), .unreachable)
        XCTAssertEqual(S.resolve(overview: nil, page: .failed), .unreachable)
        for o in [nil, "running", "not_running", "not_installed"] { XCTAssertEqual(S.resolve(overview: o, page: .loaded), .ready) }
    }

    func testHTTPFailuresOnlyChangeMainPageReadiness() {
        for status in [200, 201, 204, 299] {
            XCTAssertFalse(ApolloHTTPResponse.failed(status: status, isMainFrame: true))
        }
        for status in [300, 404, 500, 503] {
            XCTAssertTrue(ApolloHTTPResponse.failed(status: status, isMainFrame: true))
            XCTAssertFalse(ApolloHTTPResponse.failed(status: status, isMainFrame: false))
        }
    }

    @MainActor func testWebKitPolicyAndPermissionDelegatesAreExposed() {
        let controller = ApolloWebController(makeDataStore: { .nonPersistent() })
        let selectors = [
            "webView:decidePolicyForNavigationAction:decisionHandler:",
            "webView:decidePolicyForNavigationResponse:decisionHandler:",
            "webView:requestMediaCapturePermissionForOrigin:initiatedByFrame:type:decisionHandler:",
            "webView:runOpenPanelWithParameters:initiatedByFrame:completionHandler:",
            "webView:runJavaScriptAlertPanelWithMessage:initiatedByFrame:completionHandler:",
            "webView:runJavaScriptConfirmPanelWithMessage:initiatedByFrame:completionHandler:",
            "download:willPerformHTTPRedirection:newRequest:decisionHandler:"
        ]
        for name in selectors {
            XCTAssertTrue(controller.responds(to: NSSelectorFromString(name)), "Missing WebKit delegate: \(name)")
        }
    }

    @MainActor func testWebKitRejectsHTTPErrorAndRecovers() async throws {
        let parameters = NWParameters.tcp
        parameters.requiredLocalEndpoint = .hostPort(host: "127.0.0.1", port: .any)
        let listener = try NWListener(using: parameters)
        defer { listener.cancel() }
        let queue = DispatchQueue(label: "apollo-webkit-http-fixture")
        let listening = expectation(description: "local fixture listening")
        listener.stateUpdateHandler = { state in
            if case .ready = state { listening.fulfill() }
        }
        let fixture = FixtureHTTPStatus()
        listener.newConnectionHandler = { connection in
            connection.start(queue: queue)
            connection.receive(minimumIncompleteLength: 1, maximumLength: 65536) { _, _, _, _ in
                let status = fixture.status()
                let body = "<html><body>Apollo fixture</body></html>"
                let response = "HTTP/1.1 \(status)\r\nContent-Type: text/html\r\nContent-Length: \(body.utf8.count)\r\nConnection: close\r\n\r\n\(body)"
                connection.send(content: Data(response.utf8), completion: .contentProcessed { _ in connection.cancel() })
            }
        }
        listener.start(queue: queue)
        await fulfillment(of: [listening], timeout: 5)
        let port = try XCTUnwrap(listener.port?.rawValue)
        let url = try XCTUnwrap(URL(string: "http://127.0.0.1:\(port)/"))
        // An earlier request must not make WebKit's first navigation succeed.
        let (_, earlierResponse) = try await URLSession.shared.data(from: url)
        XCTAssertEqual((earlierResponse as? HTTPURLResponse)?.statusCode, 500)
        let controller = ApolloWebController(makeDataStore: { .nonPersistent() }, readOverview: { nil },
                                              pageURL: url, allowsURL: { candidate in
            guard let candidate else { return false }
            return candidate.scheme == "http" && candidate.host == "127.0.0.1" && candidate.port == Int(port)
        })
        let navigationObserver = FixtureNavigationObserver(controller: controller)
        controller.webView.navigationDelegate = navigationObserver
        let failed = expectation(description: "HTTP 500 is not ready")
        var observation = controller.$load.dropFirst().sink { state in
            if state == .failed { failed.fulfill() }
        }
        controller.loadPage()
        await fulfillment(of: [failed], timeout: 10)
        XCTAssertEqual(controller.state, .unreachable)
        XCTAssertTrue(navigationObserver.mainResponseStatuses.contains(500))
        observation.cancel()
        fixture.recover()
        let recovered = expectation(description: "HTTP 200 becomes ready")
        observation = controller.$load.dropFirst().sink { state in
            if state == .loaded { recovered.fulfill() }
        }
        controller.loadPage()
        await fulfillment(of: [recovered], timeout: 10)
        XCTAssertEqual(controller.state, .ready)
        XCTAssertTrue(navigationObserver.mainResponseStatuses.contains(200))
        observation.cancel()
    }

    @MainActor func testApolloPageStartsBeforeSlowStatusProbeReturns() async throws {
        let parameters = NWParameters.tcp
        parameters.requiredLocalEndpoint = .hostPort(host: "127.0.0.1", port: .any)
        let listener = try NWListener(using: parameters)
        defer { listener.cancel() }
        let queue = DispatchQueue(label: "apollo-slow-status-fixture")
        let listening = expectation(description: "local fixture listening")
        listener.stateUpdateHandler = { if case .ready = $0 { listening.fulfill() } }
        listener.newConnectionHandler = { connection in
            connection.start(queue: queue)
            connection.receive(minimumIncompleteLength: 1, maximumLength: 65536) { _, _, _, _ in
                let body = "<html><body>Apollo fixture</body></html>"
                let response = "HTTP/1.1 200 OK\r\nContent-Type: text/html\r\nContent-Length: \(body.utf8.count)\r\nConnection: close\r\n\r\n\(body)"
                connection.send(content: Data(response.utf8), completion: .contentProcessed { _ in connection.cancel() })
            }
        }
        listener.start(queue: queue)
        await fulfillment(of: [listening], timeout: 5)
        let port = try XCTUnwrap(listener.port?.rawValue)
        let url = try XCTUnwrap(URL(string: "http://127.0.0.1:\(port)/"))
        let controller = ApolloWebController(makeDataStore: { .nonPersistent() }, readOverview: {
            try? await Task.sleep(nanoseconds: 20_000_000_000)
            return "not_installed"
        }, pageURL: url, allowsURL: { candidate in
            candidate?.scheme == "http" && candidate?.host == "127.0.0.1" && candidate?.port == Int(port)
        })
        let loaded = expectation(description: "page loads while status is still pending")
        let observation = controller.$load.dropFirst().sink { if $0 == .loaded { loaded.fulfill() } }
        let retryTask = Task { await controller.keepTrying() }
        await fulfillment(of: [loaded], timeout: 8)
        retryTask.cancel()
        await retryTask.value
        observation.cancel()
        XCTAssertNil(controller.overview, "cancelled status probe must not publish stale state")
        XCTAssertEqual(controller.state, .ready)
    }

    @MainActor func testWebKitRejectsRedirectToAnotherLocalOrigin() async throws {
        let sourceParameters = NWParameters.tcp
        sourceParameters.requiredLocalEndpoint = .hostPort(host: "127.0.0.1", port: .any)
        let targetParameters = NWParameters.tcp
        targetParameters.requiredLocalEndpoint = .hostPort(host: "127.0.0.1", port: .any)
        let source = try NWListener(using: sourceParameters)
        let target = try NWListener(using: targetParameters)
        defer { source.cancel(); target.cancel() }
        let queue = DispatchQueue(label: "apollo-webkit-redirect-fixture")
        let sourceReady = expectation(description: "source listening")
        let targetReady = expectation(description: "target listening")
        source.stateUpdateHandler = { if case .ready = $0 { sourceReady.fulfill() } }
        target.stateUpdateHandler = { if case .ready = $0 { targetReady.fulfill() } }
        let targetRequest = expectation(description: "other origin receives no request")
        targetRequest.isInverted = true
        target.newConnectionHandler = { connection in
            targetRequest.fulfill()
            connection.cancel()
        }
        target.start(queue: queue)
        await fulfillment(of: [targetReady], timeout: 5)
        let targetPort = try XCTUnwrap(target.port?.rawValue)
        source.newConnectionHandler = { connection in
            connection.start(queue: queue)
            connection.receive(minimumIncompleteLength: 1, maximumLength: 65536) { _, _, _, _ in
                let response = "HTTP/1.1 302 Found\r\nLocation: http://127.0.0.1:\(targetPort)/redirected\r\nContent-Length: 0\r\nConnection: close\r\n\r\n"
                connection.send(content: Data(response.utf8), completion: .contentProcessed { _ in connection.cancel() })
            }
        }
        source.start(queue: queue)
        await fulfillment(of: [sourceReady], timeout: 5)
        let sourcePort = try XCTUnwrap(source.port?.rawValue)
        let rejected = expectation(description: "redirect target reaches the navigation policy")
        rejected.assertForOverFulfill = false
        let external = expectation(description: "automatic redirect is not opened externally")
        external.isInverted = true
        let url = try XCTUnwrap(URL(string: "http://127.0.0.1:\(sourcePort)/"))
        let controller = ApolloWebController(makeDataStore: { .nonPersistent() },
                                              openExternal: { _ in external.fulfill() },
                                              readOverview: { nil }, pageURL: url, allowsURL: { candidate in
            guard let candidate else { return false }
            if candidate.port == Int(targetPort) { rejected.fulfill() }
            return candidate.scheme == "http" && candidate.host == "127.0.0.1" && candidate.port == Int(sourcePort)
        })
        controller.loadPage()
        await fulfillment(of: [rejected], timeout: 10)
        await fulfillment(of: [targetRequest, external], timeout: 1)
        withExtendedLifetime(controller) {}
    }

    @MainActor func testPageSurvivesModuleSwitchesBecauseTheSessionOwnsIt() {
        let name = "ApolloModuleTests." + UUID().uuidString
        let store = UserDefaults(suiteName: name)!
        addTeardownBlock { UserDefaults(suiteName: name)?.removePersistentDomain(forName: name) }
        let session = PantheonWorkspaceSession(defaults: store)
        let web = session.apolloWeb
        session.select(.apollo); session.apolloPage = .planner
        session.select(.maat); session.select(.stackLab); session.select(.apollo)
        XCTAssertTrue(session.apolloWeb === web)
        XCTAssertEqual(web.load, .idle) // no web view was ever built by this test (it is created on first use)
        XCTAssertEqual(PantheonWorkspaceSession(defaults: store).apolloPage, .apollo)
    }

    @MainActor func testPageHasNoBridgeIntoPantheon() throws {
        let c = ApolloWebController.makeConfiguration(dataStore: .nonPersistent())
        XCTAssertTrue(c.userContentController.userScripts.isEmpty)
        XCTAssertFalse(c.preferences.javaScriptCanOpenWindowsAutomatically)
        let source = try String(contentsOfFile: #filePath.replacingOccurrences(
            of: "Tests/SirsiMenubarTests/ApolloModuleTests.swift", with: "Sources/SirsiMenubar/ApolloModuleView.swift"))
        for banned in ["add(Script", "addScriptMessageHandler", "WKScriptMessageHandler", "addUserScript", "evaluateJavaScript"] {
            XCTAssertFalse(source.contains(banned), banned)
        }
    }
}
