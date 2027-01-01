import SwiftUI

// The Horus repair does not own or recreate Ma'at's failure-memory store.
// This adapter exposes the existing typed inspection and first-use consent.
@MainActor final class HorusLivenessReadiness: ObservableObject {
    enum Stage: Equatable { case idle, inspecting, firstUse, ready, unavailable }
    @Published private(set) var stage: Stage = .idle
    @Published private(set) var message = "Inspect local failure memory before reviewing this repair."
    let memory: MaatDiagnosticRecordModel
    private let currentFinding: @MainActor () -> Bool
    private var generation = UUID()
    private var memoryGeneration: UUID?

    init(memory: MaatDiagnosticRecordModel, currentFinding: @escaping @MainActor () -> Bool) {
        self.memory = memory
        self.currentFinding = currentFinding
    }

    func inspect() async {
        guard stage != .inspecting else { return }
        guard !memory.busy, currentFinding(), !Task.isCancelled else {
            stage = .unavailable; message = "The finding or local memory is unavailable. Review it again; no repair was started."
            return
        }
        generation = UUID(); let token = generation
        memoryGeneration = nil
        stage = .inspecting; message = "Inspecting local failure memory. No repair is running."
        let status = await memory.inspectForManagedAction()
        guard token == generation, !Task.isCancelled else { return }
        guard currentFinding() else {
            stage = .unavailable; message = "The finding changed. Review the current finding; no repair was started."
            return
        }
        guard let status else {
            stage = .unavailable; message = "Local failure memory could not be verified. Inspect Ma'at recovery before retrying; no repair was started."
            return
        }
        memoryGeneration = memory.inspectionGeneration
        // The CLI checks journal readiness for first use only; an initialized
        // store reports "unknown" here and the repair owns its full preflight.
        if status.state == "ready", ["ready", "unknown"].contains(status.journalReadiness ?? ""), status.debtEvidenceComplete,
           let id = status.storeUUID, MaatDiagnosticWire.uuid(id),
           !status.incompleteAttempt, !status.projectionDebt, status.preparedPreflight == nil,
           status.receiptRecoveryError == nil {
            stage = .ready
            message = "Local failure memory was inspected. Review and confirm the liveness-watch repair separately; Ma'at will run its own preflight."
        } else if status.storeUUID == nil, status.debtEvidenceComplete, memory.approval(.initialize) != nil {
            stage = .firstUse
            message = "Local failure memory has not been created. Review first-use initialization; no incidents will be imported."
        } else {
            stage = .unavailable
            let state = String(SirsiEngine.stripANSI(status.state).prefix(80))
            let journal = String(SirsiEngine.stripANSI(status.journalReadiness ?? "unknown").prefix(80))
            let detail = status.detail.map { " " + String(SirsiEngine.stripANSI($0).prefix(300)) } ?? ""
            message = "Local failure memory: \(state); journal: \(journal).\(detail) Inspect Ma'at recovery; no initialization or repair was started."
        }
    }

    var initializationApproval: MaatDiagnosticRecordModel.Approval? {
        guard stage == .firstUse, currentFinding(), memoryGeneration == memory.inspectionGeneration else { return nil }
        return memory.approval(.initialize)
    }

    func initialize(_ approval: MaatDiagnosticRecordModel.Approval) async {
        guard initializationApproval == approval, !Task.isCancelled else {
            stage = .unavailable; message = "The finding or memory changed. Inspect again; initialization was not submitted."
            return
        }
        generation = UUID(); let token = generation
        stage = .inspecting; message = "Initializing local failure memory after confirmation. No repair is running."
        let ok = await memory.confirm(approval, authorizeInitialization: { self.currentFinding() })
        guard token == generation, !Task.isCancelled else { return }
        stage = .unavailable
        message = ok
            ? "Local failure memory was initialized and verified. Inspect again, then separately review the repair."
            : (memory.message ?? "Initialization is unverified. Inspect local memory before any other action; it will not be replayed.")
    }

    var canReviewRepair: Bool {
        stage == .ready && currentFinding() && !memory.busy && memoryGeneration == memory.inspectionGeneration
    }
    var readyGeneration: UUID? { canReviewRepair ? memoryGeneration : nil }
    func cancel() {
        generation = UUID(); if stage == .inspecting { memory.cancel() }; stage = .unavailable
        message = "Canceled. If initialization was submitted, its outcome may be unknown; inspect local memory before another action. No repair was replayed."
    }
}

@MainActor struct HorusLivenessReadinessView: View {
    @Environment(\.dismiss) private var dismiss
    @StateObject private var review: HorusLivenessReadiness
    @ObservedObject private var memory: MaatDiagnosticRecordModel
    @ObservedObject private var engine: SirsiEngine
    @State private var approval: MaatDiagnosticRecordModel.Approval?
    @State private var confirming = false
    let onReviewRepair: (UUID) -> Void

    init(engine: SirsiEngine, memory: MaatDiagnosticRecordModel, currentFinding: @escaping @MainActor () -> Bool,
         onReviewRepair: @escaping (UUID) -> Void) {
        _review = StateObject(wrappedValue: HorusLivenessReadiness(memory: memory, currentFinding: currentFinding))
        _memory = ObservedObject(wrappedValue: memory)
        _engine = ObservedObject(wrappedValue: engine)
        self.onReviewRepair = onReviewRepair
    }

    var body: some View {
        ScrollView {
          VStack(alignment: .leading, spacing: 14) {
            Text("Review liveness-watch repair").sirsiFont(.headline)
            Text(review.message).sirsiFont(.callout).fixedSize(horizontal: false, vertical: true)
            if review.stage == .inspecting { ProgressView("Inspecting local memory…") }
            if review.initializationApproval != nil {
                Button("Review first-use initialization") {
                    approval = review.initializationApproval; confirming = approval != nil
                }.buttonStyle(.bordered)
            }
            if review.stage != .inspecting {
                Button("Inspect local memory again") { Task { await review.inspect() } }.buttonStyle(.bordered)
            }
            if review.stage == .unavailable {
                DisclosureGroup("Inspect Ma'at recovery") {
                    MaatWorkspaceMemoryEntry(model: engine.maatCaseOperations.preparedPreflightRecovery, engine: engine)
                }
            }
            HStack {
                Button("Cancel") { review.cancel(); dismiss() }.keyboardShortcut(.cancelAction)
                Spacer()
                Button("Review repair") {
                    if let generation = review.readyGeneration { onReviewRepair(generation) }
                }.buttonStyle(.borderedProminent)
                    .disabled(!review.canReviewRepair)
            }
          }.padding(20).frame(maxWidth: .infinity, alignment: .leading)
        }
        .frame(minWidth: 420, maxHeight: 650)
        .task { await review.inspect() }
        .onDisappear { if review.stage == .inspecting { review.cancel() } }
        .confirmationDialog("Initialize local failure memory?", isPresented: $confirming, titleVisibility: .visible) {
            Button("Initialize local memory") {
                let captured = approval; approval = nil
                if let captured { Task { await review.initialize(captured) } }
            }
            Button("Cancel", role: .cancel) { approval = nil }
        } message: {
            Text("Create private failure memory only if it is still genuinely uninitialized. No incidents are imported. This does not repair liveness-watch; a separate review and confirmation are required.")
        }
    }
}
