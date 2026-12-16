import SwiftUI

struct StackLabLocalState: Decodable, Equatable {
    let schema: String
    let enabled: Bool
    let provider: String
    var valid: Bool { schema == "sirsi.stacklab.local.v1" && ["local", "frontier", "self-hosted"].contains(provider) }
}

struct StackLabLocalCatalog: Decodable {
    struct Entry: Decodable, Identifiable { let id: String; let kind: String; let purpose: String? }
    let entries: [Entry]
    let unknown: [String]?
}

@MainActor final class StackLabLocalModel: ObservableObject {
    @Published private(set) var state: StackLabLocalState?
    @Published private(set) var catalog: StackLabLocalCatalog?
    @Published private(set) var error: String?
    @Published private(set) var busy = false
    private let read: @MainActor ([String]) async -> SirsiEngine.JSONCommandRead
    init(read: @escaping @MainActor ([String]) async -> SirsiEngine.JSONCommandRead = { await SirsiEngine.runJSONRead(args: $0) }) { self.read = read }
    func inspect() async { await stateCommand(["inspect"]) }
    func setEnabled(_ enabled: Bool, provider: String) async {
        guard ["local", "frontier", "self-hosted"].contains(provider) else { error = "Unsupported provider kind. No setting was changed."; return }
        await stateCommand(enabled ? ["enable", "--provider", provider] : ["disable"])
    }
    private func stateCommand(_ operation: [String]) async {
        guard !busy else { return }
        busy = true
        defer { busy = false }
        let result = await read(["stacklab", "local"] + operation + ["--json"])
        guard !Task.isCancelled else { return }
        guard result.exitStatus == 0, !result.timedOut, result.launchError == nil,
              let value = try? JSONDecoder().decode(StackLabLocalState.self, from: result.data), value.valid else {
            error = "Local preferences could not be verified. No enablement or provider change is claimed. Inspect again; retained prior state is not a fresh result."
            return
        }
        state = value; error = nil
        if !value.enabled { catalog = nil }
    }
    func inspectRecipes() async {
        guard !busy, state?.enabled == true, error == nil else { return }
        busy = true; defer { busy = false }
        let result = await read(["stacklab", "local", "catalog", "--json"])
        guard !Task.isCancelled else { return }
        guard result.exitStatus == 0, !result.timedOut, result.launchError == nil,
              let value = try? JSONDecoder().decode(StackLabLocalCatalog.self, from: result.data) else {
            error = "Installed recipes could not be read. Inspect again or open the release workspace to check the installed payload."
            return
        }
        catalog = value; error = nil
    }
}

// The normal root is local and off by default. Fabric doctor stays available as
// a deliberate separate navigation, never an automatic request on opening this.
struct StackLabView: View {
    @ObservedObject var engine: SirsiEngine
    var body: some View { StackLabLocalFrame(engine: engine, model: engine.localStackLab) }
}

private struct StackLabLocalFrame: View {
    @ObservedObject var engine: SirsiEngine
    @ObservedObject var model: StackLabLocalModel
    @State private var provider = "local"
    var body: some View {
        MaybeScroll {
        VStack(alignment: .leading, spacing: 14) {
            BackBar(title: "Stack Lab")
            StackLabStoreView(engine: engine)
            DisclosureGroup {
              VStack(alignment: .leading, spacing: 12) {
            Text("Separate from the model store above. These settings only decide whether Pantheon lists its own packaged recipes (ready-made setups). Turning them on never starts a model or connects an account.")
                .sirsiFont(.subheadline).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
            Text(model.state.map { (model.error == nil ? "" : "Last seen: ") + ($0.enabled ? "Recipe list is on" : "Recipe list is off") } ?? "Not checked yet")
                .sirsiFont(.headline)
            if let error = model.error { Text(error).sirsiFont(.subheadline).foregroundStyle(.orange) }
            Picker("Recipes for", selection: $provider) {
                Text("Models on your Macs").tag("local")
                Text("Cloud AI services").tag("frontier")
                Text("Servers you run").tag("self-hosted")
            }.disabled(model.busy)
            HStack {
                Button("Check again") { Task { await model.inspect(); provider = model.state?.provider ?? provider } }
                Button(model.state?.enabled == true ? "Save" : "Turn on recipe list") { Task { await model.setEnabled(true, provider: provider) } }
                    .disabled(model.busy || model.state == nil || model.error != nil)
                if model.state?.enabled == true {
                    Button("Turn off") { Task { await model.setEnabled(false, provider: provider) } }.disabled(model.busy)
                }
            }.buttonStyle(.bordered)
            HStack(spacing: 8) {
                Button("Show recipes") { Task { await model.inspectRecipes() } }
                    .buttonStyle(.bordered).disabled(model.busy || model.state?.enabled != true || model.error != nil)
                if model.state?.enabled != true {
                    Text("Turn on the recipe list first.").sirsiFont(.caption).foregroundStyle(.secondary)
                }
            }
            if model.busy { ProgressView("Reading local Stack Lab…") }
            if let catalog = model.catalog {
                Text(model.error == nil ? "Local structural projection · not remote pin or execution proof" : "Retained local catalogue · freshness unverified").sirsiFont(.caption).foregroundStyle(.secondary)
                ForEach(catalog.entries) { entry in
                    VStack(alignment: .leading) {
                        Text(entry.id).sirsiFont(.subheadline, weight: .semibold)
                        if let purpose = entry.purpose { Text(purpose).sirsiFont(.caption).foregroundStyle(.secondary) }
                    }
                }
                ForEach(catalog.unknown ?? [], id: \.self) { Text($0).sirsiFont(.caption).foregroundStyle(.orange) }
            }
            NavLink { StackLabDoctorView(engine: engine) } label: { Label("Check Stack Lab records", systemImage: "network") }.buttonStyle(.bordered)
            Text("Requires a project folder").sirsiFont(.caption).foregroundStyle(.secondary)
            NavLink { PantheonReleaseWorkspaceView(engine: engine) } label: { Label("Pantheon releases", systemImage: "shippingbox") }.buttonStyle(.bordered)
              }
              .padding(.top, 8)
            } label: {
                Text("Advanced: Pantheon recipe settings").sirsiFont(.headline)
            }
            .tint(gold)
            Spacer(minLength: 0)
        }
        .padding(20)
        .task { await model.inspect(); provider = model.state?.provider ?? "local" }
        }
    }
}
