import SwiftUI

// A plain sentence for the owner, with the raw error behind a closed "Details".
struct Notice: Equatable {
    // The kinds differ by icon shape and spoken label, not only by colour.
    enum Kind: CaseIterable {
        case done, failed, sentButOpen, unknown

        var symbol: String {
            switch self {
            case .done: "checkmark.seal.fill"
            case .failed: "exclamationmark.triangle.fill"
            case .sentButOpen: "info.circle.fill"
            case .unknown: "questionmark.circle.fill"
            }
        }

        var color: Color {
            switch self {
            case .done: .green
            case .failed: .orange
            case .sentButOpen: PantheonTheme.goldMuted
            case .unknown: .secondary
            }
        }

        var spokenLabel: String {
            switch self {
            case .done: "Done"
            case .failed: "Failed"
            case .sentButOpen: "Sent, but still open"
            case .unknown: "Not confirmed"
            }
        }
    }

    let kind: Kind
    let message: String
    var detail: String? = nil
}

struct PlainNotice: View {
    let notice: Notice
    @State var showDetails = false

    var body: some View {
        VStack(alignment: .leading, spacing: 6) {
            HStack(spacing: 6) {
                Image(systemName: notice.kind.symbol)
                    .foregroundStyle(notice.kind.color)
                    .accessibilityLabel(notice.kind.spokenLabel)
                Text(notice.message).sirsiFont(.caption)
                    .fixedSize(horizontal: false, vertical: true)
                    .textSelection(.enabled)
            }
            if let detail = notice.detail, !detail.isEmpty {
                DisclosureGroup(isExpanded: $showDetails) {
                    Text(detail).sirsiFont(10, design: .monospaced)
                        .fixedSize(horizontal: false, vertical: true)
                        .textSelection(.enabled)
                        .frame(maxWidth: .infinity, alignment: .leading)
                } label: {
                    Text("Details").sirsiFont(.caption2).foregroundStyle(.secondary)
                }
            }
        }
        .padding(8).frame(maxWidth: .infinity, alignment: .leading)
        .background(RoundedRectangle(cornerRadius: 7).fill(notice.kind.color.opacity(0.12)))
    }
}
