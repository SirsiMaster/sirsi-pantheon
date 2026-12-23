import XCTest
import WebKit
import Network
import Combine
import AppKit
import SwiftUI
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

private final class StreamingPageFixture: @unchecked Sendable {
    private let lock = NSLock()
    private var connection: NWConnection?
    private var count = 0
    private var healthy = false
    private var reject = false
    func hold(_ c: NWConnection) { lock.lock(); connection = c; count += 1; lock.unlock() }
    func requestCount() -> Int { lock.lock(); defer { lock.unlock() }; return count }
    func shouldFinish() -> Bool { lock.lock(); defer { lock.unlock() }; return healthy }
    func recover() { lock.lock(); healthy = true; lock.unlock() }
    func rejectNext() { lock.lock(); reject = true; lock.unlock() }
    func shouldReject() -> Bool { lock.lock(); defer { lock.unlock() }; return reject }
    func close() { lock.lock(); let c = connection; connection = nil; lock.unlock(); c?.cancel() }
}

@MainActor private final class FixtureNavigationObserver: NSObject, WKNavigationDelegate, WKDownloadDelegate {
    let controller: ApolloWebController
    private(set) var mainResponseStatuses: [Int] = []
    private(set) var lastStarted: WKNavigation?
    var onCommit: (() -> Void)?
    var onAction: ((URL?) -> Void)?
    var onDownload: (() -> Void)?
    var downloads: [WKDownload] = []

    init(controller: ApolloWebController) { self.controller = controller }

    func webView(_ webView: WKWebView, decidePolicyFor action: WKNavigationAction,
                 decisionHandler: @escaping @MainActor @Sendable (WKNavigationActionPolicy) -> Void) {
        onAction?(action.request.url)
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
        lastStarted = navigation
        controller.webView(webView, didStartProvisionalNavigation: navigation)
    }

