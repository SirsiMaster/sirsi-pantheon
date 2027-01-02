import SwiftUI
import Foundation
import AppKit
import os

// applyLog routes one-click-remediation outcomes to the unified logging system
// (Console.app / `log show --predicate 'subsystem == "ai.sirsi.pantheon"'`) —
// structured, queryable, and rotated by the OS, rather than an ad-hoc write to a
// /tmp file. Used to diagnose a failed apply (FDA / cancel / 0-cleaned).
private let applyLog = Logger(subsystem: "ai.sirsi.pantheon", category: "apply")

// Pantheon is deliberately a black, emerald, and gold product. Black owns the
// interface. Emerald is reserved for live/healthy state and one clear action;
// gold is reserved for the brand and consequential commitment. The result is a
// quiet operational surface, not a green dashboard.
enum PantheonTheme {
    static let canvas = Color(red: 0.008, green: 0.025, blue: 0.021)
    static let sidebar = Color(red: 0.016, green: 0.039, blue: 0.031)
    static let panel = Color(red: 0.027, green: 0.055, blue: 0.043)
    static let panelRaised = Color(red: 0.043, green: 0.075, blue: 0.059)
    static let emerald = Color(red: 0.431, green: 0.906, blue: 0.718)
    static let emeraldMuted = Color(red: 0.075, green: 0.22, blue: 0.14)
    static let gold = Color(red: 0.890, green: 0.784, blue: 0.471)
    static let goldMuted = Color(red: 0.50, green: 0.37, blue: 0.12)
    static let mutedText = Color(red: 0.643, green: 0.788, blue: 0.725)
    static let separator = Color(red: 0.137, green: 0.282, blue: 0.231)
    static let text = Color(red: 0.929, green: 0.957, blue: 0.937)
}

let gold = PantheonTheme.gold
let emerald = PantheonTheme.emerald

// Use the canonical Sirsi application mark in identity positions rather than an
// SF Symbol. The fallback is present only for development targets built without
// resources; release packaging binds the PNG byte-for-byte in package inventory.
struct PantheonBrandMark: View {
    let size: CGFloat
    @Environment(\.pantheonBrandImage) private var suppliedImage

    var body: some View {
        Group {
            if let image = suppliedImage ?? Bundle.main.url(forResource: "sirsi-logo-white", withExtension: "png").flatMap(NSImage.init(contentsOf:)) {
                Image(nsImage: image)
                    .resizable()
                    .interpolation(.high)
                    .scaledToFit()
            } else {
                Image(systemName: "eye.fill")
                    .resizable()
                    .scaledToFit()
                    .padding(size * 0.22)
                    .foregroundStyle(gold)
            }
        }
        .frame(width: size, height: size)
        .accessibilityLabel("Sirsi logo")
    }
}

private struct PantheonBrandImageKey: EnvironmentKey {
    static let defaultValue: NSImage? = nil
}
extension EnvironmentValues {
    var pantheonBrandImage: NSImage? {
        get { self[PantheonBrandImageKey.self] }
        set { self[PantheonBrandImageKey.self] = newValue }
    }
}

// openSystemURL opens a System Settings / file URL (e.g. the Full Disk Access
// pane). macOS cannot self-grant FDA — this is the one click that gets the user
// to the right pane so Sirsi can see and clean the whole workstation.
func openSystemURL(_ url: String) {
    let p = Process()
    p.executableURL = URL(fileURLWithPath: "/usr/bin/open")
    p.arguments = [url]
    try? p.run()
}

// registerForFullDiskAccess forces this app into the Full Disk Access list so
// there is actually a row to toggle. macOS never *prompts* for FDA: an app only
// appears in the list after it attempts a TCC-guarded `open()` and is denied —
// that denial is what registers it. Without this the FDA pane shows no
// "Sirsi Menubar" row at all, so the button looked like it pointed at nothing.
//
// We use the raw POSIX open(2) syscall, NOT Data(contentsOf:): Foundation tends
// to do an access(R_OK) preflight, take the TCC denial as EACCES, and bail
// before the real open() — but it is open() that TCC intercepts and registers.
// Fired both at launch (so the row exists before the user ever opens the pane)
// and on the button. The opens are expected to fail; failure is the point.
func registerForFullDiskAccess() {
    let home = FileManager.default.homeDirectoryForCurrentUser.path
    let protectedPaths = [
        home + "/Library/Application Support/com.apple.TCC/TCC.db",
        home + "/Library/Mail",
        home + "/Library/Messages/chat.db",
        home + "/Library/Safari/Bookmarks.plist",
    ]
    for path in protectedPaths {
        let fd = open(path, O_RDONLY)   // TCC intercepts; EPERM here registers us
        if fd >= 0 { close(fd) }
    }
}

// fullDiskAccessPaneURL is the System Settings deep link for the Full Disk
// Access list. macOS 13+ (Ventura → macOS 26) replaced the old System
// Preferences anchor `com.apple.preference.security` with the System Settings
// extension id below; the legacy id opens Settings but no longer resolves the
// `?Privacy_AllFiles` anchor, landing the user on a page with nothing to do.
let fullDiskAccessPaneURL =
    "x-apple.systempreferences:com.apple.settings.PrivacySecurity.extension?Privacy_AllFiles"

// revealAppInFinder opens Finder with this app bundle selected, so the user can
// drag it straight onto the Full Disk Access list. macOS does not let an app add
// itself to that list — the "+" button (or a drag) is the only sanctioned path —
// so we make the drag target one click away instead of pretending to self-grant.
func revealAppInFinder() {
    let url = URL(fileURLWithPath: Bundle.main.bundlePath)
    NSWorkspace.shared.activateFileViewerSelecting([url])
}

// sirsiArgs turns a CLI command string ("sirsi clean --confirm") into argv for
// SirsiEngine.run, dropping the leading binary name.
func sirsiArgs(_ command: String) -> [String] {
    var toks = command.split(separator: " ").map(String.init)
    if toks.first == "sirsi" { toks.removeFirst() }
    return toks
}

// RootView is the NavigationStack the popover hosts. Every screen pushes onto it
// and the native back button returns — the "persistent menubar that can go back"
// the user asked for. No screen ever kicks out to Terminal or a browser.
// ── Responsive type ──────────────────────────────────────────────────────────
//
// Desktop text size is a persisted presentation preference. Applying it through
// the environment keeps native layout and glyph rasterization while preserving
// each workspace's existing state and view identity.
private struct TypeScaleKey: EnvironmentKey { static let defaultValue: CGFloat = 1 }

enum PantheonTextSizePreference {
    static let key = "pantheon.textSizePercent"
    static let values = Array(stride(from: 100, through: 150, by: 10))

    static func normalized(_ value: Int?) -> Int {
        guard let value, values.contains(value) else { return 100 }
        return value
    }

    static func current(defaults: UserDefaults = .standard) -> Int {
        let stored = defaults.object(forKey: key) as? Int
        let value = normalized(stored)
        if stored != value { defaults.set(value, forKey: key) }
        return value
    }

    static func set(_ value: Int, defaults: UserDefaults = .standard) {
        defaults.set(normalized(value), forKey: key)
    }

    static func adjust(by delta: Int, defaults: UserDefaults = .standard) {
        set(min(150, max(100, current(defaults: defaults) + delta)), defaults: defaults)
    }
}

func pantheonScaledPointSize(_ size: CGFloat, scale: CGFloat) -> CGFloat {
    max(size, 12) * scale
}

extension EnvironmentValues {
    var sirsiTypeScale: CGFloat {
        get { self[TypeScaleKey.self] }
        set { self[TypeScaleKey.self] = newValue }
    }
}

// Kept for existing snapshot callers and width-scale consumers. The desktop
// workspace intentionally uses the persisted text-size preference instead.
func typeScale(forWidth width: CGFloat) -> CGFloat {
    let progress = min(max((width - 360) / (900 - 360), 0), 1)
    return 1 + 0.6 * progress
}

private struct ScaledFont: ViewModifier {
    @Environment(\.sirsiTypeScale) private var scale
    let size: CGFloat
    let weight: Font.Weight
    let design: Font.Design
    func body(content: Content) -> some View {
        content.font(.system(size: pantheonScaledPointSize(size, scale: scale), // sirsi:scaling-primitive
                             weight: weight, design: design))
    }
}

extension View {
    // sirsiFont replaces `.font(.system(size:weight:design:))` everywhere on this
    // surface. Same call shape, with the point size controlled by the desktop
    // text-size preference and a 12 pt floor for supporting copy.
    func sirsiFont(_ size: CGFloat, weight: Font.Weight = .regular,
                   design: Font.Design = .default) -> some View {
        modifier(ScaledFont(size: size, weight: weight, design: design))
    }
}

// Explicit semantic sizes keep body and secondary copy readable, with 12 pt as
// the minimum for supporting details.
enum SirsiTextStyle {
    case largeTitle, title, title2, title3, headline, body, callout, subheadline, footnote, caption, caption2

    var base: CGFloat {
        switch self {
        case .largeTitle: return 30
        case .title: return 24
        case .title2: return 19
        case .title3: return 17
        case .headline: return 16
        case .body: return 15
        case .callout, .subheadline: return 14
        case .footnote, .caption, .caption2: return 12
        }
    }

    // headline is the only style macOS renders bold by default.
    var defaultWeight: Font.Weight { self == .headline ? .bold : .regular }

}

private struct ScaledSemanticFont: ViewModifier {
    @Environment(\.sirsiTypeScale) private var scale
    let style: SirsiTextStyle
    let weight: Font.Weight?
    let design: Font.Design

    func body(content: Content) -> some View {
        content.font(.system(size: pantheonScaledPointSize(style.base, scale: scale), // sirsi:scaling-primitive
                             weight: weight ?? style.defaultWeight,
                             design: design))
    }
}

extension View {
    // Semantic styles use the same preference and minimum size as explicit
    // point-size calls.
    func sirsiFont(_ style: SirsiTextStyle, weight: Font.Weight? = nil,
                   design: Font.Design = .default) -> some View {
        modifier(ScaledSemanticFont(style: style, weight: weight, design: design))
    }
}

// ScaledFrame keeps a fixed-width element (glyph gutters, avatars) in step with
// the type it sits beside — without it, scaled text overflows a 28pt gutter.
private struct ScaledFrame: ViewModifier {
    @Environment(\.sirsiTypeScale) private var scale
    let width: CGFloat
    let height: CGFloat?
    func body(content: Content) -> some View {
        content.frame(width: width * scale, height: height.map { $0 * scale })
    }
}

extension View {
    func sirsiFrame(width: CGFloat, height: CGFloat? = nil) -> some View {
        modifier(ScaledFrame(width: width, height: height))
    }
}

// Nav is the explicit navigation stack. SwiftUI's NavigationStack, pushed inside
// this NSPanel, silently DROPPED the in-content BackBar of
// every drilled-in screen — the custom "‹ Back" row never rendered no matter
// what (proven exhaustively 2026-07-10: clean builds, insets, toolbar-hidden,
// fixed heights — none made it appear). So we drive navigation ourselves: a
// stack of destinations, a Back that pops it, and a top bar we fully control.
final class Nav: ObservableObject {
    struct Frame: Identifiable { let id = UUID(); let view: AnyView }
    @Published var stack: [Frame] = []
    private var forwardFrames: [Frame] = []
    private var fallbackApollo: ApolloWebController?
    var canGoBack: Bool { !stack.isEmpty }
    var canGoForward: Bool { !forwardFrames.isEmpty }

    @MainActor func fallbackApolloController(make: @MainActor () -> ApolloWebController = { ApolloWebController() }) -> ApolloWebController {
        if let fallbackApollo { return fallbackApollo }
        let controller = make()
        fallbackApollo = controller
        return controller
    }

    func push<V: View>(_ v: V) {
        forwardFrames.removeAll()
        stack.append(Frame(view: AnyView(v)))
    }

    func pop() {
        guard let frame = stack.last else { return }
        forwardFrames.append(frame)
        stack.removeLast()
    }

    func forward() {
        guard let frame = forwardFrames.popLast() else { return }
        stack.append(frame)
    }

    func popToRoot() {
        guard !stack.isEmpty || !forwardFrames.isEmpty else { return }
        forwardFrames.removeAll()
        stack = []
    }

    var atRoot: Bool { stack.isEmpty }
}

// NavLink is a drop-in replacement for NavLink { destination } label: {…}
// that pushes onto our own Nav instead of a NavigationStack. Same call shape, so
// converting a screen is a rename. The pushed destination inherits `nav` via the
// environment object, so nested NavLinks keep working to any depth.

// MaybeList — a List that stays a real List in the live app but renders as a
// plain stack under snapshot QA: ImageRenderer cannot draw NSTableView-backed
// Lists (they rasterize as a giant prohibition glyph), so every List-based
// screen was invisible to the harness. .listStyle on the stack is a no-op.
struct MaybeList<Content: View>: View {
    @Environment(\.snapshotMode) private var snapshotMode
    @ViewBuilder let content: Content
    var body: some View {
        if snapshotMode {
            VStack(alignment: .leading, spacing: 10) { content }
                .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
                .padding(12)
        } else {
            List { content }
        }
    }
}

// ScrollView has the same ImageRenderer limitation as List: its hosted content
// is blank in snapshot mode. This wrapper keeps the live app scrollable while
// rendering the identical stack directly for visual regression proof.
struct MaybeScroll<Content: View>: View {
    @Environment(\.snapshotMode) private var snapshotMode
    @ViewBuilder let content: Content
    var body: some View {
        if snapshotMode {
            content.frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
        } else {
            ScrollView { content }
        }
    }
}

// ImageRenderer cannot draw AppKit-backed prominent buttons: it substitutes a
// blank amber control with a prohibition glyph. SnapshotActionButton keeps the
// live control entirely native while giving visual QA a truthful, labelled
// representation of the same action. It never changes a live interaction.
// ImageRenderer (snapshot mode) cannot draw AppKit-backed bordered buttons and
// paints a yellow 🚫 placeholder instead. Draw the same label in snapshots.
struct SnapshotBorderedButton<Label: View>: View {
    @Environment(\.snapshotMode) private var snapshotMode
    var disabled = false
    let action: () -> Void
    @ViewBuilder let label: () -> Label

    var body: some View {
        if snapshotMode {
            label()
                .padding(.horizontal, 10).padding(.vertical, 5)
                .background(RoundedRectangle(cornerRadius: 6).fill(Color.primary.opacity(0.1)))
                .opacity(disabled ? 0.5 : 1)
        } else {
            Button(action: action, label: label).buttonStyle(.bordered).disabled(disabled)
        }
    }
}

struct SnapshotActionButton<Label: View>: View {
    @Environment(\.snapshotMode) private var snapshotMode
    let action: () -> Void
    let disabled: Bool
    @ViewBuilder let label: () -> Label

    init(disabled: Bool = false, action: @escaping () -> Void,
         @ViewBuilder label: @escaping () -> Label) {
        self.action = action
        self.disabled = disabled
        self.label = label
    }

    var body: some View {
        if snapshotMode {
            label()
                .foregroundStyle(Color.black)
                .frame(maxWidth: .infinity)
                .padding(.horizontal, 12)
                .padding(.vertical, 8)
                .background(RoundedRectangle(cornerRadius: 8).fill(gold))
                .opacity(disabled ? 0.5 : 1)
        } else {
            Button(action: action, label: label)
                .buttonStyle(.borderedProminent)
                .tint(gold)
                .disabled(disabled)
        }
    }
}

struct NavLink<Label: View, Destination: View>: View {
    @EnvironmentObject private var nav: Nav
    private let destination: () -> Destination
    private let label: () -> Label
    init(@ViewBuilder destination: @escaping () -> Destination, @ViewBuilder label: @escaping () -> Label) {
        self.destination = destination
        self.label = label
    }
    var body: some View {
        // No style here: a style set inside NavLink silently overrides any
        // .buttonStyle(.bordered/.borderedProminent) a caller applies outside it,
        // which left every "button" NavLink rendering as bare text. Callers choose.
        Button { nav.push(destination()) } label: { label() }
    }
}

struct RootView: View {
    @ObservedObject var engine: SirsiEngine
    @StateObject private var nav = Nav()

    var body: some View {
        // Wrapping the content in an explicit VStack (instead of a bare Group)
        // is what finally lets each pushed view's BackBar render — a bare Group
        // under the NSHostingView (sizingOptions: []) dropped the top row.
        //
        // No titlebar spacer here: the panel is a plain .titled window (NOT
        // fullSizeContentView, whatever the stale comment above Nav used to
        // claim), so AppKit already insets contentView by the 32pt titlebar —
        // NSWindow.contentRect(forFrameRect:) measures exactly that. The old
        // 50pt Color.clear stacked a SECOND clearance under the real one and
        // put ~82pt of dead space above every screen (owner, 2026-07-24:
        // "huge display gap ... on every window").
        //
        VStack(spacing: 0) {
            if let top = nav.stack.last {
                top.view.id(top.id)
            } else {
                HomeView(engine: engine)
            }
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .top)
        .environment(\.sirsiTypeScale, 1)
        // Every panel (re)open starts at a fresh Home. Pushed screens load their
        // command output once (.task) and would otherwise show it forever — the
        // RTK screen kept rendering output from a since-replaced binary.
        .onChange(of: engine.reopenTick) { _ in nav.popToRoot() }
        // Toast deep-link: a clicked owner-gated notification lands directly on
        // that item's action screen (set by AppDelegate.openOwnerItem).
        .onChange(of: engine.pendingOwnerItemID) { id in
            guard let id else { return }
            nav.popToRoot()
            nav.push(OwnerActionView(engine: engine, itemID: id))
            engine.pendingOwnerItemID = nil
        }
        .environmentObject(nav)
        // Keep the entire popover legible, including drilled-in screens that
        // use semantic caption/callout styles rather than Home's explicit sizes.
        .dynamicTypeSize(.large)
    }
}

// ── Home ─────────────────────────────────────────────────────────────────────

struct HomeView: View {
    @ObservedObject var engine: SirsiEngine

    var body: some View {
        PantheonControlCenterView(engine: engine)
    }
}

// CommandDeckView is the first screen: the operator should know, at a glance,
// whether local AI, compute, router, context, and risk are ready before opening
// a drill-down. It uses existing live engine state only; no decorative claims.
struct CommandDeckSignal {
    let title: String
    let detail: String
    let tint: Color
    var evidence: [String] = []
}

struct CommandDeckView: View {
    @ObservedObject var engine: SirsiEngine
    @Environment(\.snapshotMode) private var snapshotMode
    @Environment(\.colorScheme) private var colorScheme

    private var panelFill: Color {
        snapshotMode && colorScheme == .dark ? Color(red: 0.105, green: 0.105, blue: 0.105) : Color.primary.opacity(0.04)
    }

    private var tileFill: Color {
        snapshotMode && colorScheme == .dark ? Color(red: 0.145, green: 0.145, blue: 0.145) : Color.primary.opacity(0.035)
    }

    private var aiState: CommandDeckSignal {
        guard let llm = engine.localLLM else {
            return CommandDeckSignal(title: "Local AI", detail: "checking conduit", tint: .yellow)
        }
        if llm.healthy == true {
            let model = llm.model?.isEmpty == false ? llm.model! : "local model"
            let memory = llm.rssMB.map { " · \($0) MB" } ?? ""
            return CommandDeckSignal(title: "Local AI", detail: "\(model)\(memory)", tint: .green)
        }
        return CommandDeckSignal(title: "Local AI", detail: "offline or misregistered", tint: .red)
    }

    private var aiStatusLabel: String {
        guard let llm = engine.localLLM else { return "CHECK" }
        return llm.healthy == true ? "ONLINE" : "OFFLINE"
    }

    private var computeState: CommandDeckSignal {
        guard let v = engine.vitals else {
            return CommandDeckSignal(title: "Compute", detail: "reading pressure", tint: .yellow)
        }
        let evidence = [
            "swap \(SirsiEngine.human(v.swapUsedBytes))",
            v.top?.first.map { "top \($0.name) \(SirsiEngine.human($0.rssBytes))" },
        ].compactMap { $0 }
        switch v.pressure {
        case "critical":
            return CommandDeckSignal(title: "Compute", detail: "\(SirsiEngine.human(v.freeBytes)) free · critical", tint: .red, evidence: evidence)
        case "warn":
            return CommandDeckSignal(title: "Compute", detail: "\(SirsiEngine.human(v.freeBytes)) free · tight", tint: .orange, evidence: evidence)
        default:
            return CommandDeckSignal(title: "Compute", detail: "\(SirsiEngine.human(v.freeBytes)) free", tint: .green, evidence: evidence)
        }
    }

    private var routerState: CommandDeckSignal {
        CommandDeckSignal(title: "Ra fabric", detail: engine.routerSummary, tint: statusColor(engine.routerStatus))
    }

    private var contextState: CommandDeckSignal {
        let owner = engine.ownerGatedItems.count
        if owner > 0 {
            return CommandDeckSignal(title: "Context", detail: "\(owner) owner decision\(owner == 1 ? "" : "s")", tint: .yellow)
        }
        if engine.threadsReadError {
            return CommandDeckSignal(title: "Context", detail: "Thread status unavailable", tint: .secondary)
        }
        if !engine.threadsHasSnapshot {
            return CommandDeckSignal(title: "Context", detail: "Thread status not read", tint: .secondary)
        }
        if engine.threadsTotal > 0 {
            return CommandDeckSignal(title: "Context", detail: "\(engine.threadsTotal) live threads", tint: .green)
        }
        return CommandDeckSignal(title: "Context", detail: "wake digest ready", tint: .secondary)
    }

    private var riskState: CommandDeckSignal {
        if engine.healthStatus != "green" {
            return CommandDeckSignal(title: "Risk", detail: engine.healthSummary, tint: statusColor(engine.healthStatus))
        }
        if engine.scanInProgress || engine.scanOutcomeUnknown || engine.lastScanError != nil || engine.savedScanState != .available {
            return CommandDeckSignal(title: "Risk", detail: engine.hygieneSummary.title, tint: .secondary)
        }
        if engine.scanCoverageWarning != nil {
            return CommandDeckSignal(title: "Risk", detail: "Scan coverage unverified", tint: .yellow)
        }
        if engine.safeBytes >= SirsiEngine.wasteThreshold {
            return CommandDeckSignal(title: "Risk", detail: "\(SirsiEngine.human(engine.safeBytes)) reclaimable", tint: .yellow)
        }
        return CommandDeckSignal(title: "Risk", detail: "clean checkpoint", tint: .green)
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 10) {
            HStack(alignment: .firstTextBaseline) {
                VStack(alignment: .leading, spacing: 2) {
                    Text("Sirsi Command Deck")
                        .sirsiFont(18, weight: .bold)
                        .foregroundStyle(.primary)
                    Text("Local intelligence control plane")
                        .sirsiFont(12, weight: .semibold)
                        .foregroundStyle(gold)
                }
                Spacer()
                // The status capsule annotates the local AI — so it opens it.
                NavLink { AskSirsiView(engine: engine) } label: {
                    HStack(spacing: 6) {
                        Circle().fill(aiState.tint).frame(width: 8, height: 8)
                        Text(aiStatusLabel)
                            .sirsiFont(10, weight: .bold)
                            .foregroundStyle(.secondary)
                    }
                    .padding(.horizontal, 8)
                    .padding(.vertical, 5)
                    .background(Capsule().fill(tileFill))
                    .contentShape(Capsule())
                }.buttonStyle(.plain)
                .accessibilityLabel("\(aiStatusLabel) — open Ask Sirsi")
            }

            CanonicalFabricView(store:engine.fabricProjection,compact:true)

            VStack(alignment: .leading, spacing: 8) {
                // The hero annotates the local AI; tapping it opens Ask Sirsi.
                NavLink { AskSirsiView(engine: engine) } label: {
                    HStack(alignment: .top, spacing: 10) {
                        RoundedRectangle(cornerRadius: 3)
                            .fill(aiState.tint)
                            .frame(width: 4)
                        VStack(alignment: .leading, spacing: 3) {
                            Text(aiState.title)
                                .sirsiFont(24, weight: .bold)
                                .foregroundStyle(.primary)
                            Text(aiState.detail)
                                .sirsiFont(14, weight: .medium)
                                .foregroundStyle(.secondary)
                                .lineLimit(2)
                                .fixedSize(horizontal: false, vertical: true)
                        }
                        Spacer(minLength: 8)
                        Image(systemName: "chevron.right")
                            .sirsiFont(11, weight: .semibold)
                            .foregroundStyle(.tertiary)
                            .padding(.top, 6)
                    }
                    .contentShape(Rectangle())
                }.buttonStyle(.plain)
                .accessibilityLabel("\(aiState.title) — open Ask Sirsi")

                // Every chip is a drill-down into the surface it annotates (owner
                // gate): a chip that names a number the user cannot open teaches
                // them the panel is a poster, not an instrument. Context and Risk
                // pick their destination from the SAME condition that picked their
                // text, so the tap always lands on the thing the words describe.
                // Text and destination are derived ATOMICALLY: the route enum is
                // computed in the same body pass as the chip text and captured BY
                // VALUE in the destination closure. Re-reading engine state at tap
                // time could show "owner decisions" and open Threads if the engine
                // updated between render and tap (codex post-merge finding 3).
                let ctxRoute: DeckRoute = engine.ownerGatedItems.count > 0 ? .ownerActions : .threads
                let riskRoute: DeckRoute = engine.healthStatus != "green" ? .horus
                    : (engine.safeBytes >= SirsiEngine.wasteThreshold ? .anubis : .osiris)
                LazyVGrid(columns: [GridItem(.adaptive(minimum: 132), spacing: 8)], spacing: 8) {
                    CommandDeckMetric(state: computeState, fill: tileFill, destinationName: DeckRoute.horus.surfaceName) { HorusView(engine: engine) }
                    CommandDeckMetric(state: routerState, fill: tileFill, destinationName: DeckRoute.routerFabric.surfaceName) { RaFabricView(engine: engine) }
                    CommandDeckMetric(state: contextState, fill: tileFill, destinationName: ctxRoute.surfaceName) {
                        DeckRouteView(route: ctxRoute, engine: engine)
                    }
                    CommandDeckMetric(state: riskState, fill: tileFill, destinationName: riskRoute.surfaceName) {
                        DeckRouteView(route: riskRoute, engine: engine)
                    }
                }

                if let sentence = engine.lastRunSentence {
                    NavLink { ActivityView(engine: engine) } label: {
                        HStack(spacing: 4) {
                            Text(sentence)
                                .sirsiFont(12, weight: .medium)
                                .foregroundStyle(engine.lastRun?.outcome == "degraded" ? Color.orange : Color.secondary)
                                .lineLimit(2)
                                .fixedSize(horizontal: false, vertical: true)
                            Image(systemName: "chevron.right")
                                .sirsiFont(9, weight: .semibold)
                                .foregroundStyle(.tertiary)
                        }
                        .contentShape(Rectangle())
                    }.buttonStyle(.plain)
                    .accessibilityLabel("Last run — open Activity")
                }
            }
            .padding(12)
            .background(
                RoundedRectangle(cornerRadius: 8)
                    .fill(panelFill)
                    .overlay(RoundedRectangle(cornerRadius: 8).stroke(gold.opacity(0.34), lineWidth: 1))
            )

            HStack(spacing: 8) {
                CommandDeckNav(title: "Ask", symbol: "sparkles") {
                    AskSirsiView(engine: engine)
                }
                CommandDeckNav(title: "Ra fabric", symbol: "point.3.connected.trianglepath.dotted") {
                    RaFabricView(engine: engine)
                }
                CommandDeckNav(title: "Ops", symbol: "waveform.path.ecg") {
                    HorusView(engine: engine)
                }
                CommandDeckNav(title: "Insight", symbol: "scope") {
                    InsightView(engine: engine)
                }
            }

            HStack(spacing: 8) {
                Image(systemName: engine.autonomousOn ? "bolt.shield.fill" : "eye")
                    .foregroundStyle(engine.autonomousOn ? gold : Color.secondary)
                    .sirsiFrame(width: 18)
                VStack(alignment: .leading, spacing: 1) {
                    Text("Autonomous fixes")
                        .sirsiFont(14, weight: .semibold)
                    Text(engine.autonomousOn ? "enabled for safe health work" : "review-first mode")
                        .sirsiFont(11, weight: .medium)
                        .foregroundStyle(.secondary)
                }
                Spacer()
                Toggle("", isOn: Binding(
                    get: { engine.autonomousOn },
                    set: { on in Task { await engine.setAutonomous(on) } }
                ))
                .labelsHidden()
                .toggleStyle(.switch)
                .controlSize(.small)
            }
            .padding(.horizontal, 10)
            .padding(.vertical, 8)
            .background(RoundedRectangle(cornerRadius: 7).fill(panelFill))
        }
    }
}

// DeckRoute is a VALUE captured at render time, so the surface a tap opens is
// the one the chip's text described — text and destination cannot diverge.
enum DeckRoute {
    case horus, routerFabric, ownerActions, threads, anubis, osiris

    var surfaceName: String {
        switch self {
        case .horus: return "Horus — Ops"
        case .routerFabric: return "Ra — Fabric"
        case .ownerActions: return "Owner Actions"
        case .threads: return "Threads"
        case .anubis: return "Anubis — Hygiene"
        case .osiris: return "Osiris — Checkpoints"
        }
    }
}

struct DeckRouteView: View {
    let route: DeckRoute
    @ObservedObject var engine: SirsiEngine

    var body: some View {
        switch route {
        case .horus: HorusView(engine: engine)
        case .routerFabric: RaFabricView(engine: engine)
        case .ownerActions: OwnerActionsListView(engine: engine)
        case .threads: ThreadsView(engine: engine)
        case .anubis: AnubisView(engine: engine)
        case .osiris: RiskView(engine: engine)
        }
    }
}

// CommandDeckMetric is a DRILL-DOWN, not a poster (owner gate 2026-07-30):
// every chip on the deck opens the surface whose state it annotates. The
// chevron and hover ring exist so it also LOOKS openable — an affordance the
// user cannot see is one they will never try.
struct CommandDeckMetric<Destination: View>: View {
    let state: CommandDeckSignal
    let fill: Color
    // Named so the accessibility label can say where the tap actually lands —
    // "open Context" names the chip, not the surface (codex post-merge finding 4).
    let destinationName: String
    @ViewBuilder let destination: () -> Destination
    @State private var hovering = false

