import XCTest
import Darwin
@testable import SirsiMenubar

private actor MaatLaunchdHistoryGate {
    private var didSuspend = false
    private var releaseContinuation: CheckedContinuation<Void, Never>?
    private var enteredContinuation: CheckedContinuation<Void, Never>?

    func pause() async {
        await withCheckedContinuation { continuation in
            didSuspend = true
            enteredContinuation?.resume()
            enteredContinuation = nil
            releaseContinuation = continuation
        }
    }

    func waitUntilSuspended() async {
        guard !didSuspend else { return }
        await withCheckedContinuation { enteredContinuation = $0 }
    }

    func resume() {
        releaseContinuation?.resume()
        releaseContinuation = nil
    }
}

private actor MaatLaunchdStaleBindingProbe {
    private var currentBinding: String
    private var submittedArguments: [String]?
    private var refusedStaleBinding = false
    private var actuatorCalls = 0

    init(currentBinding: String) { self.currentBinding = currentBinding }

    func replaceCurrentBinding(_ binding: String) { currentBinding = binding }

    func submit(_ arguments: [String]) -> Bool {
        submittedArguments = arguments
        guard let index = arguments.firstIndex(of: "--preview-binding"), arguments.indices.contains(index + 1),
              arguments[index + 1] == currentBinding else {
            refusedStaleBinding = true
            return false
        }
        actuatorCalls += 1
        return true
    }

    func snapshot() -> (arguments: [String]?, refused: Bool, actuatorCalls: Int) {
        (submittedArguments, refusedStaleBinding, actuatorCalls)
    }
}

final class CoreContractsTests: XCTestCase {
    func testPeriodicMemoryVitalsRequestsSummaryAndDecodesEmptyTop() throws {
        XCTAssertEqual(SirsiEngine.vitalsReadArguments, ["vitals", "--summary", "--json"])
        let raw = #"{"total_bytes":51539607552,"used_bytes":34359738368,"free_bytes":17179869184,"swap_used_bytes":42,"pressure":"normal","pressure_source":"fixture","top":[]}"#
        let read = try JSONDecoder().decode(MemoryVitals.self, from: Data(raw.utf8))
        XCTAssertEqual(read.usedBytes, 34359738368)
        XCTAssertEqual(read.swapUsedBytes, 42)
        XCTAssertEqual(read.top?.count, 0)
    }

