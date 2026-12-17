import Foundation

// A project selection and request generation fence asynchronous UI results.
// The CLI's review digest independently binds the recorded observation.
struct MaatReleaseReviewBinding {
    struct Ticket: Equatable {
        let generation: UInt64
        let root: String
    }

    private(set) var generation: UInt64 = 0
    private(set) var notice: String?

    mutating func invalidate() { generation &+= 1; notice = nil }
    mutating func setNotice(_ value: String?) { notice = value }
    func visibleNotice(retainedVerified: Bool) -> String? { retainedVerified ? notice : nil }

    mutating func begin(root: String) -> Ticket {
        invalidate()
        return Ticket(generation: generation, root: Self.canonical(root))
    }

    func isCurrent(_ ticket: Ticket, selectedRoot: String?) -> Bool {
        guard let selectedRoot else { return false }
        return ticket.generation == generation && ticket.root == Self.canonical(selectedRoot)
    }

    func mayPresent(_ ticket: Ticket, selectedRoot: String?, attemptRoot: String, attemptDigest: String, reviewDigest: String) -> Bool {
        isCurrent(ticket, selectedRoot: selectedRoot) && ticket.root == attemptRoot && attemptDigest == reviewDigest
    }

    static func canonical(_ path: String) -> String {
        URL(fileURLWithPath: path).standardizedFileURL.resolvingSymlinksInPath().path
    }

    static func validDigest(_ digest: String) -> Bool {
        guard digest.hasPrefix("sha256="), digest.utf8.count == 71 else { return false }
        return digest.dropFirst(7).utf8.allSatisfy { (48...57).contains($0) || (97...102).contains($0) }
    }
}
