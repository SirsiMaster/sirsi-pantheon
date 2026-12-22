import SwiftUI
import WebKit
import AppKit

// The Apollo module IS Apollo: Apollo's own web pages (chat, model pill,
// Normal/Flash, speeds, Work/Lab/System) shown inside Pantheon's window.
//
// Address: the installed Apollo dashboard LaunchAgent (ai.sirsi.apollo.dashboard,
// cmd/apollo-dashboard `--addr` default) serves http://127.0.0.1:8488. A request
// whose Host is loopback and carries no Tailscale or forwarded header is the
// owner's own, so loopback needs no token; Pantheon never reads, stores or logs one.
enum ApolloOrigin {
    static let port = 8488
    static let pageURL = URL(string: "http://127.0.0.1:8488/?embed=pantheon")!

    // Exactly http://127.0.0.1:8488, no userinfo. A blob: URL counts only when
    // it was minted by that origin (Apollo's own downloads).
    static func allows(_ url: URL?) -> Bool {
        guard var s = url?.absoluteString else { return false }
        if s.lowercased().hasPrefix("blob:") { s.removeFirst(5) }
        guard !s.contains("\\"), !s.contains(where: { $0.isWhitespace }),
              let c = URLComponents(string: s) else { return false }
        return c.scheme?.lowercased() == "http" && c.host?.lowercased() == "127.0.0.1"
            && c.port == port && c.user == nil && c.password == nil
    }
}

extension ApolloOrigin {
    // Own origin loads; anything else is cancelled and goes to the browser only when a person clicked an http(s) link.
    static func decide(_ url: URL?, clicked: Bool, allows: (URL?) -> Bool = ApolloOrigin.allows) -> (allow: Bool, external: URL?) {
        if allows(url) { return (true, nil) }
        guard clicked, let u = url, ["http", "https"].contains(u.scheme?.lowercased() ?? "") else { return (false, nil) }
        return (false, u)
    }
}

enum ApolloPageLoad: Equatable { case idle, loading, loaded, failed }

enum ApolloHTTPResponse {
    static func failed(status: Int, isMainFrame: Bool) -> Bool {
        isMainFrame && !(200..<300).contains(status)
    }
}

enum ApolloModuleState: Equatable {
    case checking, notInstalled, notRunning, starting, unreachable, ready

    // overview is `sirsi apollo overview --json` state, nil when unread.
    static func resolve(overview: String?, page: ApolloPageLoad) -> Self {
        if page == .loaded { return .ready }
        switch overview {
        case "not_installed": return .notInstalled
        case "not_running": return .notRunning
        case "running": return page == .failed ? .unreachable : .starting
        default: return page == .failed ? .unreachable : .checking
        }
    }
}

enum ApolloPage: String, CaseIterable, Identifiable {
    case apollo = "Apollo", details = "Details", planner = "Run planner"
    var id: String { rawValue }
}

@MainActor final class ApolloWebController: NSObject, ObservableObject, WKNavigationDelegate, WKUIDelegate, WKDownloadDelegate {
    @Published private(set) var load: ApolloPageLoad = .idle
    @Published private(set) var overview: String?
    @Published private(set) var note: String?
    @Published private(set) var pageCommitted = false
    @Published private(set) var hasExposedPage = false
    var state: ApolloModuleState { .resolve(overview: overview, page: load) }
    var canInteractWhileLoading: Bool { load == .loading && hasExposedPage }
    private var activeNavigation: WKNavigation?
    private let supersededNavigations = NSHashTable<WKNavigation>.weakObjects()

    private let makeDataStore: @MainActor () -> WKWebsiteDataStore
    private let openExternal: (URL) -> Void
    private let readOverview: () async -> String?
    private let pageURL: URL
    private let allowsURL: (URL?) -> Bool

