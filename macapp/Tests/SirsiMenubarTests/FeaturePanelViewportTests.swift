import AppKit
import SwiftUI
import XCTest
@testable import SirsiMenubar

final class FeaturePanelViewportTests: XCTestCase {
    private let panelSize = NSSize(width: 560, height: 460)

    @MainActor
    func testScanSourcePreviewWhenExplicitlyRequested() throws {
        guard let path = ProcessInfo.processInfo.environment["PANTHEON_TEST_SCAN_PREVIEW_PNG"] else {
            throw XCTSkip("Opt-in synthetic Scan view preview; no installed-app claim")
        }
        XCTAssertTrue(path.hasPrefix("/"))
        _ = NSApplication.shared
        let view = ScanCleanView(engine: SirsiEngine())
            .environmentObject(Nav())
            .environment(\.snapshotMode, true)
            .environment(\.colorScheme, .dark)
            .frame(width: 1000, height: 650)
            .background(.black)
        let renderer = ImageRenderer(content: view)
        renderer.scale = 1
        let image = try XCTUnwrap(renderer.nsImage)
        let bitmap = try XCTUnwrap(NSBitmapImageRep(data: try XCTUnwrap(image.tiffRepresentation)))
        assertVisiblePreview(bitmap)
        let png = try XCTUnwrap(bitmap.representation(using: .png, properties: [:]))
        try png.write(to: URL(fileURLWithPath: path), options: .withoutOverwriting)
    }

    @MainActor
    func testHygieneSourcePreviewWhenExplicitlyRequested() throws {
        guard let path = ProcessInfo.processInfo.environment["PANTHEON_TEST_HYGIENE_PREVIEW_PNG"] else {
            throw XCTSkip("Opt-in synthetic hygiene view preview; no installed-app claim")
        }
        XCTAssertTrue(path.hasPrefix("/"))
        _ = NSApplication.shared
        let view = HygieneActionsView(engine: SirsiEngine())
            .environmentObject(Nav())
            .environment(\.snapshotMode, true)
            .environment(\.colorScheme, .dark)
            .frame(width: 1000, height: 650)
            .background(.black)
        let renderer = ImageRenderer(content: view)
        renderer.scale = 1
        let image = try XCTUnwrap(renderer.nsImage)
        let bitmap = try XCTUnwrap(NSBitmapImageRep(data: try XCTUnwrap(image.tiffRepresentation)))
        assertVisiblePreview(bitmap)
        let png = try XCTUnwrap(bitmap.representation(using: .png, properties: [:]))
        try png.write(to: URL(fileURLWithPath: path), options: .withoutOverwriting)
    }

    private func assertVisiblePreview(_ bitmap: NSBitmapImageRep) {
        var visibleSamples = 0
        for y in stride(from: 0, to: bitmap.pixelsHigh, by: 4) {
            for x in stride(from: 0, to: bitmap.pixelsWide, by: 4) {
                if let color = bitmap.colorAt(x: x, y: y)?.usingColorSpace(.deviceRGB),
                   max(color.redComponent, max(color.greenComponent, color.blueComponent)) > 0.1 {
                    visibleSamples += 1
                }
            }
        }
        XCTAssertGreaterThan(visibleSamples, 30, "Synthetic preview must contain visible control content")
    }

    @MainActor
    func testScanNowNativeButtonStartsInertScan() async throws {
        let oracle = independentAccessibilityOracle()
        guard oracle.available else {
            throw XCTSkip("Independent native accessibility oracle unavailable; Scan now interaction UNVERIFIED. \(oracle.diagnostics)")
        }
        var calls = 0
        let engine = SirsiEngine()
        let window = try host(ScanCleanView(engine: engine, scanOperation: { calls += 1 }).environmentObject(Nav()))
        defer { window.close() }
        let snapshot = try waitForAccessibilityTree(window) { state in
            state.buttons.contains { $0.labels.contains("Scan now") }
        }
        let button = try XCTUnwrap(snapshot.buttons.first { $0.labels.contains("Scan now") }, snapshot.diagnostics)
        let control = try XCTUnwrap(button.element as? NSAccessibilityProtocol)
        XCTAssertTrue(control.accessibilityPerformPress())
        for _ in 0..<2000 where calls == 0 { try await Task.sleep(nanoseconds: 10_000_000) }
        XCTAssertEqual(calls, 1, "Scan now must invoke exactly one inert scan")
    }