    var body: some View {
        NavLink { destination() } label: {
            VStack(alignment: .leading, spacing: 4) {
                HStack(spacing: 6) {
                    Circle().fill(state.tint).frame(width: 7, height: 7)
                    Text(state.title.uppercased())
                        .sirsiFont(9, weight: .bold)
                        .foregroundStyle(.secondary)
                        .lineLimit(1)
                    Spacer(minLength: 2)
                    Image(systemName: "chevron.right")
                        .sirsiFont(8, weight: .semibold)
                        .foregroundStyle(hovering ? .secondary : .tertiary)
                }
                Text(state.detail)
                    .sirsiFont(12, weight: .semibold)
                    .foregroundStyle(.primary)
                    .lineLimit(2)
                    .fixedSize(horizontal: false, vertical: true)
                ForEach(state.evidence, id: \.self) { line in
                    Text(line)
                        .sirsiFont(10, weight: .medium)
                        .foregroundStyle(.secondary)
                        .lineLimit(1)
                }
            }
            .frame(maxWidth: .infinity, minHeight: state.evidence.isEmpty ? 46 : 70, alignment: .topLeading)
            .padding(8)
            .background(
                RoundedRectangle(cornerRadius: 7)
                    .fill(fill)
                    .overlay(RoundedRectangle(cornerRadius: 7)
                        .stroke(hovering ? Color.secondary.opacity(0.35) : .clear, lineWidth: 1))
            )
            .contentShape(Rectangle())
        }.buttonStyle(.plain)
        .onHover { hovering = $0 }
        .accessibilityLabel("\(state.title): \(state.detail) — open \(destinationName)")
    }
}

struct CommandDeckNav<Destination: View>: View {
    let title: String
    let symbol: String
    private let destination: () -> Destination

    init(title: String, symbol: String, @ViewBuilder destination: @escaping () -> Destination) {
        self.title = title
        self.symbol = symbol
        self.destination = destination
    }

    var body: some View {
        NavLink { destination() } label: {
            Label(title, systemImage: symbol).lineLimit(1)
        }.buttonStyle(.bordered)
    }
}

// statusColor maps the canonical green/amber/red roll-up to a dot/label colour.
func statusColor(_ status: String) -> Color {
    switch status {
    case "red": return .red
    case "amber": return .yellow
    default: return .green
    }
}

// findingColor colours a single finding's dot per the rubric (Go severity scale:
// 0 OK · 1 Info · 2 Warn · 3 Critical). A 7-day TREND critical is amber, not red —
// only a LIVE critical is act-now red, matching guard.HealthStatus.
func findingColor(_ f: DiagFinding) -> Color {
    switch f.severity {
    case 0, 1: return .green       // OK / Info
    case 2: return .yellow         // Warn
    default: return (f.trend ?? false) ? .yellow : .red  // Critical: trend → amber
    }
}

// insightSeverityColor maps an Insight signal's ALREADY-rolled-up severity
// (0 green · 1 amber · 2 red) to a dot. Distinct from findingColor's raw scale.
func insightSeverityColor(_ sev: Int) -> Color {
    switch sev {
    case 0: return .green
    case 1: return .yellow
    default: return .red
    }
}

// DeityRow: `detail` is LIVE STATE ONLY (a count, a verdict, a repo under
// audit) — never a static category label. A row with nothing current to say
// shows just its name; fake-state chips are what made Home unreadable
// (owner, 2026-07-22). Dot colors: red broken · yellow waiting-on-someone ·
// green good; a dot never accompanies neutral text.
struct DeityRow: View {
    let glyph: String; let title: String
    var detail: String? = nil
    var dot: Color? = nil
    @Environment(\.snapshotMode) private var snapshotMode
    @Environment(\.colorScheme) private var colorScheme
    private var panelFill: Color {
        snapshotMode && colorScheme == .dark ? Color(red: 0.105, green: 0.105, blue: 0.105) : Color.primary.opacity(0.04)
    }
    var body: some View {
        HStack(spacing: 10) {
            Text(glyph).sirsiFont(20).sirsiFrame(width: 28)
            Text(title).sirsiFont(15, weight: .semibold)
            Spacer()
            if let dot { Circle().fill(dot).frame(width: 7, height: 7) }
            if let detail {
                Text(detail).sirsiFont(14, weight: .medium).foregroundStyle(.secondary)
            }
            Image(systemName: "chevron.right").sirsiFont(13, weight: .medium).foregroundStyle(.tertiary)
        }
        .padding(.vertical, 8).padding(.horizontal, 10)
        .contentShape(Rectangle())
        .background(RoundedRectangle(cornerRadius: 7).fill(panelFill))
    }
}

// BackBar is the in-content "‹ Back" header every drilled-in screen needs. On
// macOS a NavigationStack draws its back button in the host window's toolbar —
// which an NSPopover does not have — so the native control is invisible and the
// user gets trapped. This calls @Environment(\.dismiss) to pop the stack
// regardless of toolbar chrome. Put it at the very top of each pushed view.
struct BackBar: View {
    @EnvironmentObject private var nav: Nav
    let title: String
    var body: some View {
        HStack(spacing: 6) {
            if nav.atRoot {
                Spacer()
                Text(title).sirsiFont(12, weight: .semibold).foregroundStyle(.secondary)
                Spacer()
            } else {
                Button { nav.pop() } label: {
                // The LABEL is the hit area for a .plain button — the bare
                // chevron+text was a ~40×16pt target the owner had to "click
                // around a few times to actuate" (2026-07-09). Pad it to a
                // 44pt-class target and make the whole padded region tappable.
                HStack(spacing: 4) {
                    Image(systemName: "chevron.left").sirsiFont(12, weight: .semibold)
                    Text("Back").sirsiFont(12)
                }
                .padding(.vertical, 10)
                .padding(.leading, 12)
                .padding(.trailing, 24)
                .contentShape(Rectangle())
                }
                .buttonStyle(.borderless).foregroundStyle(gold)
                Spacer()
                Text(title).sirsiFont(12, weight: .semibold).foregroundStyle(.secondary)
                Spacer()
                // invisible spacer mirroring the back button keeps the title centered
                HStack(spacing: 4) {
                    Image(systemName: "chevron.left").sirsiFont(12)
                    Text("Back").sirsiFont(12)
                }
                .padding(.leading, 12).padding(.trailing, 24)
                .opacity(0)
            }
        }
        .padding(.vertical, 0)
        .contentShape(Rectangle())
        Divider()
    }
}

// ── Full Disk Access guide ───────────────────────────────────────────────────
// macOS has no API for an app to grant itself (or even reliably list itself in)
// Full Disk Access — the list is user-managed via "+". This screen is honest
// about that: it opens the right pane AND reveals the app for drag-to-add, with
// the exact steps, instead of a one-click button that silently does nothing.
struct FDAGuideView: View {
    @EnvironmentObject private var nav: Nav
    var returnToTrash = false
    @State private var settingsOpenFailed = false
    private let guide = PantheonAccessGuide()

    // Same owned custom stack as BackBar; this screen is not a sheet or
    // NavigationStack destination, so presentation dismissal is not a return.
    func returnToOrigin(using nav: Nav) { nav.pop() }

    private var steps: [(String, String)] {
        [
            ("1", "Tap “Open Full Disk Access” below. If the list does not appear, open System Settings → Privacy & Security → Full Disk Access yourself."),
            ("2", "Click the + button (or drag “\(guide.appName)” in from the Finder window we reveal)."),
            ("3", "Review the entry for \(guide.appName) and enable it only if you choose to grant access."),
        ]
    }

    var body: some View {
        VStack(spacing: 0) {
            BackBar(title: "Full Disk Access")
            MaybeScroll {
                VStack(alignment: .leading, spacing: 14) {
                    Text("Grant Full Disk Access")
                        .sirsiFont(.headline).foregroundStyle(gold)
                    Text("\(guide.appName) cannot grant its own access. A folder denial may involve permissions or privacy restrictions; it does not prove Full Disk Access is missing. Review access yourself in macOS:")
                        .sirsiFont(.callout).foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)

                    VStack(alignment: .leading, spacing: 10) {
                        ForEach(steps, id: \.0) { step in
                            HStack(alignment: .top, spacing: 10) {
                                Text(step.0)
                                    .sirsiFont(12, weight: .bold)
                                    .frame(width: 20, height: 20)
                                    .background(Circle().fill(gold.opacity(0.20)))
                                    .foregroundStyle(gold)
                                Text(step.1).sirsiFont(12)
                                    .fixedSize(horizontal: false, vertical: true)
                            }
                        }
                    }

                    VStack(spacing: 8) {
                        Button {
                            settingsOpenFailed = !guide.openSettings(open: { NSWorkspace.shared.open($0) },
                                                                      reveal: { NSWorkspace.shared.activateFileViewerSelecting([$0]) })
                        } label: {
                            Label("Open Full Disk Access", systemImage: "lock.open")
                        }
                        .buttonStyle(.borderedProminent)

                        if settingsOpenFailed {
                            Text("System Settings could not be opened. Open System Settings → Privacy & Security → Full Disk Access yourself. Access has not been checked.")
                                .sirsiFont(.caption).foregroundStyle(.secondary)
                                .fixedSize(horizontal: false, vertical: true)
                        }

                        Button {
                            revealAppInFinder()
                        } label: {
                            Label("Reveal \(guide.appName) in Finder", systemImage: "folder")
                        }
                        .buttonStyle(.bordered)
                    }

                    if returnToTrash {
                        Text("Return to Trash, then explicitly start a fresh browse. Access is not confirmed until that read succeeds. Old selections and approvals are discarded. If macOS requires a relaunch, do so yourself; Pantheon will not restart automatically.")
                            .sirsiFont(12).foregroundStyle(.secondary)
                            .fixedSize(horizontal: false, vertical: true)
                        Button("Back to Trash") { returnToOrigin(using: nav) }.buttonStyle(.bordered)
                    }
                }
                .padding(16)
                .frame(maxWidth: .infinity, alignment: .leading)
            }
            .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
        }
        .navigationTitle("Full Disk Access")
    }
}

// ── Horus — Ops (health → cause) ─────────────────────────────────────────────

struct HorusView: View {
    @ObservedObject var engine: SirsiEngine

    private static let memoryChecks: Set<String> = [
        "RAM Pressure", "Memory Death Spiral", "Swap", "Top Memory Consumers",
        "Process Footprint", "Duplicate Model Brokers",
    ]

    private var memoryFindings: [DiagFinding] {
        engine.health.filter { Self.memoryChecks.contains($0.check) }
    }
    private var memoryIssues: [DiagFinding] { memoryFindings.filter { $0.severity >= 2 } }
    private var otherIssues: [DiagFinding] {
        engine.health.filter { $0.severity >= 2 && !Self.memoryChecks.contains($0.check) }
    }
    private var quietFindings: [DiagFinding] { engine.health.filter { $0.severity < 2 } }

    private var statusTitle: String {
        switch engine.healthStatus {
        case "red": return "System needs attention"
        case "amber": return "Worth a look"
        default: return "Your Mac looks good"
        }
    }

    private var statusDetail: String {
        let n = engine.healthIssueCount
        if n == 0 { return "No active issues. Horus is watching quietly." }
        let count = "\(n) check\(n == 1 ? "" : "s") need attention."
        return memoryIssues.count > 1 ? count + " Related signals are grouped into one clear story." : count
    }

    var body: some View {
        VStack(spacing: 0) {
            BackBar(title: "Horus — Ops")
            if engine.health.isEmpty {
                VStack(spacing: 10) {
                    if engine.healthLoading { ProgressView() }
                    Text(engine.healthLoading ? "Checking system health…" : "No health data")
                        .sirsiFont(.callout).foregroundStyle(.secondary)
                }.frame(maxWidth: .infinity, maxHeight: .infinity)
            } else {
                MaybeScroll {
                    VStack(alignment: .leading, spacing: 14) {
                        HorusStatusCard(status: engine.healthStatus, title: statusTitle,
                                        detail: statusDetail, issueCount: engine.healthIssueCount)

                        if !memoryIssues.isEmpty {
                            SectionLabel("WHAT'S HAPPENING")
                            HorusMemoryStory(engine: engine, findings: memoryFindings,
                                             issueCount: memoryIssues.count)
                        }

                        if !otherIssues.isEmpty {
                            SectionLabel(memoryIssues.isEmpty ? "WHAT'S HAPPENING" : "ALSO NEEDS ATTENTION")
                            VStack(spacing: 0) {
                                ForEach(Array(otherIssues.enumerated()), id: \.element.id) { index, finding in
                                    HealthRow(engine: engine, finding: finding)
                                        .padding(.horizontal, 10).padding(.vertical, 5)
                                    if index != otherIssues.count - 1 { Divider().padding(.leading, 26) }
                                }
                            }
                            .background(RoundedRectangle(cornerRadius: 12).fill(Color.primary.opacity(0.045)))
                        }

                        if !quietFindings.isEmpty {
                            DisclosureGroup {
                                VStack(spacing: 0) {
                                    ForEach(Array(quietFindings.enumerated()), id: \.element.id) { index, finding in
                                        HealthRow(engine: engine, finding: finding)
                                            .padding(.horizontal, 8).padding(.vertical, 4)
                                        if index != quietFindings.count - 1 { Divider().padding(.leading, 24) }
                                    }
                                }.padding(.top, 6)
                            } label: {
                                HStack(spacing: 8) {
                                    Image(systemName: "checkmark.circle.fill").foregroundStyle(.green)
                                    Text("Healthy checks").sirsiFont(12, weight: .semibold)
                                    Spacer()
                                    Text("\(quietFindings.count)").sirsiFont(.caption).foregroundStyle(.secondary)
                                }
                            }
                            .padding(12)
                            .background(RoundedRectangle(cornerRadius: 12).fill(Color.primary.opacity(0.035)))
                        }
                    }
                    .padding(14)
                }
            }
            Divider()
            if engine.healthLoading {
                HStack(spacing: 8) {
                    ProgressView().controlSize(.small)
                    Text("Rechecking this Mac…")
                        .sirsiFont(.caption, weight: .semibold)
                        .foregroundStyle(.secondary)
                    Spacer()
                }
                .padding(.horizontal, 14)
                .padding(.vertical, 12)
            } else {
                SnapshotActionButton {
                    Task { await engine.diagnose(force: true) }
                } label: {
                    Label("Recheck this Mac", systemImage: "arrow.clockwise")
                }
                .accessibilityHint("Runs a fresh local Horus health observation. It does not repair, terminate, or install anything.")
                .padding(.horizontal, 14)
                .padding(.vertical, 10)
            }
        }
        .navigationTitle("Horus — Ops")
    }
}

// The calm overview keeps the canonical roll-up exactly as reported by Go, but
// expresses it in human language. Colour is a compact accent, never a wall of
// alarm text; the explanation carries the meaning for accessibility.
private struct HorusStatusCard: View {
    let status: String
    let title: String
    let detail: String
    let issueCount: Int

    private var label: String {
        switch status { case "red": return "Critical"; case "amber": return "Attention"; default: return "Healthy" }
    }

    var body: some View {
        HStack(alignment: .top, spacing: 12) {
            ZStack {
                Circle().fill(statusColor(status).opacity(0.16)).frame(width: 38, height: 38)
                Image(systemName: status == "green" ? "checkmark" : "waveform.path.ecg")
                    .sirsiFont(15, weight: .semibold).foregroundStyle(statusColor(status))
            }
            VStack(alignment: .leading, spacing: 5) {
                HStack(alignment: .firstTextBaseline) {
                    Text(title).sirsiFont(16, weight: .semibold)
                    Spacer(minLength: 8)
                    Text(label.uppercased()).sirsiFont(.caption2, weight: .bold)
                        .foregroundStyle(statusColor(status))
                        .padding(.horizontal, 7).padding(.vertical, 3)
                        .background(Capsule().fill(statusColor(status).opacity(0.12)))
                }
                Text(detail).sirsiFont(.callout).foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
            }
        }
        .padding(14)
        .background(RoundedRectangle(cornerRadius: 14).fill(Color.primary.opacity(0.055)))
        .overlay(RoundedRectangle(cornerRadius: 14).stroke(Color.primary.opacity(0.07)))
        .accessibilityElement(children: .combine)
        .accessibilityLabel(issueCount == 0 ? "\(label). \(detail)" : "\(label). \(issueCount) checks need attention. \(detail)")
    }
}

// Memory findings are intentionally different measurements (live usage, peak
// footprint, system pressure, broker count). Presenting each as a peer row made
// one process look like several unrelated emergencies. This card preserves all
// measurements while telling one story and offering one path to the strongest
// actionable finding.
private struct HorusMemoryStory: View {
    @ObservedObject var engine: SirsiEngine
    let findings: [DiagFinding]
    let issueCount: Int

    private var actionable: DiagFinding {
        findings.sorted {
            if $0.severity != $1.severity { return $0.severity > $1.severity }
            return !($0.fix ?? "").isEmpty && ($1.fix ?? "").isEmpty
        }.first!
    }
    private var current: DiagFinding? { findings.first { $0.check == "Top Memory Consumers" } }
    private var peak: DiagFinding? { findings.first { $0.check == "Process Footprint" } }
    private var pressure: DiagFinding? {
        findings.first { $0.check == "RAM Pressure" || $0.check == "Memory Death Spiral" || $0.check == "Swap" }
    }
    private var broker: DiagFinding? { findings.first { $0.check == "Duplicate Model Brokers" } }

    var body: some View {
        NavLink { FindingView(engine: engine, finding: actionable) } label: {
            VStack(alignment: .leading, spacing: 11) {
                HStack(spacing: 9) {
                    ZStack {
                        RoundedRectangle(cornerRadius: 8).fill(findingColor(actionable).opacity(0.15))
                        Image(systemName: "memorychip").foregroundStyle(findingColor(actionable))
                    }.frame(width: 34, height: 34)
                    VStack(alignment: .leading, spacing: 1) {
                        Text("Memory load").sirsiFont(14, weight: .semibold)
                        Text("\(issueCount) related check\(issueCount == 1 ? "" : "s") · one system story")
                            .sirsiFont(.caption).foregroundStyle(.secondary)
                    }
                    Spacer()
                    Image(systemName: "chevron.right").sirsiFont(.caption).foregroundStyle(.tertiary)
                }

                if let current { HorusEvidence(label: "NOW", text: current.message) }
                if let peak { HorusEvidence(label: "PEAK", text: peak.message) }
                if current == nil, let pressure { HorusEvidence(label: "NOW", text: pressure.message) }

                if let broker, broker.severity < 2 {
                    HStack(spacing: 5) {
                        Image(systemName: "checkmark.circle.fill").foregroundStyle(.green)
                        Text(broker.message).sirsiFont(.caption).foregroundStyle(.secondary)
                    }
                }
            }
            .padding(14)
            .background(RoundedRectangle(cornerRadius: 14).fill(Color.primary.opacity(0.055)))
            .overlay(RoundedRectangle(cornerRadius: 14).stroke(findingColor(actionable).opacity(0.24)))
            .contentShape(Rectangle())
        }.buttonStyle(.plain)
    }
}

private struct HorusEvidence: View {
    let label: String
    let text: String
    var body: some View {
        HStack(alignment: .top, spacing: 9) {
            Text(label).sirsiFont(.caption2, weight: .bold).foregroundStyle(.secondary)
                .sirsiFrame(width: 34)
                .frame(alignment: .leading)
            Text(text).sirsiFont(.callout).foregroundStyle(.primary.opacity(0.9))
                .fixedSize(horizontal: false, vertical: true)
        }
    }
}

struct HealthRow: View {
    @ObservedObject var engine: SirsiEngine
    let finding: DiagFinding

    private var hasFix: Bool { !(finding.fix ?? "").isEmpty }
    // Every diagnostic is a place an operator can understand the observed
    // evidence and its outcome. A healthy or informational result is a
    // completed observation, not an inert row; a warning or critical result
    // without a safe repair routes to Ma'at rather than becoming a dead end.
    private var navigable: Bool { true }

    var body: some View {
        if navigable {
            NavLink { FindingView(engine: engine, finding: finding) } label: { row }
                .buttonStyle(.plain)
        } else {
            row
        }
    }

    private var row: some View {
        HStack(spacing: 8) {
            Circle().fill(findingColor(finding)).frame(width: 8, height: 8)
            VStack(alignment: .leading, spacing: 2) {
                Text(finding.check).sirsiFont(12, weight: .semibold)
                Text(finding.message).sirsiFont(.caption).foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
            }
            Spacer()
            if hasFix {
                Image(systemName: "wrench.and.screwdriver.fill").sirsiFont(.caption2).foregroundStyle(gold)
            } else if navigable {
                Image(systemName: "chevron.right").sirsiFont(.caption2).foregroundStyle(.tertiary)
            }
        }
        .padding(.vertical, 3)
        .contentShape(Rectangle())
    }
}

// FindingView is the resolution surface for one health finding — "health → cause
// → fix" made real. It explains the finding and, when a safe remediation exists,
// offers a direct repair or a confirmation-gated repair. No finding dead-ends
// at "here's a problem" with no way to act.
func diagnosticFixExpectation(kind: String, check: String) -> String? {
    switch kind {
    case "relief" where check == "Jetsam Events (7d)":
        return "This is a 7-day record of past memory-pressure events. Relieving a live cause may help prevent more events; the historical count changes only as the window advances."
    case "relief":
        return "This is a current reading. Relieving an active cause may ease pressure, but it does not guarantee an immediate change to this reading. Recheck after the workload or system state changes."
    case "guidance":
        return "This acts only while the issue is happening live. If it isn't happening right now, you'll get steps to prevent it — the status won't change immediately."
    case "instant" where check == "App Crashes (7d)":
        return "These are the last 7 days of crash reports. Clearing the backlog drops the count now — it won't stop future crashes, but the signal clears."
    default:
        return nil
    }
}

// FindingDetailEntry is one parsed row of a pipe-separated finding detail —
// "Name (SIZE) | Name (SIZE) | …" (the Top Memory Consumers shape) or
// "name 45% | name 12%" (the Spotlight shape, no parenthesised value).
private struct FindingDetailEntry: Identifiable {
    let id: Int
    let name: String
    let value: String? // trailing "(…)" content, right-aligned when present
}

// parseFindingDetailList turns a pipe-separated detail string into rows so it
// renders as a legible list instead of one caption-monospaced blob (the owner's
// "tiny unreadable pipe-string" defect). Returns nil unless the string is
// genuinely a list (2+ pipe-separated items) so prose details keep wrapped text.
private func parseFindingDetailList(_ detail: String) -> [FindingDetailEntry]? {
    let parts = detail.components(separatedBy: "|")
        .map { $0.trimmingCharacters(in: .whitespaces) }
        .filter { !$0.isEmpty }
    guard parts.count >= 2 else { return nil }
    return parts.enumerated().map { i, part in
        // A trailing "(…)" is a value column (e.g. "Python (6.2 GB)").
        if part.hasSuffix(")"), let open = part.range(of: "(", options: .backwards) {
            let name = String(part[..<open.lowerBound]).trimmingCharacters(in: .whitespaces)
            let value = String(part[part.index(after: open.lowerBound)..<part.index(before: part.endIndex)])
            if !name.isEmpty && !value.isEmpty {
                return FindingDetailEntry(id: i, name: name, value: value)
            }
        }
        return FindingDetailEntry(id: i, name: part, value: nil)
    }
}

// Health checks remain stable machine-facing identifiers so that Ma'at can
// bind findings and receipts across every Pantheon surface. The title at the
// top of a native screen, however, should tell a person what Pantheon can do
// next—not expose an implementation detail as the task they have to solve.
func findingDisplayTitle(check: String) -> String {
    switch check {
    case "launchd Disabled Override":
        return "Restore managed services"
    default:
        return check
    }
}

// Older installed CLIs can omit a typed `fix` while still emitting a known
// diagnostic identifier.  Keep the compatibility surface closed: only these
// audited native actions may be recovered from the identifier, never prose or
// a command copied out of the diagnostic.
func legacyDiagnosticRepairArgs(check: String, severity: Int, resolution: String? = nil) -> [String]? {
    // This fallback is only for older CLIs that did not provide a disposition.
    guard resolution == nil else { return nil }
    switch check {
    case "binary-drift":
        return ["self-update"]
    case "App Hangs (7d)", "Process Footprint", "Thread Leaks":
        return severity >= 2 ? ["relieve"] : nil
    case "RAM Pressure", "Top Memory Consumers", "Jetsam Events (7d)", "Memory Death Spiral", "Swap Usage":
        return severity >= 2 ? ["relieve", "--memory"] : nil
    case "Duplicate Model Brokers":
        return severity >= 2 ? ["gemma", "reap-orphans"] : nil
    case "Local Snapshots":
        return ["reclaim-snapshots"]
    case "Runaway Executor":
        return severity >= 2 ? ["router", "quarantine-worker"] : nil
    default:
        return nil
    }
}

struct FindingView: View {
    @ObservedObject var engine: SirsiEngine
    let finding: DiagFinding
    private var observedFinding: DiagFinding {
        engine.health.first(where: { $0.check == finding.check }) ?? finding
    }
    private var snapshot: FindingObservationSnapshot { engine.diagnosticSnapshot(check: finding.check) }
    @State private var approval: DiagnosticRepairApproval?
    // The frozen approval is the result-sheet trigger and content, atomically.
    @State private var presentedRepair: DiagnosticRepairPresentation?

    private func freezeRepair(_ args: [String]) -> DiagnosticRepairApproval {
        let actual = remediationArguments(args)
        let frozen = DiagnosticRepairApproval(snapshot: snapshot, args: actual,
            directory: SirsiEngine.workingDirectory(for: actual))
        approval = frozen
        return frozen
    }
    private func approved(_ args: [String]) -> Bool {
        guard let approval else { return false }
        return approved(args, using: approval)
    }
    private func approved(_ args: [String], using approval: DiagnosticRepairApproval) -> Bool {
        let actual = remediationArguments(args)
        return approval.authorizes(snapshot: snapshot, args: actual,
            directory: SirsiEngine.workingDirectory(for: actual))
    }
    private var isLivenessWatchRepair: Bool {
        observedFinding.check == "liveness-watch" && observedFinding.fix == "sirsi liveness-watch install"
    }
    private var livenessMemoryCurrent: Bool {
        guard isLivenessWatchRepair else { return true }
        let memory = engine.maatCaseOperations.diagnosticRecord
        return livenessMemoryGeneration != nil && livenessMemoryGeneration == memory.inspectionGeneration && !memory.busy
    }

    // The honesty class drives EVERY label so a 7-day history never wears an
    // "instant fix" costume. See guard.FixKind (instant | relief | guidance).
    private var kind: String { observedFinding.fixKind ?? "" }
    private var displayTitle: String { findingDisplayTitle(check: observedFinding.check) }
    @State private var maatReviewResult: CommandResult?
    @State private var maatReviewError: String?
    @State private var maatReviewInFlight = false
    @State private var confirmMaatReview = false
    @State private var confirmFix = false
    @State private var executeReviewedFix = false
    @State private var reviewLivenessMemory = false
    @State private var continueLivenessReview = false
    @State private var livenessMemoryGeneration: UUID?
    @State private var repairReviewMessage: String?
    @State private var confirmLegacyRepair = false
    @State private var executeReviewedLegacyRepair = false
    @State private var launchdPreview: MaatLaunchdDisabledPreview?
    @State private var launchdPreviewLoading = false
    @State private var launchdPreviewError: String?

    private var isLaunchdDisabledRepair: Bool {
        observedFinding.check == "launchd Disabled Override"
    }

    // Older installed CLIs can omit `fix` and leave only prose or a backticked
    // command. Never turn that text into executable authority and never send a
    // person to Terminal. This closed compatibility registry supplies only the
    // bounded repairs Pantheon itself can run, based on the typed check name
    // and current severity. Everything else stays in the native Ma'at route.
    private var legacyNativeRepairArgs: [String]? {
        guard observedFinding.fix?.isEmpty != false else { return nil }
        return legacyDiagnosticRepairArgs(check: observedFinding.check, severity: observedFinding.severity,
                                          resolution: observedFinding.resolution)
    }

    // A generic health observation cannot safely choose or widen a cleanup
    // scope. Older CLIs that omitted their typed `fix` therefore enter the
    // app's guided cleanup route: scan, explain every candidate, select the
    // exact bounded scope, confirm the Trash move, then receive the outcome in
    // Pantheon. This is deliberately a resolution flow, not a Terminal handoff
    // or a fake one-click repair.
    private var requiresNativeCleanupReview: Bool {
        guard observedFinding.fix?.isEmpty != false, observedFinding.severity >= 2 else { return false }
        return observedFinding.check == "App Crashes (7d)" || observedFinding.check == "Disk Space"
    }

    private var resolutionRoute: DiagnosticResolutionRoute {
        diagnosticResolutionRoute(
            resolution: observedFinding.resolution,
            severity: observedFinding.severity,
            hasFix: !(observedFinding.fix ?? "").isEmpty,
            hasRecommendedCommand: legacyNativeRepairArgs != nil || requiresNativeCleanupReview
        )
    }

    private var requiresMaatReview: Bool { resolutionRoute == .maatReview }
    private var isAcceptedObservation: Bool { resolutionRoute == .accepted }

    private var fixIcon: String {
        switch kind {
        case "relief": return "gauge.with.dots.needle.bottom.50percent"
        case "guidance": return "info.circle.fill"
        default: return "wrench.and.screwdriver.fill"
        }
    }
    private var fixSectionLabel: String {
        if observedFinding.check == "launchd Disabled Override" {
            return "RESTORE MANAGED SERVICES"
        }
        switch kind {
        case "relief": return "RELIEVE THE LIVE CAUSE"
        case "guidance": return "HOW TO ADDRESS"
        default: return "RESOLVE"
        }
    }
    private var fixButtonLabel: String {
        if diagnosticOpensMemoryPreview(repairArgs) { return "Review memory relief" }
        if observedFinding.check == "launchd Disabled Override" {
            return "Restore managed services"
        }
        switch kind {
        case "relief": return "Relieve the live cause"
        case "guidance": return "Show how to address"
        default: return "Fix it"
        }
    }
    // A fix that already carries --confirm is a state-changing operation. The
    // native surface must obtain the same explicit operator confirmation rather
    // than starting it merely because a person opened the finding detail.
    private var fixRequiresConfirmation: Bool {
        observedFinding.fix?.split(separator: " ").contains(where: { String($0) == "--confirm" }) ?? false
    }

    // A managed launchd override is the first repair Ma'at can attest end to
    // end. The Health finding remains the factual source, but this native route
    // moves the confirm → bounded repair → re-check → durable outcome loop into
    // Ma'at instead of leaving a successful repair as a transient sheet.
    private var repairArgs: [String] {
        if isLaunchdDisabledRepair {
            guard let preview = launchdPreview, preview.isValid else { return maatLaunchdPreviewArguments }
            return maatLaunchdRepairArguments(previewBinding: preview.binding)
        }
		if observedFinding.check == "liveness-watch",
		   observedFinding.fix == "sirsi liveness-watch install" {
			return ["maat", "repair", "liveness-watch", "--confirm"]
		}
        return sirsiArgs(observedFinding.fix ?? "")
    }