    // Its own persistent store so chats survive restarts (macOS 14+; 13 shares WebKit's default store).
    static func persistentStore() -> WKWebsiteDataStore {
        if #available(macOS 14, *) {
            return WKWebsiteDataStore(forIdentifier: UUID(uuidString: "5A1C0DE0-A901-4A10-9E55-0A9A11051111")!)
        }
        return .default()
    }

    // No script message handlers, no user scripts: the page gets no bridge into Pantheon.
    static func makeConfiguration(dataStore: WKWebsiteDataStore) -> WKWebViewConfiguration {
        let c = WKWebViewConfiguration()
        c.websiteDataStore = dataStore
        c.preferences.javaScriptCanOpenWindowsAutomatically = false
        return c
    }

    init(makeDataStore: @escaping @MainActor () -> WKWebsiteDataStore = ApolloWebController.persistentStore,
         openExternal: @escaping (URL) -> Void = { NSWorkspace.shared.open($0) },
         readOverview: @escaping () async -> String? = ApolloWebController.readOverviewState,
         pageURL: URL = ApolloOrigin.pageURL,
         allowsURL: @escaping (URL?) -> Bool = ApolloOrigin.allows) {
        self.makeDataStore = makeDataStore
        self.openExternal = openExternal
        self.readOverview = readOverview
        self.pageURL = pageURL
        self.allowsURL = allowsURL
    }

    nonisolated static func readOverviewState() async -> String? {
        struct Probe: Decodable { let state: String }
        let read = await SirsiEngine.runJSONRead(args: ["apollo", "overview", "--json"], timeoutSeconds: 12)
        guard read.exitStatus == 0 else { return nil }
        return (try? JSONDecoder().decode(Probe.self, from: read.data))?.state
    }

    // Created on first use, then kept by the workspace session: switching Pantheon
    // modules re-parents this view instead of rebuilding it, so an answer in progress survives.
    private(set) lazy var webView: WKWebView = {
        let w = WKWebView(frame: .zero, configuration: Self.makeConfiguration(dataStore: makeDataStore()))
        w.navigationDelegate = self
        w.uiDelegate = self
        return w
    }()

    func apply(dark: Bool, zoom: CGFloat) {
        webView.appearance = NSAppearance(named: dark ? .darkAqua : .aqua)
        if webView.pageZoom != zoom { webView.pageZoom = zoom }
    }

    // Retry every few seconds while visible; the caller's task is cancelled when the screen leaves.
    func keepTrying() async {
        while !Task.isCancelled {
            if state != .ready {
                // A committed page may already be serving a reply. A failure
                // after that point needs a person's explicit reload.
                if load == .idle || (load == .failed && !hasExposedPage) { loadPage() }
                let status = await readOverview()
                guard !Task.isCancelled else { return }
                overview = status
            } else { note = nil } // the reload note shows until the page is back and one tick has passed
            do { try await Task.sleep(nanoseconds: 4_000_000_000) } catch { return }
        }
    }

    func loadPage() {
        pageCommitted = false
        if let activeNavigation { supersededNavigations.add(activeNavigation) }
        activeNavigation = nil
        load = .loading
        activeNavigation = webView.load(URLRequest(url: pageURL))
        if activeNavigation == nil { load = .failed }
    }

    // MARK: navigation (only the exact loopback origin)

    func webView(_ w: WKWebView, decidePolicyFor action: WKNavigationAction,
                 decisionHandler: @escaping @MainActor @Sendable (WKNavigationActionPolicy) -> Void) {
        let d = ApolloOrigin.decide(action.request.url, clicked: action.navigationType == .linkActivated, allows: allowsURL)
        decisionHandler(d.allow ? (action.shouldPerformDownload ? .download : .allow) : .cancel)
        if let u = d.external { openExternal(u) }
    }

    func webView(_ w: WKWebView, decidePolicyFor response: WKNavigationResponse,
                 decisionHandler: @escaping @MainActor @Sendable (WKNavigationResponsePolicy) -> Void) {
        guard allowsURL(response.response.url) else { return decisionHandler(.cancel) }
        if let http = response.response as? HTTPURLResponse,
           ApolloHTTPResponse.failed(status: http.statusCode, isMainFrame: response.isForMainFrame) {
            // The policy callback has no navigation identity. Cancel this
            // response and let the navigation-specific failure callback update
            // state only if it still belongs to the active navigation.
            return decisionHandler(.cancel)
        }
        let attachment = (response.response as? HTTPURLResponse)?
            .value(forHTTPHeaderField: "Content-Disposition")?.lowercased().hasPrefix("attachment") == true
        decisionHandler(response.canShowMIMEType && !attachment ? .allow : .download)
    }

    func webView(_ w: WKWebView, didStartProvisionalNavigation n: WKNavigation!) {
        guard let n, !supersededNavigations.contains(n) else { return }
        if let activeNavigation, activeNavigation !== n { supersededNavigations.add(activeNavigation) }
        activeNavigation = n
        pageCommitted = false
        load = .loading
    }
    func webView(_ w: WKWebView, didCommit n: WKNavigation!) {
        guard let n, n === activeNavigation else { return }
        pageCommitted = true
        hasExposedPage = true
    }
    func webView(_ w: WKWebView, didFinish n: WKNavigation!) {
        guard let n, n === activeNavigation else { return }
        load = .loaded
    }
    func webView(_ w: WKWebView, didFail n: WKNavigation!, withError e: Error) {
        guard let n, n === activeNavigation else { return }; failed(e)
    }
    func webView(_ w: WKWebView, didFailProvisionalNavigation n: WKNavigation!, withError e: Error) {
        guard let n, n === activeNavigation else { return }; failed(e)
    }
    private func failed(_ e: Error) {
        // Stale callbacks were rejected by navigation identity above; a
        // cancellation of the current navigation still needs a terminal state.
        load = .failed
    }

    func webViewWebContentProcessDidTerminate(_ w: WKWebView) {
        note = "The Apollo page stopped unexpectedly, so Pantheon reloaded it. A reply that was being written may need to be asked again."
        loadPage()
    }

    func webView(_ w: WKWebView, navigationAction: WKNavigationAction, didBecome download: WKDownload) { download.delegate = self }
    func webView(_ w: WKWebView, navigationResponse: WKNavigationResponse, didBecome download: WKDownload) { download.delegate = self }

    // MARK: page requests

    // No popups: a new-window request is refused, and opens in the browser only if it was a click on an outside link.
    func webView(_ w: WKWebView, createWebViewWith c: WKWebViewConfiguration, for action: WKNavigationAction,
                 windowFeatures: WKWindowFeatures) -> WKWebView? {
        if let u = ApolloOrigin.decide(action.request.url, clicked: action.navigationType == .linkActivated, allows: allowsURL).external { openExternal(u) }
        return nil
    }

    func webView(_ w: WKWebView, requestMediaCapturePermissionFor origin: WKSecurityOrigin, initiatedByFrame f: WKFrameInfo,
                 type: WKMediaCaptureType, decisionHandler: @escaping @MainActor @Sendable (WKPermissionDecision) -> Void) { decisionHandler(.deny) }

    func webView(_ w: WKWebView, runOpenPanelWith p: WKOpenPanelParameters, initiatedByFrame f: WKFrameInfo,
                 completionHandler: @escaping @MainActor @Sendable ([URL]?) -> Void) {
        let panel = NSOpenPanel()
        panel.allowsMultipleSelection = p.allowsMultipleSelection
        panel.canChooseDirectories = p.allowsDirectories
        panel.begin { completionHandler($0 == .OK ? panel.urls : nil) }
    }

    func webView(_ w: WKWebView, runJavaScriptAlertPanelWithMessage m: String, initiatedByFrame f: WKFrameInfo,
                 completionHandler: @escaping @MainActor @Sendable () -> Void) {
        let a = NSAlert(); a.messageText = m; a.runModal(); completionHandler()
    }

    func webView(_ w: WKWebView, runJavaScriptConfirmPanelWithMessage m: String, initiatedByFrame f: WKFrameInfo,
                 completionHandler: @escaping @MainActor @Sendable (Bool) -> Void) {
        let a = NSAlert(); a.messageText = m; a.addButton(withTitle: "OK"); a.addButton(withTitle: "Cancel")
        completionHandler(a.runModal() == .alertFirstButtonReturn)
    }

    // MARK: downloads (always through a save panel, only from the exact origin)

    func download(_ d: WKDownload, decideDestinationUsing r: URLResponse, suggestedFilename: String) async -> URL? {
        await withCheckedContinuation { continuation in
            let panel = NSSavePanel()
            panel.nameFieldStringValue = suggestedFilename
            panel.begin { continuation.resume(returning: $0 == .OK ? panel.url : nil) }
        }
    }

    func download(_ d: WKDownload, willPerformHTTPRedirection r: HTTPURLResponse, newRequest: URLRequest,
                  decisionHandler: @escaping @MainActor @Sendable (WKDownload.RedirectPolicy) -> Void) {
        decisionHandler(allowsURL(newRequest.url) ? .allow : .cancel)
    }
}