    @MainActor
    func testHygieneNavigationUsesAccessibleButtons() throws {
        let oracle = independentAccessibilityOracle()
        guard oracle.available else {
            throw XCTSkip("Independent native accessibility oracle unavailable; hygiene navigation UNVERIFIED. \(oracle.diagnostics)")
        }
        let nav = Nav()
        let window = try host(AnubisView(engine: SirsiEngine()).environmentObject(nav))
        defer { window.close() }
        let labels = ["Scan & Clean Waste", "Find Leftover Apps", "Empty Trash"]
        let snapshot = try waitForAccessibilityTree(window) { state in
            labels.allSatisfy { label in state.buttons.contains { $0.labels.contains(label) } }
        }
        XCTAssertTrue(snapshot.strings.contains { $0.contains("no undo") }, "The irreversible Trash warning must remain visible to accessibility")
        for (index, label) in labels.enumerated() {
            let button = try XCTUnwrap(snapshot.buttons.first { $0.labels.contains(label) }, snapshot.diagnostics)
            let control = try XCTUnwrap(button.element as? NSAccessibilityProtocol)
            XCTAssertTrue(control.accessibilityPerformPress(), "\(label) must accept native accessibility activation")
            for _ in 0..<600 where nav.stack.count < index + 1 { settle(window) }
            XCTAssertEqual(nav.stack.count, index + 1, "\(label) must navigate once")
        }
    }

    @MainActor
    func testScanSelectionNativeCheckboxAccessibilityPress() throws {
        let oracle = independentCheckboxOracle()
        guard oracle.available else { throw XCTSkip("Independent native accessibility oracle unavailable; scan checkbox interaction UNVERIFIED. \(oracle.diagnostics)") }
        let engine = SirsiEngine()
        let raw = #"{"path":"/tmp/pantheon-synthetic-cache","size_bytes":100,"severity":"safe","description":"Synthetic cache"}"#
        engine.findings = [try JSONDecoder().decode(Finding.self, from: Data(raw.utf8))]
        let window = try host(ScanCleanView(engine: engine).environmentObject(Nav()))
        defer { window.close() }
        let label = "Select Synthetic cache: /tmp/pantheon-synthetic-cache"
        let initial = try waitForAccessibilityTree(window) { snapshot in
            snapshot.checkboxes.contains { box in
                box.labels.contains(label) && ((box.element as? NSAccessibilityProtocol)?.accessibilityValue() as? NSNumber)?.intValue == 1
            }
        }
        let checkbox = try XCTUnwrap(initial.checkboxes.first { $0.labels.contains(label) }, initial.diagnostics)
        let control = try XCTUnwrap(checkbox.element as? NSAccessibilityProtocol)
        XCTAssertEqual((control.accessibilityValue() as? NSNumber)?.intValue, 1, "safe finding starts selected")
        XCTAssertTrue(control.accessibilityPerformPress())
        let changed = try waitForAccessibilityTree(window) { snapshot in
            snapshot.checkboxes.contains { box in
                box.labels.contains(label) && ((box.element as? NSAccessibilityProtocol)?.accessibilityValue() as? NSNumber)?.intValue == 0
            }
        }
        XCTAssertTrue(changed.checkboxes.contains { box in
            box.labels.contains(label) && ((box.element as? NSAccessibilityProtocol)?.accessibilityValue() as? NSNumber)?.intValue == 0
        }, changed.diagnostics)
    }