    private var repairCommand: String {
        "sirsi " + repairArgs.joined(separator: " ")
    }
    // The expectation set BEFORE the click — the heart of the honesty fix.
    private var fixExpectation: String? {
        diagnosticFixExpectation(kind: kind, check: observedFinding.check)
    }

    var body: some View {
        VStack(spacing: 0) {
            BackBar(title: displayTitle)
            ScrollView {
                VStack(alignment: .leading, spacing: 14) {
                    if isLaunchdDisabledRepair {
                        Label("Pantheon can restore these managed services", systemImage: "wrench.and.screwdriver.fill")
                            .sirsiFont(.callout, weight: .semibold)
                            .foregroundStyle(gold)
                        Text("Review the affected labels below. After confirmation, Pantheon shows Ma'at's repair result and the status of a fresh check of this finding. Failed or incomplete checks remain labeled unverified; the interface does not call them fixed.")
                            .sirsiFont(.subheadline)
                            .foregroundStyle(.secondary)
                            .fixedSize(horizontal: false, vertical: true)
                            .padding(12)
                            .frame(maxWidth: .infinity, alignment: .leading)
                            .background(RoundedRectangle(cornerRadius: 10).fill(PantheonTheme.panel))
                        MaatLaunchdPreviewReviewControls(
                            preview: $launchdPreview, loading: $launchdPreviewLoading, error: $launchdPreviewError,
                            confirmLabel: "Review and confirm these targets",
                            canConfirm: true,
                            onConfirm: beginLaunchdRepairConfirmation
                        )
                    }
                    HStack(alignment: .top, spacing: 8) {
                        Circle().fill(findingColor(observedFinding)).frame(width: 10, height: 10).padding(.top, 4)
                        Text(observedFinding.message).sirsiFont(14, weight: .semibold)
                            .fixedSize(horizontal: false, vertical: true)
                    }
                    if let d = observedFinding.detail, !d.isEmpty {
                        // Live data is never tiny or greyed: a pipe-separated
                        // detail ("Python (6.2 GB) | node (1.1 GB) | …") becomes
                        // one readable row per item; prose wraps at .callout.
                        if let entries = parseFindingDetailList(d) {
                            VStack(spacing: 0) {
                                ForEach(entries) { e in
                                    HStack(alignment: .firstTextBaseline) {
                                        Text(e.name).sirsiFont(.callout)
                                            .fixedSize(horizontal: false, vertical: true)
                                        Spacer(minLength: 12)
                                        if let v = e.value {
                                            Text(v).sirsiFont(.callout, design: .monospaced)
                                        }
                                    }
                                    .padding(.horizontal, 10).padding(.vertical, 5)
                                    if e.id != entries.count - 1 { Divider() }
                                }
                            }
                            .textSelection(.enabled)
                            .background(RoundedRectangle(cornerRadius: 8).fill(Color.primary.opacity(0.04)))
                        } else {
                            Text(d).sirsiFont(.callout)
                                .fixedSize(horizontal: false, vertical: true)
                                .textSelection(.enabled)
                                .frame(maxWidth: .infinity, alignment: .leading)
                                .padding(10)
                                .background(RoundedRectangle(cornerRadius: 8).fill(Color.primary.opacity(0.04)))
                        }
                    }
                    if !isLaunchdDisabledRepair, let fix = observedFinding.fix, !fix.isEmpty {
                        // Honest framing BEFORE the click: a 7-day history must never
                        // look like an instant cure — that's the "I clicked Fix and
                        // nothing changed" trap. The banner sets the true expectation.
                        if let note = fixExpectation {
                            HStack(alignment: .top, spacing: 6) {
                                Image(systemName: fixIcon).sirsiFont(.caption)
                                    .foregroundStyle(.secondary).padding(.top, 1)
                                Text(note).sirsiFont(.caption).foregroundStyle(.secondary)
                                    .fixedSize(horizontal: false, vertical: true)
                            }
                            .padding(10)
                            .frame(maxWidth: .infinity, alignment: .leading)
                            .background(RoundedRectangle(cornerRadius: 8).fill(Color.primary.opacity(0.04)))
                        }
                        Text(fixSectionLabel).sirsiFont(.caption2, weight: .semibold).foregroundStyle(.secondary)
                        Button {
                            repairReviewMessage = nil
                            livenessMemoryGeneration = nil
                            let frozen = freezeRepair(repairArgs)
                            if isLivenessWatchRepair {
                                reviewLivenessMemory = true
                            } else if diagnosticOpensMemoryPreview(repairArgs) {
                                presentedRepair = DiagnosticRepairPresentation(approval: frozen, route: .typed)
                            } else {
                                confirmFix = true
                            }
                        } label: { Label(fixButtonLabel, systemImage: fixIcon) }
                        .buttonStyle(.borderedProminent).tint(gold)
                        Text(repairCommand).sirsiFont(.caption, design: .monospaced)
                            .foregroundStyle(.secondary).textSelection(.enabled)
                            .fixedSize(horizontal: false, vertical: true)
                        if let repairReviewMessage {
                            Text(repairReviewMessage).sirsiFont(.callout)
                                .fixedSize(horizontal: false, vertical: true)
                        }
                    } else if !isLaunchdDisabledRepair, requiresNativeCleanupReview {
                        nativeCleanupReview
                    } else if !isLaunchdDisabledRepair, legacyNativeRepairArgs != nil {
                        legacyNativeRepair
                    } else if !isLaunchdDisabledRepair, requiresMaatReview {
                        // A high-severity finding without a safe automatic
                        // mutation still gets a complete resolution path. Ma'at
                        // records the exact observed finding only after the
                        // operator confirms; its Casebook then owns the next,
                        // explicit acceptance step. This never paints a manual
                        // conclusion as a completed repair.
                        maatResolutionPath
                    } else if !isLaunchdDisabledRepair, isAcceptedObservation {
                        acceptedObservation
                    } else if !isLaunchdDisabledRepair {
                        // The route function is deliberately exhaustive, but
                        // preserve a visible recovery route if a future CLI
                        // resolution value arrives before this native surface
                        // knows its dedicated action.
                        maatResolutionPath
                    }
                    if isLaunchdDisabledRepair, let repairReviewMessage {
                        Text(repairReviewMessage).sirsiFont(.callout)
                            .fixedSize(horizontal: false, vertical: true)
                    }
                    Spacer()
                }.padding(16)
            }
        }
        .onChange(of: snapshot) { _ in
            // Evidence changes invalidate an open dialog, not only the final launch.
            // Keep an executing sheet's receipt visible. Its final authorizer
            // still rejects changed evidence; do not discard capture on refresh.
            if case nil = presentedRepair {
                approval = nil
                launchdPreview = nil
                launchdPreviewError = nil
            }
            livenessMemoryGeneration = nil
            if reviewLivenessMemory {
                continueLivenessReview = false
                reviewLivenessMemory = false
                repairReviewMessage = "The finding changed. Inspect local memory if initialization was in progress, then review the current finding; no repair was replayed."
            }
            confirmFix = false
            confirmLegacyRepair = false
        }
        .confirmationDialog("Record a Ma'at owner review?", isPresented: $confirmMaatReview, titleVisibility: .visible) {
            Button("Record owner review") { Task { await recordMaatReview() } }
            Button("Cancel", role: .cancel) {}
        } message: {
            Text("Ma'at will retain this exact diagnostic finding for review. It will not change the system or claim that the issue is repaired.")
        }
        .sheet(isPresented: $reviewLivenessMemory, onDismiss: {
            guard continueLivenessReview else { return }
            continueLivenessReview = false
            guard approved(repairArgs), livenessMemoryCurrent else {
                repairReviewMessage = "The finding or memory inspection changed. Review it again; no repair ran."
                return
            }
            confirmFix = true
        }) {
            if let frozen = approval {
                HorusLivenessReadinessView(engine: engine, memory: engine.maatCaseOperations.diagnosticRecord,
                    currentFinding: { approved(repairArgs, using: frozen) },
                    onReviewRepair: { generation in
                        guard approved(repairArgs, using: frozen) else {
                            repairReviewMessage = "The finding changed. No repair ran."
                            reviewLivenessMemory = false
                            return
                        }
                        livenessMemoryGeneration = generation
                        continueLivenessReview = true
                        reviewLivenessMemory = false
                    })
            }
        }
        .sheet(isPresented: $confirmFix, onDismiss: {
            guard executeReviewedFix else { return }
            executeReviewedFix = false
            guard approved(repairArgs), livenessMemoryCurrent else {
                repairReviewMessage = "The finding or memory inspection changed while the review closed. No repair ran. Review it again."
                return
            }
            guard let frozen = approval else { return }
            presentedRepair = DiagnosticRepairPresentation(approval: frozen, route: .typed)
        }) {
            let reviewScope = approval.map { frozen in
                var scope = actionReviewScope(arguments: frozen.args, directory: frozen.directory)
                if isLaunchdDisabledRepair, let launchdPreview {
                    scope += "\n\n\(launchdPreview.reviewDetails)"
                }
                return scope
            }
            ActionReviewSheet(title: "Review system repair",
                detail: "Pantheon will run the exact command below, then recheck this finding. A changed finding or project requires a fresh review. No unrelated service is selected.",
                scope: reviewScope ?? "No current reviewed command is available.",
                confirmLabel: fixButtonLabel,
                cancel: { confirmFix = false },
                confirm: {
                    if approved(repairArgs), livenessMemoryCurrent { executeReviewedFix = true }
                    else { repairReviewMessage = "The finding or memory inspection changed during review. Review it again; no repair ran." }
                    confirmFix = false
                })
        }
        .sheet(isPresented: $confirmLegacyRepair, onDismiss: {
            guard executeReviewedLegacyRepair else { return }
            executeReviewedLegacyRepair = false
            guard let args = legacyNativeRepairArgs, approved(args) else {
                repairReviewMessage = "The finding changed while the review closed. No repair ran. Review the current finding again."
                return
            }
            guard let frozen = approval else { return }
            presentedRepair = DiagnosticRepairPresentation(approval: frozen, route: .legacy)
        }) {
            ActionReviewSheet(title: "Review bounded repair",
                detail: "Pantheon will run only the registered repair shown here, then re-check this finding. It will not execute diagnostic message text. A changed finding or project requires a fresh review.",
                scope: approval.map { actionReviewScope(arguments: $0.args, directory: $0.directory) } ?? "No current reviewed command is available.",
                confirmLabel: "Run repair",
                cancel: { confirmLegacyRepair = false },
                confirm: {
                    if let args = legacyNativeRepairArgs, approved(args) { executeReviewedLegacyRepair = true }
                    else { repairReviewMessage = "The finding changed during review. Read the current finding and review it again; no repair ran." }
                    confirmLegacyRepair = false
                })
        }
        .modifier(DiagnosticRepairResultSheet(item: $presentedRepair) { presentation in
            let frozen = presentation.approval
            let authorize: () -> Bool = {
                switch presentation.route {
                case .typed:
                    return approved(repairArgs, using: frozen) && livenessMemoryCurrent
                case .legacy:
                    return legacyNativeRepairArgs.map { approved($0, using: frozen) } ?? false
                }
            }
            return ResultView(engine: engine, title: frozen.snapshot.check ?? observedFinding.check,
                              args: frozen.args, reverifyCheck: frozen.snapshot.check,
                              reverifyKind: frozen.snapshot.fixKind,
                              authorizeExecution: authorize)
                .modifier(ResultPanelLayout())
        })
    }

    private func beginLaunchdRepairConfirmation() {
        guard let preview = launchdPreview, preview.isValid else {
            launchdPreviewError = "A valid exact-target preview is required before confirmation. Refresh the preview and review the displayed targets."
            return
        }
        repairReviewMessage = nil
        _ = freezeRepair(maatLaunchdRepairArguments(previewBinding: preview.binding))
        confirmFix = true
    }

    @ViewBuilder private var legacyNativeRepair: some View {
        VStack(alignment: .leading, spacing: 9) {
            Text("PANTHEON CAN REPAIR THIS").sirsiFont(.caption2, weight: .semibold).foregroundStyle(.secondary)
            Text("This diagnostic came from an older local contract. Pantheon matched it to a bounded built-in action, not message text. Read-only memory relief opens a preview first; other repairs show their exact scope and require confirmation.")
                .sirsiFont(.caption).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
            if let repairReviewMessage {
                Text(repairReviewMessage).sirsiFont(.callout).fixedSize(horizontal: false, vertical: true)
            }
            Button {
                guard let args = legacyNativeRepairArgs else { return }
                let frozen = freezeRepair(args)
                if diagnosticOpensMemoryPreview(args) {
                    presentedRepair = DiagnosticRepairPresentation(approval: frozen, route: .legacy)
                } else {
                    confirmLegacyRepair = true
                }
            } label: {
                Label(legacyNativeRepairArgs.map { diagnosticOpensMemoryPreview($0) } == true ? "Review memory relief" : "Resolve in Pantheon",
                      systemImage: "wrench.and.screwdriver.fill")
            }
            .buttonStyle(.borderedProminent).tint(gold)
        }
        .padding(12)
        .background(RoundedRectangle(cornerRadius: 10).fill(Color.primary.opacity(0.05)))
    }

    @ViewBuilder private var nativeCleanupReview: some View {
        VStack(alignment: .leading, spacing: 9) {
            Label("Pantheon has a guided resolution", systemImage: "wand.and.stars")
                .sirsiFont(.callout, weight: .semibold)
                .foregroundStyle(gold)
            Text("First, Pantheon scans and explains every candidate. Next, you choose the exact items you accept rebuilding. Finally, Pantheon confirms the scoped Trash move and shows the outcome here. Nothing is sent to Terminal and nothing outside your selection is touched.")
                .sirsiFont(.caption).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
            NavLink {
                AnubisView(engine: engine)
            } label: {
                Label("Start guided cleanup", systemImage: "arrow.right.circle.fill")
            }
            .buttonStyle(.borderedProminent).tint(gold)
        }
        .padding(12)
        .background(RoundedRectangle(cornerRadius: 10).fill(Color.primary.opacity(0.05)))
    }

    @ViewBuilder private var maatResolutionPath: some View {
        VStack(alignment: .leading, spacing: 10) {
            Label("Ma'at can guide this to an explicit resolution", systemImage: "scale.3d")
                .sirsiFont(.callout, weight: .semibold)
                .foregroundStyle(gold)
            Text("Record this exact finding as an owner review, then use Ma'at Casebook to inspect the retained evidence and explicitly accept a documented conclusion. Recording or accepting a conclusion does not repair the system.")
                .sirsiFont(.caption)
                .foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
            Button {
                confirmMaatReview = true
            } label: {
                Label("Record Ma'at review", systemImage: "arrow.triangle.branch")
            }
            .buttonStyle(.borderedProminent)
            .tint(gold)
            .disabled(maatReviewInFlight)
            .accessibilityHint("Requires confirmation and records evidence only; it does not repair the system.")

            if maatReviewInFlight {
                HStack(spacing: 8) {
                    ProgressView().controlSize(.small)
                    Text("Recording the evidence-bound review…")
                }
                .sirsiFont(.caption)
                .foregroundStyle(.secondary)
            }
            if let result = maatReviewResult {
                Label(result.summary, systemImage: result.ok ? "checkmark.seal.fill" : "exclamationmark.triangle.fill")
                    .sirsiFont(.caption)
                    .foregroundStyle(result.ok ? .green : .orange)
                if result.ok {
                    NavLink {
                        MaatCasebookView(engine: engine,
                            caseSelection: MaatCaseSelection.recorded(from: result),
                            selectionFallbackMessage: MaatCaseSelection.fallbackMessage(for: result))
                    } label: {
                        Label("Continue in Ma'at Casebook", systemImage: "book.closed")
                    }
                    .buttonStyle(.bordered)
                    .accessibilityHint("Inspect the recorded evidence and explicitly accept an owner conclusion when appropriate.")
                }
            }
            if let error = maatReviewError {
                Label(error, systemImage: "exclamationmark.triangle.fill")
                    .sirsiFont(.caption)
                    .foregroundStyle(.orange)
                    .fixedSize(horizontal: false, vertical: true)
            }
        }
        .padding(12)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(RoundedRectangle(cornerRadius: 10).fill(Color.primary.opacity(0.05)))
    }

    private var acceptedObservation: some View {
        VStack(alignment: .leading, spacing: 9) {
            Label("No change required", systemImage: "checkmark.seal.fill")
                .sirsiFont(.callout, weight: .semibold)
                .foregroundStyle(.green)
            Text("Ma'at has classified this observation as complete. The evidence remains available for review; Pantheon will not invent a repair where none is needed.")
                .sirsiFont(.caption)
                .foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
            NavLink { MaatCasebookView(engine: engine) } label: {
                Label("Review Ma'at evidence", systemImage: "book.closed")
            }
            .buttonStyle(.bordered)
            .accessibilityHint("Open the local Ma'at evidence and decision history for this completed observation.")
        }
        .padding(12)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(RoundedRectangle(cornerRadius: 10).fill(Color.green.opacity(0.08)))
    }

    @MainActor private func recordMaatReview() async {
        guard !maatReviewInFlight else { return }
        maatReviewInFlight = true
        maatReviewError = nil
        var args = ["maat", "record-resolution", "--check", finding.check, "--message", finding.message]
        if let detail = finding.detail?.trimmingCharacters(in: .whitespacesAndNewlines), !detail.isEmpty {
            args += ["--detail", detail]
        }
        args.append("--confirm")
        maatReviewResult = await SirsiEngine.runResult(args: args)
        if maatReviewResult == nil {
            maatReviewError = "Ma'at could not record the review. The original finding remains open and no system state changed. Try again or inspect the local decision journal."
        }
        maatReviewInFlight = false
    }
}

extension View {
    // Visually mark a not-yet-ported deity row without a dead-looking control.
    func disabledRow() -> some View { self.opacity(0.45) }
}

// Fleet/Command Deck/Ra consume the canonical FabricBoard projection. The
// legacy FleetLaneRow remains a compatibility renderer, not a second producer.
struct FleetView: View {
    @ObservedObject var engine: SirsiEngine
    var body: some View {
        VStack(alignment:.leading,spacing:0) {
            BackBar(title:"Fleet")
            ScrollView {CanonicalFabricView(store:engine.fabricProjection).padding(14)}
        }
    }
}

// Shared with the decoded rendering regression; no engine or live-read task.
struct FleetLaneRow: View {
    let lane: FleetLane

    var body: some View {
        let l = lane
        HStack(alignment: .firstTextBaseline, spacing: 8) {
            Text(l.agent).sirsiFont(12, weight: .medium)
                .sirsiFrame(width: 150).frame(alignment: .leading)
                .lineLimit(1)
            Text(FleetStatePresentation.label(l.state)).sirsiFont(11)
                .foregroundColor(FleetStatePresentation.color(l.state))
                .sirsiFrame(width: 130).frame(alignment: .leading)
                .lineLimit(1)
            Text(laneCounts(l)).sirsiFont(11)
                .foregroundColor(.secondary)
                .frame(maxWidth: .infinity, alignment: .leading)
                .lineLimit(1)
        }
    }

    private func laneCounts(_ l: FleetLane) -> String {
        var parts = ["\(l.open) open"]
        if l.active > 0 { parts.append("\(l.active) active") }
        if l.stalled > 0 { parts.append("\(l.stalled) stalled") }
        if l.blocked > 0 { parts.append("\(l.blocked) blocked") }
        if let t = l.touchedAgo, !t.isEmpty { parts.append("last ledger update " + t) }
        return parts.joined(separator: " · ")
    }
}

struct FleetTile: View {
    let label: String, value: String, detail: String
    var body: some View {
        VStack(alignment: .leading, spacing: 2) {
            Text(label).sirsiFont(10, weight: .semibold).foregroundColor(.secondary)
            Text(value).sirsiFont(20, weight: .semibold)
            Text(detail).sirsiFont(11).foregroundColor(.secondary)
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }
}

// ── Ra — Fabric (liveness + wake-enablement) ─────────────────────────────────
//
// The Ra view is the owner-actionable board: it leads with BLOCKERS (only
// current, fixable conditions — a real logout, a broken router daemon), then
// stranded inboxes (per-agent open-item counts, each with a one-click "Arm wake
// channel"). A degraded/inconclusive auth probe is shown as plain INFO, never an
// alarm — nothing the user clicks would clear it, so it must not read red
// (feedback_surfaces_current_actionable_only). A healthy fabric reads calm green.

// Some evidence views expose a copy affordance for immutable references. This
// is separate from the retired Terminal workflow: the user remains in the app
// and can paste a receipt or identifier wherever they choose.
func copyToClipboard(_ text: String) {
    NSPasteboard.general.clearContents()
    NSPasteboard.general.setString(text, forType: .string)
}

// RaFabricView is the operator's native work surface. Ra owns the router
// function; “router” remains the compatibility CLI/store name underneath, not
// a second product surface.
struct RaFabricView: View {
    @ObservedObject var engine: SirsiEngine
    @State private var resultLine: String?
    @State private var showingHandoff = false
    @Environment(\.snapshotMode) private var snapshotMode

    static let snapshotExplanation = "The task, message and host snapshot refreshes independently from the router board below. Relay evidence has its own freshness."
    static let routerRefreshLabel = "Refresh router board"
    static func routerSectionTitle(current: Bool) -> String {
        current ? "ROUTER BOARD — CURRENT OBSERVATION" : "ROUTER BOARD — LAST OBSERVATION"
    }

    // ImageRenderer draws ScrollView viewports EMPTY — swap for a plain stack
    // under snapshot QA (same contract as HomeView.maybeScroll / ResultView).
    @ViewBuilder private func maybeScrollRouter<Content: View>(@ViewBuilder _ content: () -> Content) -> some View {
        if snapshotMode {
            content().frame(maxHeight: .infinity, alignment: .top)
        } else {
            ScrollView { content() }
        }
    }

    var body: some View {
        TimelineView(.periodic(from: .now, by: 5)) { context in
            fabricContent(at: context.date)
        }
    }

    private func fabricContent(at now: Date) -> some View {
        VStack(spacing: 0) {
            BackBar(title: "Ra — Fabric")
            Text(Self.snapshotExplanation).sirsiFont(.caption).foregroundStyle(.secondary)
                .frame(maxWidth:.infinity,alignment:.leading).padding(.horizontal,16)
            CanonicalFabricView(store:engine.fabricProjection,compact:true).padding(.horizontal,16)
            maybeScrollRouter {
                VStack(alignment: .leading, spacing: 14) {

                    HStack(spacing: 8) {
                        Button {
                            showingHandoff = true
                        } label: {
                            Label("Hand off work", systemImage: "arrowshape.turn.up.right.fill")
                        }
                        .buttonStyle(.borderedProminent)
                        .tint(gold)
                        .disabled(engine.busy)

                        NavLink {
                            ThreadsView(engine: engine)
                        } label: {
                            Label("Live work", systemImage: "circle.dotted")
                        }
                        .buttonStyle(.bordered)
                    }
                    Text("Ra keeps Horus instances on one durable work fabric. Handoffs, decisions, and recovery stay visible here instead of ending in a terminal transcript.")
                        .sirsiFont(.caption)
                        .foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)

                    if engine.routerBoard != nil {
                        VStack(alignment: .leading, spacing: 8) {
                            Text(engine.routerReadAt.map { "Observed \($0.formatted(date: .omitted, time: .standard))" } ?? "Observation time unavailable")
                                .sirsiFont(.caption).foregroundStyle(.secondary)
                            if !engine.routerObservationIsCurrent(at: now) {
                                Text(engine.routerReadError ?? "Retained fabric observation · current health and availability are unknown.")
                                    .sirsiFont(.caption).foregroundStyle(gold)
                            }
                            Button {
                                Task { await engine.loadRouterBoard(force: true) }
                            } label: {
                                Label(Self.routerRefreshLabel, systemImage: "arrow.clockwise")
                            }.buttonStyle(.bordered).disabled(engine.routerLoading)
                        }
                    }

                    // ── Honest empty state: never a false "healthy" ─────────
                    if engine.routerBoard == nil {
                        VStack(alignment: .leading, spacing: 10) {
                            HStack(spacing: 8) {
                                Circle().fill(.gray).frame(width: 8, height: 8)
                                Text(engine.routerEmptyStateTitle)
                                    .sirsiFont(14, weight: .medium)
                                    .fixedSize(horizontal: false, vertical: true)
                                Spacer()
                            }
                            if !engine.routerLoading {
                                Text(engine.routerEmptyStateMessage)
                                    .sirsiFont(.caption)
                                    .foregroundStyle(.secondary)
                                    .fixedSize(horizontal: false, vertical: true)
                                HStack(spacing: 8) {
                                    Button {
                                        Task { await engine.loadRouterBoard(force: true) }
                                    } label: {
                                        Label(Self.routerRefreshLabel, systemImage: "arrow.clockwise")
                                    }
                                    .buttonStyle(.borderedProminent)
                                    .tint(gold)
                                    NavLink { MaatWorkspaceView(engine: engine) } label: {
                                        Label("Open Ma'at", systemImage: "checkmark.seal")
                                    }
                                    .buttonStyle(.bordered)
                                }
                            }
                        }
                        .padding(12)
                        .frame(maxWidth: .infinity, alignment: .leading)
                        .background(RoundedRectangle(cornerRadius: 9).fill(Color.primary.opacity(0.05)))
                    }

                    // ── Fabric overview — the actual work map ───────────────
                    if let board = engine.routerBoard {
                        SectionLabel(Self.routerSectionTitle(current:engine.routerObservationIsCurrent(at: now)))
                        HStack(spacing: 16) {
                            VStack(alignment: .leading, spacing: 1) {
                                Text("\(board.liveThreadCount ?? 0)").sirsiFont(22, weight: .bold).foregroundStyle(engine.routerObservationIsCurrent(at: now) ? .green : gold)
                                Text("live threads").sirsiFont(.caption2).foregroundStyle(.secondary)
                            }
                            VStack(alignment: .leading, spacing: 1) {
                                Text("\(board.totalPending ?? 0)").sirsiFont(22, weight: .bold)
                                    .foregroundStyle((board.totalPending ?? 0) > 0 ? gold : .green)
                                Text("open items").sirsiFont(.caption2).foregroundStyle(.secondary)
                            }
                            Spacer()
                        }
                        let pending = (board.pendingByAgent ?? [:]).filter { !$0.value.isEmpty }
                        let activeRecipients = pending.keys.sorted {
                            let left = pending[$0]?.count ?? 0
                            let right = pending[$1]?.count ?? 0
                            return left == right ? $0 < $1 : left > right
                        }
                        if !activeRecipients.isEmpty {
                            VStack(spacing: 0) {
                                ForEach(Array(activeRecipients.prefix(4).enumerated()), id: \.element) { index, agent in
                                    HStack {
                                        Text(agent).sirsiFont(.caption)
                                        Spacer()
                                        Text("\(pending[agent]?.count ?? 0) open").sirsiFont(.caption, design: .monospaced).foregroundStyle(.secondary)
                                    }
                                    .padding(.vertical, 6)
                                    if index < min(activeRecipients.count, 4) - 1 { Divider() }
                                }
                                if activeRecipients.count > 4 {
                                    Divider()
                                    NavLink {
                                        ThreadsView(engine: engine)
                                    } label: {
                                        HStack {
                                            Text("View \(activeRecipients.count - 4) more active recipients")
                                                .sirsiFont(.caption, weight: .semibold)
                                            Spacer()
                                            Image(systemName: "chevron.right")
                                                .sirsiFont(.caption2)
                                                .foregroundStyle(.tertiary)
                                        }
                                        .padding(.vertical, 8)
                                        .contentShape(Rectangle())
                                    }
                                    .buttonStyle(.plain)
                                }
                            }
                            .padding(.horizontal, 12)
                            .background(RoundedRectangle(cornerRadius: 8).fill(Color.primary.opacity(0.04)))
                        }
                    }

                    // ── Blockers (current + fixable ONLY) ───────────────────
                    if engine.routerBoard != nil && engine.routerHasBlockers {
                        SectionLabel("NEEDS ATTENTION — OBSERVE OR RESOLVE", tint: .red)

                        ForEach(engine.routerAuthBlockers) { h in
                            AuthBlockerCard(engine: engine, health: h)
                        }
                        if !engine.routerDaemonBlockers.isEmpty {
                            DaemonBlockerCard(engine: engine,
                                              broken: engine.routerDaemonBlockers,
                                              onResult: { resultLine = $0 })
                        }
                        if !engine.routerOutboxBlockers.isEmpty {
                            OutboxBlockerCard(engine: engine, blocked: engine.routerOutboxBlockers)
                        }
                    } else if engine.routerBoard != nil {
                        HStack(spacing: 8) {
                            Circle().fill(engine.routerObservationIsCurrent(at: now) ? Color.green : gold).frame(width: 8, height: 8)
                            Text(engine.routerObservationIsCurrent(at: now) ? "No blockers in the latest fabric observation" : "No blockers in the retained observation · refresh to revalidate")
                                .sirsiFont(15, weight: .semibold)
                            Spacer()
                        }
                        .padding(12)
                        .frame(maxWidth: .infinity, alignment: .leading)
                        .background(RoundedRectangle(cornerRadius: 9).fill((engine.routerObservationIsCurrent(at: now) ? Color.green : gold).opacity(0.10)))
                    }

                    // ── Held for retry (nonblocking, but must stay visible) ──
                    if !engine.routerServiceOutboxes.isEmpty {
                        OutboxServiceObservationCard(engine: engine, rows: engine.routerServiceOutboxes, now: now)
                    }
                    if engine.routerBoard?.outboxHealthError != nil || engine.routerOutboxCoverageUnknown {
                        VStack(alignment: .leading, spacing: 8) {
                            Text(engine.routerOutboxCoverageUnknown
                                 ? "Relay retry inventory is incomplete or expired. Individually observed lanes remain visible; totals and omitted lanes are unknown. Refresh or use guided resolution."
                                 : "Relay producer metadata is unavailable. A complete direct inventory can still be observed; a missing publisher requires an owner-managed relay update, not a local permission repair.")
                                .sirsiFont(.caption).foregroundStyle(.secondary)
                                .fixedSize(horizontal: false, vertical: true)
                            HStack(spacing: 8) {
                                Button("Refresh relay observation") {
                                    Task { resultLine = await engine.refreshRelayOutboxObservation() }
                                }.buttonStyle(.bordered).disabled(engine.routerLoading || engine.busy)
                                NavLink { MaatWorkspaceView(engine: engine) } label: {
                                    Label("Guided resolution", systemImage: "checkmark.seal")
                                }.buttonStyle(.bordered)
                            }
                        }
                    }
                    if !engine.routerRetryOutbox.isEmpty {
                        OutboxRetryCard(held: engine.routerRetryOutbox)
                    }

                    // ── Stranded inboxes (work-to-do, not an alarm) ─────────
                    if !engine.routerStranded.isEmpty {
                        SectionLabel("STRANDED INBOXES — OPEN ITEMS, NO WATCHER")
                        Text("These agents have work waiting but no armed session watching. Arm a wake channel so their inbox is pulled automatically.")
                            .sirsiFont(.caption).foregroundStyle(.secondary)
                            .fixedSize(horizontal: false, vertical: true)
                        ForEach(Array(engine.routerStranded.prefix(3))) { s in
                            NavLink {
                                StrandedAgentView(engine: engine, agent: s)
                            } label: {
                                RaStrandedInboxRow(stranded: s)
                            }.buttonStyle(.plain)
                        }
                        if engine.routerStranded.count > 3 {
                            NavLink {
                                RaStrandedInboxesView(engine: engine)
                            } label: {
                                HStack {
                                    Text("View all \(engine.routerStranded.count) stranded inboxes")
                                        .sirsiFont(.caption, weight: .semibold)
                                    Spacer()
                                    Image(systemName: "chevron.right")
                                        .sirsiFont(.caption2)
                                        .foregroundStyle(.tertiary)
                                }
                                .padding(.vertical, 8)
                                .padding(.horizontal, 10)
                                .contentShape(Rectangle())
                                .background(RoundedRectangle(cornerRadius: 7).fill(Color.primary.opacity(0.04)))
                            }
                            .buttonStyle(.plain)
                        }
                    }

                    if !engine.routerUnverifiedInbox.isEmpty {
                        SectionLabel("REMOTE / UNKNOWN SCOPE — VERIFICATION PENDING")
                        Text("These lanes have pending work, but this node cannot verify their loop liveness from its local process table. Refresh the observation to check for updated scope.")
                            .sirsiFont(.caption).foregroundStyle(.secondary)
                            .fixedSize(horizontal: false, vertical: true)
                        ForEach(engine.routerUnverifiedInbox) { row in
                            HStack(spacing: 10) {
                                Image(systemName: "questionmark.circle")
                                    .foregroundStyle(.secondary)
                                    .frame(width: 24)
                                VStack(alignment: .leading, spacing: 1) {
                                    Text(row.agentId).sirsiFont(14, weight: .medium)
                                    Text("\(row.openItems) pending item\(row.openItems == 1 ? "" : "s") · \(row.scopeLabel)")
                                        .sirsiFont(.caption).foregroundStyle(.secondary)
                                }
                                Spacer()
                            }
                            .padding(.vertical, 8)
                            .padding(.horizontal, 10)
                            .background(RoundedRectangle(cornerRadius: 7).fill(Color.primary.opacity(0.04)))
                        }
                        Button {
                            Task { await engine.loadRouterBoard(force: true) }
                        } label: {
                            Label("Refresh scope observation", systemImage: "arrow.clockwise")
                        }
                        .buttonStyle(.bordered)
                        .disabled(engine.routerLoading)
                    }

                    // ── Inconclusive probes (plain info, never an alarm) ────
                    if !engine.routerDegraded.isEmpty {
                        SectionLabel("AUTHENTICATION — UNVERIFIED")
                        ForEach(engine.routerDegraded) { h in
                            HStack(alignment: .top, spacing: 8) {
                                Text("🛈").sirsiFont(.callout)
                                VStack(alignment: .leading, spacing: 2) {
                                    Text("\(h.agentType) — authentication not verified")
                                        .sirsiFont(12, weight: .medium)
                                    Text("The agent is present, but this observation does not establish whether authentication works. No login failure is inferred.")
                                        .sirsiFont(.caption).foregroundStyle(.secondary)
                                        .fixedSize(horizontal: false, vertical: true)
                                }
                            }
                            .padding(10)
                            .frame(maxWidth: .infinity, alignment: .leading)
                            .background(RoundedRectangle(cornerRadius: 8).fill(Color.primary.opacity(0.04)))
                        }
                    }

                    if let line = resultLine {
                        Text(line).sirsiFont(.caption, design: .monospaced).foregroundStyle(.secondary)
                            .textSelection(.enabled)
                            .frame(maxWidth: .infinity, alignment: .leading)
                    }

                    Spacer()
                }.padding(16)
            }
            if engine.busy {
                HStack { ProgressView().controlSize(.small); Text("Working…").sirsiFont(.caption).foregroundStyle(.secondary); Spacer() }
                    .padding(.horizontal, 16).padding(.bottom, 8)
            }
        }
        .task { await engine.loadRouterBoard() }
        .sheet(isPresented: $showingHandoff) {
            RaHandoffView(engine: engine, isPresented: $showingHandoff)
        }
    }
}