// Re-parents the controller's one WKWebView into a fresh container each time the screen appears.
private struct ApolloWebHost: NSViewRepresentable {
    let controller: ApolloWebController
    let dark: Bool
    let zoom: CGFloat

    func makeNSView(context: Context) -> NSView {
        let box = NSView()
        let w = controller.webView
        w.frame = box.bounds
        w.autoresizingMask = [.width, .height]
        box.addSubview(w) // moves it out of any previous container
        return box
    }

    func updateNSView(_ box: NSView, context: Context) { controller.apply(dark: dark, zoom: zoom) }
}

// A planner can be opened from several workspaces. Keep its navigation stack
// in place so the visible Back control returns to that exact journey.
struct ApolloJourneyView: View {
    @ObservedObject var controller: ApolloWebController
    @ObservedObject var engine: SirsiEngine

    var body: some View {
        VStack(spacing: 0) {
            BackBar(title: "Apollo")
            ApolloModuleView(controller: controller, engine: engine)
        }
    }
}

struct ApolloModuleView: View {
    @ObservedObject var controller: ApolloWebController
    @ObservedObject var engine: SirsiEngine
    @Environment(\.colorScheme) private var colorScheme
    @Environment(\.sirsiTypeScale) private var typeScale
    @Environment(\.openPantheonWorkspace) private var openWorkspace

