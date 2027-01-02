import SwiftUI
import Foundation

struct MercuryNativeRoute: Hashable, Identifiable {
    let from: String
    let to: String
    let cables: [String]
    var id: String { "\(from)|\(to)" }
    var label: String { "\(from) → \(to) · \(cables.joined(separator: ", "))" }
}

// A route comes only from a current dashboard's reported paired links. The
// monitor still revalidates the actual cable graph before it accepts a run.
func mercuryNativeRoutes(_ dashboard: MercuryMonitorDashboard, eligibleNodes: Set<String>) -> [MercuryNativeRoute] {
    let valid = try! NSRegularExpression(pattern: #"^[A-Za-z0-9][A-Za-z0-9._-]{0,39}$"#)
    func token(_ s: String) -> Bool { valid.firstMatch(in: s, range: NSRange(s.startIndex..., in: s)) != nil }
    var pairs: [String: MercuryNativeRoute] = [:]
    for link in dashboard.links where link.state == "up" {
        guard let ends = link.ends, ends.count == 2, let a = ends[0], let b = ends[1],
              eligibleNodes.contains(a.node), eligibleNodes.contains(b.node), a.node != b.node,
              token(a.node), token(b.node), token(a.iface), token(b.iface) else { continue }
        for (from, to, cable) in [(a.node, b.node, a.iface), (b.node, a.node, b.iface)] {
            let key = "\(from)|\(to)"
            let previous = pairs[key]?.cables ?? []
            if !previous.contains(cable) {
                pairs[key] = MercuryNativeRoute(from: from, to: to, cables: (previous + [cable]).sorted())
            }
        }
    }
    return pairs.values.filter { $0.cables.count <= 8 }.sorted { $0.id < $1.id }
}

struct MercuryRunProposal: Equatable {
    let route: MercuryNativeRoute
    let seconds: Int
    let transport: String

    func stillMatches(route: MercuryNativeRoute?, seconds: Int, transport: String) -> Bool {
        self.route == route && self.seconds == seconds && self.transport == transport
    }
}

private struct MercuryStartReply: Decodable { let state: String; let message: String; let job_id: String? }

// Shared for the life of this app process so navigating away cannot create a
// second request while the first one is in flight or its outcome is unknown.
@MainActor final class MercuryNativeRunAction: ObservableObject {
    static let shared = MercuryNativeRunAction()
    @Published private(set) var starting = false
    @Published private(set) var uncertain = false
    @Published private(set) var message = ""
    @Published private(set) var acceptedID: String?
    private let run: ([String]) async -> SirsiEngine.JSONCommandRead

    init(run: @escaping ([String]) async -> SirsiEngine.JSONCommandRead = {
        await SirsiEngine.runJSONRead(args: $0, timeoutSeconds: 16)
    }) { self.run = run }

    func acknowledgeUnknown() { if !starting { uncertain = false; message = "" } }

    func start(_ route: MercuryNativeRoute, seconds: Int, transport: String) async {
        guard !starting, !uncertain else { return }
        starting = true
        message = "Sending run request…"
        defer { starting = false }
        var args = ["mercury", "start", "--from", route.from, "--to", route.to, "--seconds", String(seconds), "--transport", transport]
        for cable in route.cables { args += ["--cable", cable] }
        let read = await run(args)
        guard read.exitStatus == 0, !read.timedOut, read.launchError == nil,
              let reply = try? JSONDecoder().decode(MercuryStartReply.self, from: read.data) else {
            uncertain = true; message = "The request outcome is unknown. Check Mercury before trying again."; return
        }
        switch reply.state {
        case "accepted":
            guard let id = reply.job_id, !id.isEmpty, id.utf8.count <= 16,
                  id.utf8.allSatisfy({ (48...57).contains($0) || (97...122).contains($0) }) else {
                uncertain = true; message = "The request outcome is unknown. Check Mercury before trying again."; return
            }
            acceptedID = id
            message = "Mercury accepted run \(id); it may wait in the queue."
        case "refused": message = "Mercury refused the run. Refresh the route and check its availability."
        case "invalid": message = "The route or Mercury configuration is invalid. Refresh and check it."
        default: uncertain = true; message = "The request outcome is unknown. Check Mercury before trying again."
        }
    }
}

struct MercuryNativeRunView: View {
    @ObservedObject var monitor: MercuryMonitor
    @State private var selection = ""
    @State private var seconds = 60
    @State private var transport = "tcp"
    @State private var confirming = false
    @State private var proposal: MercuryRunProposal?
    @State private var localMessage = ""
    @StateObject private var action = MercuryNativeRunAction.shared

    private var routes: [MercuryNativeRoute] {
        guard monitor.error == nil, let p = monitor.projection, let d = p.snapshot,
              p.envelopeIsCurrent(readCompletedAt: monitor.readCompletedAt, elapsed: monitor.elapsedSinceRead()) else { return [] }
        let eligible = Set(d.nodes.filter { p.isCurrent($0, readCompletedAt: monitor.readCompletedAt, elapsed: monitor.elapsedSinceRead()) }.map(\.id))
        return mercuryNativeRoutes(d, eligibleNodes: eligible)
    }
    private var selected: MercuryNativeRoute? { routes.first { $0.id == selection } }

    var body: some View {
        VStack(alignment: .leading, spacing: 8) {
            Text("Start a Mercury run").sirsiFont(.headline)
            Text("Choose a reported cable route. Mercury checks it again and may queue the run behind current work.").sirsiFont(.caption)
            Picker("Route", selection: $selection) {
                Text("Choose a route").tag("")
                ForEach(routes) { route in Text(route.label).tag(route.id) }
            }
            HStack {
                Picker("Transport", selection: $transport) { Text("TCP").tag("tcp"); Text("RDMA").tag("rdma") }
                Picker("Duration", selection: $seconds) { Text("1 min").tag(60); Text("3 min").tag(180); Text("5 min").tag(300) }
                Button("Start run") {
                    if let route = selected {
                        localMessage = ""
                        proposal = MercuryRunProposal(route: route, seconds: seconds, transport: transport)
                        confirming = true
                    }
                }.disabled(action.starting || action.uncertain || selected == nil)
            }
            if routes.isEmpty { Text("No current paired route is available. Refresh Mercury and check the cables.").sirsiFont(.caption) }
            if !localMessage.isEmpty { Text(localMessage).sirsiFont(.caption) }
            if !action.message.isEmpty { Text(action.message).sirsiFont(.caption) }
            if let id = action.acceptedID {
                TimelineView(.periodic(from: .now, by: 1)) { _ in
                    let phase = monitor.projection?.reportedRunPhase(id: id, readSucceeded: monitor.error == nil,
                                                                     readCompletedAt: monitor.readCompletedAt, elapsed: monitor.elapsedSinceRead())
                    Text(phase.map { "Last confirmed accepted ID \(id): dashboard reported \($0). Report freshness and source are unverified." }
                         ?? "No matching status is available for last confirmed accepted ID \(id); this does not mean the run stopped.")
                        .sirsiFont(.caption)
                }
            }
            if action.uncertain { Button("I checked Mercury") { action.acknowledgeUnknown() }.sirsiFont(.caption) }
        }
        .confirmationDialog("Start this Mercury run?", isPresented: $confirming, titleVisibility: .visible) {
            Button("Start run") {
                guard let proposal, proposal.stillMatches(route: selected, seconds: seconds, transport: transport) else {
                    localMessage = "The route changed. Choose it again before starting."
                    return
                }
                Task { await action.start(proposal.route, seconds: proposal.seconds, transport: proposal.transport) }
            }
            Button("Cancel", role: .cancel) { }
        } message: { Text("\(proposal?.route.label ?? "Route unavailable") · \(proposal?.seconds ?? 0) seconds · \(proposal?.transport.uppercased() ?? ""). Mercury may queue this run.") }
    }

}