// RaHandoffView replaces the former “copy a router command and hope” dead end
// with a typed, durable handoff. It never executes arbitrary shell input: the
// only mutation is the canonical router send command with its instruction body
// passed as the router's required @file argument.
struct RaHandoffView: View {
    @ObservedObject var engine: SirsiEngine
    @Binding var isPresented: Bool
    @State private var recipient = ""
    @State private var title = ""
    @State private var kind = "proposal"
    @State private var instructions = ""
    @State private var result: SirsiEngine.FabricHandoffOutcome?
    @State private var sending = false
    // Sends that may have arrived: the same words to the same lane stay locked.
    @State private var unconfirmed: Set<[String]> = []

    static func sendKey(_ recipient: String, _ title: String, _ instructions: String) -> [String] {
        [recipient, title, instructions].map { $0.trimmingCharacters(in: .whitespacesAndNewlines) }
    }

    private var knownRecipients: [String] {
        let pending = engine.routerBoard?.pendingByAgent?.keys.map { $0 } ?? []
        let active = engine.threadRoster.map(\.agent)
        return Array(Set(pending + active)).sorted()
    }

    private var canSend: Bool {
        !recipient.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty &&
            !title.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty &&
            !instructions.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty &&
            !unconfirmed.contains(Self.sendKey(recipient, title, instructions)) &&
            !sending
    }

    var body: some View {
        VStack(spacing: 0) {
            HStack {
                VStack(alignment: .leading, spacing: 2) {
                    Text("Hand off work")
                        .sirsiFont(18, weight: .bold)
                    Text("Create one durable Ra work item.")
                        .sirsiFont(.caption)
                        .foregroundStyle(.secondary)
                }
                Spacer()
                Button("Cancel") { isPresented = false }
                    .disabled(sending)
                    .accessibilityIdentifier("ra-handoff-cancel")
            }
            .padding(16)

            Divider()
            ScrollView {
                VStack(alignment: .leading, spacing: 14) {
                    VStack(alignment: .leading, spacing: 6) {
                        Text("FROM")
                            .sirsiFont(.caption2, weight: .semibold)
                            .foregroundStyle(.secondary)
                        Text("horus")
                            .sirsiFont(14, weight: .medium)
                            .frame(maxWidth: .infinity, alignment: .leading)
                            .padding(8)
                            .background(RoundedRectangle(cornerRadius: 6).fill(Color.primary.opacity(0.055)))
                            .accessibilityLabel("Sending as Horus")
                    }
                    field("TO", text: $recipient, prompt: "Horus or agent id")

                    if !knownRecipients.isEmpty {
                        VStack(alignment: .leading, spacing: 6) {
                            Text("ON THE FABRIC")
                                .sirsiFont(.caption2, weight: .semibold)
                                .foregroundStyle(.secondary)
                            ScrollView(.horizontal, showsIndicators: false) {
                                HStack(spacing: 6) {
                                    ForEach(knownRecipients, id: \.self) { agent in
                                        Button(agent) { recipient = agent }
                                            .buttonStyle(.bordered)
                                            .tint(recipient == agent ? gold : .gray)
                                    }
                                }
                            }
                            .frame(maxWidth: .infinity, alignment: .leading)
                            .accessibilityIdentifier("ra-handoff-recipient-scroll")
                        }
                    }

                    field("TITLE", text: $title, prompt: "What needs to happen?")
                    VStack(alignment: .leading, spacing: 6) {
                        Text("KIND")
                            .sirsiFont(.caption2, weight: .semibold)
                            .foregroundStyle(.secondary)
                        Picker("Kind", selection: $kind) {
                            Text("Proposal").tag("proposal")
                            Text("Review").tag("review")
                            Text("Decision").tag("decision")
                        }
                        .pickerStyle(.segmented)
                        .labelsHidden()
                    }
                    VStack(alignment: .leading, spacing: 6) {
                        Text("THE WORK")
                            .sirsiFont(.caption2, weight: .semibold)
                            .foregroundStyle(.secondary)
                        TextEditor(text: $instructions)
                            .sirsiFont(15)
                            .frame(minHeight: 132)
                            .padding(7)
                            .background(RoundedRectangle(cornerRadius: 8).fill(Color.primary.opacity(0.055)))
                            .overlay(RoundedRectangle(cornerRadius: 8).stroke(Color.primary.opacity(0.10), lineWidth: 1))
                    }

                    if let result {
                        PlainNotice(notice: result.notice)
                    }
                }
                .padding(16)
            }
            .accessibilityIdentifier("ra-handoff-form-scroll")
            Divider()
            Button {
                sending = true
                let key = Self.sendKey(recipient, title, instructions)
                Task {
                    result = await engine.sendFabricWork(to: recipient, title: title, type: kind, instructions: instructions)
                    if result?.unconfirmed == true { unconfirmed.insert(key) }
                    sending = false
                }
            } label: {
                HStack {
                    if sending { ProgressView().controlSize(.small) }
                    Text(sending ? "Sending…" : "Send to Ra fabric")
                }
            }
            .buttonStyle(.borderedProminent)
            .tint(gold)
            .disabled(!canSend)
            .accessibilityIdentifier("ra-handoff-send")
            .padding(16)
        }
        .frame(minWidth: 420, idealWidth: 620, maxWidth: 720,
               minHeight: 420, idealHeight: 560, maxHeight: 680)
    }

    private func field(_ label: String, text: Binding<String>, prompt: String) -> some View {
        VStack(alignment: .leading, spacing: 6) {
            Text(label)
                .sirsiFont(.caption2, weight: .semibold)
                .foregroundStyle(.secondary)
            TextField(prompt, text: text)
                .textFieldStyle(.roundedBorder)
                .sirsiFont(15)
        }
    }
}

private struct RaStrandedInboxRow: View {
    let stranded: RBStranded

    var body: some View {
        HStack(spacing: 10) {
            Image(systemName: "tray.and.arrow.down.fill")
                .foregroundStyle(.orange)
                .frame(width: 24)
            VStack(alignment: .leading, spacing: 1) {
                Text(stranded.agentId).sirsiFont(14, weight: .medium)
                Text("\(stranded.openItems) item\(stranded.openItems == 1 ? "" : "s") waiting")
                    .sirsiFont(.caption).foregroundStyle(.secondary)
            }
            Spacer()
            Image(systemName: "chevron.right").sirsiFont(.caption2).foregroundStyle(.tertiary)
        }
        .padding(.vertical, 8)
        .padding(.horizontal, 10)
        .contentShape(Rectangle())
        .background(RoundedRectangle(cornerRadius: 7).fill(Color.primary.opacity(0.04)))
    }
}

// The fabric overview intentionally stays short. This companion screen keeps
// every stranded inbox actionable without burying the Ra summary and handoff.
struct RaStrandedInboxesView: View {
    @ObservedObject var engine: SirsiEngine

    var body: some View {
        VStack(spacing: 0) {
            BackBar(title: "Ra — Stranded inboxes")
            if engine.routerStranded.isEmpty {
                VStack(spacing: 8) {
                    Image(systemName: "tray").sirsiFont(.title).foregroundStyle(.tertiary)
                    Text("No stranded inboxes").sirsiFont(.callout).foregroundStyle(.secondary)
                    Text("Every open work queue has a watcher.")
                        .sirsiFont(.caption).foregroundStyle(.tertiary)
                }
                .frame(maxWidth: .infinity, maxHeight: .infinity)
                .padding(28)
            } else {
                ScrollView {
                    VStack(alignment: .leading, spacing: 10) {
                        Text("These queues have work waiting but no armed watcher. Open one to inspect it and arm its wake channel.")
                            .sirsiFont(.caption)
                            .foregroundStyle(.secondary)
                            .fixedSize(horizontal: false, vertical: true)
                        ForEach(engine.routerStranded) { stranded in
                            NavLink {
                                StrandedAgentView(engine: engine, agent: stranded)
                            } label: {
                                RaStrandedInboxRow(stranded: stranded)
                            }
                            .buttonStyle(.plain)
                        }
                    }
                    .padding(16)
                }
            }
        }
        .task { await engine.loadRouterBoard() }
    }
}

// SectionLabel is a small caption header used across the Ra Fabric view.
struct SectionLabel: View {
    let text: String
    var tint: Color = .secondary
    init(_ text: String, tint: Color = .secondary) { self.text = text; self.tint = tint }
    var body: some View {
        Text(text).sirsiFont(.caption2, weight: .semibold).foregroundStyle(tint)
            .frame(maxWidth: .infinity, alignment: .leading)
    }
}

func agentAuthRefreshMessage(refreshed: Bool) -> String {
    refreshed
        ? "Status refreshed. Authentication may still be unverified; review the current evidence."
        : "Status could not be refreshed. The previous observation may be stale."
}

// An explicit authentication failure is distinct from an unverified status.
// Refreshing the board does not itself prove that the route is repaired.
struct AuthBlockerCard: View {
    @ObservedObject var engine: SirsiEngine
    let health: RBAgentHealth
    @State private var rechecking = false
    @State private var recheckResult: String?

    var body: some View {
        VStack(alignment: .leading, spacing: 8) {
            HStack(spacing: 8) {
                Image(systemName: "key.fill")
                    .sirsiFont(16)
                    .foregroundStyle(gold)
                VStack(alignment: .leading, spacing: 1) {
                    Text("\(health.agentType) authentication unavailable")
                        .sirsiFont(14, weight: .semibold)
                    Text(blockedNote).sirsiFont(.caption).foregroundStyle(.secondary)
                }
                Spacer()
            }
            Text("The configured agent authentication route needs attention. Review the current evidence in Ma'at.")
                .sirsiFont(.caption).foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
            NavLink { MaatWorkspaceView(engine: engine) } label: {
                Label("Review in Ma'at", systemImage: "checkmark.seal")
            }.buttonStyle(.bordered)
            Button {
                rechecking = true
                recheckResult = nil
                Task {
                    let refreshed = await engine.loadRouterBoard(force: true)
                    recheckResult = agentAuthRefreshMessage(refreshed: refreshed)
                    rechecking = false
                }
            } label: {
                Label(rechecking ? "Checking fabric…" : "Refresh status", systemImage: "arrow.clockwise")
            }
            .buttonStyle(.bordered)
            .disabled(rechecking)
            if let recheckResult {
                Label(recheckResult, systemImage: "info.circle")
                    .sirsiFont(.caption)
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
                    .frame(maxWidth: .infinity, alignment: .leading)
            }
        }
        .padding(12)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(RoundedRectangle(cornerRadius: 9).fill(Color.red.opacity(0.10)))
    }

    private var blockedNote: String {
        let n = health.blockedItems ?? 0
        return n > 0 ? "blocking \(n) item\(n == 1 ? "" : "s")" : "authentication needs attention"
    }
}

// DaemonBlockerCard surfaces missing/broken router LaunchAgents with a one-click
// `sirsi router install-daemons` repair.
struct DaemonBlockerCard: View {
    @ObservedObject var engine: SirsiEngine
    let broken: [RBLaunchAgent]
    let onResult: (String) -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: 8) {
            HStack(spacing: 8) {
                Text("⚙️").sirsiFont(18)
                VStack(alignment: .leading, spacing: 1) {
                    Text("\(broken.count) Ra relay\(broken.count == 1 ? "" : "s") missing")
                        .sirsiFont(14, weight: .semibold)
                    Text("Work can't relay while a session is closed.")
                        .sirsiFont(.caption).foregroundStyle(.secondary)
                }
                Spacer()
            }
            ForEach(broken) { d in
                Text("• \(friendlyDaemon(d.role)) (\(d.label))")
                    .sirsiFont(.caption).foregroundStyle(.secondary)
                    .frame(maxWidth: .infinity, alignment: .leading)
            }
            Button {
                Task { onResult(await engine.installRouterDaemons()) }
            } label: {
                Label("Repair Ra relays", systemImage: "wrench.and.screwdriver.fill")
            }.buttonStyle(.borderedProminent).tint(gold).disabled(engine.busy)
        }
        .padding(12)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(RoundedRectangle(cornerRadius: 9).fill(Color.red.opacity(0.10)))
    }
}

// OutboxBlockerCard surfaces an unreadable spool relay outbox (ADR-069). It
// offers the bounded local repair only after explicit confirmation; the repair
// is descriptor-relative, same-user only, and never touches held messages.
struct OutboxBlockerCard: View {
    @ObservedObject var engine: SirsiEngine
    let blocked: [RBOutbox]
    @State private var repairTarget: RelayOutboxRepairApproval?
    @State private var result: String?

    func guidedResolution(for outbox: RBOutbox) -> MaatWorkspaceView {
        MaatWorkspaceView(engine: engine, relayOutboxContext: RelayOutboxResolutionContext(outbox: outbox))
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 8) {
            HStack(spacing: 8) {
                Text("📪").sirsiFont(18)
                VStack(alignment: .leading, spacing: 1) {
                    Text("\(blocked.count) relay outbox observation\(blocked.count == 1 ? "" : "s") unavailable")
                        .sirsiFont(14, weight: .semibold)
                    Text("Retry depth is unknown, not zero. Repair is offered only after a same-user metadata preflight; service-owned private outboxes are observed through the relay.")
                        .sirsiFont(.caption).foregroundStyle(.secondary)
                }
                Spacer()
            }
            ForEach(blocked) { o in
                VStack(alignment: .leading, spacing: 6) {
                    Text("\(o.agent): \(o.observationText(at: Date()))\(o.observerAccess == "service-private" ? " · service-managed private outbox" : "")")
                        .sirsiFont(.caption, design: .monospaced).foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                        .frame(maxWidth: .infinity, alignment: .leading)
                    HStack(spacing: 8) {
                        if let approval = engine.relayOutboxRepairApproval(for: o) {
                            Button("Repair this outbox") { repairTarget = approval }
                                .buttonStyle(.borderedProminent).tint(gold).disabled(engine.busy)
                        }
                        NavLink { guidedResolution(for: o) } label: {
                            Label("Guided resolution", systemImage: "checkmark.seal")
                        }
                        .buttonStyle(.bordered)
                    }
                }
            }
            Button("Refresh relay observation") {
                Task { result = await engine.refreshRelayOutboxObservation() }
            }.buttonStyle(.bordered).disabled(engine.routerLoading || engine.busy)
            Text("No supported repair here? Use guided resolution. An older relay needs an owner-managed update before it can publish retry counts; Pantheon will not restart it or widen access automatically.")
                .sirsiFont(.caption).foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
            if let result {
                Text(result).sirsiFont(.caption).foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
                    .frame(maxWidth: .infinity, alignment: .leading)
            }
        }
        .padding(12)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(RoundedRectangle(cornerRadius: 9).fill(Color.red.opacity(0.10)))
        .confirmationDialog("Repair relay outbox?", isPresented: Binding(
            get: { repairTarget != nil },
            set: { if !$0 { repairTarget = nil } }
        ), titleVisibility: .visible) {
            Button("Repair \(repairTarget?.agent ?? "outbox")") {
                guard let target = repairTarget else { return }
                Task { result = await engine.repairRelayOutbox(approval: target) }
                repairTarget = nil
            }
        } message: {
            Text("Pantheon will restore \(repairTarget?.agent ?? "outbox") under \(repairTarget?.scope.canonicalSpool ?? "unavailable") (root \(repairTarget?.scope.rootDevice ?? 0):\(repairTarget?.scope.rootInode ?? 0)) to private mode through a retained no-follow descriptor. A changed scope is refused. Queued messages are not removed, replayed, or changed.")
        }
    }
}

// Counts are authenticated producer metadata, not permission to open private
// payloads. Explicit zero is visible; missing/stale values never render as zero.
struct OutboxServiceObservationCard: View {
    @ObservedObject var engine: SirsiEngine
    let rows: [RBOutbox]
    let now: Date
    @State private var result: String?

    var body: some View {
        VStack(alignment: .leading, spacing: 8) {
            Label("Relay-owned retry observations", systemImage: "tray.full")
                .sirsiFont(14, weight: .semibold)
            ForEach(rows) { row in
                VStack(alignment: .leading, spacing: 3) {
                    Text(row.agent).sirsiFont(.caption, design: .monospaced)
                    Text(row.observationText(at: now)).sirsiFont(.caption).foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                }
                .accessibilityElement(children: .combine)
            }
            Text("Observation only. Private request contents remain inaccessible; counts do not prove delivery or a completed retry.")
                .sirsiFont(.caption).foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
            Button("Refresh relay observation") {
                Task { result = await engine.refreshRelayOutboxObservation() }
            }.buttonStyle(.bordered).disabled(engine.routerLoading || engine.busy)
            if let result {
                Text(result).sirsiFont(.caption).foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
            }
        }
        .padding(12)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(RoundedRectangle(cornerRadius: 9).fill(Color.primary.opacity(0.05)))
    }
}

// OutboxRetryCard surfaces readable outboxes holding queued-for-retry
// messages (ADR-069). Nonblocking — unlike OutboxBlockerCard, this is
// expected transient state, not a fixable error — but it must still be
// operator-visible read-only (codex-pantheon review, router item
// 20261001-024344): rendering only the unreadable subset let a healthy-looking
// board hide a real held queue.
struct OutboxRetryCard: View {
    let held: [RBOutbox]

    var body: some View {
        VStack(alignment: .leading, spacing: 8) {
            HStack(spacing: 8) {
                Text("⏳").sirsiFont(18)
                VStack(alignment: .leading, spacing: 1) {
                    Text("\(held.count) relay outbox\(held.count == 1 ? "" : "es") holding retries")
                        .sirsiFont(14, weight: .semibold)
                    Text("Held for the relay's retry path. This observation does not prove delivery.")
                        .sirsiFont(.caption).foregroundStyle(.secondary)
                }
                Spacer()
            }
            ForEach(held) { o in
                Text("• \(o.agent): \(o.queuedForRetry ?? 0) held")
                    .sirsiFont(.caption, design: .monospaced).foregroundStyle(.secondary)
                    .frame(maxWidth: .infinity, alignment: .leading)
            }
        }
        .padding(12)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(RoundedRectangle(cornerRadius: 9).fill(Color.primary.opacity(0.05)))
    }
}

// friendlyDaemon turns a Ra relay role into plain English.
func friendlyDaemon(_ role: String) -> String {
    switch role {
    case "router-supervisor": return "Ra background supervisor"
    case "router-watchpaths": return "Live dispatch (on change)"
    case "router-sweep": return "Hourly queue sweep"
    case "registry-police": return "Thread cleanup"
    default: return role
    }
}

// StrandedAgentView drills into one stranded agent: the open-item count and the
// one-click "Arm wake channel" (sirsi router wake-install <agent>).
struct StrandedAgentView: View {
    @ObservedObject var engine: SirsiEngine
    let agent: RBStranded
    @State private var resultLine: String?

    var body: some View {
        VStack(spacing: 0) {
            BackBar(title: agent.agentId)
            ScrollView {
                VStack(alignment: .leading, spacing: 14) {
                    VStack(spacing: 4) {
                        Text("\(agent.openItems)").sirsiFont(34, weight: .bold).foregroundStyle(gold)
                        Text("item\(agent.openItems == 1 ? "" : "s") waiting").sirsiFont(.caption).foregroundStyle(.secondary)
                    }
                    .frame(maxWidth: .infinity).padding(.vertical, 8)

                    Text("This agent has work in its inbox but no armed session watching. Arming a wake channel installs a pull-loop that checks its inbox automatically, so the work no longer waits for someone to open the session.")
                        .sirsiFont(.callout).foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)

                    Button {
                        Task { resultLine = await engine.installWake(agent: agent.agentId) }
                    } label: {
                        Label("Arm wake channel", systemImage: "bolt.horizontal.circle")
                    }.buttonStyle(.borderedProminent).tint(gold).disabled(engine.busy)

                    Text("Runs: sirsi router wake-install \(agent.agentId)")
                        .sirsiFont(.caption2, design: .monospaced).foregroundStyle(.tertiary)

                    if let line = resultLine {
                        Text(line).sirsiFont(.caption, design: .monospaced).foregroundStyle(.secondary)
                            .textSelection(.enabled)
                            .frame(maxWidth: .infinity, alignment: .leading)
                            .padding(10)
                            .background(RoundedRectangle(cornerRadius: 8).fill(Color.primary.opacity(0.04)))
                    }
                    if engine.busy {
                        HStack { ProgressView().controlSize(.small); Text("Arming…").sirsiFont(.caption).foregroundStyle(.secondary) }
                    }
                    Spacer()
                }.padding(16)
            }
        }
    }
}

// ── Anubis ───────────────────────────────────────────────────────────────────

struct AnubisView: View {
    @ObservedObject var engine: SirsiEngine

    var body: some View {
        VStack(spacing: 0) {
            BackBar(title: "Anubis — Hygiene")
            ScrollView {
                VStack(alignment: .leading, spacing: 14) {
                    HStack {
                        HygieneSummaryView(engine: engine)
                        Spacer()
                    }
                    .padding(.top, 6)

                    HygieneActionsView(engine: engine)

                    // Legible, plain-English note about what's held back (was tiny).
                    if engine.savedScanState == .available && engine.lastScanError == nil && !engine.scanInProgress && engine.cautionBytes > 0 {
                        ExclusionNote(bytes: engine.cautionBytes, count: engine.caution.count)
                    }
                }
                .padding(16)
            }
        }
        .navigationTitle("Anubis")
    }
}

struct HygieneSummaryView: View {
    @ObservedObject var engine: SirsiEngine
    var body: some View {
        VStack(alignment: .leading) {
            Text(engine.hygieneSummary.title).sirsiFont(.title2, weight: .bold).foregroundStyle(gold)
            Text(engine.hygieneSummary.detail).sirsiFont(.caption).foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
        }
    }
}

// The landing-page controls stay separate from the scroll container so their
// labels and warning can also be rendered with an inert synthetic engine.
struct HygieneActionsView: View {
    @ObservedObject var engine: SirsiEngine

    var body: some View {
        VStack(alignment: .leading, spacing: 14) {
            NavLink { ScanCleanView(engine: engine) } label: {
                Label(engine.savedScanState != .available || engine.lastScanError != nil || engine.scanInProgress || engine.safe.isEmpty
                      ? "Scan & Clean Waste"
                      : "Review \(SirsiEngine.human(engine.safeBytes)) ready to reclaim",
                      systemImage: "sparkles")
            }.buttonStyle(.bordered)
            Text(engine.savedScanState != .available || engine.lastScanError != nil || engine.scanInProgress || engine.safe.isEmpty
                 ? "Find waste, review every item, move what you choose to Trash"
                 : "Pantheon can move the regenerable items to Trash here; choose review-required items individually.")
                .sirsiFont(.caption).foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)

            NavLink { GhostsView(engine: engine) } label: {
                Label("Find Leftover Apps", systemImage: "magnifyingglass")
            }.buttonStyle(.bordered)
            Text("Remnants of apps you've uninstalled (Ka)")
                .sirsiFont(.caption).foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)

            NavLink { EmptyTrashView(engine: engine) } label: {
                Label("Empty Trash", systemImage: "trash")
            }.buttonStyle(.bordered)
            Text("Permanently delete what Sirsi (and you) moved to Trash — no undo")
                .sirsiFont(.caption).foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
        }
    }
}

// EmptyTrashView — the only surface in Sirsi that destroys something
// permanently. Everything else is trash-first and recoverable, so this screen
// is deliberately shaped against the rest of the app:
//
//   - it SHOWS the contents before offering the action (you cannot permanently
//     delete a list you have not seen);
//   - the destructive button is disabled until that list has loaded, so it can
//     never fire against unknown contents;
//   - it takes TWO taps, and the second one is the one that says "permanently";
//   - the result reports confirmed reviewed deletions and advisory logical
//     bytes, never an optimistic empty/physical-space claim.
@MainActor struct EmptyTrashView: View {
    @ObservedObject var engine: SirsiEngine
    // Nav.Frame retains this view value while the guide is the visible frame.
    // Own the model in that value, not remount-scoped StateObject storage: a
    // return must preserve the explicit-retry fence, never create new intent.
    @ObservedObject var workflow: TrashWorkflow
    @State private var historyExpanded = false
    private let initialBrowse: @MainActor () async -> CommandExecution

    init(engine: SirsiEngine, workflow: TrashWorkflow? = nil, initialBrowse: (@MainActor () async -> CommandExecution)? = nil) {
        self.engine = engine
        let resolved = workflow ?? TrashWorkflow()
        self.workflow = resolved
        self.initialBrowse = initialBrowse ?? { await engine.trashList(browser: resolved.browser) }
    }

