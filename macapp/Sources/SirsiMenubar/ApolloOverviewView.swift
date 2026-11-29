import SwiftUI
import Foundation

// The top of the Apollo workspace: is Apollo running, which version, which
// model it answers with by default, its modes, its live speed and the Macs it
// runs on. Everything comes from `sirsi apollo overview --json`, which reads
// the installed Apollo router (127.0.0.1:8520) and Fleet Care.
struct ApolloOverview: Decodable, Equatable {
    struct Model: Decodable, Equatable { let id: String; let name: String; let variant: String; let variantNote: String
        enum CodingKeys: String, CodingKey { case id, name, variant; case variantNote = "variant_note" } }
    struct Deployment: Decodable, Equatable { let name: String; let mode: String; let state: String; let selfTestOK: Bool?; let selfTestTokS: Double?
        enum CodingKeys: String, CodingKey { case name, mode, state; case selfTestOK = "self_test_ok"; case selfTestTokS = "self_test_tokens_per_second" } }
    struct Mode: Decodable, Equatable, Identifiable { let id: String; let name: String; let detail: String; let `default`: Bool; let `for`: [String]? }
    struct Answer: Decodable, Equatable { let model: String; let mode: String?; let tokensPerSecond: Double; let answers: Int?; let endedAt: Int64
        enum CodingKeys: String, CodingKey { case model, mode, answers; case tokensPerSecond = "tokens_per_second"; case endedAt = "ended_at" } }
    struct Machine: Decodable, Equatable, Identifiable { let id: String; let name: String; let thisMac: Bool; let chip: String?; let memoryGB: Double?
        let online: Bool; let apolloVersion: String?; let serviceHealthy: Bool; let deployments: [String]?
        enum CodingKeys: String, CodingKey { case id, name, chip, online, deployments
            case thisMac = "this_mac"; case memoryGB = "memory_gb"; case apolloVersion = "apollo_version"; case serviceHealthy = "service_healthy" } }

    let state: String
    let headline: String
    let advice: String?
    let version: String?
    let endpoint: String
    let defaultModel: Model?
    let deployment: Deployment?
    let modes: [Mode]
    let lastAnswer: Answer?
    let activeRequests: Int
    let machines: [Machine]
    let sources: [String: String]?

    enum CodingKeys: String, CodingKey {
        case state, headline, advice, version, endpoint, modes, machines, sources
        case defaultModel = "default_model"; case deployment = "default_deployment"
        case lastAnswer = "last_answer"; case activeRequests = "active_requests"
    }

    var running: Bool { state == "running" }
}

func apolloAgo(_ seconds: Int64, now: Date = Date()) -> String {
    let delta = max(0, Int64(now.timeIntervalSince1970) - seconds)
    if delta < 60 { return "just now" }
    if delta < 3600 { return "\(delta / 60) min ago" }
    if delta < 86_400 { return "\(delta / 3600) h ago" }
    return "\(delta / 86_400) days ago"
}

struct ApolloOverviewView: View {
    @ObservedObject var engine: SirsiEngine
    @Environment(\.snapshotMode) private var snapshotMode
    @State private var overview: ApolloOverview?
    @State private var readFailed = false

