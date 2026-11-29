import SwiftUI
import Foundation

// Stack Lab is this Mac's model store: what is in ~/.sirsi/stacklab, the hub
// it copies from, copies in flight, and the engines. All of it comes from
// `sirsi stacklab store --json`.
struct StackLabStore: Decodable, Equatable {
    struct Model: Decodable, Equatable, Identifiable {
        let id: String; let name: String; let variant: String; let variantNote: String
        let sizeBytes: Int64; let apolloDefault: Bool; let servedBy: [String]
        enum CodingKeys: String, CodingKey { case id, name, variant
            case variantNote = "variant_note"; case sizeBytes = "size_bytes"; case apolloDefault = "apollo_default"; case servedBy = "served_by" }
    }
    struct Hub: Decodable, Equatable { let urls: [String]; let reachable: Bool; let url: String?; let viaMercury: Bool; let detail: String
        enum CodingKeys: String, CodingKey { case urls, reachable, url, detail; case viaMercury = "via_mercury" } }
    struct Copy: Decodable, Equatable { let model: String; let bytes: Int64?; let when: String; let state: String }
    struct Engine: Decodable, Equatable, Identifiable { let id: String; let name: String; let exact: Bool; let description: String }

    let headline: String
    let advice: String?
    let storeDir: String
    let models: [Model]
    let hub: Hub
    let movingNow: [Copy]
    let recentCopies: [Copy]
    let engines: [Engine]
    enum CodingKeys: String, CodingKey { case headline, advice, models, hub, engines
        case storeDir = "store_dir"; case movingNow = "moving_now"; case recentCopies = "recent_copies" }
}

func stackLabGB(_ bytes: Int64) -> String { String(format: "%.1f GB", Double(bytes) / 1e9) }

func stackLabWhen(_ iso: String, now: Date = Date()) -> String {
    let formatter = ISO8601DateFormatter()
    formatter.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
    let date = formatter.date(from: iso) ?? ISO8601DateFormatter().date(from: iso)
    guard let date else { return iso }
    return apolloAgo(Int64(date.timeIntervalSince1970), now: now)
}

struct StackLabStoreView: View {
    @ObservedObject var engine: SirsiEngine
    @Environment(\.snapshotMode) private var snapshotMode
    @State private var store: StackLabStore?
    @State private var readFailed = false

    var body: some View {
        VStack(alignment: .leading, spacing: 14) {
            if let store {
                content(store)
            } else if readFailed {
                Text("Pantheon could not read this Mac's Stack Lab. It will try again in a few seconds.")
                    .sirsiFont(.subheadline).foregroundStyle(.orange)
            } else {
                ProgressView("Reading this Mac's Stack Lab…")
            }
        }
        .padding(16)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(RoundedRectangle(cornerRadius: 12).fill(Color.primary.opacity(0.05)))
        .task(id: engine.workspaceVisible) {
            guard !snapshotMode, engine.workspaceVisible else { return }
            while !Task.isCancelled {
                let read = await SirsiEngine.runJSONRead(args: ["stacklab", "store", "--json"], timeoutSeconds: 15)
                if read.exitStatus == 0, let decoded = try? JSONDecoder().decode(StackLabStore.self, from: read.data) {
                    store = decoded; readFailed = false
                } else { readFailed = true }
                do { try await Task.sleep(nanoseconds: 10_000_000_000) } catch { return }
            }
        }
    }

    @ViewBuilder private func content(_ s: StackLabStore) -> some View {
        VStack(alignment: .leading, spacing: 4) {
            Text(s.headline).sirsiFont(.title3, weight: .bold)
            Text("Stack Lab is this Mac's model store. Apollo loads every model from here, and new models are copied in from the hub.")
                .sirsiFont(.subheadline).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
            if let advice = s.advice {
                Text(advice).sirsiFont(.subheadline, weight: .semibold).foregroundStyle(.orange)
                    .fixedSize(horizontal: false, vertical: true)
            }
        }
        section("Models on this Mac") {
            ForEach(s.models) { model in
                HStack(alignment: .top, spacing: 8) {
                    VStack(alignment: .leading, spacing: 2) {
                        Text(model.name + (model.apolloDefault ? "  ·  Apollo's default" : ""))
                            .sirsiFont(.subheadline, weight: .semibold)
                            .foregroundStyle(model.apolloDefault ? gold : Color.primary)
                        Text(model.variantNote + (model.servedBy.isEmpty ? "" : " Runs on " + model.servedBy.joined(separator: ", ") + "."))
                            .sirsiFont(.caption).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
                    }
                    Spacer()
                    Text(stackLabGB(model.sizeBytes)).sirsiFont(.caption, weight: .semibold).monospacedDigit()
                }
            }
        }
        section("Hub") {
            HStack(alignment: .top, spacing: 8) {
                Circle().fill(s.hub.reachable ? Color.green : Color.orange).frame(width: 8, height: 8).padding(.top, 5)
                Text(s.hub.detail).sirsiFont(.subheadline).fixedSize(horizontal: false, vertical: true)
            }
        }
        section("Copies") {
            if s.movingNow.isEmpty {
                Text("Nothing is being copied right now.").sirsiFont(.subheadline).foregroundStyle(.secondary)
            }
            ForEach(Array(s.movingNow.enumerated()), id: \.offset) { _, copy in
                Text("Copying now: \(copy.model) (\(copy.state))").sirsiFont(.subheadline, weight: .semibold)
            }
            ForEach(Array(s.recentCopies.enumerated()), id: \.offset) { _, copy in
                Text("Copied \(stackLabWhen(copy.when)): \(copy.model)\(copy.bytes.map { ", " + stackLabGB($0) } ?? "")")
                    .sirsiFont(.caption).foregroundStyle(.secondary)
            }
        }
        section("Engines") {
            ForEach(s.engines) { e in
                HStack(alignment: .firstTextBaseline, spacing: 8) {
                    Text(e.name).sirsiFont(.subheadline, weight: .semibold).frame(width: 150, alignment: .leading)
                    Text(e.description).sirsiFont(.caption).foregroundStyle(.secondary)
                }
            }
        }
        DisclosureGroup("Details") {
            VStack(alignment: .leading, spacing: 4) {
                Text("Store folder: \(s.storeDir)").sirsiFont(.caption, design: .monospaced).textSelection(.enabled)
                ForEach(s.hub.urls, id: \.self) { Text("Hub address: \($0)").sirsiFont(.caption, design: .monospaced) }
                ForEach(s.models) { Text("\($0.name): \($0.id)").sirsiFont(.caption, design: .monospaced).textSelection(.enabled) }
                Text("Same data on the command line: sirsi stacklab store").sirsiFont(.caption, design: .monospaced).foregroundStyle(.secondary)
            }.padding(.top, 6)
        }
        .sirsiFont(.caption, weight: .semibold).tint(gold)
    }

    private func section<Content: View>(_ title: String, @ViewBuilder _ content: () -> Content) -> some View {
        VStack(alignment: .leading, spacing: 7) {
            Text(title).sirsiFont(.headline)
            content()
        }
    }
}