    var body: some View {
        ZStack(alignment: .top) {
            ApolloWebHost(controller: controller, dark: colorScheme == .dark, zoom: typeScale)
            if controller.state != .ready {
                if controller.load == .failed && controller.hasExposedPage {
                    HStack {
                        Text("Apollo’s page stopped loading.")
                        Button("Reload") { controller.loadPage() }
                    }
                    .sirsiFont(.caption).padding(8)
                    .background(PantheonTheme.canvas, in: RoundedRectangle(cornerRadius: 8)).padding(8)
                } else if controller.canInteractWhileLoading {
                    ProgressView("Loading Apollo…")
                        .sirsiFont(.caption).padding(8)
                        .background(PantheonTheme.canvas, in: RoundedRectangle(cornerRadius: 8))
                        .padding(8).allowsHitTesting(false)
                } else { status }
            }
            else if let note = controller.note {
                Text(note).sirsiFont(.caption).padding(8).background(.orange.opacity(0.2), in: RoundedRectangle(cornerRadius: 8)).padding(8)
            }
        }
        .task(id: engine.workspaceVisible) {
            guard engine.workspaceVisible else { return }
            await controller.keepTrying()
        }
    }

    private var status: some View {
        VStack(spacing: 12) {
            switch controller.state {
            case .notInstalled:
                Text("Apollo was not found in its usual locations.").sirsiFont(.title3, weight: .bold)
                Text("Install it from Stack Lab, then come back here.").foregroundStyle(.secondary)
                Button("Open Stack Lab") { openWorkspace?(.stackLab) }
            case .notRunning:
                Text("Apollo is installed but not running.").sirsiFont(.title3, weight: .bold)
                Text("Open the Apollo app. This screen opens by itself a few seconds later.").foregroundStyle(.secondary)
                Button("Open Apollo") {
                    if let url = NSWorkspace.shared.urlForApplication(withBundleIdentifier: "ai.sirsi.apollo") { NSWorkspace.shared.open(url) }
                }
            case .unreachable:
                Text("Apollo’s page is not responding.").sirsiFont(.title3, weight: .bold)
                Text("If Apollo is installed, open it to start its service. Pantheon keeps trying every few seconds.").foregroundStyle(.secondary)
                Button("Try now") { controller.loadPage() }
            case .starting:
                ProgressView("Apollo is starting…")
            default:
                ProgressView("Looking for Apollo…")
            }
            if let note = controller.note { Text(note).sirsiFont(.caption).foregroundStyle(.orange) }
        }
        .sirsiFont(.subheadline)
        .frame(maxWidth: .infinity, maxHeight: .infinity)
        .background(PantheonTheme.canvas)
    }
}
