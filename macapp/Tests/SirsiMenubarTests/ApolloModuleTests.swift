import XCTest
import WebKit
@testable import SirsiMenubar

final class ApolloModuleTests: XCTestCase {
    private func allows(_ s: String) -> Bool { ApolloOrigin.allows(URL(string: s)) }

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