    func testStackLabReportTreatsNullCollectionsAsAnEmptyTypedReport() {
        let raw = #"""
        {"roster":["stacklab.wing.maat"],"findings":null}
        """#

        let report = StackLabReport.decode(Data(raw.utf8))

        XCTAssertEqual(report?.roster, ["stacklab.wing.maat"])
        XCTAssertEqual(report?.findings.count, 0)
        XCTAssertEqual(report?.unknown.count, 0)
        XCTAssertEqual(report?.clean, true)
    }

    func testStackLabReadFailureExplainsTheRealRecoveryBoundary() {
        let timedOut = SirsiEngine.JSONCommandRead(data: Data(), exitStatus: nil, timedOut: true, launchError: nil)
        XCTAssertTrue(StackLabReadFailure.message(for: timedOut).contains("20 seconds"))

        let empty = SirsiEngine.JSONCommandRead(data: Data(), exitStatus: 1, timedOut: false, launchError: nil)
        XCTAssertTrue(StackLabReadFailure.message(for: empty).contains("exit 1"))
    }

    func testStackLabMissingGitHubCLIDiagnosticStaysUnknownWithStaticGuidance() {
        let raw = #"{"diagnostic":{"code":"missing_gh"}}"#
        let read = SirsiEngine.JSONCommandRead(data: Data(raw.utf8), exitStatus: 1, timedOut: false, launchError: nil)

        XCTAssertNil(StackLabReport.decode(read.data))
        let guidance = StackLabReadFailure.message(for: read)
        XCTAssertTrue(guidance.contains("brew install gh"))
        XCTAssertTrue(guidance.contains("No registry result was inferred"))
    }

    func testStackLabUnknownAndMalformedDiagnosticsNeverDecodeAsCleanReports() {
        let payloads = [
            #"{"diagnostic":{"code":"future_error"},"roster":[]}"#,
            #"{"diagnostic":{"code":null}}"#,
            #"{"diagnostic":null,"roster":[]}"#,
            #"{"diagnostic":{"detail":"bad"}}"#,
        ]

        for raw in payloads {
            let data = Data(raw.utf8)
            XCTAssertNil(StackLabReport.decode(data), "diagnostic payload became a report: \(raw)")
            let read = SirsiEngine.JSONCommandRead(data: data, exitStatus: 1, timedOut: false, launchError: nil)
            XCTAssertTrue(StackLabReadFailure.message(for: read).contains("did not infer a registry result"))
        }
    }

    func testFleetWorkspaceMetadataDescribesWorkerLanesNotMachineInventory() {
        let fleet = PantheonWorkspace.fleet
        XCTAssertEqual(fleet.detail, "Worker lanes, task progress, and supervision states")
        XCTAssertEqual(fleet.title, "Fleet")
        XCTAssertEqual(fleet.symbol, "desktopcomputer")
        for query in ["worker", "task"] {
            XCTAssertTrue(fleet.matches(query))
            XCTAssertTrue(PantheonWorkspace.matching(query).contains(fleet))
        }
        XCTAssertFalse(fleet.detail.localizedCaseInsensitiveContains("machine"))
        XCTAssertFalse(fleet.matches("connected machines"))
        XCTAssertFalse(PantheonWorkspace.matching("connected machines").contains(fleet))
    }

    func testFleetStatePresentationCoversCanonicalSixStatesAndUnknown() {
        let cases: [(String, String)] = [
            ("WORKING", "WORKING"),
            ("ASSIGNED", "ASSIGNED"),
            ("IDLE_WITH_WORK", "IDLE — WORK WAITING"),
            ("BLOCKED", "BLOCKED"),
            ("UNROUTABLE", "UNROUTABLE"),
            ("COMPLETE", "COMPLETE"),
            ("new_router_state", "UNKNOWN — REVIEW"),
        ]

        for (state, expected) in cases {
            XCTAssertEqual(FleetStatePresentation.label(state), expected, "state \\(state)")
        }
        // Older routers remain readable, but the app never maps an unknown
        // state to the old, incorrect "stopped" label.
        XCTAssertEqual(FleetStatePresentation.label("working"), "WORKING")
        XCTAssertEqual(FleetStatePresentation.label("stopped"), "UNKNOWN — REVIEW")
    }

    func testFleetUsesBoundedDirectRaProducerInsteadOfStartingTheDashboardServer() {
        XCTAssertEqual(SirsiEngine.fleetReadArgs, ["router", "fleet", "--json"])
        XCTAssertEqual(SirsiEngine.fleetReadTimeoutSeconds, 20)
        XCTAssertFalse(SirsiEngine.fleetReadArgs.contains("board-serve"))
    }

    func testKnownFailureProposalDecodesTheTypedLocalReviewQueue() throws {
        let raw = #"""
        [{
          "schema":"sirsi.maat.known-failure-proposal.v1",
          "id":"catalog-root-missing",
          "title":"Catalog root missing",
          "signature":"catalog missing",
          "cause":"an ambient checkout is incomplete",
          "status":"proposed",
          "created_at_utc":"2026-10-05T20:00:00Z",
          "catalog_sha256":"e8a1b1a1e295f3ff02eef4342d4bd315555960d561458687c8ee1be034b2b178",
          "catalog_relation":"historical"
        }]
        """#

        let proposals = MaatKnownFailureProposalsView.decode(raw)

        XCTAssertEqual(proposals?.count, 1)
        XCTAssertEqual(proposals?.first?.id, "catalog-root-missing")
        XCTAssertEqual(proposals?.first?.titleOrID, "Catalog root missing")
        XCTAssertEqual(proposals?.first?.catalogRelationLabel,
                       "Recorded against a prior catalog · review against current catalog")
    }

    func testKnownFailureProposalWithoutCatalogProjectionIsNotLabeledCurrent() throws {
        let raw = #"[{"schema":"sirsi.maat.known-failure-proposal.v1","id":"legacy","signature":"x","cause":"y","status":"proposed","created_at_utc":"2026-10-05T20:00:00Z","catalog_sha256":"e8a1b1a1e295f3ff02eef4342d4bd315555960d561458687c8ee1be034b2b178"}]"#

        let proposal = try XCTUnwrap(MaatKnownFailureProposalsView.decode(raw)?.first)

        XCTAssertNil(proposal.catalogRelation)
        XCTAssertEqual(proposal.catalogRelationLabel, "Catalog generation unavailable")
    }

    func testKnownFailureProposalCurrentProjectionLabelsCurrent() throws {
        let raw = #"[{"schema":"sirsi.maat.known-failure-proposal.v1","id":"current","signature":"x","cause":"y","status":"proposed","created_at_utc":"2026-10-30T12:00:00Z","catalog_sha256":"80145ab40c50d156607fc3155e7840f194398f7674d42f7bdc39b553586473d8","catalog_relation":"current"}]"#

        let proposal = try XCTUnwrap(MaatKnownFailureProposalsView.decode(raw)?.first)

        XCTAssertEqual(proposal.catalogRelationLabel, "Recorded against the current known-failure catalog")
    }

    func testActivityResolutionAlwaysClosesAnAmbiguousOrFailedOutcome() {
        XCTAssertEqual(activityResolution(for: "applied"), .resolved)
        XCTAssertEqual(activityResolution(for: "The command exited successfully, but returned no readable structured result. No repair is claimed."), .evidenceOnly)
        XCTAssertEqual(activityResolution(for: "registry-police: exit status 1"), .maatReview)
        XCTAssertEqual(activityResolution(for: "Error: evidence unavailable"), .maatReview)
    }

    func testLegacyActivityUnknownReceiptHeadersAndInterruptedOutcomesNeedEvidenceReview() {
        for result in [
            "STDOUT:",
            "STDERR:",
            "STDOUT:\n\nSTDERR:\n\nExit status: 0",
            "Capture deadline expired; execution outcome is not confirmed.",
            "Cancelled; execution outcome is not confirmed.",
            "Output exceeded the shared 4 MiB capture budget; execution outcome is not confirmed.",
            "Owned child exit is unknown.",
            "The command exited successfully, but returned no readable structured result. No repair is claimed.",
        ] {
            XCTAssertEqual(activityResolution(for: result), .evidenceOnly, result)
        }
        XCTAssertEqual(activityResolution(for: "Flushed inactive caches."), .resolved)
    }

    func testCapturedRepairActivityRequiresClosedTypedCompletion() {
        func receipt(_ stdout: String, exitCode: Int32? = 0, complete: Bool = true,
                     statusFlags: (timedOut: Bool, cancelled: Bool, overflow: Bool) = (false, false, false),
                     childState: OwnedCommandState = .exitConfirmed) -> CommandExecution {
            CommandExecution(stdout: Data(stdout.utf8), exitCode: exitCode,
                timedOut: statusFlags.timedOut, cancelled: statusFlags.cancelled,
                overflow: statusFlags.overflow,
                childState: complete ? childState : .exitUnknown)
        }
        func report(status: String?, summary: String = "Flushed caches successfully.", errors: [String] = []) -> String {
            let encodedStatus = status.map { "\"status\":\"\($0)\"," } ?? ""
            let encodedErrors = errors.map { "\"\($0)\"" }.joined(separator: ",")
            return "{\"summary\":\"\(summary)\",\"evidence\":[],\"next_actions\":[],\(encodedStatus)\"errors\":[\(encodedErrors)]}"
        }
        let cases: [(String, CommandExecution, ActivityResolution)] = [
            ("structured ok", receipt(report(status: "ok")), .resolved),
            ("producer success", receipt(report(status: "success")), .resolved),
            ("typed error", receipt(report(status: "error", errors: ["admin authorization failed"])), .maatReview),
            ("typed skipped", receipt(report(status: "skipped")), .maatReview),
            ("preview is not completion", receipt(report(status: "preview")), .evidenceOnly),
            ("future status with success prose", receipt(report(status: "future-status")), .evidenceOnly),
            ("no structured status with success prose", receipt(report(status: nil)), .evidenceOnly),
            ("cancelled", receipt(report(status: nil), exitCode: nil,
                statusFlags: (false, true, false), childState: .exitUnknown), .evidenceOnly),
            ("timed out", receipt(report(status: nil), exitCode: nil,
                statusFlags: (true, false, false), childState: .exitUnknown), .evidenceOnly),
            ("unknown child exit", receipt(report(status: nil), exitCode: nil,
                childState: .exitUnknown), .evidenceOnly),
            ("nonzero exit", receipt(report(status: "ok"), exitCode: 7), .maatReview),
            ("empty output", receipt(""), .evidenceOnly),
            ("incomplete success-looking capture", receipt(report(status: "success"), complete: false,
                statusFlags: (false, false, true)), .evidenceOnly),
        ]

        for (name, command, expected) in cases {
            let captured = capturedRepairActivity(command)
            XCTAssertEqual(captured.resolution, expected, name)
        }
    }

    func testCapturedRepairRetainsSummaryExitAndBoundedUTF8Receipt() {
        let json = #"{"summary":"Flushed inactive caches; pressure now normal.","evidence":[],"next_actions":[],"status":"ok","errors":[]}"#
        let complete = capturedRepairActivity(CommandExecution(stdout: Data(json.utf8), exitCode: 0,
            childState: .exitConfirmed))
        XCTAssertTrue(complete.evidence.contains("Flushed inactive caches; pressure now normal."))
        XCTAssertTrue(complete.evidence.contains("Exit status: 0"))
        XCTAssertNotEqual(complete.evidence, "STDOUT:")
        XCTAssertEqual(activityResolution(for: complete.evidence, executionOutcome: complete.outcome), .resolved)

        let largeJSON = #"{"summary":"Readable summary: caches flushed.","evidence":[],"next_actions":[],"status":"success","errors":[],"padding":"\#(String(repeating: "🧾", count: 40_000))"}"#
        let truncated = capturedRepairActivity(CommandExecution(stdout: Data(largeJSON.utf8), stderr: Data("final stderr evidence".utf8),
            exitCode: 0, childState: .exitConfirmed))
        XCTAssertLessThanOrEqual(truncated.evidence.utf8.count, activityEvidenceLimitBytes)
        XCTAssertNotNil(String(data: Data(truncated.evidence.utf8), encoding: .utf8))
        XCTAssertTrue(truncated.evidence.contains("Readable summary: caches flushed."))
        XCTAssertTrue(truncated.evidence.contains("[Activity receipt truncated at 64 KiB"))
        XCTAssertTrue(truncated.evidence.contains("final stderr evidence"))
        XCTAssertTrue(truncated.evidence.contains("Exit status: 0"))
        XCTAssertTrue(truncated.outcome.truncated)
        XCTAssertEqual(truncated.outcome.structuredStatus, "success")
        XCTAssertEqual(truncated.resolution, .evidenceOnly)
    }

    func testGenericBoundedActivityOutputCannotResolveTruncatedSuccessLookingText() {
        let large = "Operation completed successfully.\n" + String(repeating: "Readable diagnostic evidence. ", count: 3_000)
        let bounded = boundedActivityEvidence(large)

        XCTAssertTrue(bounded.truncated)
        XCTAssertTrue(bounded.text.contains("Operation completed successfully."))
        XCTAssertTrue(bounded.text.contains("[Activity receipt truncated at 64 KiB"))
        XCTAssertEqual(activityResolution(for: bounded.text), .evidenceOnly)

        let nonreceipt = nonreceiptActivityEvidence("Human summary first.\nRaw diagnostic detail that should not be retained.")
        XCTAssertEqual(nonreceipt, "Human summary first.")

        let longHeadline = nonreceiptActivityEvidence(
            "Completed successfully. " + String(repeating: "private-looking detail ", count: 4_000))
        XCTAssertLessThanOrEqual(longHeadline.utf8.count, activityEvidenceLimitBytes)
        XCTAssertTrue(longHeadline.contains("[Activity receipt truncated at 64 KiB"))
        XCTAssertEqual(activityResolution(for: longHeadline), .evidenceOnly)
    }

    func testActivityEntryCodableKeepsLegacyAndUnknownStatusEvidence() throws {
        let legacyData = Data(#"[{"title":"Flush caches now","command":"relieve --memory --confirm","when":"Oct 31, 4:43 PM","result":"STDOUT:"}]"#.utf8)
        let legacy = try XCTUnwrap(JSONDecoder().decode([ActivityEntry].self, from: legacyData).first)
        XCTAssertNil(legacy.executionOutcome)
        XCTAssertEqual(legacy.resolution, .evidenceOnly)
        let reviewArgs = activityMaatReviewArgs(for: legacy)
        XCTAssertTrue(reviewArgs.contains("STDOUT:"))
        XCTAssertTrue(reviewArgs.contains("Retained Pantheon activity command: sirsi relieve --memory --confirm"))

        let unknown = ActivityEntry(title: "Flush caches now", command: "relieve --memory --confirm",
            when: "Oct 31, 4:43 PM", result: "Flushed caches successfully.",
            executionOutcome: ActivityExecutionOutcome(complete: true, exitCode: 0,
                structuredStatus: "future-attestation", hasStructuredErrors: false, truncated: false))
        let roundTrip = try JSONDecoder().decode([ActivityEntry].self, from: JSONEncoder().encode([unknown]))
        XCTAssertEqual(roundTrip.first?.executionOutcome?.structuredStatus, "future-attestation")
        XCTAssertEqual(roundTrip.first?.resolution, .evidenceOnly)
    }

    func testActivityMaatReviewCarriesEvidenceButNeverReplaysTheActivityCommand() {
        let entry = ActivityEntry(
            title: "LaunchAgent restore",
            command: "liveness-watch restore-disabled --confirm",
            when: "2026-10-05T20:00:00Z",
            result: "exit status 1: verification is incomplete"
        )

        XCTAssertEqual(
            activityMaatReviewArgs(for: entry),
            [
                "maat", "record-resolution",
                "--check", "Pantheon activity: LaunchAgent restore",
                "--message", "exit status 1: verification is incomplete",
                "--detail", "Retained Pantheon activity command: sirsi liveness-watch restore-disabled --confirm",
                "--confirm",
            ]
        )
    }

    func testEveryDiagnosticHasAClosedNativeResolutionRoute() {
        XCTAssertEqual(
            diagnosticResolutionRoute(resolution: nil, severity: 0, hasFix: false, hasRecommendedCommand: false),
            .accepted
        )
        XCTAssertEqual(
            diagnosticResolutionRoute(resolution: "information", severity: 1, hasFix: false, hasRecommendedCommand: false),
            .accepted
        )
        XCTAssertEqual(
            diagnosticResolutionRoute(resolution: nil, severity: 2, hasFix: false, hasRecommendedCommand: false),
            .maatReview
        )
        XCTAssertEqual(
            diagnosticResolutionRoute(resolution: "maat_review", severity: 3, hasFix: false, hasRecommendedCommand: false),
            .maatReview
        )
        XCTAssertEqual(
            diagnosticResolutionRoute(resolution: nil, severity: 3, hasFix: true, hasRecommendedCommand: false),
            .repair
        )
        XCTAssertEqual(
            diagnosticResolutionRoute(resolution: nil, severity: 1, hasFix: false, hasRecommendedCommand: true),
            .command
        )
    }

    func testFindingDisplayTitleLeadsWithTheManagedRecoveryInsteadOfTheLaunchdImplementationDetail() {
        XCTAssertEqual(findingDisplayTitle(check: "launchd Disabled Override"), "Restore managed services")
        XCTAssertEqual(findingDisplayTitle(check: "Swap Usage"), "Swap Usage")
    }

    func testLegacyLaunchdOverrideCannotBecomeAnUnboundRepairCommand() {
        XCTAssertNil(legacyDiagnosticRepairArgs(check: "launchd Disabled Override", severity: 3))
        XCTAssertNil(legacyDiagnosticRepairArgs(check: "unrecognized historical diagnostic", severity: 3))
    }

    func testExplicitReviewCannotBecomeLegacyBinaryUpdate() throws {
        let raw = #"{"check":"binary-drift","severity":2,"message":"Inventory could not be verified","unverified":true,"resolution":"maat_review"}"#.data(using: .utf8)!
        let finding = try JSONDecoder().decode(DiagFinding.self, from: raw)
        let legacy = legacyDiagnosticRepairArgs(check: finding.check, severity: finding.severity)
        XCTAssertEqual(diagnosticResolutionRoute(resolution: finding.resolution, severity: finding.severity,
                                                 hasFix: finding.fix != nil, hasRecommendedCommand: legacy != nil), .maatReview)
        XCTAssertEqual(diagnosticResolutionRoute(resolution: "maat_review", severity: 2,
                                                 hasFix: true, hasRecommendedCommand: true), .maatReview)
        XCTAssertNil(legacyDiagnosticRepairArgs(check: finding.check, severity: finding.severity, resolution: finding.resolution))
        XCTAssertEqual(legacy, ["self-update"]) // Older CLI without a disposition remains supported.
    }

    func testMaatSystemOneCommandResultDecodesBothTypedTriageAndScreenShapes() {
        let triage = MaatSystemOneCommandResult.decode(#"""
        {
          "schema_version": 1,
          "feather_weight": 42,
          "gate": "changes",
          "confidence": 0.91,
          "subject": {"kind": "host", "ref": "M5", "head_sha": ""},
          "floor": {"passed": true, "checks": []},
          "model": {"provider": "Ma'at", "version": "1", "local": true, "latency_ms": 3},
          "findings": [],
          "snapshot_evidence": "diagnostic:sha256=abc",
          "decision_evidence": "decision:sha256=def"
        }
        """#)
        XCTAssertEqual(triage?.verdict.gate, "changes")
        XCTAssertEqual(triage?.snapshotEvidence, "diagnostic:sha256=abc")
        XCTAssertEqual(triage?.decisionEvidence, "decision:sha256=def")

        let screen = MaatSystemOneCommandResult.decode(#"""
        {
          "schema_version": 1,
          "feather_weight": 100,
          "gate": "pass",
          "confidence": 0.99,
          "subject": {"kind": "recipe", "ref": "stack-lab", "head_sha": "abc"},
          "floor": {"passed": true, "checks": []},
          "model": {"provider": "Ma'at", "version": "1", "local": true, "latency_ms": 1},
          "findings": []
        }
        """#)
        XCTAssertEqual(screen?.verdict.gate, "pass")
        XCTAssertEqual(screen?.decisionEvidence, "")
    }

    func testDiagnosticFindingDecodesExplicitMaatReviewRoute() throws {
        let raw = #"""
        {
          "check": "Kernel Panics (7d)",
          "severity": 3,
          "message": "Two recent kernel panics need review",
          "resolution": "maat_review"
        }
        """#.data(using: .utf8)!

        let finding = try JSONDecoder().decode(DiagFinding.self, from: raw)

        XCTAssertEqual(finding.check, "Kernel Panics (7d)")
        XCTAssertEqual(finding.resolution, "maat_review")
        XCTAssertNil(finding.fix)
    }

    func testApolloSnapshotCatalogMakesAllDetectedEstatesVisible() {
        let catalog = ApolloCatalog.snapshotPreview

        XCTAssertEqual(catalog.machine.id, "this-mac")
        XCTAssertGreaterThan(catalog.machine.cpuCores, 0)
        XCTAssertGreaterThan(catalog.machine.memoryBytes, 0)
        XCTAssertEqual(Set(catalog.machine.chipEstates ?? []), Set(catalog.estates.map(\.id)))
        XCTAssertTrue(catalog.estates.contains { $0.id == "neural-engine" && !$0.available })
    }

    func testApolloCatalogKeepsResidentModelChoicesBoundToTheirEngineAndMachine() throws {
        let raw = #"""
        {
          "machine": {"id":"m1","name":"M1","cpu_cores":8,"memory_bytes":17179869184},
          "machines": [
            {"id":"m1","name":"M1","cpu_cores":8,"memory_bytes":17179869184,"estates":[{"id":"cpu","name":"M1 CPU","available":true,"description":"8 cores"}]},
            {"id":"m2","name":"M2","cpu_cores":12,"memory_bytes":34359738368,"estates":[{"id":"gpu","name":"M2 GPU","available":true,"description":"12 cores"}]}
          ],
          "engines": [
            {"id":"apollo-m1","machine_id":"m1","name":"Apollo MLX","provider":"SNE","resident_model":"Apollo Plain","state":"configured"},
            {"id":"apollo-m2","machine_id":"m2","name":"Apollo Flash","provider":"SNE","resident_model":"Apollo Flash","state":"configured"}
          ],
          "chip_estates": [{"id":"cpu","name":"Local CPU","available":false,"description":"local only"}]
        }
        """#.data(using: .utf8)!

        let catalog = try JSONDecoder().decode(ApolloCatalog.self, from: raw)

        XCTAssertEqual(catalog.residentModelOptions(for: "m1").map(\.id), ["apollo-m1"])
        XCTAssertEqual(catalog.residentModelOptions(for: "m1").map(\.residentModel), ["Apollo Plain"])
        XCTAssertEqual(catalog.residentModelOptions(for: "m2").map(\.id), ["apollo-m2"])
        XCTAssertEqual(catalog.residentModelOptions(for: "m2").map(\.residentModel), ["Apollo Flash"])
        XCTAssertEqual(catalog.route(machineID: "m1", engineID: "apollo-m1")?.residentModel, "Apollo Plain")
        XCTAssertNil(catalog.route(machineID: "m1", engineID: "apollo-m2"))
        XCTAssertEqual(catalog.estateOptions(for: "m1").map(\.name), ["M1 CPU"])
        XCTAssertEqual(catalog.estateOptions(for: "m2").map(\.name), ["M2 GPU"])
    }

    func testApolloPlanPreservesRequestedUnqualifiedEstate() throws {
        let raw = #"""
        {
          "machine_id": "this-mac",
          "engine_id": "apollo-local",
          "resident_model": "Apollo Plain",
          "cpu_cores": 4,
          "memory_bytes": 8589934592,
          "swap_bytes": 0,
          "chip_estates": ["cpu", "neural-engine"],
          "unavailable_chip_estates": ["neural-engine"]
        }
        """#.data(using: .utf8)!

        let plan = try JSONDecoder().decode(ApolloPlan.self, from: raw)

        XCTAssertEqual(plan.chipEstates, ["cpu", "neural-engine"])
        XCTAssertEqual(plan.unqualifiedEstates, ["neural-engine"])
        XCTAssertEqual(plan.residentModel, "Apollo Plain")
    }

    func testApolloTelemetryDecodesSelectedAndAdditionalReportedEstates() throws {
        let raw = #"""
        {
          "state": "active",
          "telemetry": {
            "engine_id": "apollo-local",
            "tokens_per_second": 31.5,
            "bandwidth_bytes_per_second": 1048576,
            "memory_bytes": 8589934592,
            "network_saturation_percent": 12.5,
            "cpu_residency_percent": 43.0,
            "gpu_residency_percent": 66.0,
            "chip_estates": [
              {"id": "gpu", "residency_percent": 66.0, "utilization_percent": 51.0, "memory_bytes": 4294967296},
              {"id": "neural-engine", "residency_percent": 8.0, "utilization_percent": 5.0, "memory_bytes": 0}
            ]
          }
        }
        """#.data(using: .utf8)!

        let read = try JSONDecoder().decode(ApolloTelemetryRead.self, from: raw)

        XCTAssertEqual(read.state, "active")
        XCTAssertEqual(read.telemetry?.tokensPerSec, 31.5)
        XCTAssertEqual(read.telemetry?.estates.map(\.id), ["gpu", "neural-engine"])
    }

    func testApolloTelemetryRequiresMachineMatchForASelectedPeer() throws {
        let plan = try JSONDecoder().decode(ApolloPlan.self, from: #"""
        {"machine_id":"horus-m1","engine_id":"apollo-m1","cpu_cores":4,"memory_bytes":8589934592,"swap_bytes":0,"chip_estates":["cpu"]}
        """#.data(using: .utf8)!)
        let matching = try JSONDecoder().decode(ApolloSessionTelemetry.self, from: #"""
        {"engine_id":"apollo-m1","machine_id":"horus-m1","chip_estates":[]}
        """#.data(using: .utf8)!)
        let ambiguousLegacy = try JSONDecoder().decode(ApolloSessionTelemetry.self, from: #"""
        {"engine_id":"apollo-m1","chip_estates":[]}
        """#.data(using: .utf8)!)

        XCTAssertTrue(matching.matches(plan: plan))
        XCTAssertFalse(ambiguousLegacy.matches(plan: plan))
    }

    func testApolloTelemetryRecoveryAlwaysClosesAwaitingStates() throws {
        let awaiting = try JSONDecoder().decode(ApolloTelemetryRead.self, from: #"""
        {"state":"awaiting_session","reason":"SNE has not published a sample"}
        """#.data(using: .utf8)!)
        let different = try JSONDecoder().decode(ApolloTelemetryRead.self, from: #"""
        {"state":"active","telemetry":{"engine_id":"other-engine","chip_estates":[]}}
        """#.data(using: .utf8)!)

        XCTAssertEqual(
            apolloTelemetryResolution(read: awaiting, matchesSelectedPlan: nil, localRouteHealthy: true, telemetryDecodeFailed: false),
            .awaitingAdmission
        )
        XCTAssertEqual(
            apolloTelemetryResolution(read: awaiting, matchesSelectedPlan: nil, localRouteHealthy: false, telemetryDecodeFailed: false),
            .routeUnavailable
        )
        XCTAssertEqual(
            apolloTelemetryResolution(read: different, matchesSelectedPlan: false, localRouteHealthy: true, telemetryDecodeFailed: false),
            .differentSession
        )
        XCTAssertEqual(
            apolloTelemetryResolution(read: nil, matchesSelectedPlan: nil, localRouteHealthy: false, telemetryDecodeFailed: true),
            .unreadableEvidence
        )
    }

    func testMaatCredentialPreflightDecodesObservedNonDeveloperIdentityTypes() throws {
        let raw = #"""
        {
          "team_id": "9D382WV988",
          "fingerprint": "sha256=fixture",
          "developer_identities": [],
          "observed_non_developer_identity_types": ["Apple Distribution"],
          "notarization_observed": false,
          "verdict": {
            "schema_version": 1,
            "feather_weight": 0,
            "gate": "block",
            "confidence": 1,
            "subject": {"kind": "host", "ref": "release-credentials", "head_sha": "fixture"},
            "floor": {"passed": false, "checks": []},
            "model": {"provider": "local:test", "version": "v1", "local": true, "latency_ms": 0},
            "findings": []
          }
        }
        """#.data(using: .utf8)!

        let preflight = try JSONDecoder().decode(MaatReleaseCredentialPreflight.self, from: raw)

        XCTAssertEqual(preflight.observedNonDeveloperIdentityTypes, ["Apple Distribution"])
    }

    func testMaatCredentialProjectionKeepsAdditionalIdentityNeutralAndNotarizationUnknown() throws {
        let preflight = try credentialPreflightFixture(applicationPassed: true, installerPassed: true)
        let projection = MaatCredentialPreflightProjection(preflight)

        XCTAssertEqual(projection.identityHeading, "Local identities observed")
        XCTAssertEqual(projection.observedRequiredKindCount, 2)
        XCTAssertTrue(projection.allRequiredKindsObserved)
        XCTAssertEqual(projection.additionalIdentityLabels, ["Additional local identity: Apple Distribution"])
        XCTAssertEqual(projection.notarizationStatus, "Notarization not inspected here.")
        XCTAssertFalse(preflight.notarizationObserved)
        XCTAssertEqual(preflight.verdict.gate, "block")
    }

    func testMaatCredentialProjectionCountsDistinctRequiredKindsAndUnconfirmedObservation() throws {
        for (application, installer) in [(true, false), (false, true)] {
            let preflight = try credentialPreflightFixture(applicationPassed: application, installerPassed: installer)
            let projection = MaatCredentialPreflightProjection(preflight)
            XCTAssertEqual(projection.observedRequiredKindCount, 1)
            XCTAssertFalse(projection.allRequiredKindsObserved)
        }

        let failed = try credentialPreflightFixture(applicationPassed: false, installerPassed: false, observationFailed: true)
        let projection = MaatCredentialPreflightProjection(failed)
        XCTAssertTrue(projection.identityObservationFailed)
        XCTAssertEqual(projection.identityHeading, "Local identities unconfirmed")
        XCTAssertEqual(projection.requiredKindsSummary, "Required identity types could not be confirmed.")
        let fallbackPlan = protectedReleaseRecoverySteps(for: failed).joined(separator: "\n")
        XCTAssertFalse(fallbackPlan.contains("Developer ID Application identity available"))
        XCTAssertFalse(fallbackPlan.contains("Developer ID Installer identity available"))
    }

    func testCredentialPreflightAlwaysProvidesAProtectedRecoveryPlan() throws {
        let raw = #"""
        {
          "team_id": "9D382WV988",
          "fingerprint": "sha256=fixture",
          "developer_identities": [],
          "notarization_observed": false,
          "verdict": {
            "schema_version": 1,
            "feather_weight": 0,
            "gate": "block",
            "confidence": 1,
            "subject": {"kind": "host", "ref": "release-credentials", "head_sha": "fixture"},
            "floor": {"passed": false, "checks": []},
            "model": {"provider": "local:test", "version": "v1", "local": true, "latency_ms": 0},
            "findings": []
          }
        }
        """#.data(using: .utf8)!

        let preflight = try JSONDecoder().decode(MaatReleaseCredentialPreflight.self, from: raw)
        let steps = protectedReleaseRecoverySteps(for: preflight)

        XCTAssertTrue(steps.contains { $0.contains("Developer ID Application") && $0.contains("9D382WV988") })
        XCTAssertTrue(steps.contains { $0.contains("Developer ID Installer") && $0.contains("9D382WV988") })
        XCTAssertTrue(steps.contains { $0.contains("notarization credential") })
        XCTAssertTrue(steps.last?.contains("Recheck readiness") == true)
    }

    func testCredentialPreflightPrefersCanonicalRecoveryPlan() throws {
        let raw = #"""
        {
          "team_id": "9D382WV988",
          "fingerprint": "sha256=fixture",
          "developer_identities": [],
          "notarization_observed": false,
          "recovery_plan": ["Use the protected workflow.", "Recheck readiness."],
          "verdict": {
            "schema_version": 1,
            "feather_weight": 0,
            "gate": "block",
            "confidence": 1,
            "subject": {"kind": "host", "ref": "release-credentials", "head_sha": "fixture"},
            "floor": {"passed": false, "checks": []},
            "model": {"provider": "local:test", "version": "v1", "local": true, "latency_ms": 0},
            "findings": []
          }
        }
        """#.data(using: .utf8)!

        let preflight = try JSONDecoder().decode(MaatReleaseCredentialPreflight.self, from: raw)

        XCTAssertEqual(protectedReleaseRecoverySteps(for: preflight), ["Use the protected workflow.", "Recheck readiness."])
    }

    func testMaatClosedRepairActionDecodesWithoutAcceptingACommand() throws {
        let raw = #"""
        {
          "kind": "maat_repair",
          "action_id": "launchd-disabled",
          "title": "Restore the managed launchd labels",
          "detail": "bounded repair",
          "evidence": "maat-system-one:sha256=fixture",
          "requires_confirmation": true
        }
        """#.data(using: .utf8)!

        let action = try JSONDecoder().decode(MaatCaseNextAction.self, from: raw)

        XCTAssertEqual(action.kind, "maat_repair")
        XCTAssertEqual(action.actionID, "launchd-disabled")
        XCTAssertFalse(action.detail.contains("launchctl"))
    }

    func testMaatCasebookExecutesOnlyClosedNativeRepairReferences() {
        XCTAssertEqual(
            maatCasebookRepairArguments(actionID: "launchd-disabled"),
            nil
        )
        XCTAssertEqual(
            maatCasebookRepairArguments(actionID: "liveness-watch"),
            ["maat", "repair", "liveness-watch", "--confirm"]
        )
        XCTAssertNil(maatCasebookRepairArguments(actionID: "launchctl bootstrap gui/501/untrusted"))
    }

    func testMaatLaunchdRepairRequiresReviewedTypedPreview() throws {
        let binding = String(repeating: "a", count: 64)
        XCTAssertEqual(maatLaunchdPreviewArguments, ["maat", "repair", "launchd-disabled", "--json"])
        XCTAssertEqual(
            maatLaunchdRepairArguments(previewBinding: binding),
            ["maat", "repair", "launchd-disabled", "--preview-binding", binding, "--confirm", "--json"]
        )

        let raw = #"{"schema":"sirsi.maat.launchd-disabled-preview.v1","targets":[{"label":"ai.sirsi.menubar","plist":"ai.sirsi.menubar.plist","sha256":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","was_loaded":false}],"binding":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}"#
        let preview = try XCTUnwrap(MaatLaunchdDisabledPreview.decode(raw))
        XCTAssertTrue(preview.isValid)
        XCTAssertEqual(preview.targets.map(\.label), ["ai.sirsi.menubar"])
        XCTAssertFalse(preview.targets[0].wasLoaded)
        XCTAssertTrue(preview.reviewDetails.contains("ai.sirsi.menubar · unloaded; enable and bootstrap"))
        XCTAssertTrue(preview.reviewDetails.contains("plist sha256 bbbbbbbbb"))

        let malformed = raw.replacingOccurrences(of: "ai.sirsi.menubar", with: "ai.sirsi../untrusted")
        XCTAssertFalse(try XCTUnwrap(MaatLaunchdDisabledPreview.decode(malformed)).isValid)
        let nonASCII = raw.replacingOccurrences(of: "ai.sirsi.menubar", with: "ai.sirsi.💥")
        XCTAssertFalse(try XCTUnwrap(MaatLaunchdDisabledPreview.decode(nonASCII)).isValid)
        let missing = #"{"schema":"sirsi.maat.launchd-disabled-preview.v1","targets":[],"binding":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}"#
        XCTAssertFalse(try XCTUnwrap(MaatLaunchdDisabledPreview.decode(missing)).isValid)
    }

    @MainActor
    func testCasebookConfirmedLaunchdPreviewSurvivesHistoryWaitAndStaleBindingDoesNotActuate() async throws {
        func preview(bindingCharacter: Character) throws -> MaatLaunchdDisabledPreview {
            let binding = String(repeating: bindingCharacter, count: 64)
            let plistHash = String(repeating: "b", count: 64)
            let raw = #"{"schema":"sirsi.maat.launchd-disabled-preview.v1","targets":[{"label":"ai.sirsi.menubar","plist":"ai.sirsi.menubar.plist","sha256":"\#(plistHash)","was_loaded":false}],"binding":"\#(binding)"}"#
            return try XCTUnwrap(MaatLaunchdDisabledPreview.decode(raw))
        }

        let previewP = try preview(bindingCharacter: "a")
        let previewQ = try preview(bindingCharacter: "c")
        XCTAssertNotEqual(previewP.binding, previewQ.binding)
        let consent = try XCTUnwrap(MaatCasebookLaunchdConsent(preview: previewP))
        let gate = MaatLaunchdHistoryGate()
        let probe = MaatLaunchdStaleBindingProbe(currentBinding: previewP.binding)

        let attempt = Task { @MainActor in
            await consent.apply(afterHistoryRead: {
                await gate.pause()
                return true
            }, run: { arguments in
                await probe.submit(arguments)
            })
        }

        await gate.waitUntilSuspended()
        await probe.replaceCurrentBinding(previewQ.binding)
        await gate.resume()

        guard case .submitted(let accepted) = await attempt.value else {
            return XCTFail("validated history should reach the stale-binding refusal")
        }
        let result = await probe.snapshot()
        XCTAssertFalse(accepted)
        XCTAssertEqual(try XCTUnwrap(result.arguments), maatLaunchdRepairArguments(previewBinding: previewP.binding))
        XCTAssertTrue(result.refused)
        XCTAssertEqual(result.actuatorCalls, 0)
    }

    func testLaunchdStaleApprovalGuidanceIsRenderedAndConsentUsesFrozenPreview() throws {
        let macapp = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
        let casebook = try String(contentsOf: macapp.appendingPathComponent("Sources/SirsiMenubar/MaatCasebookView.swift"), encoding: .utf8)
        let finding = try String(contentsOf: macapp.appendingPathComponent("Sources/SirsiMenubar/Views.swift"), encoding: .utf8)
        let launchd = try String(contentsOf: macapp.appendingPathComponent("Sources/SirsiMenubar/MaatLaunchdReview.swift"), encoding: .utf8)
        let resolutionStart = try XCTUnwrap(casebook.components(separatedBy: "@MainActor private func performResolution(").last)
        let resolution = try XCTUnwrap(resolutionStart.components(separatedBy: "@MainActor private func reviewRetry()").first)
        XCTAssertTrue(casebook.contains("let launchdConsent = confirmedLaunchdConsent"))
        XCTAssertTrue(casebook.contains("performResolution(confirmedNote: confirmedNote, confirmedLaunchdConsent: launchdConsent)"))
        XCTAssertTrue(casebook.contains("confirmedLaunchdConsent: MaatCasebookLaunchdConsent? = nil"))
        XCTAssertTrue(casebook.contains("let consent = confirmedLaunchdConsent else"))
        XCTAssertTrue(casebook.contains("confirmedLaunchdConsent = consent"))
        XCTAssertTrue(casebook.contains("canRefresh: !operationInFlight"))
        XCTAssertTrue(casebook.contains("consent.apply(afterHistoryRead: { true }"))
        XCTAssertFalse(resolution.contains("guard let preview = launchdPreview"))
        XCTAssertFalse(resolution.contains("maatLaunchdRepairArguments(previewBinding: launchdPreview"))
        XCTAssertTrue(launchd.contains("let frozenArguments = repairArguments"))
        XCTAssertTrue(launchd.contains("guard preview.isValid, await afterHistoryRead()"))
        XCTAssertTrue(launchd.contains("run(frozenArguments)"))
        XCTAssertTrue(finding.contains("if isLaunchdDisabledRepair, let repairReviewMessage"))
        XCTAssertTrue(finding.contains("Text(repairReviewMessage).sirsiFont(.callout)"))
        XCTAssertTrue(finding.contains("DiagnosticRepairResultSheet(item: $presentedRepair)"))
        XCTAssertTrue(finding.contains("args: frozen.args, reverifyCheck: frozen.snapshot.check"))
        XCTAssertTrue(finding.contains("Failed or incomplete checks remain labeled unverified; the interface does not call them fixed."))
    }

    func testMaatBinaryDriftUsesEvidenceBoundPreviewAndConfirmedUpdaterArguments() {
        let evidence = "maat-system-one:sha256:fixture"
        let binding = String(repeating: "a", count: 64)
        XCTAssertEqual(
            maatCasebookBinaryDriftPreviewArguments(caseEvidence: evidence),
            ["maat", "repair", "binary-drift", "--case-evidence", evidence, "--json"]
        )
        XCTAssertEqual(
            maatCasebookBinaryDriftRepairArguments(caseEvidence: evidence, previewBinding: binding),
            ["maat", "repair", "binary-drift", "--case-evidence", evidence,
             "--preview-binding", binding, "--confirm", "--json"]
        )
        XCTAssertNil(maatCasebookRepairArguments(actionID: "brew upgrade sirsi-pantheon"))
    }

    func testMaatInactiveBinaryDriftDispositionIsDistinctFromUpdaterAndRepair() throws {
        let evidence = "maat-system-one:sha256:fixture"
        XCTAssertEqual(
            maatCasebookBinaryDriftInactiveArguments(caseEvidence: evidence),
            ["maat", "repair", "binary-drift", "--record-inactive", "--case-evidence", evidence, "--confirm", "--json"]
        )
        let raw = #"{"schema":"sirsi.maat.binary-drift-inactive-disposition-receipt.v1","case_evidence":"maat-system-one:sha256:fixture","disposition_evidence":"maat-binary-drift-inactive:sha256=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","host":"fixture","observed_from_utc":"2026-10-31T12:00:00Z","observed_through_utc":"2026-10-31T12:00:01Z","finding_state":"no longer active","repair_performed":false}"#.data(using: .utf8)!
        let receipt = try JSONDecoder().decode(MaatBinaryDriftInactiveDispositionReceipt.self, from: raw)
        XCTAssertTrue(receipt.isValid(for: evidence))
        XCTAssertFalse(receipt.isValid(for: evidence + "stale"))

        let live = diagnosticFixExpectation(kind: "relief", check: "Top Memory Consumers") ?? ""
        let historical = diagnosticFixExpectation(kind: "relief", check: "Jetsam Events (7d)") ?? ""
        XCTAssertTrue(live.contains("current reading"))
        XCTAssertTrue(live.contains("does not guarantee"))
        XCTAssertFalse(live.contains("7-day"))
        XCTAssertTrue(historical.contains("7-day record"))
    }

    func testMaatBinaryDriftRecoveryReviewsDispatchOnlyToTheirTypedNativeCommands() {
        let evidence = "maat-system-one:sha256:fixture"
        XCTAssertEqual(
            maatCasebookSystemOneReviewArguments(kind: "system_one_review", actionID: "inspect_binary_drift_attempt", evidence: evidence),
            ["maat", "repair", "binary-drift", "--inspect-attempt", "--case-evidence", evidence, "--json"]
        )
        XCTAssertEqual(
            maatCasebookSystemOneReviewArguments(kind: "system_one_review", actionID: "rescreen_system_one", evidence: evidence),
            ["maat", "triage", "--confirm", "--json"]
        )
        XCTAssertNil(maatCasebookSystemOneReviewArguments(kind: "system_one_review", actionID: "untrusted command", evidence: evidence))
        XCTAssertNil(maatCasebookSystemOneReviewArguments(kind: "owner_acceptance", actionID: "inspect_binary_drift_attempt", evidence: evidence))
    }

    func testMaatBinaryDriftPreviewDecodesExactTypedTargets() throws {
        let raw = #"""
        {
          "case_evidence":"maat-system-one:sha256:fixture",
          "updater":"brew upgrade sirsi-pantheon",
          "updater_path":"/opt/homebrew/bin/brew",
          "updater_sha256":"eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee",
          "self_path":"/Applications/Pantheon.app/Contents/MacOS/sirsi",
          "self_version":"1.2.4",
          "self_sha256":"cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc",
          "targets":[{"path":"/opt/homebrew/bin/sirsi","method":"homebrew","version":"1.2.3","sha256":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}],
          "binding":"dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd"
        }
        """#.data(using: .utf8)!
        let decoded = try JSONDecoder().decode(MaatBinaryDriftPreview.self, from: raw)
        XCTAssertEqual(decoded.caseEvidence, "maat-system-one:sha256:fixture")
        XCTAssertEqual(decoded.updaterPath, "/opt/homebrew/bin/brew")
        XCTAssertEqual(decoded.targets.map(\.path), ["/opt/homebrew/bin/sirsi"])
        XCTAssertEqual(decoded.targets.first?.method, "homebrew")
    }

    func testMaatCasebookIntegrityKeepsValidCasesVisibleAndRoutesRepair() throws {
        let raw = #"""
        {
          "cases": [],
          "summary": {"total":0,"open":0,"urgent":0,"high":0,"resolved":0},
          "journal_integrity": {
            "invalid_count": 1,
            "issues": [
              {"line": 14, "digest": "sha256=fixture-a", "reason": "requester is required"},
              {"line": 15, "digest": "sha256=fixture-b", "reason": "host is required"}
            ]
          }
        }
        """#.data(using: .utf8)!

        let projection = try JSONDecoder().decode(MaatCasebookProjection.self, from: raw)

        XCTAssertEqual(projection.cases.count, 0)
        XCTAssertEqual(projection.journalIntegrity.invalidCount, 1)
        XCTAssertEqual(projection.journalIntegrity.issues.first?.line, 14)
        XCTAssertEqual(projection.journalIntegrity.issues.first?.reason, "requester is required")
        XCTAssertEqual(Set(projection.journalIntegrity.issues.map(\.id)).count, 2)
    }

    func testMaatCaseDistinguishesVerifiedRepairFromOwnerAcceptance() throws {
        let raw = #"{"id":"case","status":"resolved","resolution":"","verified_repair_evidence":"diagnostic-repair:sha256=receipt","repair_outcome_evidence":"diagnostic-repair:sha256=receipt"}"#.data(using: .utf8)!
        let entry = try JSONDecoder().decode(MaatCase.self, from: raw)
        XCTAssertEqual(entry.verifiedRepairEvidence, "diagnostic-repair:sha256=receipt")
        XCTAssertEqual(entry.repairOutcomeEvidence, "diagnostic-repair:sha256=receipt")
        XCTAssertTrue(entry.resolution.isEmpty)
        XCTAssertTrue(entry.searchText.contains("diagnostic-repair:sha256=receipt"))
    }

    func testMaatCaseKeepsFailedRepairReceiptNeutralAndRoutesFreshScreen() throws {
        let raw = #"{"id":"case","status":"open","repair_outcome_evidence":"diagnostic-repair:sha256=failed","next_action":{"kind":"system_one_review","action_id":"rescreen_system_one","title":"Review failed updater","detail":"Fresh local screen","evidence":"maat-system-one:sha256:fixture","requires_confirmation":true}}"#.data(using: .utf8)!
        let entry = try JSONDecoder().decode(MaatCase.self, from: raw)
        XCTAssertTrue(entry.verifiedRepairEvidence.isEmpty)
        XCTAssertEqual(entry.repairOutcomeEvidence, "diagnostic-repair:sha256=failed")
        XCTAssertEqual(entry.nextAction?.actionID, "rescreen_system_one")
    }

    func testMaatBinaryRepairOutcomeCopySeparatesBinarySuccessFromScreenDebt() throws {
        let cases: [(String, String, Bool)] = [
            (#"{"id":"binary-only","status":"resolved","verified_repair_evidence":"receipt:binary","repair_outcome_evidence":"receipt:binary"}"#, "verified", false),
            (#"{"id":"multi","status":"open","verified_repair_evidence":"receipt:multi","repair_outcome_evidence":"receipt:multi","next_action":{"kind":"system_one_review","action_id":"rescreen_system_one","title":"Re-screen","detail":"Fresh screen","evidence":"screen:multi","requires_confirmation":true}}"#, "verified", true),
            (#"{"id":"floor","status":"open","verified_repair_evidence":"receipt:floor","repair_outcome_evidence":"receipt:floor","next_action":{"kind":"system_one_review","action_id":"rescreen_system_one","title":"Re-screen","detail":"Fresh screen","evidence":"screen:floor","requires_confirmation":true}}"#, "verified", true),
            (#"{"id":"failed","status":"open","repair_outcome_evidence":"receipt:failed","next_action":{"kind":"system_one_review","action_id":"rescreen_system_one","title":"Re-screen","detail":"Fresh screen","evidence":"screen:failed","requires_confirmation":true}}"#, "unverified", true),
        ]

        for (raw, expectedCopy, expectsRescreen) in cases {
            let entry = try JSONDecoder().decode(MaatCase.self, from: Data(raw.utf8))
            let presentation = try XCTUnwrap(maatCasebookRepairOutcomePresentation(entry))
            if expectedCopy == "verified" {
                XCTAssertEqual(presentation.title, "Verified binary repair receipt")
                XCTAssertTrue(presentation.detail.contains("binary-drift updater"))
                XCTAssertTrue(presentation.detail.contains("does not itself resolve other findings"))
            } else {
                XCTAssertEqual(presentation.title, "Unverified repair outcome evidence")
                XCTAssertTrue(presentation.detail.contains("unsuccessful or unverified"))
                XCTAssertFalse(presentation.detail.contains("were verified"))
            }
            if expectsRescreen {
                XCTAssertEqual(entry.status, "open")
                XCTAssertEqual(entry.nextAction?.actionID, "rescreen_system_one")
                XCTAssertEqual(
                    maatCasebookSystemOneReviewArguments(kind: entry.nextAction?.kind ?? "", actionID: entry.nextAction?.actionID ?? "", evidence: entry.nextAction?.evidence ?? ""),
                    ["maat", "triage", "--confirm", "--json"]
                )
            } else {
                XCTAssertEqual(entry.status, "resolved")
                XCTAssertNil(entry.nextAction)
            }
        }
    }

    func testDesktopEnginePrefersTheBundledCLIOverAHostInstall() throws {
        let root = URL(fileURLWithPath: NSTemporaryDirectory())
            .appendingPathComponent("sirsi-bundled-cli-\(UUID().uuidString)", isDirectory: true)
        let macOS = root.appendingPathComponent("Pantheon.app/Contents/MacOS", isDirectory: true)
        try FileManager.default.createDirectory(at: macOS, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: root) }
        let menubar = macOS.appendingPathComponent("sirsi-menubar")
        let cli = macOS.appendingPathComponent("sirsi")
        try Data().write(to: menubar)
        try Data().write(to: cli)
        try FileManager.default.setAttributes([.posixPermissions: 0o755], ofItemAtPath: cli.path)

        let selected = SirsiEngine.sirsiBinary(bundleExecutableURL: menubar, homeDirectory: "/does-not-exist")

        XCTAssertEqual(selected, cli.path)

        try FileManager.default.removeItem(at: cli)
        try FileManager.default.createSymbolicLink(atPath: cli.path, withDestinationPath: "/bin/true")
        XCTAssertNil(SirsiEngine.sirsiBinary(bundleExecutableURL: menubar, homeDirectory: "/does-not-exist"))

        try FileManager.default.removeItem(at: cli)
        XCTAssertNil(SirsiEngine.sirsiBinary(bundleExecutableURL: menubar, homeDirectory: "/does-not-exist"))
    }

    func testMenubarLeaseAllowsOneLocalProcessAtATime() throws {
        let root = URL(fileURLWithPath: NSTemporaryDirectory())
            .appendingPathComponent("sirsi-menubar-lease-\(UUID().uuidString)", isDirectory: true)
        try FileManager.default.createDirectory(at: root, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: root) }
        let path = root.appendingPathComponent("menubar.instance.lock").path

        var first: MenubarInstanceLease?
        if case .acquired(let lease) = MenubarInstanceLease.acquire(at: path) { first = lease }
        XCTAssertNotNil(first)
        guard case .busy = MenubarInstanceLease.acquire(at: path) else { return XCTFail("contention was not reported") }
        first = nil
        guard case .acquired = MenubarInstanceLease.acquire(at: path) else { return XCTFail("released lease was not acquired") }
    }

    func testMenubarLeaseReportsOpenAndLockFailures() {
        let path = "/synthetic/unused"
        let open = MenubarInstanceLease.acquire(at: path, openFile: { _ in errno = EACCES; return -1 })
        guard case .failed(.open(EACCES)) = open else { return XCTFail("permission error was not reported") }
        var closed = false
        let io = MenubarInstanceLease.acquire(at: path, openFile: { _ in 42 },
            lock: { _ in errno = EIO; return -1 }, closeFile: { fd in closed = fd == 42; errno = EACCES; return 0 })
        guard case .failed(.lock(EIO)) = io else { return XCTFail("lock I/O error was not retained") }
        XCTAssertTrue(closed)
        let message = MenubarInstanceLease.Failure.open(EACCES).recoveryMessage
        XCTAssertTrue(message.contains("instance lock"))
        XCTAssertTrue(message.contains("permissions"))
        XCTAssertTrue(message.contains("reopen Pantheon"))
    }

    @MainActor
    func testMenubarCleanupLabelNamesTheActionInsteadOfShowingAnAmbiguousByteCount() throws {
        let finding = try JSONDecoder().decode(Finding.self, from: #"""
        {"path":"/tmp/reclaimable","size_bytes":43379169689,"severity":"safe","description":"reclaimable data"}
        """#.data(using: .utf8)!)
        let engine = SirsiEngine()
        engine.findings = [finding]

        XCTAssertEqual(engine.titleLabel(), "Clean 40.4 GB")
        XCTAssertFalse(engine.titleLabel().hasPrefix("40"))
    }

    func testProjectRootAdmissionAcceptsGitWorktreesAndRejectsPlainFolders() throws {
        let root = URL(fileURLWithPath: NSTemporaryDirectory())
            .appendingPathComponent("sirsi-project-root-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: root) }
        try FileManager.default.createDirectory(at: root, withIntermediateDirectories: true)

        XCTAssertNil(SirsiEngine.projectRootPath(root.path))

        // A linked worktree represents .git as a file rather than a directory.
        try "gitdir: /tmp/fixture".write(to: root.appendingPathComponent(".git"), atomically: true, encoding: .utf8)
        XCTAssertEqual(SirsiEngine.projectRootPath(root.path), root.path)
    }
}

private func credentialPreflightFixture(applicationPassed: Bool, installerPassed: Bool, observationFailed: Bool = false) throws -> MaatReleaseCredentialPreflight {
    let findings: [[String: Any]] = observationFailed ? [["id": "security-identity-observation"]] : []
    let checks: [[String: Any]] = [
        ["name": "developer-id-application", "passed": applicationPassed, "detail": "Application observed"],
        ["name": "developer-id-installer", "passed": installerPassed, "detail": "Installer observed"],
        ["name": "notarization-credential", "passed": false, "detail": "Not observed"]
    ]
    let verdict: [String: Any] = [
        "schema_version": 1,
        "feather_weight": 0,
        "gate": "block",
        "confidence": 1,
        "subject": ["kind": "host", "ref": "release-credentials", "head_sha": "fixture"],
        "floor": ["passed": false, "checks": checks],
        "model": ["provider": "local:test", "version": "v1", "local": true, "latency_ms": 0],
        "findings": findings
    ]
    let fixture: [String: Any] = [
        "team_id": "9D382WV988",
        "fingerprint": "sha256=fixture",
        "developer_identities": [],
        "observed_non_developer_identity_types": ["Apple Distribution"],
        "notarization_observed": false,
        "verdict": verdict
    ]
    let data = try JSONSerialization.data(withJSONObject: fixture)
    return try JSONDecoder().decode(MaatReleaseCredentialPreflight.self, from: data)
}
