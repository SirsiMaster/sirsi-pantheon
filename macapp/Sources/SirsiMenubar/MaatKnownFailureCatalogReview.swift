import SwiftUI

// A comparison is deliberately read-only: it neither promotes a proposal nor
// asserts that a matching ID or text means two failure patterns are equivalent.
struct MaatKnownFailureCatalogReview: View {
    let proposal: MaatKnownFailureProposal
    @Environment(\.dismiss) private var dismiss
    @State private var catalog: Catalog?
    @State private var loading = true
    @State private var query = ""

    struct Catalog: Decodable {
        struct Entry: Decodable, Identifiable {
            let id: String
            let title: String
            let signature: String
            let cause: String
            let status: String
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
        return catalog
    }

    private var visibleEntries: [Catalog.Entry] {
        guard let catalog else { return [] }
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
            Text(proposal.cause).textSelection(.enabled)
            Text("Proposed signature: \(proposal.signature)")
                .sirsiFont(.caption, design: .monospaced).textSelection(.enabled)
            Text("Compare this local proposal with the installed catalog. Matching text or IDs do not prove equivalent failures. Review does not promote or alter a rule.")
                .sirsiFont(.caption).foregroundStyle(.secondary)
            if loading {
                ProgressView("Reading the installed catalog…")
            } else if let catalog {
                Text(proposal.catalogSHA256 == catalog.catalogSHA256 ?
                     "Proposal recorded against this catalog" : "Catalog has changed since this proposal was recorded")
                    .sirsiFont(.caption, weight: .semibold)
                TextField("Filter catalog by ID, title, signature or cause", text: $query)
                List(visibleEntries) { entry in
                    VStack(alignment: .leading, spacing: 4) {
                        Text(entry.title.isEmpty ? entry.id : entry.title).sirsiFont(.subheadline, weight: .semibold)
                        Text("\(entry.id) · \(entry.status)").sirsiFont(.caption)
                        Text(entry.cause).sirsiFont(.caption)
                        Text("Signature: \(entry.signature)").sirsiFont(.caption, design: .monospaced).textSelection(.enabled)
                    }
                }
                if visibleEntries.isEmpty { Text("No catalog entries match this filter.").sirsiFont(.caption) }
            } else {
                Text("The installed catalog could not be read. No review or promotion has been recorded.")
                    .foregroundStyle(.secondary)
                Button("Try again") { Task { await load() } }
            }
        }
        .padding(20).frame(minWidth: 600, minHeight: 500)
        .task { await load() }
    }

    @MainActor private func load() async {
        loading = true
        let result = await SirsiEngine.runJSONRead(args: ["maat", "known-failures", "list", "--json"])
        guard !Task.isCancelled else { loading = false; return }
        catalog = Self.decode(result)
        loading = false
    }
}