    var body: some View {
        VStack(spacing: 0) {
            BackBar(title: "Empty Trash")
            ScrollView {
                VStack(alignment: .leading, spacing: 12) {
                    if workflow.phase == .loading || workflow.phase == .applying {
                        HStack(spacing: 8) {
                            ProgressView().controlSize(.small)
                            Text(workflow.phase == .applying ? "Deleting only reviewed items…" : "Reading Trash…")
                                .sirsiFont(12).foregroundStyle(.secondary)
                        }
                    } else if workflow.phase == .error {
                        Label("Trash could not be read", systemImage: "exclamationmark.triangle")
                            .foregroundStyle(.orange)
                        Text(workflow.message ?? "The contents are unknown, not empty.")
                            .sirsiFont(15).fixedSize(horizontal: false, vertical: true)
                        if let failure = workflow.browseFailure {
                            Text("\(failure.stage.rawValue) · \(failure.code.rawValue)\(failure.posixErrno.map { " · errno \($0)" } ?? "")")
                                .sirsiFont(12).foregroundStyle(.secondary)
                        }
                        if workflow.canReviewAccess {
                            NavLink {
                                FDAGuideView(returnToTrash: true).onAppear { workflow.beginAccessReview() }
                            } label: {
                                Label("Review macOS access", systemImage: "lock")
                            }.buttonStyle(.bordered)
                        }
                        Button("Retry this folder page") {
                            let request = workflow.browseRequest
                            Task { await workflow.loadPage { await engine.trashList(request, browser: workflow.browser) } }
                        }
                        if workflow.page != nil { Button("Choose fewer entries or open a folder") { workflow.showPage() } }
                        Button("Start a fresh Trash browse") { Task { await workflow.loadPage { await engine.trashList(browser: workflow.browser) } } }
                    } else if workflow.phase == .empty {
                        Text("This folder page has no entries. Nothing is selected for deletion.")
                            .sirsiFont(15).foregroundStyle(.secondary)
                        if let page = workflow.page, page.directory != "." {
                            Button("Browse parent folder") { browseParent(page) }
                        }
                    } else if workflow.phase == .browsing, let page = workflow.page {
                        Text(page.directory == "." ? "Browse Trash" : page.directory)
                            .sirsiFont(17, weight: .bold).foregroundStyle(gold)
                            .fixedSize(horizontal: false, vertical: true)
                        Text("Choose a manageable batch. A selected folder includes its whole reviewed tree only if it fits; open a large folder to select descendants instead. Browsing never authorizes deletion.")
                            .sirsiFont(12).foregroundStyle(.secondary)
                        if page.directory != "." { Button("Browse parent folder") { browseParent(page) } }
                        ForEach(page.entries, id: \.path) { member in
                            HStack(alignment: .top) {
                                Toggle(isOn: Binding(
                                    get: { workflow.selected.contains(member.path) },
                                    set: { workflow.setSelected(member, selected: $0) }
                                )) {
                                    Text(member.path).sirsiFont(12).fixedSize(horizontal: false, vertical: true)
                                }
                                .toggleStyle(.checkbox)
                                if member.identity.type == "directory" {
                                    Button("Open folder") {
                                        let request = TrashBrowseRequest(directory: member.path, root: page.root)
                                        Task { await workflow.loadPage { await engine.trashList(request, browser: workflow.browser) } }
                                    }.sirsiFont(12)
                                }
                            }
                        }
                        ForEach(Array(page.blocked.enumerated()), id: \.offset) { _, member in
                            VStack(alignment: .leading, spacing: 2) {
                                Text(member.path).sirsiFont(12).fixedSize(horizontal: false, vertical: true)
                                Text("Not selectable — \(member.explanation)").sirsiFont(12).foregroundStyle(.secondary)
                            }
                        }
                        Button("Review \(workflow.selected.count) selected entry/entries") {
                            Task { await workflow.reviewSelection { await engine.trashSelection($0) } }
                        }.disabled(workflow.selected.isEmpty || engine.busy)
                        if let message = workflow.message { Text(message).sirsiFont(12).foregroundStyle(.orange) }
                        if page.more, let next = page.next {
                            Text("More entries are available. Changing pages clears this selection.").sirsiFont(12).foregroundStyle(.secondary)
                            Button("Next page") { Task { await workflow.loadPage { await engine.trashList(next, browser: workflow.browser) } } }
                        }
                        Button("First page of this folder") {
                            let request = workflow.browseRequest
                            Task { await workflow.loadPage { await engine.trashList(request, browser: workflow.browser) } }
                        }
                    } else if workflow.phase == .result {
                        Label(workflow.confirmedSuccess ? "Reviewed items deleted" : "Deletion is not complete",
                              systemImage: workflow.confirmedSuccess ? "checkmark.seal.fill" : "exclamationmark.triangle")
                            .foregroundStyle(workflow.confirmedSuccess ? .green : .orange)
                        if let operation = workflow.operation {
                            Text("\(operation.deleted.count) reviewed member(s) deleted · \(SirsiEngine.human(operation.logical_bytes)) advisory logical bytes")
                                .sirsiFont(15).fixedSize(horizontal: false, vertical: true)
                            Text("This is the reviewed operation, not a claim that Trash is now empty or that physical disk space was reclaimed.")
                                .sirsiFont(12).foregroundStyle(.secondary)
                        }
                        if let message = workflow.message {
                            Text(message).sirsiFont(15).fixedSize(horizontal: false, vertical: true)
                        }
                        Button("Review next batch / remaining items") {
                            let request = workflow.browseRequest
                            Task { await workflow.loadPage { await engine.trashList(request, browser: workflow.browser) } }
                        }
                    } else if let preview = workflow.preview {
                        Text("\(preview.entries.count) reviewed member(s), including nested contents")
                            .sirsiFont(17, weight: .bold).foregroundStyle(gold)
                        Text("These are already in the Trash. Deleting the reviewed members removes them for good — Sirsi cannot restore them, and neither can Finder. Changes to selected members or container identity require a new review; unrelated siblings are not selected.")
                            .sirsiFont(12).foregroundStyle(.secondary)
                            .fixedSize(horizontal: false, vertical: true)
                        VStack(alignment: .leading, spacing: 3) {
                            ForEach(preview.entries, id: \.path) { entry in
                                Text(entry.path).sirsiFont(12).foregroundStyle(.secondary)
                                    .fixedSize(horizontal: false, vertical: true)
                            }
                        }
                        if !preview.containers.isEmpty {
                            Text("Container folders are retained, not deleted: \(preview.containers.map(\.path).joined(separator: ", ")).")
                                .sirsiFont(12).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
                        }
                        Button("Back to entry selection") { workflow.showPage() }
                        if workflow.approval != nil {
                            Button(role: .destructive) {
                                Task {
                                    await executeReviewedTrash(workflow: workflow, engine: engine)
                                }
                            } label: {
                                Text("Permanently delete these \(preview.entries.count) reviewed members")
                            }
                            .buttonStyle(.borderedProminent)
                            .tint(.red)
                            .disabled(engine.busy)
                            Button("Cancel") { workflow.cancelApproval() }
                                .buttonStyle(.bordered)
                        } else {
                            Button {
                                workflow.prepareApproval()
                            } label: {
                                Text("Empty Trash…")
                            }
                            .buttonStyle(.bordered)
                            .disabled(engine.busy)
                        }
                        if let message = workflow.message { Text(message).sirsiFont(12).foregroundStyle(.orange) }
                    }
                    Divider()
                    DisclosureGroup("Operation history", isExpanded: $historyExpanded) {
                        VStack(alignment: .leading, spacing: 10) {
                            Text("Read-only records of reviewed Empty Trash operations. History cannot repeat deletion or restore items. No undo is available for permanent deletion.")
                                .sirsiFont(12).foregroundStyle(.secondary)
                                .fixedSize(horizontal: false, vertical: true)
                            HStack(spacing: 12) {
                                Button(workflow.historyItems.isEmpty ? "Load history" : "Refresh history") {
                                    Task { await workflow.loadHistory { limit, cursor in
                                        await engine.emptyTrashHistory(limit: limit, cursor: cursor)
                                    } }
                                }.disabled(workflow.historyLoading)
                                if workflow.historyLoading {
                                    ProgressView().controlSize(.small)
                                    Button("Cancel read") { workflow.cancelHistoryRead() }
                                }
                            }
                            if let message = workflow.historyMessage {
                                Text(message).sirsiFont(12).foregroundStyle(.orange)
                                    .textSelection(.enabled).fixedSize(horizontal: false, vertical: true)
                            }
                            if workflow.historyIncomplete {
                                Label("History is incomplete; some records may be missing or corrupt.", systemImage: "exclamationmark.triangle")
                                    .sirsiFont(12).foregroundStyle(.orange)
                            }
                            if !workflow.historyHasLoaded && workflow.historyMessage == nil && !workflow.historyLoading {
                                Text("Load saved operation history to review previous results.")
                                    .sirsiFont(13).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
                            } else if workflow.historyVerifiedEmpty && workflow.historyMessage == nil && !workflow.historyLoading {
                                Text("No recorded Empty Trash operations are available on this page.")
                                    .sirsiFont(13).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
                            }
                            ForEach(workflow.historyItems) { item in
                                VStack(alignment: .leading, spacing: 4) {
                                    Button {
                                        Task { await workflow.loadHistoryDetail(item.operation_id) { id in
                                            await engine.emptyTrashHistoryDetail(operationID: id)
                                        } }
                                    } label: {
                                        VStack(alignment: .leading, spacing: 3) {
                                            Text(historyStateLabel(item.state))
                                                .sirsiFont(13, weight: .semibold)
                                            if item.state == "unknown" {
                                                Text("Recorded counts unavailable")
                                                    .sirsiFont(12).foregroundStyle(.orange)
                                            } else {
                                                Text("\(item.deleted)/\(item.manifest_entry_count) deleted")
                                                    .sirsiFont(13)
                                                Text("\(item.attempted) attempts · \(item.errors_count) errors")
                                                    .sirsiFont(12).foregroundStyle(.secondary)
                                            }
                                            if item.started_at.isEmpty {
                                                Text("Start time unavailable")
                                                    .sirsiFont(12).foregroundStyle(.orange)
                                            } else {
                                                Text(item.started_at).sirsiFont(12).foregroundStyle(.secondary)
                                                    .fixedSize(horizontal: false, vertical: true)
                                            }
                                            Text(item.operation_id).sirsiFont(12).foregroundStyle(.secondary)
                                                .textSelection(.enabled).fixedSize(horizontal: false, vertical: true)
                                            if item.state == "unknown" || item.state == "review_required" {
                                                Text("Review the latest Trash contents before any new confirmed action. Never repeat deletion from history.")
                                                    .sirsiFont(12).foregroundStyle(.orange)
                                                    .fixedSize(horizontal: false, vertical: true)
                                            }
                                            ForEach(workflow.historyIssues.filter {
                                                $0.hasPrefix(item.operation_id + ": ")
                                            }, id: \.self) { issue in
                                                Text(issue).sirsiFont(12).foregroundStyle(.orange)
                                                    .textSelection(.enabled).fixedSize(horizontal: false, vertical: true)
                                            }
                                        }.frame(maxWidth: .infinity, alignment: .leading)
                                    }.buttonStyle(.plain)
                                    if workflow.historySelectedID == item.operation_id,
                                       let detail = workflow.historyDetail {
                                        historyDetail(detail)
                                    }
                                }
                                .padding(9)
                                .background(RoundedRectangle(cornerRadius: 8).fill(Color.primary.opacity(0.045)))
                            }
                            ForEach(workflow.historyIssues.filter { issue in
                                !workflow.historyItems.contains { issue.hasPrefix($0.operation_id + ": ") }
                            }, id: \.self) { issue in
                                Text(issue).sirsiFont(12).foregroundStyle(.orange)
                                    .textSelection(.enabled).fixedSize(horizontal: false, vertical: true)
                            }
                            if workflow.historyCursor != nil {
                                Button("Load older operations") {
                                    Task { await workflow.loadMoreHistory { limit, cursor in
                                        await engine.emptyTrashHistory(limit: limit, cursor: cursor)
                                    } }
                                }.disabled(workflow.historyLoading)
                            }
                        }
                        .padding(.top, 8)
                    }
                    if let execution = workflow.execution {
                        DisclosureGroup("Retained operation receipt") {
                            Text(execution.displayText).sirsiFont(12)
                                .textSelection(.enabled).fixedSize(horizontal: false, vertical: true)
                        }
                    }
                }
                .padding(16)
            }
        }
        .task {
            await workflow.loadInitial(capture: initialBrowse)
        }
        .onAppear { workflow.activateBrowse() }
        .onDisappear { workflow.cancelBrowse(); workflow.cancelHistoryRead() }
        .navigationTitle("Empty Trash")
    }

    private func browseParent(_ page: TrashPage) {
        let parent = page.directory.split(separator: "/").dropLast().joined(separator: "/")
        let request = TrashBrowseRequest(directory: parent.isEmpty ? "." : parent, root: page.root)
        Task { await workflow.loadPage { await engine.trashList(request, browser: workflow.browser) } }
    }

    private func historyStateLabel(_ state: String) -> String {
        switch state {
        case "not_finalized": return "Result not finalized"
        case "completed": return "Completed"
        case "partial": return "Partially completed"
        case "failed", "review_required": return "Needs attention"
        default: return "Record could not be verified"
        }
    }

    @ViewBuilder private func historyDetail(_ detail: TrashHistoryDetail) -> some View {
        VStack(alignment: .leading, spacing: 7) {
            HStack {
                Text("Reviewed inventory · \(historyStateLabel(detail.state))").sirsiFont(13, weight: .bold)
                Spacer()
                Button("Retry read") {
                    Task { await workflow.loadHistoryDetail(detail.operation_id) { id in
                        await engine.emptyTrashHistoryDetail(operationID: id)
                    } }
                }.sirsiFont(13).disabled(workflow.historyLoading)
            }
            if detail.started_at.isEmpty {
                Text("Start time is unavailable because this record could not be verified.")
                    .sirsiFont(12).foregroundStyle(.orange).fixedSize(horizontal: false, vertical: true)
            } else {
                Text("Started \(detail.started_at)")
                    .sirsiFont(12).foregroundStyle(.secondary).textSelection(.enabled)
                    .fixedSize(horizontal: false, vertical: true)
            }
            if let manifest = detail.reviewed_manifest, manifest.validWireShape {
                Text("Trash root device/inode \(manifest.root.device):\(manifest.root.inode)")
                    .sirsiFont(12).foregroundStyle(.secondary).textSelection(.enabled)
                    .fixedSize(horizontal: false, vertical: true)
                if !manifest.containers.isEmpty {
                    Text("Retained containers:").sirsiFont(12, weight: .semibold)
                    ForEach(manifest.containers, id: \.path) { container in
                        Text(container.path).sirsiFont(12).textSelection(.enabled)
                            .fixedSize(horizontal: false, vertical: true)
                    }
                }
            } else {
                Text("The reviewed inventory is unavailable because this record could not be verified.")
                    .sirsiFont(12).foregroundStyle(.orange).fixedSize(horizontal: false, vertical: true)
            }
            ForEach(detail.attempts) { attempt in
                VStack(alignment: .leading, spacing: 2) {
                    Text(attempt.path).sirsiFont(12).textSelection(.enabled)
                        .fixedSize(horizontal: false, vertical: true)
                    Text(attemptStateLabel(attempt.state))
                        .sirsiFont(12).foregroundStyle(attempt.state == "unlink_failed" || attempt.state == "outcome_unknown" ? .orange : .secondary)
                    if let error = attempt.error {
                        Text(error).sirsiFont(12).foregroundStyle(.orange).textSelection(.enabled)
                            .fixedSize(horizontal: false, vertical: true)
                    }
                }
            }
            if let report = detail.terminal_report {
                Text("Terminal receipt: \(historyStateLabel(report.status)) · \(report.deleted.count) deleted · \(SirsiEngine.human(report.logical_bytes)) advisory logical bytes")
                    .sirsiFont(12).fixedSize(horizontal: false, vertical: true)
                ForEach(Array(report.errors.enumerated()), id: \.offset) { _, error in
                    Text(error).sirsiFont(12).foregroundStyle(.orange).textSelection(.enabled)
                        .fixedSize(horizontal: false, vertical: true)
                }
            }
            if let integrityError = detail.integrity_error {
                Label("This record could not be verified: \(integrityError)", systemImage: "exclamationmark.triangle")
                    .sirsiFont(12).foregroundStyle(.orange).textSelection(.enabled)
                    .fixedSize(horizontal: false, vertical: true)
            }
            if detail.state == "not_finalized" {
                Text("No valid terminal receipt is recorded. Items without a durable result have an unknown outcome; this does not establish whether the command is still running or stopped.")
                    .sirsiFont(12).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
                Text("Refresh history and review the latest Trash contents before any new confirmed action. Never repeat deletion from history.")
                    .sirsiFont(12).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
            } else if detail.state == "unknown" {
                Text("The record could not be verified. Refresh history and review the latest Trash contents before any new confirmed action. Never repeat deletion from history.")
                    .sirsiFont(12).foregroundStyle(.orange).fixedSize(horizontal: false, vertical: true)
            } else if detail.state == "review_required" {
                Text("Deletion was not confirmed for this operation. Review the latest Trash contents before any new confirmed action. Never repeat deletion from history.")
                    .sirsiFont(12).foregroundStyle(.orange).fixedSize(horizontal: false, vertical: true)
            }
        }
        .padding(8)
        .background(RoundedRectangle(cornerRadius: 7).fill(Color.primary.opacity(0.035)))
    }

    private func attemptStateLabel(_ state: String) -> String {
        switch state {
        case "not_attempted": return "Not attempted"
        case "outcome_unknown": return "Outcome unknown; the result was not durably recorded"
        case "unlink_succeeded": return "Deleted"
        case "unlink_failed": return "Deletion failed"
        default: return "Outcome could not be verified"
        }
    }
}

struct ActionCard: View {
    let glyph: String; let title: String; let sub: String
    var body: some View {
        HStack(spacing: 12) {
            Text(glyph).sirsiFont(22).sirsiFrame(width: 30)
            VStack(alignment: .leading, spacing: 2) {
                Text(title).sirsiFont(14, weight: .semibold)
                Text(sub).sirsiFont(.caption).foregroundStyle(.secondary).multilineTextAlignment(.leading)
            }
            Spacer()
        }
        .padding(12)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(RoundedRectangle(cornerRadius: 9).fill(Color.primary.opacity(0.05)))
    }
}

// shortenPath renders a path with $HOME collapsed to ~ for legibility.
func shortenPath(_ p: String) -> String {
    let home = FileManager.default.homeDirectoryForCurrentUser.path
    return p.hasPrefix(home) ? "~" + p.dropFirst(home.count) : p
}

// prettyBundle turns a bundle id / folder name into a friendly app name:
// "com.google.Chrome" → "Chrome", "com.apple.Safari" → "Safari".
func prettyBundle(_ s: String) -> String {
    let parts = s.components(separatedBy: ".")
    if parts.count >= 2, ["com", "org", "io", "net", "app"].contains(parts[0]) {
        return (parts.last ?? s).replacingOccurrences(of: "-", with: " ")
    }
    return s
}

// owningEntity answers "whose is this?" for a finding — the app, project, or
// developer tool the file belongs to — derived from the path and rule. This is
// what makes each row drillable and honest ("Google Chrome", "FinalWishes
// (project)", "Go (developer tool)") instead of an opaque path.
func owningEntity(_ f: Finding) -> String {
    let p = f.path
    let comps = p.components(separatedBy: "/")
    // Project-scoped dev artifacts → the project folder name.
    for marker in ["node_modules", ".next", "target", "build", "dist", "DerivedData"] {
        if let i = comps.firstIndex(of: marker), i > 0 {
            return comps[i - 1] + " (project)"
        }
    }
    // App-scoped caches/support/containers → the owning app.
    for anchor in ["/Library/Caches/", "/Library/Application Support/", "/Library/Containers/", "/Library/Group Containers/"] {
        if let r = p.range(of: anchor) {
            let first = String(p[r.upperBound...]).components(separatedBy: "/").first ?? ""
            if !first.isEmpty { return prettyBundle(first) }
        }
    }
    // Developer-tool caches identified by rule/description.
    let d = (f.rule ?? "").lowercased() + " " + f.description.lowercased()
    if d.contains("npm") || d.contains("yarn") || d.contains("pnpm") || d.contains("node") { return "npm / Node (developer tool)" }
    if d.contains("go_mod") || d.contains("go module") || d.contains("golang") { return "Go (developer tool)" }
    if d.contains("cargo") || d.contains("rust") { return "Rust / Cargo (developer tool)" }
    if d.contains("pip") || d.contains("python") { return "Python (developer tool)" }
    if d.contains("docker") { return "Docker" }
    if d.contains("xcode") || d.contains("deriveddata") { return "Xcode" }
    if d.contains("brew") || d.contains("homebrew") { return "Homebrew" }
    return f.category?.capitalized ?? "System"
}

// ExclusionNote — legible, plain-English explanation of what's held back from
// one-click cleaning and why (was an unreadably tiny caption2 before).
struct ExclusionNote: View {
    let bytes: Int64; let count: Int
    var body: some View {
        HStack(alignment: .top, spacing: 8) {
            Text("🛈").sirsiFont(.callout)
            VStack(alignment: .leading, spacing: 2) {
                Text("\(SirsiEngine.human(bytes)) held back for now")
                    .sirsiFont(.callout, weight: .semibold)
                Text("\(count) review-required items (such as package caches and app remnants) need your selection because they take longer to rebuild. Open Scan & Clean to choose them; Pantheon performs the scoped Trash move here, not in Terminal.")
                    .sirsiFont(.footnote).foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
            }
        }
        .padding(12)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(RoundedRectangle(cornerRadius: 9).fill(Color.primary.opacity(0.05)))
    }
}

// ── Scan & Clean — the ONE unified flow: scan → review each item → clean ─────
//
// Replaces the old split "Scan for Waste" (silent, no screen) + "Review & Clean"
// (no per-item control) with a single drillable workflow: visible scan progress,
// a per-item checklist you curate, per-row drill-in, and a clean scoped to
// exactly what you picked (Go `--only`, intersection-only).
func reconciledScanSelection(_ selected: Set<String>, findings: [Finding]) -> Set<String> {
    selected.intersection(Set(findings.map(\.path)))
}

func currentSelectedScanFindings(_ selected: Set<String>, findings: [Finding]) -> [Finding] {
    findings.filter { selected.contains($0.path) }
}

func scanCleanupResultDetail(_ line: String, failed: Bool) -> String {
    if line == "Nothing selected." { return "No items were moved." }
    return failed ? "The cleanup did not complete cleanly. Rescan to see what is still present."
                  : "Moved to Trash — recoverable until you empty it."
}

struct ScanCleanView: View {
    @ObservedObject var engine: SirsiEngine
    // Tests can supply an inert scan operation while exercising the real button
    // and the engine's single-flight state. Production uses the normal scan.
    var scanOperation: (@MainActor () async -> Void)? = nil
    @EnvironmentObject private var nav: Nav
    @State private var selected: Set<String> = []
    @State private var resultLine: String?
    @State private var showCaution = false
    @State private var confirmCautionClean = false
    @State private var didInit = false
    // Engine-wide refreshes (health, router, and project evidence) must never
    // impersonate a destructive cleanup here. This screen owns its own visible
    // operation state so an unrelated background read cannot trap someone on
    // “Moving selected items to Trash…”.
    @State private var isCleaning = false

    private var selectedSafe: [Finding] { engine.safe.filter { selected.contains($0.path) } }
    private var selectedCaution: [Finding] { engine.caution.filter { selected.contains($0.path) } }
    private var selectedFindings: [Finding] { currentSelectedScanFindings(selected, findings: engine.safe + engine.caution) }
    private var selectedBytes: Int64 { selectedFindings.reduce(0) { $0 + $1.sizeBytes } }
    private var includesCaution: Bool { !selectedCaution.isEmpty }

    var body: some View {
        VStack(spacing: 0) {
            BackBar(title: "Scan & Clean")
            content
        }
        .navigationTitle("Scan & Clean")
        .task { if !didInit { didInit = true; syncSelection() } }
        .onChange(of: engine.scanGeneration) { _ in
            selected = reconciledScanSelection(selected, findings: engine.safe + engine.caution)
        }
        .onChange(of: engine.scanInProgress) { running in
            if !running && engine.lastScanError == nil { syncSelection() }
        }
    }

    @ViewBuilder private var content: some View {
        if let resultLine {
            resultState(resultLine)
        } else if engine.scanInProgress || isCleaning {
            progressState
        } else if engine.safe.isEmpty && engine.caution.isEmpty {
            emptyState
        } else {
            reviewList
            Divider()
            bottomBar
        }
    }

    // Progress — scanning OR cleaning; both read as visible work, never silent.
    private var progressState: some View {
        VStack(spacing: 12) {
            ProgressView()
            Text(isCleaning ? "Moving selected items to Trash…" : "Scanning your Mac for waste…")
                .sirsiFont(.callout).foregroundStyle(.secondary)
            if engine.scanInProgress {
                Button("Cancel scan") { engine.cancelScan() }
                    .buttonStyle(.bordered).sirsiFont(.callout)
            }
        }
        .frame(maxWidth: .infinity).padding(.top, 60)
    }

    // Empty — no scan yet, or nothing reclaimable. Always offers the next step.
    private var emptyState: some View {
        VStack(spacing: 14) {
            Text(engine.scannedAt.isEmpty || engine.lastScanError != nil ? "🔍" : "✓")
                .sirsiFont(40)
                .foregroundStyle(engine.scannedAt.isEmpty || engine.lastScanError != nil ? Color.secondary : .green)
            Text(engine.lastScanError != nil ? "The latest scan did not complete. Try again to inspect."
                 : engine.savedScanState == .unavailable ? "The saved scan could not be read. Scan again to inspect."
                 : engine.savedScanState == .tooLarge ? "The saved scan exceeds the 64 MiB display limit. The file was not changed."
                 : engine.savedScanState != .available ? "Scan your Mac to find reclaimable waste."
                 : "Nothing reclaimable was reported in the saved scan.")
                .sirsiFont(.callout).multilineTextAlignment(.center)
            if engine.scanOutcomeUnknown {
                Text("The previous scan has not been confirmed to exit. Retry is unavailable until it exits; verify exit before restarting the app.")
                    .sirsiFont(.caption).foregroundStyle(.red).multilineTextAlignment(.center)
            } else if let error = engine.lastScanError {
                Text("Scan failed: \(error)")
                    .sirsiFont(.caption).foregroundStyle(.red)
                    .multilineTextAlignment(.center).textSelection(.enabled)
            }
            if engine.savedScanState == .tooLarge && engine.lastScanError != nil {
                Text("The saved scan also exceeds the 64 MiB display limit. The file was not changed.")
                    .sirsiFont(.caption).foregroundStyle(.orange).multilineTextAlignment(.center)
            }
            if let warning = engine.scanCoverageWarning {
                Text(warning).sirsiFont(.caption).foregroundStyle(.orange)
                    .multilineTextAlignment(.center)
            }
            Button {
                startScan()
            } label: {
                Label(engine.lastScanError == nil ? "Scan now" : "Try again", systemImage: "magnifyingglass")
            }
            .buttonStyle(.borderedProminent).controlSize(.large).tint(gold)
            .disabled(engine.scanInProgress || engine.scanOutcomeUnknown)
        }
        .frame(maxWidth: .infinity).padding(24)
    }

    private func resultState(_ line: String) -> some View {
        let failed = engine.lastError != nil
        return VStack(spacing: 14) {
            Text(failed ? "✕" : "✓").sirsiFont(40).foregroundStyle(failed ? .red : .green)
            Text(line).sirsiFont(.callout).multilineTextAlignment(.center).textSelection(.enabled)
            Text(scanCleanupResultDetail(line, failed: failed))
                .sirsiFont(.caption).foregroundStyle(.secondary)
            Button("Done") { nav.pop() }
                .buttonStyle(.borderedProminent).tint(gold).padding(.top, 4)
        }
        .frame(maxWidth: .infinity).padding(24)
    }

    private var reviewList: some View {
        MaybeList {
            if let warning = engine.scanCoverageWarning {
                Section {
                    Text(warning).sirsiFont(.caption).foregroundStyle(.orange)
                }
            }
            if let error = engine.lastScanError {
                Section {
                    Text("The latest scan did not complete: \(error) Previous results may be stale.")
                        .sirsiFont(.caption).foregroundStyle(.red).textSelection(.enabled)
                    if engine.scanOutcomeUnknown { Text("Retry and cleanup are unavailable until the previous scan exits.").sirsiFont(.caption) }
                    Button("Try scan again") { startScan() }.buttonStyle(.bordered).sirsiFont(.callout)
                        .disabled(engine.scanOutcomeUnknown)
                }
            }
            Section {
                ForEach(engine.safe) { f in
                    itemRow(f, toggleable: true)
                }
            } header: {
                Text("SAFE TO MOVE — \(selectedSafe.count) of \(engine.safe.count) selected · \(SirsiEngine.human(selectedBytes))")
            } footer: {
                Text("Regenerable caches, node_modules and build artifacts. Protected system paths are never touched. Tap a row for details.")
            }

            if !engine.caution.isEmpty {
                Section {
                    DisclosureGroup(isExpanded: $showCaution) {
                        ForEach(engine.caution) { f in itemRow(f, toggleable: true) }
                    } label: {
                        Text("REQUIRES REVIEW — \(engine.caution.count) caution items · \(SirsiEngine.human(engine.cautionBytes))")
                            .sirsiFont(.callout, weight: .semibold)
                    }
                } footer: {
                    Text("Caution items are never selected automatically. Review each item, choose only what you accept rebuilding, then confirm the scoped Trash move here.")
                }
            }
        }
        .listStyle(.inset)
    }