    @MainActor
    func testTrashSelectionNativeCheckboxAccessibilityPress() async throws {
        let oracle = independentCheckboxOracle()
        guard oracle.available else { throw XCTSkip("Independent native accessibility oracle unavailable; Trash checkbox interaction UNVERIFIED. \(oracle.diagnostics)") }
        let root = TrashIdentity(device: 1, inode: 2, uid: 501, mode: 0o040700, size: 0, mtime_ns: 10, ctime_ns: 10, type: "directory")
        let identity = TrashIdentity(device: 1, inode: 3, uid: 501, mode: 0o100600, size: 4, mtime_ns: 10, ctime_ns: 10, type: "file")
        let member = TrashMember(path: "synthetic-entry", identity: identity)
        let page = TrashPage(schema: "pantheon.trash-browse.v3", status: "page", uid: 501, root: root,
                             directory: ".", containers: [], entries: [member], blocked: [],
                             work: TrashBrowseWork(native_calls: 1, bytes: 4, inspected: 1),
                             generation: String(repeating: "a", count: 64), more: false, next: nil, errors: [])
        let workflow = TrashWorkflow()
        let data = try JSONEncoder().encode(page)
        await workflow.loadInitial { CommandExecution(stdout: data, exitCode: 0, childState: .exitConfirmed) }
        XCTAssertEqual(workflow.phase, .browsing)
        var unexpectedReads = 0
        let view = EmptyTrashView(engine: SirsiEngine(), workflow: workflow, initialBrowse: {
            unexpectedReads += 1
            return CommandExecution(stdout: data, exitCode: 0, childState: .exitConfirmed)
        }).environmentObject(Nav())
        let window = try host(view)
        defer { window.close() }
        let initial = try waitForAccessibilityTree(window) { $0.checkboxes.contains { $0.labels.contains(member.path) } }
        let checkbox = try XCTUnwrap(initial.checkboxes.first { $0.labels.contains(member.path) }, initial.diagnostics)
        let control = try XCTUnwrap(checkbox.element as? NSAccessibilityProtocol)
        XCTAssertEqual((control.accessibilityValue() as? NSNumber)?.intValue, 0)
        XCTAssertTrue(control.accessibilityPerformPress())
        for _ in 0..<600 where !workflow.selected.contains(member.path) { settle(window) }
        XCTAssertEqual(workflow.selected, [member.path])
        XCTAssertNil(workflow.approval, "selecting a checkbox must not authorize deletion")
        XCTAssertEqual(unexpectedReads, 0, "the preloaded fixture must not re-read on its first appearance")
        window.close()
        try await Task.sleep(nanoseconds: 30_000_000)
        let reopened = try host(view)
        defer { reopened.close() }
        for _ in 0..<600 where unexpectedReads == 0 {
            try await Task.sleep(nanoseconds: 30_000_000)
            settle(reopened)
        }
        XCTAssertEqual(unexpectedReads, 1, "reappearance reads only the injected fixture")
        XCTAssertNil(workflow.approval)
    }

    @MainActor
    func testFullDiskAccessGuideNativeScrollGeometry() throws {
        let nav = Nav()
        let guide = FDAGuideView(returnToTrash: true).environmentObject(nav)
        let window = try host(guide)
        defer { window.close() }
        settle(window)

        let root = try XCTUnwrap(window.contentView)
        let scroll = try XCTUnwrap(nativeScrollView(in: root), "FDA guide must expose its real native ScrollView")
        let document = try XCTUnwrap(scroll.documentView)
        XCTAssertGreaterThan(document.bounds.height, scroll.contentView.bounds.height)

        try scrollToDocumentEnd(scroll, window: window)
    }

    @MainActor
    func testFullDiskAccessFinalReturnControlAccessibilityFrameIsVisible() throws {
        let oracle = independentAccessibilityOracle()
        guard oracle.available else {
            throw XCTSkip("Independent native SwiftUI Text/Button AX oracle unavailable; FDA final-control visibility UNVERIFIED. \(oracle.diagnostics)")
        }
        print("FDA_AX_ORACLE_CONTROL_PASS \(oracle.diagnostics)")

        let nav = Nav()
        let window = try host(FDAGuideView(returnToTrash: true).environmentObject(nav))
        defer { window.close() }
        settle(window)

        let root = try XCTUnwrap(window.contentView)
        let scroll = try XCTUnwrap(nativeScrollView(in: root), "FDA guide must expose its real native ScrollView")
        try scrollToDocumentEnd(scroll, window: window)

        let observed = try waitForAccessibilityTree(window) { snapshot in
            snapshot.strings.contains { $0.contains("Access is not confirmed until that read succeeds") } &&
                snapshot.buttons.contains { $0.labels.contains("Back to Trash") }
        }
        print("FDA_NATIVE_AX_AFTER_SCROLL \(observed.diagnostics)")
        XCTAssertTrue(observed.strings.contains { $0.contains("Access is not confirmed until that read succeeds") },
                      "Final return guidance should be present in the native AX tree after scrolling. \(observed.diagnostics)")
        let backButton = try XCTUnwrap(
            observed.buttons.first { $0.labels.contains("Back to Trash") },
            "Expected a native AX button titled or described as Back to Trash after scrolling. \(observed.diagnostics)"
        )
        let buttonFrame = try XCTUnwrap(
            accessibilityFrame(of: backButton.element),
            "The Back to Trash AX button must expose native position and size. \(observed.diagnostics)"
        )
        let clipScreenFrame = window.convertToScreen(scroll.contentView.convert(scroll.contentView.bounds, to: nil))
        XCTAssertGreaterThan(buttonFrame.width, 0, "Back to Trash must have positive AX width")
        XCTAssertGreaterThan(buttonFrame.height, 0, "Back to Trash must have positive AX height")
        XCTAssertTrue(clipScreenFrame.contains(buttonFrame),
                      "The complete Back to Trash AX frame must be within the visible scroll clip. " +
                        "button=\(NSStringFromRect(buttonFrame)) clip=\(NSStringFromRect(clipScreenFrame))")
    }

