import Foundation
import Combine

private func canonicalGhostPath(_ path: String) -> Bool {
    guard path.hasPrefix("/"), path != "/", path.utf8.count <= 8192,
          !path.unicodeScalars.contains(where: { CharacterSet.controlCharacters.contains($0) || $0.properties.generalCategory == .format }) else { return false }
    return path.split(separator: "/", omittingEmptySubsequences: false).dropFirst().allSatisfy { !$0.isEmpty && $0 != "." && $0 != ".." }
}

struct GhostReviewApproval: Equatable {
    let reviewID: String

    static func prepare(_ report: GhostReport?) -> GhostReviewApproval? {
        guard let report, let id = report.reviewID, id.utf8.count == 64,
              id.utf8.allSatisfy({ (48...57).contains($0) || (97...102).contains($0) }),
              report.ghostCount == report.ghosts.count, report.ghostCount <= 1024 else { return nil }
        var paths = Set<String>()
        var groups = Set<String>()
        var count = report.ghosts.count
        for ghost in report.ghosts {
            guard !ghost.id.isEmpty, groups.insert(ghost.id).inserted,
                  ghost.totalSizeBytes >= 0, ghost.totalFiles >= 0 else { return nil }
            count += ghost.residuals.count
            guard count <= 1024 else { return nil }
            for residual in ghost.residuals {
                guard canonicalGhostPath(residual.path), residual.sizeBytes >= 0,
                      paths.insert(residual.path).inserted else { return nil }
                guard let members = residual.members else { return nil }
                for member in members {
                    count += 1
                    guard count <= 1024, canonicalGhostPath(member), member.hasPrefix(residual.path + "/"),
                          paths.insert(member).inserted else { return nil }
                }
            }
        }
        guard !paths.isEmpty else { return nil }
        return GhostReviewApproval(reviewID: id)
    }

    var args: [String] { ["ghosts", "clean", "--confirm", "--review-id", reviewID, "--json"] }
}

func decodeGhostReport(_ read: SirsiEngine.JSONCommandRead) -> GhostReport? {
    guard read.exitStatus == 0, !read.timedOut, read.launchError == nil, !read.childExitUnknown,
          let text = String(data: read.data, encoding: .utf8), let start = text.firstIndex(of: "{") else { return nil }
    return try? JSONDecoder().decode(GhostReport.self, from: Data(text[start...].utf8))
}

func ghostReviewChangedNotice(_ receipt: CommandExecution) -> Notice? {
    guard receipt.complete, receipt.exitCode != 0,
          receipt.stderr.contains("ghost review changed; no cleanup attempted; refresh and review again") else { return nil }
    return Notice(kind: .failed, message: "The findings changed. This cleanup moved nothing; review the refreshed list.")
}

@MainActor func ghostCleanupNotice(_ receipt: CommandExecution) -> Notice {
    if let changed = ghostReviewChangedNotice(receipt) { return changed }
    let result = SirsiEngine.cleanupNotice(receipt)
    if result.kind == .failed {
        return Notice(kind: .failed, message: "Cleanup did not finish. Inspect details and rescan before retrying.", detail: result.detail)
    }
    return result
}

typealias GhostCleanupCapture = @MainActor ([String], @escaping @Sendable () -> Void) async -> CommandExecution

// Process-local only: a restarted app, a separate CLI or descendants are not
// fenced. Keep an unknown child fenced until its own late-exit callback.
@MainActor final class GhostCleanupCoordinator: ObservableObject {
    static let shared = GhostCleanupCoordinator()
    static let blockedMessage = "An earlier ghost cleanup may still be running. Wait for its exit; before restarting the app or using the CLI, verify that it has exited."
    private enum State { case idle, running(UUID), unknown(UUID) }
    private var state: State = .idle
    private var observed = false
    @Published private(set) var blocked = false
    @Published private(set) var exitGeneration = 0

    func apply(_ approval: GhostReviewApproval, capture: GhostCleanupCapture? = nil) async -> CommandExecution? {
        guard !blocked else { return nil }
        let id = UUID()
        state = .running(id); observed = false; blocked = true
        let lateExit: @Sendable () -> Void = { [weak self] in
            Task { @MainActor in self?.didExit(id) }
        }
        let result: CommandExecution
        if let capture { result = await capture(approval.args, lateExit) }
        else { result = await SirsiEngine.runCaptured(args: approval.args, timeout: 12, lateExit: lateExit) }
        if case .running(let current) = state, current == id {
            if result.childState == .exitUnknown && !observed { state = .unknown(id) }
            else { state = .idle; blocked = false }
        }
        return result
    }

    private func didExit(_ id: UUID) {
        switch state {
        case .running(let current) where current == id: observed = true
        case .unknown(let current) where current == id:
            state = .idle; blocked = false; exitGeneration += 1
        default: break
        }
    }
}