    // One row: an optional checkbox + a drillable label that
    // says what it is and whose it is, plus its size.
    private func itemRow(_ f: Finding, toggleable: Bool) -> some View {
        HStack(spacing: 8) {
            if toggleable {
                Toggle("Select \(f.description): \(f.path)", isOn: Binding(
                    get: { selected.contains(f.path) },
                    set: { shouldSelect in
                        if shouldSelect { selected.insert(f.path) } else { selected.remove(f.path) }
                    }
                ))
                .toggleStyle(.checkbox)
                .labelsHidden()
                .accessibilityLabel("Select \(f.description): \(f.path)")
                .sirsiFrame(width: 34, height: 34)
                .contentShape(Rectangle())
            }
            NavLink { ItemDetailView(engine: engine, finding: f) } label: {
                HStack(spacing: 8) {
                    VStack(alignment: .leading, spacing: 1) {
                        Text(f.description).sirsiFont(.caption).lineLimit(1)
                        Text(owningEntity(f)).sirsiFont(.caption2).foregroundStyle(.secondary).lineLimit(1)
                    }
                    Spacer(minLength: 6)
                    Text(SirsiEngine.human(f.sizeBytes))
                        .sirsiFont(.caption, design: .monospaced)
                        .foregroundStyle(f.severity == "caution" ? .orange : gold)
                    Image(systemName: "chevron.right").sirsiFont(.caption2).foregroundStyle(.tertiary)
                }
                .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
        }
    }

    private var bottomBar: some View {
        HStack(spacing: 10) {
            Button(selectedSafe.count == engine.safe.count ? "Clear safe" : "Select all safe") {
                if selectedSafe.count == engine.safe.count {
                    selected.subtract(engine.safe.map(\.path))
                }
                else { syncSelection() }
            }
            .sirsiFont(.caption).buttonStyle(.bordered).controlSize(.small)
            Spacer()
            Button {
                if includesCaution {
                    confirmCautionClean = true
                } else {
                    Task { await cleanSelection() }
                }
            } label: {
                Text("Move \(selectedFindings.count) (\(SirsiEngine.human(selectedBytes))) to Trash")
            }
            .buttonStyle(.borderedProminent).tint(gold)
            .disabled(selectedFindings.isEmpty || engine.scanBlocksCleanup)
        }
        .padding(12)
        .confirmationDialog("Move selected caution items to Trash?", isPresented: $confirmCautionClean, titleVisibility: .visible) {
            Button("Move \(selectedCaution.count) caution item\(selectedCaution.count == 1 ? "" : "s") to Trash") {
                Task { await cleanSelection(includeCaution: true) }
            }
            Button("Keep reviewing", role: .cancel) {}
        } message: {
            Text("These items are recoverable in Trash, but may take time or network bandwidth to rebuild. Pantheon will move only the \(selectedFindings.count) item\(selectedFindings.count == 1 ? "" : "s") you selected.")
        }
    }

    private func startScan() {
        engine.startScan(operation: scanOperation)
    }

    private func cleanSelection(includeCaution: Bool = false) async {
        guard !selectedFindings.isEmpty else { resultLine = "Nothing selected."; return }
        isCleaning = true
        resultLine = await engine.cleanSelected(
            paths: selectedFindings.map(\.path), includeCaution: includeCaution
        )
        isCleaning = false
    }

    // Default selection = every safe item (opt-out curation). Re-synced after a
    // fresh scan so newly-found items start selected.
    private func syncSelection() { selected = Set(engine.safe.map { $0.path }) }
}

// DetailRow — one labelled fact in the item drill-in.
struct DetailRow: View {
    let label: String; let value: String; var mono = false
    var body: some View {
        VStack(alignment: .leading, spacing: 1) {
            Text(label.uppercased()).sirsiFont(.caption2).foregroundStyle(.tertiary)
            Text(value)
                // Conditional style: the ternary picked between two SEMANTIC
                // fonts, so a plain textual sweep could not convert it. Split so
                // both arms scale.
                .sirsiFont(mono ? .caption : .callout, design: mono ? .monospaced : .default)
                .foregroundStyle(.primary)
                .textSelection(.enabled)
                .fixedSize(horizontal: false, vertical: true)
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }
}

// ── Item detail — drill-in: what it is, where, whose, what happens if removed ─
struct ItemDetailView: View {
    @ObservedObject var engine: SirsiEngine
    let finding: Finding
    @EnvironmentObject private var nav: Nav
    @State private var resultLine: String?
    @State private var confirmCautionClean = false

    private var isSafe: Bool { finding.severity == "safe" }
    private var isCaution: Bool { finding.severity == "caution" }

    var body: some View {
        VStack(spacing: 0) {
            BackBar(title: "Item")
            ScrollView {
                VStack(alignment: .leading, spacing: 12) {
                    Text(finding.description).sirsiFont(.headline)

                    DetailRow(label: "Size", value: SirsiEngine.human(finding.sizeBytes)
                              + (finding.fileCount.map { " · \($0) files" } ?? ""))
                    DetailRow(label: "Belongs to", value: owningEntity(finding))
                    DetailRow(label: "Where", value: shortenPath(finding.path), mono: true)
                    if let cat = finding.category, !cat.isEmpty {
                        DetailRow(label: "Kind", value: cat.capitalized)
                    }
                    if let adv = finding.advisory, !adv.isEmpty {
                        DetailRow(label: "What happens if removed", value: adv)
                    }
                    if let remediation = finding.remediation, !remediation.isEmpty {
                        DetailRow(label: "Resolution", value: remediation)
                    }

                    Button {
                        NSWorkspace.shared.selectFile(finding.path, inFileViewerRootedAtPath: "")
                    } label: {
                        Label("Reveal in Finder", systemImage: "folder").sirsiFont(.caption)
                    }
                    .buttonStyle(.bordered).controlSize(.small).padding(.top, 2)
                }
                .padding(16)
            }

            Divider()
            if let resultLine {
                HStack {
                    Text("\(engine.lastError == nil ? "✓" : "✕") \(resultLine)").sirsiFont(.caption)
                        .foregroundStyle(engine.lastError == nil ? .green : .red).textSelection(.enabled)
                    Spacer()
                    Button("Done") { nav.pop() }.buttonStyle(.bordered)
                }.padding(12)
            } else if isSafe {
                Button {
                    Task { resultLine = await engine.cleanSelected(paths: [finding.path]) }
                } label: {
                    if engine.busy {
                        HStack { ProgressView().controlSize(.small); Text("Moving to Trash…").sirsiFont(.caption) }
                    } else {
                        Text("Move this to Trash (\(SirsiEngine.human(finding.sizeBytes)))")
                    }
                }
                .buttonStyle(.borderedProminent).tint(gold).disabled(engine.busy || engine.scanBlocksCleanup).padding(12)
            } else if isCaution {
                VStack(alignment: .leading, spacing: 8) {
                    Text("This item needs your explicit approval because rebuilding it may take time or network bandwidth. Pantheon will move only this item to Trash.")
                        .sirsiFont(.caption).foregroundStyle(.secondary)
                    Button {
                        confirmCautionClean = true
                    } label: {
                        Text("Review and move this item to Trash…")
                    }
                    .buttonStyle(.borderedProminent).tint(gold).disabled(engine.busy || engine.scanBlocksCleanup)
                }
                .padding(12)
            } else {
                Text("This item is not eligible for cleanup. Its detail above explains why; reveal it in Finder or return to Ma'at for a recorded resolution.")
                    .sirsiFont(.caption).foregroundStyle(.secondary)
                    .frame(maxWidth: .infinity).padding(12)
            }
            if engine.scanBlocksCleanup {
                Text("Cleanup is unavailable while the scan is running or its exit is unconfirmed.")
                    .sirsiFont(.caption).foregroundStyle(.orange).padding(.horizontal, 12)
            }
        }
        .confirmationDialog("Move this caution item to Trash?", isPresented: $confirmCautionClean, titleVisibility: .visible) {
            Button("Move to Trash") {
                Task { resultLine = await engine.cleanSelected(paths: [finding.path], includeCaution: true) }
            }
            Button("Keep reviewing", role: .cancel) {}
        } message: {
            Text("The item remains recoverable in Trash. Pantheon will not clean any other caution item.")
        }
        .navigationTitle("Item")
    }
}

// ── Ghosts (Ka) — structured leftover-app screen, not a CLI transcript ───────
//
// Checkpoint risk contract — mirrors `sirsi risk --json` (bespoke shape, kept
// stable for its TUI/script consumers; the popover decodes it natively rather
// than forcing the CLI onto CommandResult).
struct RiskReport: Decodable {
    let uncommittedFiles: Int
    let untrackedFiles: Int
    let modifiedFiles: Int
    let linesAdded: Int
    let linesDeleted: Int
    let lastCommitTime: String
    let lastCommitMessage: String
    let timeSinceCommit: Double // Go time.Duration NANOSECONDS (verified live: 1.79e15 ≈ 20.8d)
    let risk: String
    let warning: String?
    let branch: String
    let repoRoot: String
    enum CodingKeys: String, CodingKey {
        case risk, warning, branch
        case uncommittedFiles = "uncommitted_files"
        case untrackedFiles = "untracked_files"
        case modifiedFiles = "modified_files"
        case linesAdded = "lines_added"
        case linesDeleted = "lines_deleted"
        case lastCommitTime = "last_commit_time"
        case lastCommitMessage = "last_commit_message"
        case timeSinceCommit = "time_since_commit"
        case repoRoot = "repo_root"
    }
}

// Osiris — Checkpoints: uncommitted-work risk for the configured project.
// Honest states: no project configured → guidance; project configured → the
// real numbers (files at risk, line churn, time since the last checkpoint).
struct RiskView: View {
    @ObservedObject var engine: SirsiEngine
    @State private var report: RiskReport?
    @State private var rawFallback: String?
    @State private var loading = true
    @State private var checkpointing = false
    @State private var actionResult: String?

    var body: some View {
        VStack(spacing: 0) {
            BackBar(title: "Osiris — Checkpoints")
            ProjectBar(engine: engine) { Task { await load() } }
            if loading {
                ProgressView().frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .top).padding(.top, 60)
            } else if let r = report {
                MaybeList {
                    Section {
                        HStack {
                            Image(systemName: riskPresentation(r.risk).symbol)
                                .sirsiFont(18, weight: .semibold)
                                .foregroundStyle(riskPresentation(r.risk).tint)
                            VStack(alignment: .leading, spacing: 1) {
                                Text("\(r.uncommittedFiles) file\(r.uncommittedFiles == 1 ? "" : "s") not checkpointed")
                                    .sirsiFont(14, weight: .semibold)
                                Text("Last commit \(SirsiEngine.humanDuration(r.timeSinceCommit / 1_000_000_000)) ago — \(r.lastCommitMessage)")
                                    .sirsiFont(.caption2).foregroundStyle(.secondary).lineLimit(2)
                            }
                        }
                    } header: { Text("RISK: \(r.risk.uppercased())") }
                    Section {
                        LabeledContent("Repository") { Text(r.repoRoot).sirsiFont(.caption2, design: .monospaced).lineLimit(1).truncationMode(.middle) }
                        LabeledContent("Branch") { Text(r.branch).sirsiFont(.caption2, design: .monospaced) }
                        LabeledContent("Modified / untracked") { Text("\(r.modifiedFiles) / \(r.untrackedFiles)").sirsiFont(.caption2, design: .monospaced) }
                        LabeledContent("Line churn") { Text("+\(r.linesAdded) −\(r.linesDeleted)").sirsiFont(.caption2, design: .monospaced) }
                    } header: { Text("DETAILS") }
                    if let w = r.warning, !w.isEmpty {
                        Section { Text(w).sirsiFont(.caption).foregroundStyle(.secondary) } header: { Text("NOTE") }
                    }
                    if let line = actionResult {
                        Section {
                            HStack(alignment: .top, spacing: 8) {
                                Image(systemName: line.contains("Checkpointed") ? "checkmark.seal.fill" : "info.circle.fill")
                                    .foregroundStyle(line.contains("Checkpointed") ? .green : .secondary)
                                Text(line).sirsiFont(.caption).fixedSize(horizontal: false, vertical: true)
                            }
                        } header: { Text("RESULT") }
                    }
                    Section {
                        if r.uncommittedFiles == 0 {
                            // Resolved state — celebrate it, never a greyed dead-end.
                            HStack(spacing: 8) {
                                Image(systemName: "checkmark.circle.fill").foregroundStyle(.green)
                                Text("All work is checkpointed — nothing at risk right now.")
                                    .sirsiFont(.caption).fixedSize(horizontal: false, vertical: true)
                            }
                        } else {
                            VStack(alignment: .leading, spacing: 6) {
                                Button {
                                    Task { await checkpoint() }
                                } label: {
                                    HStack {
                                        if checkpointing { ProgressView().controlSize(.small) }
                                        Text(checkpointing ? "Checkpointing…" : "Checkpoint now")
                                    }
                                }
                                .buttonStyle(.borderedProminent).tint(gold)
                                .disabled(checkpointing)
                                Text("Commit all changes locally — nothing is pushed, undo with git reset.")
                                    .sirsiFont(.caption2).foregroundStyle(.secondary)
                            }
                        }
                    } header: { Text("WHAT YOU CAN DO") }
                }
                .listStyle(.inset)
            } else {
                MaybeScroll {
                    VStack(alignment: .leading, spacing: 12) {
                        Label("Choose a project to resolve checkpoint status", systemImage: "folder.badge.questionmark")
                            .sirsiFont(.callout, weight: .semibold)
                            .foregroundStyle(gold)
                        Text(rawFallback?.isEmpty == false
                             ? rawFallback!
                             : "Pantheon could not read checkpoint risk yet.")
                            .sirsiFont(.caption)
                            .foregroundStyle(.secondary)
                            .fixedSize(horizontal: false, vertical: true)
                        Text("Use the project selector above to choose the Git project you want Pantheon to protect. It will recheck automatically and offer an in-app checkpoint when there is work at risk.")
                            .sirsiFont(.caption)
                            .foregroundStyle(.secondary)
                            .fixedSize(horizontal: false, vertical: true)
                    }
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .padding(16)
                }
            }
            Divider()
            HStack {
                Button { Task { await load() } } label: {
                    Label("Refresh", systemImage: "arrow.clockwise")
                }.disabled(loading || checkpointing)
                if loading || checkpointing { ProgressView().controlSize(.small).padding(.leading, 4) }
                Spacer()
            }
            .padding(.horizontal, 14).padding(.vertical, 10)
        }
        .navigationTitle("Osiris — Checkpoints")
        .task { await load() }
    }

    private func riskPresentation(_ risk: String) -> (symbol: String, tint: Color) {
        switch risk.lowercased() {
        case "none", "clean", "": return ("checkmark.circle.fill", .green)
        case "low": return ("checkmark.circle.fill", .green)
        case "medium", "moderate": return ("exclamationmark.circle.fill", gold)
        case "high", "critical": return ("exclamationmark.triangle.fill", .red)
        default: return ("questionmark.circle.fill", .secondary)
        }
    }

    // checkpoint pulls the lever (sirsi osiris checkpoint), reports the result
    // line, and re-measures — the screen RESOLVES what it found.
    private func checkpoint() async {
        checkpointing = true
        let data = await SirsiEngine.runJSON(args: ["osiris", "checkpoint", "--json"])
        let out = String(data: data, encoding: .utf8) ?? ""
        actionResult = SirsiEngine.summaryLine(out)
        engine.recordActivity(title: "Checkpoint commit", command: "osiris checkpoint", result: out)
        checkpointing = false
        await load()
    }

    private func load() async {
        loading = true
        report = nil
        rawFallback = nil
        let data = await SirsiEngine.runJSON(args: ["risk", "--json"])
        let text = String(data: data, encoding: .utf8) ?? ""
        if let i = text.firstIndex(of: "{"),
           let r = try? JSONDecoder().decode(RiskReport.self, from: Data(String(text[i...]).utf8)) {
            report = r
            loading = false
            return
        }
        // No JSON on stdout — risk prints its guidance ("needs a git
        // repository…") to STDERR, which runJSON drops. run() captures both, so
        // the screen shows the real message instead of a blank void (the bug:
        // an empty stdout became Text("") — transparent nothing, 2026-07-09).
        let combined = await SirsiEngine.run(args: ["risk"], stdin: nil)
        let cleaned = CommandView.stripBanner(combined).trimmingCharacters(in: .whitespacesAndNewlines)
        rawFallback = cleaned.isEmpty ? "Choose a Git project above so Pantheon can measure its checkpoint risk." : cleaned
        loading = false
    }
}

// Ghost report contract — mirrors cmd/sirsi/anubis.go `ghostReport`, the shape
// `sirsi ghosts --json` actually emits (pinned by ghosts_json_test.go). The
// previous view decoded CommandResult, a contract ghosts NEVER emitted — so
// every scan "failed" with a decode nil, and the owner saw "Couldn't scan"
// over a scan that had succeeded (2026-07-05 popover).
struct GhostReport: Decodable {
    let summary: String
    let ghostCount: Int
    let totalWaste: String
    let ghosts: [GhostApp]
    let reviewID: String?
    enum CodingKeys: String, CodingKey {
        case summary, ghosts
        case reviewID = "review_id"
        case ghostCount = "ghost_count"
        case totalWaste = "total_waste"
    }
}

struct GhostApp: Decodable, Identifiable {
    var id: String { bundleID.isEmpty ? appName : bundleID }
    let appName: String
    let bundleID: String
    let totalSizeBytes: Int64
    let totalFiles: Int
    let residuals: [GhostResidual]
    enum CodingKeys: String, CodingKey {
        case residuals
        case appName = "app_name"
        case bundleID = "bundle_id"
        case totalSizeBytes = "total_size_bytes"
        case totalFiles = "total_files"
    }
}

struct GhostResidual: Decodable, Identifiable {
    var id: String { path }
    let path: String
    let type: String
    let sizeBytes: Int64
    let members: [String]?
    init(path: String, type: String, sizeBytes: Int64, members: [String]? = nil) {
        self.path = path; self.type = type; self.sizeBytes = sizeBytes; self.members = members
    }
    enum CodingKeys: String, CodingKey {
        case path, type, members
        case sizeBytes = "size_bytes"
    }
}

// Renders `sirsi ghosts --json`: the summary, one section per leftover app
// (name, reclaimable size, residual count) with its leftover paths inline.
struct GhostsView: View {
    @ObservedObject var engine: SirsiEngine
    @State private var report: GhostReport?
    @State private var loading = true
    @State private var cleaning = false
    @State private var confirmClean = false
    @State private var approval: GhostReviewApproval?
    @State private var loadGeneration = UUID()
    @StateObject private var cleanup = GhostCleanupCoordinator.shared
    @State private var notice: Notice?

    var body: some View {
        VStack(spacing: 0) {
            BackBar(title: "Leftover Apps")
            if loading {
                VStack(spacing: 12) {
                    ProgressView()
                    Text("Scanning for possible app remnants…")
                        .sirsiFont(.callout).foregroundStyle(.secondary)
                    Text("This can take a minute.").sirsiFont(.caption2).foregroundStyle(.tertiary)
                }
                .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .top).padding(.top, 60)
            } else if let r = report {
                MaybeList {
                    Section { Text(r.summary).sirsiFont(.callout) } header: { Text("RESULT") }
                    if r.ghosts.isEmpty {
                        Section {
                            Text("No leftovers were reported by this scan. Some locations may be unavailable.")
                                .sirsiFont(.caption).foregroundStyle(.secondary)
                        }
                    } else {
                        ForEach(r.ghosts) { g in
                            Section {
                                ForEach(g.residuals) { res in
                                    HStack {
                                        VStack(alignment: .leading, spacing: 3) {
                                            Text(res.path).sirsiFont(.caption2, design: .monospaced)
                                                .foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
                                                .textSelection(.enabled)
                                            if let members = res.members, !members.isEmpty {
                                                Text("Contents included in this review").sirsiFont(.caption2).foregroundStyle(.secondary)
                                                ForEach(members, id: \.self) { path in
                                                    Text(path).sirsiFont(.caption2, design: .monospaced)
                                                        .foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
                                                        .textSelection(.enabled)
                                                }
                                            }
                                        }
                                        Spacer(minLength: 8)
                                        Text(SirsiEngine.human(res.sizeBytes))
                                            .sirsiFont(.caption2, design: .monospaced).foregroundStyle(.tertiary)
                                    }
                                }
                            } header: {
                                HStack {
                                    Text(g.appName)
                                    Spacer()
                                    Text("\(g.totalFiles) file\(g.totalFiles == 1 ? "" : "s") · \(SirsiEngine.human(g.totalSizeBytes))")
                                        .sirsiFont(.caption2)
                                }
                            }
                        }
                    }
                }
                .listStyle(.inset)
            } else {
                VStack(spacing: 8) {
                    Text("Couldn't safely review leftover apps. A path may be unreadable or the review limit exceeded; use a narrower --app preview in the CLI.").foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
                    Button("Try again") { Task { await load() } }.sirsiFont(.caption)
                }
                .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .top).padding(.top, 60)
            }
            if let notice {
                Divider()
                PlainNotice(notice: notice).padding(.horizontal, 14).padding(.vertical, 8)
            }
            if cleanup.blocked {
                Text(GhostCleanupCoordinator.blockedMessage).sirsiFont(.caption).foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true).padding(.horizontal, 14)
            }
            // The lever the audit asked for: a SAFE clean (Go `ghosts clean` —
            // dry-run/trash-first/protected-aware). Only shown when there's
            // something to reclaim; confirms first (trash is recoverable).
            if let r = report, !r.ghosts.isEmpty {
                Divider()
                HStack {
                    Button {
                        approval = GhostReviewApproval.prepare(r)
                        confirmClean = approval != nil
                    } label: {
                        Label("Move remnants to Trash", systemImage: "trash")
                    }.disabled(cleaning || cleanup.blocked || GhostReviewApproval.prepare(r) == nil)
                    if cleaning { ProgressView().controlSize(.small) }
                    Spacer()
                    Text("recoverable").sirsiFont(.caption2).foregroundStyle(.tertiary)
                }.padding(.horizontal, 14).padding(.vertical, 10)
                if !cleanup.blocked && GhostReviewApproval.prepare(r) == nil {
                    Text("This scan cannot be bound to a complete cleanup review. Refresh with a compatible scanner or use a narrower --app preview in the CLI.")
                        .sirsiFont(.caption).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true).padding(.horizontal, 14)
                }
            }
        }
        .navigationTitle("Leftover Apps")
        .task { await load() }
        .onChange(of: cleanup.exitGeneration) { _ in Task { await load() } }
        .confirmationDialog("Move ghost remnants to Trash?",
                            isPresented: $confirmClean, titleVisibility: .visible) {
            Button("Move to Trash", role: .destructive) {
                if let captured = approval { approval = nil; Task { await clean(captured) } }
            }
            Button("Cancel", role: .cancel) { approval = nil }
        } message: {
            Text("Check each path: apps installed outside scanned locations may be missed. A changed rescan prevents cleanup, but a concurrent change can still race a move. If a later change is detected, cleanup stops and earlier items may already have moved. Known protected locations and items needing admin rights are excluded.")
        }
    }

    private func clean(_ captured: GhostReviewApproval) async {
        cleaning = true
        guard let receipt = await cleanup.apply(captured) else {
            notice = Notice(kind: .unknown, message: GhostCleanupCoordinator.blockedMessage)
            cleaning = false
            return
        }
        let done = ghostCleanupNotice(receipt)
        notice = done
        engine.recordActivity(title: "Clean ghost remnants", command: "ghosts clean --confirm",
                              result: [done.message, done.detail].compactMap { $0 }.joined(separator: " "))
        cleaning = false
        await load()
    }

    private func load() async {
        let generation = UUID()
        loadGeneration = generation
        approval = nil
        confirmClean = false
        loading = true
        report = nil
        let read = await SirsiEngine.runJSONRead(args: ["ghosts", "--json"])
        guard generation == loadGeneration else { return }
        report = decodeGhostReport(read)
        loading = false
    }
}

// ── CommandView — reusable inline deity surface ──────────────────────────────
//
// Shells `sirsi <args>` and renders the result INLINE in the popover (scrollable,
// monospaced, refreshable) — no kick-out to Terminal, native back button. This is
// how every remaining deity (Ma'at, Thoth, …) becomes a real, no-dead-end row
// without a bespoke parser each: Go owns the logic, the surface just renders it.
struct CommandView: View {
    let title: String
    let args: [String]
    @State private var output = ""
    @State private var loading = true

    var body: some View {
        VStack(spacing: 0) {
            BackBar(title: title)
            ScrollView {
                if loading {
                    HStack { Spacer(); ProgressView(); Spacer() }.padding(.top, 60)
                } else {
                    Text(output.isEmpty ? "No output." : output)
                        .sirsiFont(11.5, design: .monospaced)
                        .textSelection(.enabled)
                        .frame(maxWidth: .infinity, alignment: .leading)
                        .padding(14)
                }
            }
            Divider()
            HStack {
                Button { Task { await load() } } label: {
                    Label("Refresh", systemImage: "arrow.clockwise")
                }.disabled(loading)
                if loading { ProgressView().controlSize(.small).padding(.leading, 4) }
                Spacer()
            }
            .padding(.horizontal, 14).padding(.vertical, 10)
        }
        .navigationTitle(title)
        .task { await load() }
    }

    private func load() async {
        loading = true
        let raw = await SirsiEngine.run(args: args, stdin: nil)
        output = Self.stripBanner(raw)
        loading = false
    }

    // stripBanner drops the PANTHEON splash + box-drawing lines the CLI prints, so
    // the popover shows just the deity's actual content.
    static func stripBanner(_ s: String) -> String {
        let drop = ["P A N T H E O N", "One Install", "Infrastructure Hygiene", "───", "═══"]
        let lines = s.split(separator: "\n", omittingEmptySubsequences: false).filter { line in
            let t = line.trimmingCharacters(in: .whitespaces)
            return !drop.contains { t.contains($0) }
        }
        return lines.joined(separator: "\n").trimmingCharacters(in: .whitespacesAndNewlines)
    }
}

// ── ProjectBar — which project a repo-scoped deity is weighing ────────────────
// Ma'at and Net measure a code project, but the app runs `sirsi` from the home
// folder, where they honestly say "unmeasured." This bar names the project being
// weighed and offers known projects plus a native Finder chooser. Discovery is
// intentionally cheap (one level under ~/Development), but selection is never
// restricted to that convenience list. "None" returns to the honest
// unmeasured default. The same setting is scriptable:
//   defaults write ai.sirsi.pantheon projectRoot -string ~/Development/<repo>
struct ProjectBar: View {
    @ObservedObject var engine: SirsiEngine
    @Environment(\.snapshotMode) private var snapshotMode
    @Environment(\.pantheonMenuBridge) private var menuBridge
    var onChange: () -> Void   // re-runs the command after the project changes
    @State private var candidates: [String] = []
    @State private var selectionError: String?
    private let suppliedChooserRegistrationID: UUID?
    @State private var localChooserRegistrationID = UUID()

    private var chooserRegistrationID: UUID {
        suppliedChooserRegistrationID ?? localChooserRegistrationID
    }

    init(engine: SirsiEngine, chooserRegistrationID: UUID? = nil, onChange: @escaping () -> Void) {
        _engine = ObservedObject(wrappedValue: engine)
        suppliedChooserRegistrationID = chooserRegistrationID
        self.onChange = onChange
    }

    var body: some View {
        HStack(spacing: 8) {
            Image(systemName: "shippingbox")
                .sirsiFont(13).foregroundStyle(gold)
            VStack(alignment: .leading, spacing: 1) {
                if let name = engine.projectName {
                    Text("Weighing \(name)").sirsiFont(.caption, weight: .semibold)
                    Text(abbreviatedRoot).sirsiFont(.caption2).foregroundStyle(.secondary)
                } else {
                    Text("No project selected").sirsiFont(.caption, weight: .semibold)
                    Text("Pick a project to see its real score.")
                        .sirsiFont(.caption2).foregroundStyle(.secondary)
                }
            }
            Spacer()
            if snapshotMode {
                Label(
                    engine.projectRoot == nil ? "Choose a project in the live app" : "Change project in the live app",
                    systemImage: "folder"
                )
                .sirsiFont(.caption)
                .foregroundStyle(gold)
                .fixedSize(horizontal: false, vertical: true)
            } else {
                Menu {
                    Button("Choose another Git project…") {
                        chooseProject()
                    }
                    Divider()
                    ForEach(candidates, id: \.self) { path in
                        Button {
                            engine.setProjectRoot(path)
                            onChange()
                        } label: {
                            let name = (path as NSString).lastPathComponent
                            if path == engine.projectRoot {
                                Label(name, systemImage: "checkmark")
                            } else {
                                Text(name)
                            }
                        }
                    }
                    if engine.projectRoot != nil {
                        Divider()
                        Button("None — stop weighing a project") {
                            engine.setProjectRoot(nil)
                            onChange()
                        }
                    }
                } label: {
                    Text(engine.projectRoot == nil ? "Choose…" : "Change…")
                        .sirsiFont(.caption)
                }
                .menuStyle(.borderlessButton)
                .fixedSize()
            }
        }
        .padding(.horizontal, 12).padding(.vertical, 7)
        .background(Color.primary.opacity(0.03))
        .task {
            engine.loadProjectRoot()
            refreshCandidates()
        }
        .onAppear {
            guard !snapshotMode, let menuBridge else { return }
            menuBridge.registerProjectChooser(id: chooserRegistrationID) {
                guard !snapshotMode else { return }
                chooseProject()
            }
        }
        .onDisappear {
            menuBridge?.unregisterProjectChooser(id: chooserRegistrationID)
        }
        .alert("Choose a Git project", isPresented: Binding(
            get: { selectionError != nil },
            set: { if !$0 { selectionError = nil } }
        )) {
            Button("Choose again") { chooseProject() }
            Button("Keep current project", role: .cancel) { selectionError = nil }
        } message: {
            Text(selectionError ?? "")
        }
        Divider()
    }

    private func chooseProject() {
        let panel = NSOpenPanel()
        panel.title = "Choose a Git project"
        panel.message = "Pantheon runs project-scoped Ma'at and Stack Lab checks only from the Git project you select."
        panel.prompt = "Choose project"
        panel.canChooseFiles = false
        panel.canChooseDirectories = true
        panel.allowsMultipleSelection = false
        panel.canCreateDirectories = false

        guard panel.runModal() == .OK, let url = panel.url else { return }
        guard engine.setProjectRoot(url.path) else {
            selectionError = "\(url.lastPathComponent) is not a Git project. Choose the folder that contains its .git directory or worktree file."
            return
        }
        refreshCandidates()
        onChange()
    }

    private func refreshCandidates() {
        candidates = SirsiEngine.discoverProjectRoots()
        // Keep an explicitly chosen repository outside ~/Development visible
        // in the same selector for a reversible, coherent workflow.
        if let root = engine.projectRoot, !candidates.contains(root) {
            candidates.insert(root, at: 0)
        }
    }

    private var abbreviatedRoot: String {
        guard let root = engine.projectRoot else { return "" }
        let home = FileManager.default.homeDirectoryForCurrentUser.path
        return root.hasPrefix(home) ? "~" + root.dropFirst(home.count) : root
    }
}

// ── ResultView — the unified deity / action screen ───────────────────────────
// Runs a sirsi command. When the command emits the structured CommandResult, it
// renders summary + evidence + one-click next-action buttons — the `--confirm`
// applies confirm first and write to the provenance ledger. Commands without
// that shape fall back to clean text. Every path is navigable; nothing dead-ends.
struct ResultView: View {
    @ObservedObject var engine: SirsiEngine
    @Environment(\.isPresented) private var isPresented
    @Environment(\.dismiss) private var dismiss
    let title: String
    let args: [String]
    let directory: URL
    let authorizeExecution: () -> Bool
    // When set, re-run diagnose after the fix ACTUALLY applies and report the real
    // post-fix status of this finding — the proof that kills "it says it's fixing
    // but the status stays the same." nil = a generic command run, no re-verify.
    var reverifyCheck: String? = nil
    var reverifyKind: String? = nil

    @State private var result: CommandResult?
    @State private var raw = ""
    @State private var loading = true
    @State private var applying = false
    @State private var pendingApply: CRAction?
    @State private var toast: String?
    @State private var toastOK = true      // did the toasted action succeed? drives icon/color
    @State private var verification = RemediationVerificationState()
    @State private var invocation = RemediationInvocation()
    @State private var didLoad = false
    @State private var execution: CommandExecution?
    @State private var executionDirectory: URL?
    @State private var actionApproval: ResultActionApproval?