    @MainActor
    func testMaatRecoveryScrollIsBoundedAndSelectedSectionKeepsViewport() throws {
        var readerCalls = 0
        let recovery = MaatPreparedPreflightRecovery(reader: { _ in
            readerCalls += 1
            return .init(data: Data(), exitStatus: 1, timedOut: false, launchError: "inert viewport fixture")
        })
        let statusData = try JSONSerialization.data(withJSONObject: [
            "state": "incomplete",
            "journal_readiness": "unavailable",
            "receipt_recovery_error": String(repeating: "synthetic retained receipt detail ", count: 80)
        ])
        recovery.accept(try JSONDecoder().decode(MaatFailureMemoryStatus.self, from: statusData))

        let selectedContent = SelectedContentViewportProbe()
            .frame(maxWidth: .infinity, maxHeight: .infinity)
        let frame = MaatWorkspaceRecoveryFrame(
            recovery: recovery,
            content: AnyView(selectedContent)
        ).environmentObject(Nav())
        let window = try host(frame)
        defer { window.close() }
        settle(window)

        let root = try XCTUnwrap(window.contentView)
        let scroll = try XCTUnwrap(nativeScrollView(in: root), "Ma’at recovery must expose its bounded native ScrollView")
        let document = try XCTUnwrap(scroll.documentView)
        let viewportHeight = scroll.contentView.bounds.height
        let probe = try XCTUnwrap(
            descendants(of: root).first { $0.identifier?.rawValue == "selected-content-viewport" },
            "Expected the selected section's native viewport probe"
        )

        XCTAssertLessThanOrEqual(scroll.frame.height, 221, "The recovery scroll region must stay bounded")
        XCTAssertGreaterThan(document.bounds.height, viewportHeight, "Long retained recovery detail must overflow its viewport")
        XCTAssertGreaterThan(probe.frame.width, 500)
        XCTAssertGreaterThan(probe.frame.height, 100, "Selected content must retain a usable viewport below recovery")
        XCTAssertEqual(readerCalls, 0, "Rendering and scrolling must not call the injected recovery reader")

        let selectedHeight = probe.frame.height
        try scrollToDocumentEnd(scroll, window: window)
        XCTAssertEqual(probe.frame.height, selectedHeight, accuracy: 1,
                       "Scrolling recovery must not consume or resize the selected section")
    }

    @MainActor
    private func host<Content: View>(_ content: Content) throws -> NSWindow {
        _ = NSApplication.shared
        guard let screen = NSScreen.main else {
            throw XCTSkip("A native screen is required to host the AppKit scroll viewport")
        }
        let visible = screen.visibleFrame
        let origin = NSPoint(
            x: visible.minX + max(0, (visible.width - panelSize.width) / 2),
            y: visible.minY + max(0, (visible.height - panelSize.height) / 2)
        )
        let hostingView = NSHostingView(rootView: content
            .environment(\.snapshotMode, false)
            .environment(\.sirsiTypeScale, 1.5)
            .frame(width: panelSize.width, height: panelSize.height))
        hostingView.sizingOptions = []
        hostingView.autoresizingMask = [.width, .height]
        hostingView.frame = NSRect(origin: .zero, size: panelSize)

        let window = NSPanel(contentRect: NSRect(origin: origin, size: panelSize),
                             styleMask: [.titled, .closable, .resizable, .nonactivatingPanel],
                             backing: .buffered, defer: false)
        window.title = "Pantheon feature viewport fixture"
        window.isFloatingPanel = false
        window.hidesOnDeactivate = false
        window.becomesKeyOnlyIfNeeded = true
        window.isReleasedWhenClosed = false
        window.contentView = hostingView
        window.orderFront(nil)
        settle(window)
        guard window.isVisible, !window.isKeyWindow else {
            window.close()
            throw AXFailure.hostStateUnavailable
        }
        return window
    }