    init(engine: SirsiEngine, preloaded: ApolloOverview? = nil) {
        self.engine = engine
        _overview = State(initialValue: preloaded)
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 14) {
            if let overview {
                content(overview)
            } else if readFailed {
                Text("Pantheon could not ask Apollo for its status. It will try again in a few seconds.")
                    .sirsiFont(.subheadline).foregroundStyle(.orange)
            } else {
                ProgressView("Asking Apollo…")
            }
        }
        .padding(16)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(RoundedRectangle(cornerRadius: 12).fill(Color.primary.opacity(0.05)))
        .task(id: engine.workspaceVisible) {
            guard !snapshotMode, engine.workspaceVisible else { return }
            while !Task.isCancelled {
                await load()
                do { try await Task.sleep(nanoseconds: 5_000_000_000) } catch { return }
            }
        }
    }

    @MainActor private func load() async {
        let read = await SirsiEngine.runJSONRead(args: ["apollo", "overview", "--json"], timeoutSeconds: 12)
        guard !Task.isCancelled else { return }
        if read.exitStatus == 0, let decoded = try? JSONDecoder().decode(ApolloOverview.self, from: read.data) {
            overview = decoded
            readFailed = false
        } else {
            readFailed = true
        }
    }

    @ViewBuilder private func content(_ o: ApolloOverview) -> some View {
        HStack(alignment: .top, spacing: 10) {
            Circle().fill(o.running && o.advice == nil ? Color.green : Color.orange)
                .frame(width: 11, height: 11).padding(.top, 7)
            VStack(alignment: .leading, spacing: 4) {
                Text(o.headline).sirsiFont(.title3, weight: .bold)
                Text(o.advice ?? "Apollo answers questions with AI models that run on your own Macs. Nothing leaves your machines.")
                    .sirsiFont(.subheadline).foregroundStyle(o.advice == nil ? Color.secondary : .orange)
                    .fixedSize(horizontal: false, vertical: true)
            }
        }
        if o.running {
            ViewThatFits(in: .horizontal) {
                HStack(alignment: .top, spacing: 10) { tiles(o) }
                VStack(alignment: .leading, spacing: 10) { tiles(o) }
            }
            section("Modes this Mac can run") {
                ForEach(o.modes) { mode in
                    HStack(alignment: .firstTextBaseline, spacing: 8) {
                        Text(mode.name + (mode.default ? " (default)" : "")).sirsiFont(.subheadline, weight: .semibold)
                            .frame(width: 150, alignment: .leading)
                        Text(mode.detail + (mode.for.map { $0.isEmpty ? "" : " For " + $0.joined(separator: " and ") + " models." } ?? ""))
                            .sirsiFont(.caption).foregroundStyle(.secondary)
                    }
                }
            }
        }
        if !o.machines.isEmpty {
            section("Macs running Apollo") {
                ForEach(o.machines) { machine in machineRow(machine) }
            }
        }
        DisclosureGroup("Details") {
            VStack(alignment: .leading, spacing: 4) {
                if let model = o.defaultModel { detail("Default model ID", model.id) }
                detail("Apollo address", o.endpoint)
                ForEach((o.sources ?? [:]).sorted(by: { $0.key < $1.key }), id: \.key) { source in
                    detail("Source: " + source.key, source.value)
                }
                Text("Same data on the command line: sirsi apollo overview")
                    .sirsiFont(.caption, design: .monospaced).foregroundStyle(.secondary).textSelection(.enabled)
            }
            .padding(.top, 6)
        }
        .sirsiFont(.caption, weight: .semibold).tint(gold)
    }

    @ViewBuilder private func tiles(_ o: ApolloOverview) -> some View {
        tile("Installed version", o.version.map { "Apollo \($0)" } ?? "Unknown", nil)
        if let model = o.defaultModel {
            tile("Default model", model.name, model.variantNote)
        }
        if let answer = o.lastAnswer {
            let count = answer.answers ?? 1
            tile("Speed · last hour", String(format: "about %.0f tokens/s", answer.tokensPerSecond),
                 "Typical of \(count == 1 ? "1 answer" : "\(count) answers") in the last hour. Latest \(apolloAgo(answer.endedAt)): \(answer.model)\(answer.mode.flatMap { $0.isEmpty ? nil : ", \($0)" } ?? "")."
                    + (o.activeRequests > 0 ? " \(o.activeRequests) answering now." : ""))
        } else {
            tile("Speed · last hour", "No recent answers",
                 "Speed appears once Apollo writes a longer answer (about 25 words or more). Shorter answers are too quick to measure.")
        }
    }

    private func tile(_ title: String, _ value: String, _ note: String?) -> some View {
        VStack(alignment: .leading, spacing: 4) {
            Text(title).sirsiFont(.caption).foregroundStyle(.secondary)
            Text(value).sirsiFont(.headline, weight: .semibold)
            if let note { Text(note).sirsiFont(.caption).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true) }
        }
        .frame(maxWidth: .infinity, minHeight: 70, alignment: .topLeading)
        .padding(10)
        .background(RoundedRectangle(cornerRadius: 10).fill(Color.primary.opacity(0.05)))
    }

    private func section<Content: View>(_ title: String, @ViewBuilder _ content: () -> Content) -> some View {
        VStack(alignment: .leading, spacing: 7) {
            Text(title).sirsiFont(.headline)
            content()
        }
    }

    private func machineRow(_ m: ApolloOverview.Machine) -> some View {
        let healthy = m.online && m.serviceHealthy
        let memory = m.memoryGB.map { String(format: "%.0f GB", $0) }
        return HStack(alignment: .top, spacing: 8) {
            Circle().fill(healthy ? Color.green : Color.orange).frame(width: 8, height: 8).padding(.top, 6)
            VStack(alignment: .leading, spacing: 2) {
                Text(m.name).sirsiFont(.subheadline, weight: .semibold)
                Text([m.chip, memory, m.apolloVersion.map { "Apollo \($0)" },
                      healthy ? "working" : (m.online ? "Apollo service not healthy" : "offline")]
                        .compactMap { $0 }.joined(separator: " · "))
                    .sirsiFont(.caption).foregroundStyle(.secondary)
                if let deployments = m.deployments, !deployments.isEmpty {
                    Text("Set up: " + deployments.joined(separator: ", "))
                        .sirsiFont(.caption).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
                }
            }
        }
    }

    private func detail(_ key: String, _ value: String) -> some View {
        HStack(alignment: .firstTextBaseline, spacing: 6) {
            Text(key).sirsiFont(.caption).foregroundStyle(.secondary)
            Text(value).sirsiFont(.caption, design: .monospaced).textSelection(.enabled)
        }
    }
}