    func webView(_ webView: WKWebView, didCommit navigation: WKNavigation!) {
        controller.webView(webView, didCommit: navigation)
        onCommit?()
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

    func webView(_ webView: WKWebView, navigationAction: WKNavigationAction, didBecome download: WKDownload) {
        downloads.append(download); download.delegate = self; onDownload?()
    }

    func webView(_ webView: WKWebView, navigationResponse: WKNavigationResponse, didBecome download: WKDownload) {
        downloads.append(download); download.delegate = self; onDownload?()
    }

    func download(_ download: WKDownload, decideDestinationUsing response: URLResponse, suggestedFilename: String) async -> URL? { nil }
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

    @MainActor func testWebKitCanUseCommittedPageBeforeNavigationFinishes() async throws {
        let parameters = NWParameters.tcp
        parameters.requiredLocalEndpoint = .hostPort(host: "127.0.0.1", port: .any)
        let listener = try NWListener(using: parameters)
        let fixture = StreamingPageFixture()
        defer { listener.cancel(); fixture.close() }
        let queue = DispatchQueue(label: "apollo-streaming-page-fixture")
        let listening = expectation(description: "local fixture listening")
        listener.stateUpdateHandler = { if case .ready = $0 { listening.fulfill() } }
        let prefix = "<html><body><button id='run' onclick='window.didRun=true'>Run</button>" + String(repeating: " ", count: 4096)
        let tail = "</body></html>"
        listener.newConnectionHandler = { connection in
            fixture.hold(connection)
            connection.start(queue: queue)
            connection.receive(minimumIncompleteLength: 1, maximumLength: 65536) { _, _, _, _ in
                if fixture.shouldReject() {
                    let response = "HTTP/1.1 503 Service Unavailable\r\nContent-Length: 0\r\nConnection: close\r\n\r\n"
                    connection.send(content: Data(response.utf8), completion: .contentProcessed { _ in connection.cancel() })
                    return
                }
                let header = "HTTP/1.1 200 OK\r\nContent-Type: text/html\r\nContent-Length: \(prefix.utf8.count + tail.utf8.count)\r\nConnection: close\r\n\r\n"
                let full = fixture.shouldFinish()
                connection.send(content: Data((header + prefix + (full ? tail : "")).utf8), completion: .contentProcessed { _ in
                    if full { connection.cancel() }
                })
            }
        }
        listener.start(queue: queue)
        await fulfillment(of: [listening], timeout: 5)
        let port = try XCTUnwrap(listener.port?.rawValue)
        let url = try XCTUnwrap(URL(string: "http://127.0.0.1:\(port)/"))
        let controller = ApolloWebController(makeDataStore: { .nonPersistent() }, readOverview: { nil }, pageURL: url, allowsURL: { candidate in
            candidate?.scheme == "http" && candidate?.host == "127.0.0.1" && candidate?.port == Int(port)
        })
        _ = NSApplication.shared
        let engine = SirsiEngine()
        engine.workspaceVisible = false
        let window = NSWindow(contentRect: NSRect(x: -10000, y: -10000, width: 600, height: 400), styleMask: [.borderless], backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        let host = NSHostingView(rootView: ApolloModuleView(controller: controller, engine: engine))
        window.contentView = host
        host.layoutSubtreeIfNeeded()
        defer { window.close() }
        let observer = FixtureNavigationObserver(controller: controller)
        let committed = expectation(description: "page begins rendering")
        observer.onCommit = { committed.fulfill() }
        controller.webView.navigationDelegate = observer
        XCTAssertFalse(controller.canInteractWhileLoading)
        controller.loadPage()
        await fulfillment(of: [committed], timeout: 8)
        observer.onCommit = nil
        XCTAssertEqual(controller.load, .loading)
        XCTAssertTrue(controller.canInteractWhileLoading)
        let oldNavigation = try XCTUnwrap(observer.lastStarted)
        host.layoutSubtreeIfNeeded()
        let hit = host.hitTest(NSPoint(x: 150, y: 150))
        XCTAssertTrue(hit === controller.webView || (hit?.isDescendant(of: controller.webView) ?? false), "the status overlay must not capture the page's mouse events")
        for _ in 0..<200 {
            if (try await controller.webView.evaluateJavaScript("!!document.getElementById('run')") as? Bool) == true { break }
            try await Task.sleep(nanoseconds: 100_000_000)
        }
        let clicked = try await controller.webView.evaluateJavaScript("document.getElementById('run').click(); window.didRun === true") as? Bool
        XCTAssertEqual(clicked, true)
        let failed = expectation(description: "interrupted committed page reports failure")
        var observation = controller.$load.dropFirst().sink { if $0 == .failed { failed.fulfill() } }
        fixture.close()
        await fulfillment(of: [failed], timeout: 8)
        observation.cancel()
        XCTAssertTrue(controller.pageCommitted)
        // The workspace can leave and return; the new retry task must not
        // reload a page that was already exposed to the person.
        let retryTask = Task { await controller.keepTrying() }
        try await Task.sleep(nanoseconds: 4_500_000_000)
        retryTask.cancel()
        await retryTask.value
        XCTAssertEqual(fixture.requestCount(), 1)
        fixture.recover()
        let finished = expectation(description: "explicit reload can recover")
        observation = controller.$load.dropFirst().sink { if $0 == .loaded { finished.fulfill() } }
        controller.loadPage()
        controller.webView(controller.webView, didStartProvisionalNavigation: oldNavigation)
        controller.webView(controller.webView, didCommit: oldNavigation)
        XCTAssertFalse(controller.pageCommitted, "a superseded navigation must not become current again")
        await fulfillment(of: [finished], timeout: 8)
        XCTAssertFalse(controller.canInteractWhileLoading)
        XCTAssertEqual(controller.state, .ready)
        observation.cancel()

        fixture.rejectNext()
        let provisionalFailure = expectation(description: "later navigation fails before committing")
        provisionalFailure.assertForOverFulfill = false
        observation = controller.$load.dropFirst().sink { if $0 == .failed { provisionalFailure.fulfill() } }
        controller.loadPage()
        await fulfillment(of: [provisionalFailure], timeout: 8)
        observation.cancel()
        XCTAssertFalse(controller.pageCommitted)
        XCTAssertTrue(controller.hasExposedPage)
        let requestsAtFailure = fixture.requestCount()
        let noRetry = Task { await controller.keepTrying() }
        try await Task.sleep(nanoseconds: 4_500_000_000)
        noRetry.cancel()
        await noRetry.value
        XCTAssertEqual(fixture.requestCount(), requestsAtFailure, "failed later navigation must not auto-reload the exposed page")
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

    @MainActor func testIntentionalExternalAndDownloadHandoffsPreserveLoadedPage() async throws {
        let parameters = NWParameters.tcp
        parameters.requiredLocalEndpoint = .hostPort(host: "127.0.0.1", port: .any)
        let listener = try NWListener(using: parameters)
        defer { listener.cancel() }
        let queue = DispatchQueue(label: "apollo-webkit-handoff-fixture")
        let listening = expectation(description: "local fixture listening")
        listener.stateUpdateHandler = { if case .ready = $0 { listening.fulfill() } }
        listener.newConnectionHandler = { connection in
            connection.start(queue: queue)
            connection.receive(minimumIncompleteLength: 1, maximumLength: 65536) { _, _, _, _ in
                let body = "<html><body><a id='outside' href='https://example.invalid/'>Outside</a><a id='download' href='/file' download>Download</a></body></html>"
                let response = "HTTP/1.1 200 OK\r\nContent-Type: text/html\r\nContent-Length: \(body.utf8.count)\r\nConnection: close\r\n\r\n\(body)"
                connection.send(content: Data(response.utf8), completion: .contentProcessed { _ in connection.cancel() })
            }
        }
        listener.start(queue: queue)
        await fulfillment(of: [listening], timeout: 5)
        let port = try XCTUnwrap(listener.port?.rawValue)
        let url = try XCTUnwrap(URL(string: "http://127.0.0.1:\(port)/"))
        let controller = ApolloWebController(makeDataStore: { .nonPersistent() }, openExternal: { _ in }, readOverview: { nil }, pageURL: url, allowsURL: { candidate in
            candidate?.scheme == "http" && candidate?.host == "127.0.0.1" && candidate?.port == Int(port)
        })
        let observer = FixtureNavigationObserver(controller: controller)
        controller.webView.navigationDelegate = observer
        let loaded = expectation(description: "page loads")
        let observation = controller.$load.dropFirst().sink { if $0 == .loaded { loaded.fulfill() } }
        controller.loadPage()
        await fulfillment(of: [loaded], timeout: 8)
        observation.cancel()
        let external = expectation(description: "external navigation reaches policy")
        observer.onAction = { if $0?.host == "example.invalid" { external.fulfill() } }
        _ = try await controller.webView.evaluateJavaScript("document.getElementById('outside').click()")
        await fulfillment(of: [external], timeout: 8)
        observer.onAction = nil
        try await Task.sleep(nanoseconds: 300_000_000)
        XCTAssertEqual(controller.state, .ready, "refused external navigation must not mark the page failed")
        let downloading = expectation(description: "download handed off")
        observer.onDownload = { downloading.fulfill() }
        _ = try await controller.webView.evaluateJavaScript("document.getElementById('download').click()")
        await fulfillment(of: [downloading], timeout: 8)
        try await Task.sleep(nanoseconds: 300_000_000)
        XCTAssertEqual(controller.state, .ready, "download must not mark the page failed")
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