    @MainActor
    private func settle(_ window: NSWindow) {
        window.contentView?.layoutSubtreeIfNeeded()
        window.displayIfNeeded()
        RunLoop.main.run(until: Date().addingTimeInterval(0.03))
        window.contentView?.layoutSubtreeIfNeeded()
    }

    @MainActor
    private func nativeScrollView(in view: NSView) -> NSScrollView? {
        if let scroll = view as? NSScrollView { return scroll }
        for child in view.subviews {
            if let scroll = nativeScrollView(in: child) { return scroll }
        }
        return nil
    }

    @MainActor
    private func descendants(of view: NSView) -> [NSView] {
        [view] + view.subviews.flatMap { descendants(of: $0) }
    }

    @MainActor
    private func scrollToDocumentEnd(_ scroll: NSScrollView, window: NSWindow,
                                    file: StaticString = #filePath, line: UInt = #line) throws {
        let document = try XCTUnwrap(scroll.documentView, file: file, line: line)
        let clip = scroll.contentView
        let startY = clip.bounds.origin.y
        let endY = document.isFlipped
            ? document.bounds.maxY - clip.bounds.height
            : document.bounds.minY
        XCTAssertGreaterThan(abs(endY - startY), 1, file: file, line: line)
        clip.scroll(to: NSPoint(x: clip.bounds.origin.x, y: endY))
        scroll.reflectScrolledClipView(clip)
        settle(window)

        let visible = clip.documentVisibleRect
        if document.isFlipped {
            XCTAssertGreaterThanOrEqual(visible.maxY, document.bounds.maxY - 1, file: file, line: line)
        } else {
            XCTAssertLessThanOrEqual(visible.minY, document.bounds.minY + 1, file: file, line: line)
        }
        XCTAssertGreaterThan(abs(clip.bounds.origin.y - startY), 1,
                             "The native clip view should advance to the document end", file: file, line: line)
    }

    private struct AXButton {
        let element: NSObject
        let labels: [String]
    }

    private struct AXSnapshot {
        var strings: Set<String> = []
        var buttons: [AXButton] = []
        var checkboxes: [AXButton] = []
        var diagnostics = ""
    }

    private struct AXOracleResult {
        let available: Bool
        let diagnostics: String
    }

    @MainActor
    private func independentAccessibilityOracle() -> AXOracleResult {
        var diagnostics = "Independent public Text/Button host not yet available"
        do {
            var callbackCount = 0
            let window = try host(VStack {
                Text("Native SwiftUI AX text control")
                Button("Native SwiftUI AX button control") { callbackCount += 1 }
            })
            defer { window.close() }
            let observed = try waitForAccessibilityTree(window) { snapshot in
                snapshot.strings.contains("Native SwiftUI AX text control") &&
                    snapshot.buttons.contains { $0.labels.contains("Native SwiftUI AX button control") }
            }
            diagnostics = observed.diagnostics
            guard observed.strings.contains("Native SwiftUI AX text control"),
                  let button = observed.buttons.first(where: { $0.labels.contains("Native SwiftUI AX button control") }) else {
                return AXOracleResult(available: false, diagnostics: diagnostics + "\nSynthetic Text/Button missing")
            }
            guard let accessibility = button.element as? NSAccessibilityProtocol,
                  accessibility.accessibilityPerformPress() else {
                return AXOracleResult(available: false, diagnostics: diagnostics + "\nSynthetic button has no press action")
            }
            diagnostics += "\nsynthetic button press accepted"
            for _ in 0..<600 where callbackCount == 0 { settle(window) }
            guard callbackCount == 1 else {
                return AXOracleResult(available: false,
                                      diagnostics: diagnostics + "\nsynthetic inert callback count=\(callbackCount), expected 1")
            }
            diagnostics += "\nsynthetic inert callback count=1"
            return AXOracleResult(available: true, diagnostics: diagnostics)
        } catch {
            diagnostics += "\nIndependent AX oracle error: \(error)"
            return AXOracleResult(available: false, diagnostics: diagnostics)
        }
    }

