import SwiftUI

// A comparison is deliberately read-only: it neither promotes a proposal nor
// asserts that a matching ID or text means two failure patterns are equivalent.
struct MaatKnownFailureCatalogReview: View {
    let proposal: MaatKnownFailureProposal
    @Environment(\.dismiss) private var dismiss
    @StateObject private var model = MaatKnownFailureCatalogModel()
    @State private var reload = 0
    @State private var query = ""

    struct Catalog: Decodable {
        struct Entry: Decodable, Identifiable {
            struct Fix: Decodable {
                let text: String
                let fixedIn: String
                let ref: String
                enum CodingKeys: String, CodingKey { case text, ref; case fixedIn = "fixed_in" }
            }
            struct Guard: Decodable { let kind: String; let ref: String }
            let id: String
            let title: String
            let signature: String
            let cause: String
            let status: String
            let fix: Fix?
            let guardRecord: Guard?
            enum CodingKeys: String, CodingKey {
                case id, title, signature, cause, status, fix
                case guardRecord = "guard"
            }
        }
        let schema: String
        let catalogSHA256: String
        let entries: [Entry]
        enum CodingKeys: String, CodingKey {
            case schema, entries
            case catalogSHA256 = "catalog_sha256"
        }
    }

    static func decode(_ result: SirsiEngine.JSONCommandRead) -> Catalog? {
        guard result.exitStatus == 0, !result.timedOut, !result.childExitUnknown,
              result.launchError == nil,
              let catalog = try? JSONDecoder().decode(Catalog.self, from: result.data),
              catalog.schema == "sirsi.maat.known-failures.v1",
              catalog.catalogSHA256.count == 64,
              catalog.catalogSHA256.utf8.allSatisfy({ (48...57).contains($0) || (97...102).contains($0) })
        else { return nil }
        var ids = Set<String>()
        for entry in catalog.entries {
            guard !entry.id.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty,
                  !entry.signature.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty,
                  !entry.cause.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty,
                  ["open", "resolved"].contains(entry.status), ids.insert(entry.id).inserted
            else { return nil }
            if entry.status == "resolved" {
                guard let fix = entry.fix, let guardRecord = entry.guardRecord,
                      !fix.text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty,
                      !fix.fixedIn.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty,
                      ["test", "script", "cross-repo-script"].contains(guardRecord.kind),
                      !guardRecord.ref.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
                else { return nil }
            }
        }
        return catalog
    }

    static func identityLabel(_ proposal: MaatKnownFailureProposal) -> String { "ID: \(proposal.id)" }

    private var visibleEntries: [Catalog.Entry] {
        guard let catalog = model.catalog else { return [] }
        let term = query.trimmingCharacters(in: .whitespacesAndNewlines)
        if term.isEmpty { return catalog.entries }
        return catalog.entries.filter { entry in
            [entry.id, entry.title, entry.signature, entry.cause].contains {
                $0.localizedCaseInsensitiveContains(term)
            }
        }
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            HStack {
                Text("Review known-failure proposal").sirsiFont(.title3, weight: .bold)
                Spacer()
                Button("Close") { dismiss() }
            }
            Text(proposal.titleOrID).sirsiFont(.headline)
            Text(Self.identityLabel(proposal)).sirsiFont(.caption).textSelection(.enabled)
            Text(proposal.cause).textSelection(.enabled)
            Text("Proposed signature: \(proposal.signature)")
                .sirsiFont(.caption, design: .monospaced).textSelection(.enabled)
            Text("Compare this local proposal with the installed catalog. Matching text or IDs do not prove equivalent failures. Review does not promote or alter a rule.")
                .sirsiFont(.caption).foregroundStyle(.secondary)
            if model.loading {
                ProgressView("Reading the installed catalog…")
            } else if let catalog = model.catalog {
                Text(proposal.catalogSHA256 == catalog.catalogSHA256 ?
                     "Proposal recorded against this catalog" : "Catalog has changed since this proposal was recorded")
                    .sirsiFont(.caption, weight: .semibold)
                TextField("Filter catalog by ID, title, signature or cause", text: $query)
                List(visibleEntries) { entry in
                    VStack(alignment: .leading, spacing: 4) {
                        Text(entry.title.isEmpty ? entry.id : entry.title).sirsiFont(.subheadline, weight: .semibold)
                        Text("\(entry.id) · \(entry.status)").sirsiFont(.caption)
                        if entry.id == proposal.id { Text("Same ID as proposal — compare the evidence.").sirsiFont(.caption, weight: .semibold) }
                        Text(entry.cause).sirsiFont(.caption)
                        Text("Signature: \(entry.signature)").sirsiFont(.caption, design: .monospaced).textSelection(.enabled)
                        if entry.status == "resolved", let fix = entry.fix, let guardRecord = entry.guardRecord {
                            Text("Fix (\(fix.fixedIn)): \(fix.text)").sirsiFont(.caption)
                            Text("Guard: \(guardRecord.ref)").sirsiFont(.caption, design: .monospaced).textSelection(.enabled)
                            if !fix.ref.isEmpty { Text("Reference: \(fix.ref)").sirsiFont(.caption).textSelection(.enabled) }
                        }
                    }
                }
                if visibleEntries.isEmpty { Text("No catalog entries match this filter.").sirsiFont(.caption) }
            } else {
                Text("The installed catalog could not be read. This comparison did not record a review or promotion.")
                    .foregroundStyle(.secondary)
                Button("Try again") { model.invalidate(); reload &+= 1 }
            }
        }
        .padding(20).frame(minWidth: 600, minHeight: 500)
        .task(id: reload) { await load() }
        .onDisappear { model.invalidate() }
    }

    @MainActor private func load() async {
        let generation = model.begin()
        let result = await SirsiEngine.runJSONRead(args: ["maat", "known-failures", "list", "--json"])
        model.finish(generation, result: result, cancelled: Task.isCancelled)
    }
}

@MainActor final class MaatKnownFailureCatalogModel: ObservableObject {
    @Published private(set) var catalog: MaatKnownFailureCatalogReview.Catalog?
    @Published private(set) var loading = true
    private var generation: UInt64 = 0

    func begin() -> UInt64 {
        generation &+= 1
        loading = true
        return generation
    }
    func invalidate() { generation &+= 1 }
    func finish(_ token: UInt64, result: SirsiEngine.JSONCommandRead, cancelled: Bool) {
        guard token == generation, !cancelled else { return }
        catalog = MaatKnownFailureCatalogReview.decode(result)
        loading = false
    }
}