    init(engine: SirsiEngine, title: String, args: [String],
         reverifyCheck: String? = nil, reverifyKind: String? = nil,
         preloaded: CommandResult? = nil, preloadedDirectory: URL? = nil,
         authorizeExecution: @escaping () -> Bool = { true }) {
        self.engine = engine
        self.title = title
        self.args = remediationArguments(args)
        self.directory = SirsiEngine.workingDirectory(for: remediationArguments(args))
        self.authorizeExecution = authorizeExecution
        self.reverifyCheck = reverifyCheck
        self.reverifyKind = reverifyKind
        // Snapshot mode (Snapshot.swift) pre-fetches the CommandResult and
        // injects it: ImageRenderer draws the view synchronously and never runs
        // .task, so a self-loading view would render as an eternal spinner.
        _result = State(initialValue: preloaded)
        _loading = State(initialValue: preloaded == nil)
        _didLoad = State(initialValue: preloaded != nil)
        // Preloaded display-only reports with unknown producing scope cannot
        // offer executable actions. Do not infer their provenance from selection.
        _executionDirectory = State(initialValue: preloadedDirectory)
    }

    private var postFix: String? {
        guard let check = reverifyCheck, let verdict = verification.verdict else { return nil }
        switch verdict {
        case .unverified:
            return "Unverified — the fresh diagnostic read failed or was incomplete. The prior finding is not resolved."
        case .clear:
            return "Fresh check: “\(check)” is clear now. This observation does not prove which action caused the change."
        case .present:
            return "Fresh check: “\(check)” remains present. Review current evidence before choosing another action."
        }
    }

    // Repo-scoped commands (maat, net) weigh a project — show WHICH one, and the
    // picker to change it. Workstation commands never show the bar.
    private var isRepoScoped: Bool {
        args.first.map { SirsiEngine.repoScopedVerbs.contains($0) } ?? false
    }

    var body: some View {
        VStack(spacing: 0) {
            if isPresented {
                HStack {
                    Text(title).sirsiFont(.headline)
                    Spacer()
                    Button("Close") { dismiss() }.keyboardShortcut(.cancelAction)
                        .disabled(applying)
                }.padding(16)
                Divider()
            } else {
                BackBar(title: title)
            }
            if isRepoScoped {
                ProjectBar(engine: engine) { Task { await load() } }
            }
            Group {
                if loading && result == nil && raw.isEmpty {
                    VStack { Spacer(); ProgressView(); Spacer() }
                        .frame(maxWidth: .infinity, maxHeight: .infinity)
                } else if let r = result {
                    structuredScroll(r)
                } else {
                    rawScroll
                }
            }
            if applying {
                Divider()
                HStack(spacing: 8) {
                    ProgressView().controlSize(.small)
                    Text("Working…").sirsiFont(.caption).foregroundStyle(.secondary)
                    Spacer()
                }.padding(.horizontal, 14).padding(.vertical, 8)
            }
            if let pf = postFix {
                Divider()
                HStack(alignment: .top, spacing: 8) {
                    Image(systemName: pf.hasPrefix("✓") ? "checkmark.seal.fill" : "info.circle.fill")
                        .foregroundStyle(pf.hasPrefix("✓") ? .green : .secondary).padding(.top, 1)
                    Text(pf).sirsiFont(.caption).foregroundStyle(.primary)
                        .fixedSize(horizontal: false, vertical: true)
                    Spacer(minLength: 0)
                }.padding(.horizontal, 14).padding(.vertical, 10)
                .background(Color.primary.opacity(0.03))
            }
            Divider()
            HStack {
                Button { Task { await reverify() } } label: { Label("Recheck evidence", systemImage: "arrow.clockwise") }
                    .disabled(loading || applying || reverifyCheck == nil)
                Spacer()
            }.padding(.horizontal, 14).padding(.vertical, 10)
        }
        .task { if result == nil && raw.isEmpty { await load() } }   // preloaded → already have it
        .sheet(isPresented: Binding(get: { pendingApply != nil }, set: { if !$0 { pendingApply = nil } })) {
            if let action = pendingApply, let frozen = actionApproval {
                ActionReviewSheet(title: "Review: " + action.displayLabel,
                    detail: (action.displayDescription ?? "Review the exact scope before running this action.") + "\n\nPantheon will run only the command below. Any macOS administrator authorization appears separately. Cancel leaves this preview unchanged.",
                    scope: SirsiEngine.stripANSI(actionReviewScope(arguments: frozen.args, directory: frozen.directory)),
                    confirmLabel: action.displayLabel,
                    cancel: { pendingApply = nil; actionApproval = nil },
                    confirm: {
                        pendingApply = nil
                        Task { await apply(action, approval: frozen) }
                    })
            }
        }
    }

    // ImageRenderer (snapshot QA) draws ScrollView viewports empty, so snapshot
    // mode renders the same content in a plain stack. See Snapshot.swift.
    @Environment(\.snapshotMode) private var snapshotMode

    @ViewBuilder private func structuredScroll(_ r: CommandResult) -> some View {
        if snapshotMode {
            structuredBody(r).frame(maxHeight: .infinity, alignment: .top)
        } else {
            ScrollView { structuredBody(r) }
        }
    }

    @ViewBuilder private func structuredBody(_ r: CommandResult) -> some View {
            VStack(alignment: .leading, spacing: 14) {
                if let t = toast {
                    HStack(spacing: 6) {
                        Image(systemName: toastOK ? "checkmark.seal.fill" : "exclamationmark.triangle.fill")
                            .foregroundStyle(toastOK ? .green : .orange)
                        Text(t).sirsiFont(.caption)
                    }
                    .padding(8).frame(maxWidth: .infinity, alignment: .leading)
                    .background(RoundedRectangle(cornerRadius: 7).fill((toastOK ? Color.green : Color.orange).opacity(0.12)))
                }
                Text(r.displaySummary).sirsiFont(14, weight: .semibold)
                    .fixedSize(horizontal: false, vertical: true)

                if !r.errors.isEmpty {
                    ResultErrorDetails(errors: r.displayErrors)
                }

                if !r.evidence.isEmpty {
                    VStack(spacing: 0) {
                        ForEach(r.evidence) { f in
                            // Full information, never a clipped tail (owner 2026-07-17:
                            // "drill-downs don't give enough information") — label and
                            // value WRAP to show everything, and both are selectable
                            // so evidence can be copied out of the popover.
                            HStack(alignment: .firstTextBaseline) {
                                Text(f.displayLabel).sirsiFont(.caption).foregroundStyle(.secondary)
                                    .fixedSize(horizontal: false, vertical: true)
                                Spacer(minLength: 12)
                                Text(f.displayValue).sirsiFont(.caption, design: .monospaced)
                                    .multilineTextAlignment(.trailing)
                                    .fixedSize(horizontal: false, vertical: true)
                                    .textSelection(.enabled)
                            }.padding(.vertical, 7)
                            if f.id != r.evidence.last?.id { Divider() }
                        }
                    }
                    .padding(.horizontal, 12)
                    .background(RoundedRectangle(cornerRadius: 8).fill(Color.primary.opacity(0.04)))
                }

                if !r.nextActions.isEmpty {
                    Text("WHAT YOU CAN DO").sirsiFont(.caption2, weight: .semibold).foregroundStyle(.secondary)
                    VStack(spacing: 8) {
                        ForEach(r.nextActions) { actionButton($0) }
                    }
                }
            }.padding(16)
    }

    struct ResultErrorDetails: View {
        let errors: [String]

        var body: some View {
            VStack(alignment: .leading, spacing: 8) {
                Text("ERROR DETAILS").sirsiFont(.caption2, weight: .semibold)
                    .foregroundStyle(.orange)
                ForEach(Array(errors.enumerated()), id: \.offset) { _, error in
                    Text(error).sirsiFont(.caption)
                        .fixedSize(horizontal: false, vertical: true)
                        .textSelection(.enabled)
                        .frame(maxWidth: .infinity, alignment: .leading)
                        .padding(10)
                        .background(RoundedRectangle(cornerRadius: 8).fill(Color.orange.opacity(0.10)))
                }
            }
        }
    }

    // Standard bordered button for the command; its consequence sits beneath it
    // as readable text (native bezels are single-line, so the detail is not inside).
    @ViewBuilder private func actionButton(_ a: CRAction) -> some View {
        VStack(alignment: .leading, spacing: 4) {
            if a.isApply {
                Button {
                    let actual = remediationArguments(sirsiArgs(a.command))
                    actionApproval = ResultActionApproval.prepare(evidence: execution,
                        producingDirectory: executionDirectory, command: a.command,
                        currentDirectory: SirsiEngine.workingDirectory(for: actual))
                    if actionApproval != nil { pendingApply = a }
                    else { explainChangedAction() }
                } label: { Label(a.displayLabel, systemImage: "bolt.fill") }
                    .buttonStyle(.borderedProminent).tint(gold).disabled(applying)
            } else {
                Button { Task { await runFollow(a) } } label: { Label(a.displayLabel, systemImage: "arrow.right.circle") }
                    .buttonStyle(.bordered).disabled(applying)
            }
            if let detail = a.displayDescription, !detail.isEmpty {
                Text(detail).sirsiFont(.caption).foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
            }
        }
    }

    @ViewBuilder private var rawScroll: some View {
        if snapshotMode {
            rawBody.frame(maxHeight: .infinity, alignment: .top)
        } else {
            ScrollView { rawBody }
        }
    }

    private var rawBody: some View {
        VStack(alignment: .leading, spacing: 12) {
            if raw.hasPrefix("Pantheon stopped waiting after 30 seconds.") {
                Label("This action needs a state check", systemImage: "clock.badge.exclamationmark")
                    .sirsiFont(.headline)
                    .foregroundStyle(.orange)
                Text("Pantheon ended its wait to keep the app responsive. It does not assume the operation failed or succeeded. Review the captured output, then use Back to inspect the originating finding before choosing another action.")
                    .sirsiFont(.subheadline)
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
            }
            Label("This result needs a guided follow-up", systemImage: "arrow.triangle.branch")
                .sirsiFont(.headline)
                .foregroundStyle(gold)
            Text("Pantheon retained the bounded output below but could not turn it into a complete structured result. It is not treated as a completed repair or release decision. Recheck diagnostic evidence without replaying the action, inspect Ma'at’s local evidence, or review the governing Stack Lab recipe before taking another action.")
                .sirsiFont(.subheadline)
                .foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
            Text(raw.isEmpty ? "No output." : raw)
                .sirsiFont(11.5, design: .monospaced)
                .textSelection(.enabled)
                .frame(maxWidth: .infinity, alignment: .leading)
                .padding(10)
                .background(RoundedRectangle(cornerRadius: 8).fill(Color.primary.opacity(0.04)))
            VStack(alignment: .leading, spacing: 8) {
                Button { Task { await reverify() } } label: {
                    Label("Recheck evidence", systemImage: "arrow.clockwise")
                }
                .buttonStyle(.borderedProminent)
                .tint(gold)
                .disabled(loading || applying || reverifyCheck == nil)
                NavLink { MaatWorkspaceView(engine: engine) } label: {
                    Label("Inspect Ma'at evidence", systemImage: "checkmark.seal")
                }
                .buttonStyle(.bordered)
                NavLink { StackLabView(engine: engine) } label: {
                    Label("Inspect Stack Lab authority", systemImage: "cube.transparent")
                }
                .buttonStyle(.bordered)
            }
        }
        .padding(14)
    }

    private func load() async {
        guard !didLoad else { return }
        didLoad = true
        _ = verification.begin()
        // The latch is set synchronously before the first suspension, including
        // decode errors, project callbacks and repeated SwiftUI .task delivery.
        guard let receipt = await invocation.executeOnce(args: args,
            authorize: { authorizeExecution() && SirsiEngine.workingDirectory(for: args) == directory },
            capture: { actual in
                await SirsiEngine.runCaptured(args: actual,
                    stdin: actual.contains("--confirm") ? "y\n" : nil, directory: directory,
                    authorize: { authorizeExecution() && SirsiEngine.workingDirectory(for: actual) == directory })
            }) else { return }
        execution = receipt
        executionDirectory = directory
        result = receipt.result
        raw = result == nil ? receipt.displayText : ""
        loading = false
        if reverifyCheck != nil, result?.nextActions.isEmpty != false { await reverify() }
    }

    private func reverify() async {
        guard let check = reverifyCheck, !applying else { return }
        let generation = verification.begin()
        let read = await engine.readHealthForVerification()
        // This exact read is the evidence, not engine.health (which another
        // asynchronous diagnosis may have replaced while this task suspended).
        verification.publish(remediationVerification(read, check: check), generation: generation)
    }

    private func actionStillAuthorized(_ approval: ResultActionApproval) -> Bool {
        executionDirectory == approval.directory && approval.authorizes(evidence: execution,
            commands: result?.nextActions.map { $0.command } ?? [],
            directory: SirsiEngine.workingDirectory(for: approval.args)) && authorizeExecution()
    }

    private func explainChangedAction() {
        toastOK = false
        toast = "The finding, result, or project changed during review. No action ran. Close this result, read the current finding, and open a fresh preview before confirming again."
    }

    private func apply(_ action: CRAction, approval: ResultActionApproval) async {
        guard !applying else { return }
        guard action.command == approval.command, actionStillAuthorized(approval) else {
            explainChangedAction()
            return
        }
        applying = true // Before await; repeated confirmation delivery cannot replay.
        _ = verification.begin()
        actionApproval = nil
        let receipt = await SirsiEngine.runCaptured(args: approval.args, stdin: "y\n",
            directory: approval.directory, authorize: { actionStillAuthorized(approval) })
        retain(receipt, action: action, directory: approval.directory)
        applying = false
        await reverify()
    }

    private func retain(_ receipt: CommandExecution, action: CRAction, directory: URL) {
        let captured = capturedRepairActivity(receipt)
        execution = receipt
        executionDirectory = directory
        result = receipt.result
        raw = result == nil ? receipt.displayText : ""
        toastOK = captured.resolution == .resolved
        toast = toastOK ? "Command returned a complete report; check fresh evidence below."
            : "Outcome needs review — the command will not be replayed automatically."
        engine.recordActivity(title: action.label, command: action.command,
            result: receipt.displayText, capturedRepair: captured)
    }

    // applyHeadline pulls the human result line ("Cleaned 8 items. Reclaimed
    // 2.9 GB.") out of the CLI output for the toast + ledger.
    static func applyHeadline(_ out: String) -> String {
        for line in out.split(separator: "\n") {
            let t = line.trimmingCharacters(in: .whitespaces).lowercased()
            if t.contains("cleaned") || t.contains("reclaimed") || t.contains("healed") {
                return line.trimmingCharacters(in: .whitespaces)
            }
        }
        return "applied"
    }

    // An explicit follow-up is a new intent, never a reload of the mutator.
    private func runFollow(_ action: CRAction) async {
        guard !applying else { return }
        let actual = remediationArguments(sirsiArgs(action.command))
        guard let approval = ResultActionApproval.prepare(evidence: execution,
            producingDirectory: executionDirectory, command: action.command,
            currentDirectory: SirsiEngine.workingDirectory(for: actual)) else { return }
        guard actionStillAuthorized(approval) else { return }
        applying = true
        _ = verification.begin()
        let receipt = await SirsiEngine.runCaptured(args: actual, directory: approval.directory,
            authorize: { actionStillAuthorized(approval) })
        retain(receipt, action: action, directory: approval.directory)
        applying = false
        await reverify()
    }
}

// ── Threads — the ambient CTR live-thread board + heartbeat ──────────────────
// Owner directive 20260709-182003: make the `sirsi thread list` CTR board an
// always-visible passive surface with a heartbeat graphic — see liveness WITHOUT
// running a query. One row per agent (the raw list is ~72 threads, mostly
// claude-home CCD sessions); each row shows a live/idle/stale roll-up, the
// freshest last-seen (the heartbeat), and a pulse bar. Surfaces-current+actionable:
// ⚠️ only for a genuinely stale agent; live data never greyed; plain English.
// ── Ask Sirsi — Apollo's negotiated local-only route ─────────────────────────
// Owner directive 2026-07-23: the on-device model's state must be visible
// inside Pantheon, and the owner must be able to query it from here. Copy is
// brand-level ("Ask Sirsi" / "Local AI") — model identifiers appear only as
// the small technical footnote. Offline is an honest message, never a greyed
// stale panel (live-data-never-greyed).
struct AskSirsiView: View {
    @ObservedObject var engine: SirsiEngine
    @Environment(\.snapshotMode) private var snapshotMode
    @State private var question = ""
    @State private var asking = false
    @State private var answer: String?
    @State private var askError: String?
    @State private var localModels: [LocalApolloAsk.Model] = []
    @State private var selectedModel = ""
    @State private var localStatus = "Checking Apollo on this Mac…"
    @State private var checkingLocalModels = false
    private var panelFill: Color {
        snapshotMode ? Color(red: 0.13, green: 0.13, blue: 0.13) : Color.primary.opacity(0.04)
    }
    private var deepPanelFill: Color {
        snapshotMode ? Color(red: 0.095, green: 0.095, blue: 0.10) : Color.primary.opacity(0.065)
    }
    private var online: Bool { !localModels.isEmpty }
    private var canAsk: Bool { online && !selectedModel.isEmpty && !asking }
    init(engine: SirsiEngine, preloadedAnswer: String? = nil) {
        self.engine = engine
        _answer = State(initialValue: preloadedAnswer)
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            BackBar(title: "Ask Sirsi")

            if snapshotMode {
                managerContent
                    .frame(maxHeight: .infinity, alignment: .top)
            } else {
                ScrollView { managerContent }
            }

            Spacer(minLength: 8)
        }
        .task { await engine.loadRouterBoard() }
        .task { if !snapshotMode { await refreshLocalModels() } }
        .navigationTitle("Ask Sirsi — Local AI")
    }

    private func ask() {
        let q = question.trimmingCharacters(in: .whitespaces)
        guard !q.isEmpty, canAsk else { return }
        let model = selectedModel
        asking = true
        answer = nil; askError = nil
        Task {
            do { answer = try await engine.askLocalAI(q, model: model) }
            catch let e as LocalApolloAsk.Failure { askError = e.message }
            catch { askError = LocalApolloAsk.Failure.failed.message }
            asking = false
        }
    }

    private func askKnowledgeReport() {
        guard canAsk else { return }
        let model = selectedModel
        asking = true
        answer = nil; askError = nil
        Task {
            do { answer = try await engine.askLocalAIKnowledgeReport(model: model) }
            catch let e as LocalApolloAsk.Failure { askError = e.message }
            catch { askError = LocalApolloAsk.Failure.failed.message }
            asking = false
        }
    }

    private func refreshLocalModels() async {
        guard !checkingLocalModels else { return }
        checkingLocalModels = true
        defer { checkingLocalModels = false }
        do {
            localModels = try await LocalApolloAsk().models()
            if !localModels.contains(where: { $0.id == selectedModel }) { selectedModel = "" }
            localStatus = localModels.isEmpty ? "No eligible local models were listed." : "Choose a listed local model. It may need to load."
        } catch let e as LocalApolloAsk.Failure {
            localModels = []; selectedModel = ""; localStatus = e.message
        } catch {
            localModels = []; selectedModel = ""; localStatus = LocalApolloAsk.Failure.unavailable.message
        }
    }

    private var managerContent: some View {
        VStack(alignment: .leading, spacing: 16) {
            VStack(alignment: .leading, spacing: 8) {
                HStack(alignment: .firstTextBaseline) {
                    VStack(alignment: .leading, spacing: 3) {
                        Text("Ask Sirsi")
                            .sirsiFont(.title2, weight: .bold)
                        Text("A private assistant for this Mac and its active work.")
                            .sirsiFont(.subheadline)
                            .foregroundStyle(.secondary)
                    }
                    Spacer()
                    Label(online ? "Models listed" : "Unavailable", systemImage: online ? "checkmark.circle.fill" : "exclamationmark.triangle.fill")
                        .sirsiFont(.caption, weight: .semibold)
                        .foregroundStyle(online ? .green : .orange)
                }
                Text(localStatus)
                    .sirsiFont(.caption)
                    .foregroundStyle(.secondary)
            }
            .padding(14)
            .background(RoundedRectangle(cornerRadius: 10).fill(deepPanelFill))

            VStack(alignment: .leading, spacing: 10) {
                HStack {
                    Text("What would you like to know?")
                        .sirsiFont(.headline)
                    Spacer()
                    if asking {
                        ProgressView().controlSize(.small)
                        Text("Loading model or answering…").sirsiFont(.caption).foregroundStyle(.secondary)
                    }
                }

                if snapshotMode {
                    Label("Ask about current work, the Ra fabric, or this Mac.", systemImage: "text.cursor")
                        .sirsiFont(.body)
                        .foregroundStyle(.secondary)
                        .frame(maxWidth: .infinity, alignment: .leading)
                        .padding(12)
                        .background(RoundedRectangle(cornerRadius: 8).fill(panelFill))
                } else {
                    Picker("Local model", selection: $selectedModel) {
                        Text("Select a model").tag("")
                        ForEach(localModels) { model in Text(model.model).tag(model.id) }
                    }
                    .disabled(asking || !online)
                    Button("Check again") { Task { await refreshLocalModels() } }
                        .disabled(asking || checkingLocalModels)
                    HStack(spacing: 10) {
                        TextField("Ask about current work, the Ra fabric, or this Mac.", text: $question)
                            .textFieldStyle(.plain)
                            .sirsiFont(.body)
                            .onSubmit { ask() }
                        Button { ask() } label: {
                            Label("Send", systemImage: "arrow.up")
                                .labelStyle(.iconOnly)
                        }
                        .buttonStyle(.borderedProminent)
                        .disabled(question.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty || !canAsk)
                    }
                    .padding(10)
                    .background(RoundedRectangle(cornerRadius: 8).fill(panelFill))
                }

                HStack(spacing: 8) {
                    suggestion("What needs attention?")
                    suggestion("What changed?")
                    suggestion("Summarize active work")
                }
            }
            .padding(14)
            .background(RoundedRectangle(cornerRadius: 10).fill(Color.primary.opacity(0.045)))

            if let answer {
                VStack(alignment: .leading, spacing: 8) {
                    Label("Sirsi's answer", systemImage: "sparkles")
                        .sirsiFont(.headline)
                    Text(answer)
                        .sirsiFont(.body)
                        .lineLimit(snapshotMode ? 8 : nil)
                        .fixedSize(horizontal: false, vertical: true)
                        .frame(maxWidth: .infinity, alignment: .leading)
                        .textSelection(.enabled)
                    Text(snapshotMode ? "Synthetic preview" : "Generated locally on this Mac")
                        .sirsiFont(.caption)
                        .foregroundStyle(.secondary)
                }
                .padding(14)
                .background(RoundedRectangle(cornerRadius: 10).fill(panelFill))
            }
            if let askError {
                Text(askError).sirsiFont(.caption).foregroundStyle(.orange)
            }

            if snapshotMode {
                Label("Create a local briefing", systemImage: "doc.text")
                    .sirsiFont(.subheadline, weight: .semibold)
                    .foregroundStyle(.secondary)
                    .padding(.vertical, 7)
            } else {
                Button { askKnowledgeReport() } label: {
                    Label("Create a local briefing", systemImage: "doc.text")
                        .sirsiFont(.subheadline, weight: .semibold)
                }
                .buttonStyle(.bordered)
                .disabled(!canAsk)
                .accessibilityHint("Creates a concise local summary of Sirsi's current context")
            }
        }
        .padding(16)
    }

    @ViewBuilder private func suggestion(_ text: String) -> some View {
        if snapshotMode {
            Text(text)
                .sirsiFont(.caption, weight: .medium)
                .foregroundStyle(.secondary)
                .padding(.horizontal, 8)
                .padding(.vertical, 6)
                .background(Capsule().fill(panelFill))
        } else {
            Button(text) { question = text }
                .buttonStyle(.bordered)
                .controlSize(.small)
                .disabled(asking || !online)
        }
    }
}

struct ThreadsView: View {
    @ObservedObject var engine: SirsiEngine
    @Environment(\.snapshotMode) private var snapshotMode
    @State private var question = ""
    @State private var answer: String?
    @State private var answerGeneration: UInt64?
    @State private var answerHadSnapshot = false
    @State private var asking = false
    @State private var askError: SirsiEngine.ThreadAskResponse.Outcome?
    @State private var askModels: [LocalApolloAsk.Model] = []
    @State private var askModel = ""
    @State private var askStatus = "Checking local Apollo…"
    @State private var checkingAskModels = false

    static func answerText(_ text: String, answerGeneration: UInt64?, currentGeneration: UInt64,
                           answerHadSnapshot: Bool) -> String {
        guard !answerHadSnapshot, let answerGeneration, answerGeneration != currentGeneration else { return text }
        return "Thread status was checked again. Ask again for the latest result."
    }

    static func askNoticeText(_ outcome: SirsiEngine.ThreadAskResponse.Outcome,
                              requestGeneration: UInt64?, currentGeneration: UInt64) -> String? {
        switch outcome {
        case .unavailable(let text):
            return answerText(text, answerGeneration: requestGeneration,
                              currentGeneration: currentGeneration, answerHadSnapshot: false)
        case .failure(let text): return text
        case .answer: return nil
        }
    }

    static func answerContextLabel(answerGeneration: UInt64?, currentGeneration: UInt64,
                                   answerHadSnapshot: Bool, hasSnapshot: Bool) -> String? {
        guard answerHadSnapshot, let answerGeneration, answerGeneration != currentGeneration else { return nil }
        return hasSnapshot ? "Thread status was checked again. Ask again for the latest result."
            : "Thread status was checked again and is unavailable."
    }

    private func ago(_ s: Double) -> String {
        if s < 60 { return "\(Int(s))s ago" }
        if s < 3600 { return "\(Int(s / 60))m ago" }
        return "\(Int(s / 3600))h ago"
    }

    var body: some View {
        VStack(spacing: 0) {
            BackBar(title: "Threads — Heartbeat")
            HStack(spacing: 6) {
                if engine.threadsHasSnapshot {
                    Text("\(engine.threadsTotal)").sirsiFont(22, weight: .bold).foregroundStyle(.green)
                    VStack(alignment: .leading, spacing: 0) {
                        Text("live thread\(engine.threadsTotal == 1 ? "" : "s")").sirsiFont(.caption).foregroundStyle(.primary)
                        Text("\(engine.threadRoster.count) agent\(engine.threadRoster.count == 1 ? "" : "s") on the fabric").sirsiFont(.caption2).foregroundStyle(.secondary)
                    }
                } else {
                    Text(engine.threadsReadError ? "Thread status unavailable" : "Checking thread status…")
                        .sirsiFont(.callout).foregroundStyle(.secondary)
                }
                Spacer()
            }.padding(.horizontal, 16).padding(.vertical, 10)
            Divider()
            if engine.threadRoster.isEmpty {
                VStack(spacing: 8) {
                    if engine.threadsLoading { ProgressView() }
                    Text(engine.threadsLoading ? "Reading the fabric…" :
                         engine.threadsReadError ? (engine.threadsReadMessage ?? "Could not read threads. Try Refresh.") :
                         engine.threadsHasSnapshot ? "No live threads right now." : "Thread status has not been read yet.")
                        .sirsiFont(.callout).foregroundStyle(.secondary)
                }.frame(maxWidth: .infinity, maxHeight: .infinity).padding(28)
            } else {
                ScrollView {
                    VStack(spacing: 0) {
                        ForEach(engine.threadRoster) { a in
                            HStack(spacing: 10) {
                                Text(a.glyph).sirsiFont(15)
                                VStack(alignment: .leading, spacing: 2) {
                                    Text(a.agent).sirsiFont(12, weight: .semibold)
                                    Text(rollup(a)).sirsiFont(.caption2).foregroundStyle(.secondary)
                                }
                                Spacer()
                                VStack(alignment: .trailing, spacing: 3) {
                                    Text(ago(a.freshestIdle)).sirsiFont(.caption2, design: .monospaced).foregroundStyle(.secondary)
                                    PulseBar(pulse: a.pulse, stale: a.isStale)
                                }
                            }
                            .padding(.horizontal, 14).padding(.vertical, 9)
                            if a.id != engine.threadRoster.last?.id { Divider().padding(.leading, 40) }
                        }
                    }
                }
            }
            // Ask Sirsi uses the same explicit authenticated local route as
            // the main panel; errors are separate from generated answers.
            Divider()
            VStack(alignment: .leading, spacing: 6) {
                Picker("Local model", selection: $askModel) {
                    Text("Choose a model").tag("")
                    ForEach(askModels) { model in Text(model.id).tag(model.id) }
                }.disabled(asking || askModels.isEmpty)
                HStack {
                    Text(askStatus).sirsiFont(.caption2).foregroundStyle(.secondary)
                    Button("Check models") { Task { await refreshAskModels() } }
                        .disabled(asking || checkingAskModels)
                }
                HStack(spacing: 6) {
                    Image(systemName: "sparkles").sirsiFont(.caption).foregroundStyle(gold)
                    TextField("Ask about the fabric — e.g. \"what's stale?\"", text: $question)
                        .textFieldStyle(.plain).sirsiFont(12)
                        .onSubmit { ask() }
                    if asking {
                        ProgressView().controlSize(.small)
                    } else {
                        Button { ask() } label: { Image(systemName: "arrow.up.circle.fill") }
                            .buttonStyle(.borderless).foregroundStyle(gold)
                            .accessibilityLabel("Ask")
                            .disabled(question.trimmingCharacters(in: .whitespaces).isEmpty || askModel.isEmpty)
                    }
                }
                if let answer {
                    Text(Self.answerText(answer, answerGeneration: answerGeneration,
                                         currentGeneration: engine.threadsReadGeneration,
                                         answerHadSnapshot: answerHadSnapshot))
                        .sirsiFont(.caption).foregroundStyle(.primary)
                        .fixedSize(horizontal: false, vertical: true)
                        .frame(maxWidth: .infinity, alignment: .leading)
                    if let label = Self.answerContextLabel(answerGeneration: answerGeneration,
                                                           currentGeneration: engine.threadsReadGeneration,
                                                           answerHadSnapshot: answerHadSnapshot,
                                                           hasSnapshot: engine.threadsHasSnapshot) {
                        Text(label).sirsiFont(.caption2).foregroundStyle(.secondary)
                    }
                }
                if let askError, let notice = Self.askNoticeText(askError, requestGeneration: answerGeneration,
                                                                  currentGeneration: engine.threadsReadGeneration) {
                    Text(notice)
                        .sirsiFont(.caption).foregroundStyle(.orange)
                }
            }.padding(.horizontal, 14).padding(.vertical, 8)

            Divider()
            HStack {
                Button { Task { await engine.loadThreads() } } label: { Label("Refresh", systemImage: "arrow.clockwise") }
                    .disabled(engine.threadsLoading)
                Spacer()
                Text("updates every 60s").sirsiFont(.caption2).foregroundStyle(.tertiary)
            }.padding(.horizontal, 14).padding(.vertical, 10)
        }
        .task { await engine.loadThreads() }
        .task { if !snapshotMode { await refreshAskModels() } }
    }