    @MainActor
    private func independentCheckboxOracle() -> AXOracleResult {
        let common = independentAccessibilityOracle()
        guard common.available else { return common }
        var selected = false
        do {
            let checkbox = Toggle("Native SwiftUI AX checkbox control", isOn: Binding(get: { selected }, set: { selected = $0 }))
                .toggleStyle(.checkbox)
            let window = try host(checkbox)
            defer { window.close() }
            let label = "Native SwiftUI AX checkbox control"
            let observed = try waitForAccessibilityTree(window) { $0.checkboxes.contains { $0.labels.contains(label) } }
            guard let element = observed.checkboxes.first(where: { $0.labels.contains(label) })?.element as? NSAccessibilityProtocol,
                  (element.accessibilityValue() as? NSNumber)?.intValue == 0,
                  element.accessibilityPerformPress() else {
                return AXOracleResult(available: false, diagnostics: observed.diagnostics + "\nIndependent checkbox role/value/press unavailable")
            }
            for _ in 0..<600 where !selected { settle(window) }
            guard selected else { return AXOracleResult(available: false, diagnostics: observed.diagnostics + "\nIndependent checkbox press did not update state") }
            return AXOracleResult(available: true, diagnostics: observed.diagnostics + "\nIndependent checkbox press passed")
        } catch {
            return AXOracleResult(available: false, diagnostics: "Independent checkbox oracle error: \(error)")
        }
    }

    @MainActor
    private func waitForAccessibilityTree(_ window: NSWindow, matching matches: (AXSnapshot) -> Bool) throws -> AXSnapshot {
        var snapshot = try accessibilityTree(window)
        for _ in 0..<600 {
            if matches(snapshot) { break }
            settle(window)
            snapshot = try accessibilityTree(window)
        }
        return snapshot
    }

    @MainActor
    private func accessibilityTree(_ window: NSWindow) throws -> AXSnapshot {
        var pending: [Any] = [window]
        var visited: Set<ObjectIdentifier> = []
        var snapshot = AXSnapshot()
        var diagnostics: [String] = []
        while let next = pending.popLast() {
            guard let element = next as? NSObject else {
                throw AXFailure.nonObjectChild
            }
            guard visited.insert(ObjectIdentifier(element)).inserted else { continue }
            guard visited.count <= 10_000 else { throw AXFailure.treeTooLarge }

            guard let accessibility = element as? NSAccessibilityProtocol else {
                throw AXFailure.nonAccessibilityElement
            }
            let role = accessibility.accessibilityRole()?.rawValue
            let title = accessibility.accessibilityTitle()
            let description = accessibility.accessibilityLabel()
            let value = accessibility.accessibilityValue() as? String
            let children = accessibility.accessibilityChildren() ?? []
            for text in [title, description, value].compactMap({ $0 }) {
                snapshot.strings.insert(text)
            }
            let labels: [String] = [title, description].compactMap { value in
                guard let value, !value.isEmpty else { return nil }
                return value
            }
            if role == NSAccessibility.Role.button.rawValue, !labels.isEmpty {
                snapshot.buttons.append(AXButton(element: element, labels: labels))
            }
            if role == NSAccessibility.Role.checkBox.rawValue, !labels.isEmpty {
                snapshot.checkboxes.append(AXButton(element: element, labels: labels))
            }
            if diagnostics.count < 64 {
                diagnostics.append("\(type(of: element)) role=\(role ?? "nil") formal=\(element is any NSAccessibilityProtocol) children=\(children.count) title=\((title ?? "nil").prefix(100)) description=\((description ?? "nil").prefix(100)) value=\((value ?? "nil").prefix(100))")
            }
            pending.append(contentsOf: children)
        }
        snapshot.diagnostics = "visible=\(window.isVisible) key=\(window.isKeyWindow) nodes=\(visited.count)\n" +
            diagnostics.joined(separator: "\n")
        return snapshot
    }

    @MainActor
    private func accessibilityFrame(of element: NSObject) -> NSRect? {
        (element as? NSAccessibilityProtocol)?.accessibilityFrame()
    }

    private enum AXFailure: Error {
        case nonObjectChild
        case nonAccessibilityElement
        case treeTooLarge
        case hostStateUnavailable
    }
}

@MainActor
private struct SelectedContentViewportProbe: NSViewRepresentable {
    func makeNSView(context: Context) -> NSView {
        let view = NSView()
        view.identifier = NSUserInterfaceItemIdentifier("selected-content-viewport")
        return view
    }

    func updateNSView(_ view: NSView, context: Context) {}
}