    private func ask() {
        let q = question.trimmingCharacters(in: .whitespaces)
        guard !q.isEmpty, !asking, !askModel.isEmpty else { return }
        let model = askModel
        asking = true
        answer = nil; askError = nil; answerGeneration = nil; answerHadSnapshot = false
        Task {
            let result = await engine.askAboutThreads(q, model: model)
            answerGeneration = result.requestGeneration
            answerHadSnapshot = result.observationGeneration != nil
            switch result.outcome {
            case .answer(let text): answer = text
            case .unavailable, .failure: askError = result.outcome
            }
            asking = false
        }
    }

    private func refreshAskModels() async {
        guard !checkingAskModels else { return }
        checkingAskModels = true
        defer { checkingAskModels = false }
        do {
            askModels = try await LocalApolloAsk().models()
            if !askModels.contains(where: { $0.id == askModel }) { askModel = "" }
            askStatus = askModels.isEmpty ? "No eligible local models were listed." : "Choose a local model; it may need to load."
        } catch let e as LocalApolloAsk.Failure {
            askModels = []; askModel = ""; askStatus = e.message
        } catch {
            askModels = []; askModel = ""; askStatus = LocalApolloAsk.Failure.unavailable.message
        }
    }

    private func rollup(_ a: AgentHeartbeat) -> String {
        var parts: [String] = []
        if a.live > 0 { parts.append("\(a.live) live") }
        if a.idle > 0 { parts.append("\(a.idle) idle") }
        if a.staleN > 0 { parts.append("\(a.staleN) stale") }
        let counts = parts.joined(separator: " · ")
        let surf = a.surfaces.isEmpty ? "" : " — \(a.surfaces.joined(separator: "/"))"
        return counts + surf
    }
}

// PulseBar is the heartbeat graphic: a short bar that's full + green when the
// agent was just seen and shrinks/dims as it goes quiet; amber when stale.
struct PulseBar: View {
    let pulse: Double   // 1 = just seen → 0 = quiet (~10 min)
    let stale: Bool
    var body: some View {
        GeometryReader { geo in
            ZStack(alignment: .leading) {
                Capsule().fill(Color.primary.opacity(0.08))
                Capsule()
                    .fill(stale ? Color.orange : Color.green)
                    .frame(width: max(4, geo.size.width * CGFloat(stale ? 0.35 : pulse)))
                    .opacity(stale ? 0.7 : (0.4 + 0.6 * pulse))
            }
        }
        .frame(width: 48, height: 5)
    }
}

// ── ActivityView — the provenance ledger ─────────────────────────────────────
struct ActivityView: View {
    @ObservedObject var engine: SirsiEngine
    var body: some View {
        VStack(spacing: 0) {
            BackBar(title: "Activity")
            if let warning = engine.activityWarning {
                VStack(alignment: .leading, spacing: 8) {
                    Text(warning).sirsiFont(.caption).foregroundStyle(gold)
                    if engine.hasPendingActivity { Button("Retry saving") { engine.retryActivity() }.buttonStyle(.bordered) }
                }.frame(maxWidth: .infinity, alignment: .leading).padding(12)
            }
            if engine.activity.isEmpty {
                VStack(spacing: 8) {
                    Image(systemName: "clock.arrow.circlepath").sirsiFont(.title).foregroundStyle(.tertiary)
                    Text(engine.activityWarning == nil ? "No actions yet" : "Activity unavailable")
                        .sirsiFont(.callout).foregroundStyle(.secondary)
                    Text("Recorded actions appear here with their retained details. Recovery depends on the action.")
                        .sirsiFont(.caption2).foregroundStyle(.tertiary).multilineTextAlignment(.center)
                }.frame(maxWidth: .infinity, maxHeight: .infinity).padding(28)
            } else {
                List(engine.activity) { e in
                    NavLink { ActivityDetailView(entry: e, engine: engine) } label: {
                        ActivityRow(entry: e)
                    }.buttonStyle(.plain)
                }.listStyle(.inset)
            }
        }.task { engine.loadActivity() }
    }
}

private struct ActivityRow: View {
    let entry: ActivityEntry

    var body: some View {
        HStack(alignment: .top, spacing: 10) {
            Image(systemName: entry.resolution.symbol)
                .sirsiFont(14, weight: .semibold)
                .foregroundStyle(entry.resolution == .resolved ? .green : gold)
                .frame(width: 18, alignment: .center)
            VStack(alignment: .leading, spacing: 3) {
                HStack(alignment: .firstTextBaseline, spacing: 8) {
                    Text(entry.title).sirsiFont(12, weight: .semibold)
                    Spacer(minLength: 8)
                    Text(entry.when).sirsiFont(.caption2).foregroundStyle(.tertiary)
                }
                Text(entry.resolution.title)
                    .sirsiFont(.caption, weight: .medium)
                    .foregroundStyle(entry.resolution == .resolved ? .secondary : gold)
                Text(entry.resolution.summary)
                    .sirsiFont(.caption2)
                    .foregroundStyle(.secondary)
                    .lineLimit(2)
            }
        }
        .padding(.vertical, 5)
        .contentShape(Rectangle())
        .accessibilityLabel("\(entry.title), \(entry.resolution.title). Open activity details")
    }
}

private struct ActivityDetailView: View {
    let entry: ActivityEntry
    @ObservedObject var engine: SirsiEngine
    @State private var confirmMaatReview = false
    @State private var maatReviewInFlight = false
    @State private var maatReviewResult: CommandResult?
    @State private var maatReviewError: String?

    var body: some View {
        VStack(spacing: 0) {
            BackBar(title: "Activity detail")
            ScrollView {
                VStack(alignment: .leading, spacing: 16) {
                    HStack(alignment: .top, spacing: 10) {
                        Image(systemName: entry.resolution.symbol)
                            .sirsiFont(.title2, weight: .semibold)
                            .foregroundStyle(entry.resolution == .resolved ? .green : gold)
                        VStack(alignment: .leading, spacing: 4) {
                            Text(entry.title).sirsiFont(18, weight: .bold)
                            Text(entry.when).sirsiFont(.caption).foregroundStyle(.secondary)
                        }
                    }

                    Text(entry.resolution.title.uppercased())
                        .sirsiFont(.caption, weight: .semibold)
                        .foregroundStyle(entry.resolution == .resolved ? .secondary : gold)
                    Text(entry.resolution.summary)
                        .sirsiFont(.callout)
                        .foregroundStyle(.primary)

                    VStack(alignment: .leading, spacing: 6) {
                        Text("Recorded outcome").sirsiFont(.caption, weight: .semibold).foregroundStyle(.secondary)
                        Text(entry.result.isEmpty ? "No readable result was retained." : entry.result)
                            .sirsiFont(.caption)
                            .foregroundStyle(.secondary)
                            .textSelection(.enabled)
                    }

                    if entry.resolution != .resolved {
                        VStack(alignment: .leading, spacing: 10) {
                    Text("MA’AT RESOLUTION")
                                .sirsiFont(.caption, weight: .semibold)
                                .foregroundStyle(.secondary)
                            Text("Ma'at will retain this exact command and outcome, classify what is still open, and create the next bounded action in Casebook. It will not replay the command or change your Mac during review.")
                                .sirsiFont(.caption)
                                .foregroundStyle(.secondary)
                                .fixedSize(horizontal: false, vertical: true)
                            Button { confirmMaatReview = true } label: {
                                Label("Review this outcome in Ma'at", systemImage: "sparkles")
                            }
                            .buttonStyle(.borderedProminent).tint(gold)
                            .disabled(maatReviewInFlight)
                            .accessibilityLabel("Review this activity outcome in Ma'at")
                            .accessibilityHint("Records the retained command and outcome for Ma'at to classify. It does not replay the command or change the Mac.")

                            if maatReviewInFlight {
                                HStack(spacing: 8) {
                                    ProgressView().controlSize(.small)
                                    Text("Ma'at is recording the evidence-bound review…")
                                        .sirsiFont(.caption)
                                        .foregroundStyle(.secondary)
                                }
                            }

                            if let result = maatReviewResult {
                                Label(result.summary, systemImage: result.ok ? "checkmark.seal.fill" : "exclamationmark.triangle.fill")
                                    .sirsiFont(.caption)
                                    .foregroundStyle(result.ok ? .green : .orange)
                                    .fixedSize(horizontal: false, vertical: true)
                                if result.ok {
                                    NavLink {
                                        MaatCasebookView(engine: engine,
                                            caseSelection: MaatCaseSelection.recorded(from: result),
                                            selectionFallbackMessage: MaatCaseSelection.fallbackMessage(for: result))
                                    } label: {
                                        Label("Open Ma'at Casebook", systemImage: "book.closed")
                                    }
                                    .buttonStyle(.bordered)
                                    .accessibilityHint("Open the newly recorded Ma'at case and its next bounded action.")
                                }
                            }

                            if let error = maatReviewError {
                                Label(error, systemImage: "exclamationmark.triangle.fill")
                                    .sirsiFont(.caption)
                                    .foregroundStyle(.orange)
                                    .fixedSize(horizontal: false, vertical: true)
                            }
                        }
                        .padding(12)
                        .frame(maxWidth: .infinity, alignment: .leading)
                        .background(RoundedRectangle(cornerRadius: 12).fill(Color.primary.opacity(0.05)))
                    }

                    VStack(alignment: .leading, spacing: 6) {
                        Text("Technical evidence").sirsiFont(.caption, weight: .semibold).foregroundStyle(.secondary)
                        Text("sirsi \(entry.command)")
                            .sirsiFont(.caption2, design: .monospaced)
                            .foregroundStyle(.secondary)
                            .textSelection(.enabled)
                    }
                }
                .frame(maxWidth: .infinity, alignment: .leading)
                .padding(20)
            }
        }
        .confirmationDialog("Review this activity outcome in Ma'at?", isPresented: $confirmMaatReview, titleVisibility: .visible) {
            Button("Record Ma'at review") { Task { await recordMaatReview() } }
            Button("Cancel", role: .cancel) {}
        } message: {
            Text("Ma'at will retain the exact command and outcome as evidence, classify the remaining work, and expose the next safe action in Casebook. It will not replay the command or change your Mac.")
        }
    }

    @MainActor private func recordMaatReview() async {
        guard !maatReviewInFlight else { return }
        maatReviewInFlight = true
        maatReviewError = nil
        maatReviewResult = await SirsiEngine.runResult(args: activityMaatReviewArgs(for: entry))
        if maatReviewResult == nil {
            maatReviewError = "Ma'at could not record the review. This activity remains open; retry here to preserve the same retained evidence."
        }
        maatReviewInFlight = false
    }
}

// ── Insight — the cross-deity "what to do next" (sirsi insight) ───────────────
//
// Renders `sirsi insight --json` inline: prioritized next actions (with the exact
// command), the per-deity platform signals, and — on demand — the optional local
// Gemma narration. Deterministic by default (instant); "Ask Gemma" adds the
// natural-language synthesis only if the local backend is installed (AI-optional).

struct InsightSignal: Decodable, Identifiable {
    let id = UUID()
    let deity: String
    let status: String
    let severity: Int
    enum CodingKeys: String, CodingKey { case deity, status, severity }
}

struct InsightAction: Decodable, Identifiable {
    let id = UUID()
    let title: String
    let why: String
    let command: String
    enum CodingKeys: String, CodingKey { case title, why, command }
}

struct InsightReport: Decodable {
    let signals: [InsightSignal]
    let actions: [InsightAction]
    let source: String
    let narrative: String?

    // Lenient decode: `sirsi insight --json` emits `"actions": null` (a nil Go
    // slice) whenever the platform is healthy — the common case. Swift's
    // synthesized Decodable treats null for a non-optional [T] as a hard error,
    // which surfaced as "Couldn't load insight." on a perfectly healthy Mac.
    // Treat null/missing arrays as empty, and default source, so a healthy
    // report always renders.
    enum CodingKeys: String, CodingKey { case signals, actions, source, narrative }
    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        signals = try c.decodeIfPresent([InsightSignal].self, forKey: .signals) ?? []
        actions = try c.decodeIfPresent([InsightAction].self, forKey: .actions) ?? []
        source = try c.decodeIfPresent(String.self, forKey: .source) ?? "rules"
        narrative = try c.decodeIfPresent(String.self, forKey: .narrative)
    }
}

struct InsightView: View {
    @ObservedObject var engine: SirsiEngine
    @State private var report: InsightReport?
    @State private var loading = true
    @State private var askingGemma = false

    // Snapshot QA injection (same seam as ResultView): ImageRenderer never runs
    // .task, so without a preloaded report this screen renders an eternal
    // spinner and the harness can't judge it.
    init(engine: SirsiEngine, preloaded: InsightReport? = nil) {
        self.engine = engine
        _report = State(initialValue: preloaded)
        _loading = State(initialValue: preloaded == nil)
    }

    var body: some View {
        VStack(spacing: 0) {
            BackBar(title: "Insight")
            if loading && report == nil {
                HStack { Spacer(); ProgressView(); Spacer() }.padding(.top, 60)
            } else if let r = report {
                MaybeList {
                    if let n = r.narrative, !n.isEmpty {
                        Section { Text(n).sirsiFont(.callout) } header: { Text("𓂀 LOCAL GEMMA") }
                    }
                    Section {
                        if r.actions.isEmpty {
                            Text("Everything healthy — nothing to do right now.")
                                .sirsiFont(.caption).foregroundStyle(.secondary)
                        }
                        ForEach(r.actions) { a in
                            // Each suggestion RUNS its command in-panel — tap pushes
                            // a CommandView that executes `sirsi <cmd>` and shows
                            // output (TUI-is-the-session: never a dead command label).
                            NavLink {
                                ResultView(engine: engine, title: a.title, args: Self.commandArgs(a.command))
                            } label: {
                                HStack(alignment: .top, spacing: 8) {
                                    VStack(alignment: .leading, spacing: 2) {
                                        Text(a.title).sirsiFont(12, weight: .semibold)
                                        Text(a.why).sirsiFont(.caption2).foregroundStyle(.secondary)
                                            .fixedSize(horizontal: false, vertical: true)
                                        Text(a.command).sirsiFont(.caption, design: .monospaced).foregroundStyle(gold)
                                    }
                                    Spacer()
                                    Image(systemName: "play.circle.fill")
                                        .foregroundStyle(gold).sirsiFont(14)
                                }
                                .contentShape(Rectangle())
                            }
                            .buttonStyle(.plain)
                            .padding(.vertical, 1)
                        }
                    } header: { Text("DO NEXT") }

                    Section {
                        ForEach(r.signals) { s in
                            // Platform rows drill into that deity's NATIVE view.
                            // Never a raw CLI run for the big three: `scan` from
                            // the app used to spin forever (full-disk walk) and
                            // `thoth status` was a jargon dump with wrong advice.
                            NavLink {
                                Self.deityDestination(engine: engine, deity: s.deity)
                            } label: {
                                HStack(spacing: 8) {
                                    Circle().fill(insightSeverityColor(min(s.severity, 2))).frame(width: 7, height: 7)
                                    Text(s.deity).sirsiFont(.caption)
                                    Spacer()
                                    Text(s.status).sirsiFont(.caption2).foregroundStyle(.secondary)
                                    Image(systemName: "chevron.right").sirsiFont(.caption2).foregroundStyle(.tertiary)
                                }
                                .contentShape(Rectangle())
                            }
                            .buttonStyle(.plain)
                        }
                    } header: { Text("PLATFORM") } footer: { Text("source: \(r.source)") }
                }
                .listStyle(.inset)
            } else {
                Text("Couldn't load insight.").foregroundStyle(.secondary).padding(40)
            }

            Divider()
            HStack {
                Button { Task { await load(ai: false) } } label: {
                    Label("Refresh", systemImage: "arrow.clockwise")
                }.disabled(loading)
                Button { Task { await load(ai: true) } } label: {
                    Label("Ask Sirsi", systemImage: "sparkles")
                }.disabled(loading)
                if askingGemma { ProgressView().controlSize(.small) }
                Spacer()
            }
            .padding(.horizontal, 14).padding(.vertical, 10)
        }
        .navigationTitle("Insight")
        .task { if report == nil { await load(ai: false) } }
    }

    private func load(ai: Bool) async {
        loading = true; askingGemma = ai
        var args = ["insight", "--json"]
        if !ai { args.append("--no-ai") }   // deterministic default = instant
        let raw = await SirsiEngine.run(args: args, stdin: nil)
        if let r = Self.decode(raw) { report = r }
        loading = false; askingGemma = false
    }

    static func decode(_ s: String) -> InsightReport? {
        guard let start = s.firstIndex(of: "{") else { return nil }
        return try? JSONDecoder().decode(InsightReport.self, from: Data(String(s[start...]).utf8))
    }

    // commandArgs turns the action's exact command string ("sirsi self-update",
    // "sirsi clean") into argv for SirsiEngine.run, dropping the leading binary.
    // These are read/preview-safe (sirsi clean previews unless --confirm).
    static func commandArgs(_ command: String) -> [String] {
        var toks = command.split(whereSeparator: { $0 == " " }).map(String.init)
        if toks.first == "sirsi" { toks.removeFirst() }
        return toks.isEmpty ? ["status"] : toks
    }

    // deityDestination routes a PLATFORM signal to its NATIVE in-app view where
    // one exists — instant, actionable, no subprocess. Only deities without a
    // native view fall back to a fast read-only CLI render.
    @ViewBuilder
    static func deityDestination(engine: SirsiEngine, deity: String) -> some View {
        let d = deity.lowercased()
        if d.contains("anubis") {
            AnubisView(engine: engine)
        } else if d.contains("horus") {
            HorusView(engine: engine)
        } else if d.contains("thoth") {
            ThothMemoryInfoView(engine: engine)
        } else {
            ResultView(engine: engine, title: deity, args: Self.deityArgs(deity))
        }
    }

    // deityArgs maps the REMAINING deities to a fast, read-only command.
    static func deityArgs(_ deity: String) -> [String] {
        let d = deity.lowercased()
        if d.contains("ma") && d.contains("at") { return ["maat", "audit"] }
        if d.contains("ra") { return ["ra", "status"] }
        return ["status"]
    }
}

// ── Thoth (menubar) — plain-English explainer, not a CLI dump ─────────────────
//
// Thoth's memory lives inside each project folder; the menu bar app doesn't run
// inside a project, so a raw `thoth status` here said ".thoth/ not found — run
// sirsi thoth init", which is wrong advice for this surface (it would create
// /.thoth). Say what's true in plain English instead.
// ThothMemoryInfoView is project-aware (owner, 2026-07-10): like Ma'at/Net it
// weighs the ProjectBar-selected repo, showing that project's .thoth/memory.yaml
// — the compact "resume where the last session left off" state — with a Sync
// lever, instead of a generic "not in a project" dead-end.
struct ThothMemoryInfoView: View {
    @ObservedObject var engine: SirsiEngine
    @State private var memory: String?
    @State private var lineCount = 0
    @State private var modified: String?
    @State private var busy = false
    @State private var toast: String?

    private var memoryPath: String? { engine.projectRoot.map { $0 + "/.thoth/memory.yaml" } }

    var body: some View {
        VStack(spacing: 0) {
            BackBar(title: "Thoth — Memory")
            ProjectBar(engine: engine) { load() }
            Group {
                if engine.projectRoot == nil {
                    noProject
                } else if let mem = memory {
                    hasMemory(mem)
                } else {
                    noMemoryYet
                }
            }
            if let toast {
                Divider()
                HStack(spacing: 6) {
                    Image(systemName: "checkmark.seal.fill").foregroundStyle(.green)
                    Text(toast).sirsiFont(.caption); Spacer()
                }.padding(.horizontal, 14).padding(.vertical, 8)
            }
        }
        .task { load() }
        .navigationTitle("Thoth — Memory")
    }

    private var noProject: some View {
        VStack(alignment: .leading, spacing: 12) {
            Text("Project memory lives with each project.").sirsiFont(15, weight: .semibold)
            Text("Thoth keeps a small memory file inside every project so a new session picks up where the last one left off — no re-reading the whole codebase.")
                .sirsiFont(.callout).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
            Text("Pick a project above to see its memory.").sirsiFont(.callout).foregroundStyle(.secondary)
            Spacer()
        }.padding(16).frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
    }

    @ViewBuilder private func hasMemory(_ mem: String) -> some View {
        VStack(alignment: .leading, spacing: 0) {
            HStack(spacing: 6) {
                Text("📖").sirsiFont(14)
                VStack(alignment: .leading, spacing: 1) {
                    Text("\(engine.projectName ?? "project") memory").sirsiFont(14, weight: .semibold)
                    Text("\(lineCount) lines\(modified.map { " · synced \($0)" } ?? "")").sirsiFont(.caption2).foregroundStyle(.secondary)
                }
                Spacer()
            }.padding(.horizontal, 14).padding(.vertical, 10)
            Divider()
            ScrollView {
                Text(mem).sirsiFont(.caption, design: .monospaced).foregroundStyle(.primary)
                    .textSelection(.enabled)
                    .frame(maxWidth: .infinity, alignment: .leading).padding(12)
            }
            Divider()
            HStack {
                Button { runThoth(["thoth", "sync"], "Memory synced") } label: { Label("Sync memory", systemImage: "arrow.triangle.2.circlepath") }.disabled(busy)
                Button { reveal() } label: { Label("Reveal file", systemImage: "folder") }
                if busy { ProgressView().controlSize(.small) }
                Spacer()
            }.padding(.horizontal, 14).padding(.vertical, 10)
        }
    }

    private var noMemoryYet: some View {
        VStack(alignment: .leading, spacing: 12) {
            Text("No Thoth memory in \(engine.projectName ?? "this project") yet.").sirsiFont(15, weight: .semibold)
            Text("Initialize it so future sessions resume from a compact project state instead of re-reading everything.")
                .sirsiFont(.callout).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
            Button { runThoth(["thoth", "init"], "Memory initialized") } label: { Label("Initialize memory", systemImage: "sparkles") }.disabled(busy)
            if busy { ProgressView().controlSize(.small) }
            Spacer()
        }.padding(16).frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
    }

    private func load() {
        guard let path = memoryPath, let data = FileManager.default.contents(atPath: path),
              let s = String(data: data, encoding: .utf8) else { memory = nil; return }
        memory = s
        lineCount = s.split(separator: "\n", omittingEmptySubsequences: false).count
        if let attrs = try? FileManager.default.attributesOfItem(atPath: path),
           let d = attrs[.modificationDate] as? Date {
            let f = DateFormatter(); f.dateFormat = "MMM d, HH:mm"; modified = f.string(from: d)
        }
    }

    private func runThoth(_ args: [String], _ okMsg: String) {
        busy = true
        Task {
            let out = await SirsiEngine.run(args: args, stdin: nil)
            engine.recordActivity(title: okMsg, command: "sirsi " + args.joined(separator: " "), result: SirsiEngine.firstMeaningful(out))
            toast = okMsg
            busy = false
            load()
        }
    }

    private func reveal() {
        guard let path = memoryPath else { return }
        NSWorkspace.shared.activateFileViewerSelecting([URL(fileURLWithPath: path)])
    }
}

// ── Owner actions — items only the OWNER can move ────────────────────────────
// Open `to: user` router items (board owner_gated[], schema 1.1.0) get a toast
// (AppDelegate) and this pair of screens: a list, and a detail view with real
// levers — read the referenced docs, mark it handled, or reply to a decision.

struct OwnerActionsListView: View {
    @ObservedObject var engine: SirsiEngine
    var body: some View {
        VStack(spacing: 0) {
            BackBar(title: "Needs you")
            if engine.ownerGatedItems.isEmpty {
                VStack(spacing: 8) {
                    Text("✓").sirsiFont(40).foregroundStyle(.green)
                    Text("Nothing is waiting on you.").sirsiFont(.callout).foregroundStyle(.secondary)
                }.frame(maxWidth: .infinity, maxHeight: .infinity).padding(28)
            } else {
                MaybeList {
                    ForEach(engine.ownerGatedItems) { item in
                        NavLink { OwnerActionView(engine: engine, itemID: item.id) } label: {
                            HStack(alignment: .top, spacing: 10) {
                                Text(item.type == "decision" ? "❓" : "🔑").frame(width: 24)
                                VStack(alignment: .leading, spacing: 2) {
                                    Text(item.title).sirsiFont(12, weight: .semibold)
                                        .fixedSize(horizontal: false, vertical: true)
                                        .multilineTextAlignment(.leading)
                                    if let why = item.why, !why.isEmpty {
                                        Text(why).sirsiFont(.caption2).foregroundStyle(.secondary)
                                            .lineLimit(3).multilineTextAlignment(.leading)
                                    }
                                    Text("from \(item.from) · \(item.ageLabel)")
                                        .sirsiFont(.caption2).foregroundStyle(.tertiary)
                                }
                                Spacer()
                                Image(systemName: "chevron.right").sirsiFont(.caption2).foregroundStyle(.tertiary)
                            }
                            .contentShape(Rectangle())
                        }.buttonStyle(.plain)
                    }
                }
            }
        }
        .navigationTitle("Needs you")
        .task { await engine.loadRouterBoard() }
    }
}

struct OwnerActionView: View {
    @ObservedObject var engine: SirsiEngine
    let itemID: String
    var preloadedBody: String? = nil   // snapshot QA — ImageRenderer never runs .task
    @EnvironmentObject private var nav: Nav
    @Environment(\.snapshotMode) private var snapshotMode
    @State private var body_ = ""
    @State private var loading = true
    @State private var confirmClose = false
    @State private var decision = ""
    // Only what may be forgotten on Back; the rest lives in the engine.
    @State private var passing: OwnerActionOutcome?

    var outcome: OwnerActionOutcome? { engine.ownerOutcomes[itemID] ?? passing }
    var offersSend: Bool { outcome?.allowsSend ?? true }

    private var meta: OwnerGated? { engine.ownerGatedItems.first { $0.id == itemID } }

    var body: some View {
        VStack(spacing: 0) {
            BackBar(title: "Owner action")
            maybeScrollBody
            // Unconfirmed has no buttons, so no empty footer either.
            if outcome?.state != .unconfirmed {
                Divider()
                levers
            }
        }
        .navigationTitle("Owner action")
        .task {
            if let pre = preloadedBody { body_ = pre; loading = false; return }
            body_ = await SirsiEngine.ownerItemBody(id: itemID)
            loading = false
        }
        .confirmationDialog("\(closeTitle ?? "Mark handled")?", isPresented: $confirmClose, titleVisibility: .visible) {
            Button(closeTitle ?? "Mark handled", role: .destructive) {
                Task { passing = await engine.closeOwnerItem(id: itemID, note: "") }
            }
            Button("Cancel", role: .cancel) {}
        } message: {
            Text(outcome?.state == .sentButOpen
                ? "Your answer was already sent. This only closes the item."
                : "Closes the item in the Ra fabric. Do this after you've actually done what it asks.")
        }
    }

    @ViewBuilder private var maybeScrollBody: some View {
        if snapshotMode { detail.frame(maxHeight: .infinity, alignment: .top) }
        else { ScrollView { detail } }
    }

    @ViewBuilder private var detail: some View {
        VStack(alignment: .leading, spacing: 12) {
            if let m = meta {
                Text(m.title).sirsiFont(14, weight: .semibold)
                    .fixedSize(horizontal: false, vertical: true)
                HStack(spacing: 8) {
                    Text(m.type).sirsiFont(.caption2, weight: .semibold)
                        .padding(.horizontal, 6).padding(.vertical, 2)
                        .background(Capsule().fill(m.type == "decision" ? Color.yellow.opacity(0.25) : Color.primary.opacity(0.08)))
                    Text("from \(m.from) · \(m.ageLabel)").sirsiFont(.caption2).foregroundStyle(.secondary)
                }
                if let refs = m.refs, !refs.isEmpty {
                    VStack(alignment: .leading, spacing: 6) {
                        Text("REFERENCED FILES").sirsiFont(.caption2, weight: .semibold).foregroundStyle(.secondary)
                        ForEach(refs, id: \.self) { ref in
                            Button { openRef(ref) } label: {
                                Label(ref, systemImage: "doc.text").sirsiFont(.caption)
                            }.buttonStyle(.link)
                        }
                    }
                }
            }
            if let o = outcome { PlainNotice(notice: o.notice) }
            if loading {
                HStack { Spacer(); ProgressView(); Spacer() }.padding(.top, 20)
            } else {
                Text(body_.isEmpty ? "No details recorded." : body_)
                    .sirsiFont(11, design: .monospaced)
                    .textSelection(.enabled)
                    .frame(maxWidth: .infinity, alignment: .leading)
            }
        }.padding(14)
    }

    var closeTitle: String? {
        guard let outcome else { return "Mark handled" }
        return outcome.closeTitle
    }

    @ViewBuilder private var levers: some View {
        VStack(spacing: 8) {
            if meta?.type == "decision" && offersSend {
                HStack(spacing: 8) {
                    TextField("Your decision…", text: $decision)
                        .textFieldStyle(.roundedBorder).sirsiFont(.caption)
                    Button("Send") {
                        Task { passing = await engine.replyOwnerDecision(id: itemID, text: decision) }
                    }
                    .disabled(decision.trimmingCharacters(in: .whitespaces).isEmpty || engine.busy)
                }
            }
            HStack {
                if let closeTitle {
                    Button { confirmClose = true } label: {
                        Label(closeTitle, systemImage: "checkmark.circle")
                    }.disabled(engine.busy)
                } else if outcome?.state == .done {
                    Button { nav.pop() } label: { Label("Done", systemImage: "chevron.left") }
                }
                if engine.busy { ProgressView().controlSize(.small).padding(.leading, 4) }
                Spacer()
            }
        }
        .padding(.horizontal, 14).padding(.vertical, 10)
    }

    // openRef reveals a repo-relative referenced path. Resolves against the
    // configured project root, then the canonical pantheon checkout, then $HOME.
    private func openRef(_ ref: String) {
        let home = FileManager.default.homeDirectoryForCurrentUser.path
        var roots = [home + "/Development/sirsi-pantheon", home]
        if let pr = engine.projectRoot { roots.insert(pr, at: 0) }
        for root in roots {
            let p = root + "/" + ref
            if FileManager.default.fileExists(atPath: p) {
                NSWorkspace.shared.activateFileViewerSelecting([URL(fileURLWithPath: p)])
                return
            }
        }
    }
}
