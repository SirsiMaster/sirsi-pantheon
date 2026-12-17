// Package casebook turns Ma'at's factual decision feed into a local System One
// view: searchable, classified, prioritized cases with explicit evidence and
// actor/resource relationships. It never recomputes or overrides Ma'at policy.
package casebook

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"
	"strings"

	"github.com/SirsiMaster/sirsi-pantheon/internal/maat"
)

type Status string

const (
	StatusOpen     Status = "open"
	StatusResolved Status = "resolved"
)

type Priority string

const (
	PriorityUrgent Priority = "urgent"
	PriorityHigh   Priority = "high"
	PriorityNormal Priority = "normal"
)

// ResolutionPath is the controlled route that prevents an open Ma'at case from
// becoming a passive status. It can request a new producing decision, a
// deliberately confirmed owner conclusion, or a named closed repair registry
// entry; it never carries an executable command.
type ResolutionPath struct {
	Kind string `json:"kind"`
	// ActionID is a closed Ma'at action identifier, never a command. Native
	// surfaces may map it only to a matching in-process or CLI registry entry.
	ActionID             string           `json:"action_id,omitempty"`
	Title                string           `json:"title"`
	Detail               string           `json:"detail"`
	Evidence             string           `json:"evidence,omitempty"`
	RequiresConfirmation bool             `json:"requires_confirmation"`
	Steps                []ResolutionStep `json:"steps,omitempty"`
}

// ResolutionStep is one visible, non-authorizing part of a recovery route.
// A Casebook consumer may guide an operator through these levels, but it must
// never interpret a producer hint as permission to execute a command.
type ResolutionStep struct {
	Level                int    `json:"level"`
	Title                string `json:"title"`
	Detail               string `json:"detail"`
	Evidence             string `json:"evidence,omitempty"`
	RequiresConfirmation bool   `json:"requires_confirmation"`
}

// Case is a stable, operator-readable projection of exactly one recorded
// Ma'at decision. It has no independent lifecycle or write authority.
type Case struct {
	ID                             string                               `json:"id"`
	Time                           string                               `json:"time"`
	Host                           string                               `json:"host"`
	Kind                           string                               `json:"kind"`
	Category                       string                               `json:"category"`
	Status                         Status                               `json:"status"`
	Priority                       Priority                             `json:"priority"`
	Requester                      string                               `json:"requester"`
	Resource                       string                               `json:"resource,omitempty"`
	Affected                       string                               `json:"affected,omitempty"`
	Determination                  string                               `json:"determination"`
	Assessed                       string                               `json:"assessed"`
	Why                            string                               `json:"why"`
	Evidence                       string                               `json:"evidence,omitempty"`
	Resolution                     string                               `json:"resolution,omitempty"`
	VerifiedRepairEvidence         string                               `json:"verified_repair_evidence,omitempty"`
	RepairOutcomeEvidence          string                               `json:"repair_outcome_evidence,omitempty"`
	PendingRepairAttemptEvidence   string                               `json:"pending_repair_attempt_evidence,omitempty"`
	NextAction                     *ResolutionPath                      `json:"next_action,omitempty"`
	SystemOne                      *maat.MaatVerdict                    `json:"system_one,omitempty"`
	ReleaseReview                  *maat.ReleaseReviewAttempt           `json:"release_review,omitempty"`
	SystemOneCalibration           *maat.CalibrationRecord              `json:"system_one_calibration,omitempty"`
	FailureMemoryReceipt           *maat.PreflightReceiptReference      `json:"failure_memory_receipt,omitempty"`
	FailureMemoryIncidentKeys      *[]string                            `json:"failure_memory_incident_keys,omitempty"`
	SourceQualification            *maat.QualificationEvent             `json:"source_qualification,omitempty"`
	BinaryDriftInactiveDisposition *maat.BinaryDriftInactiveDisposition `json:"binary_drift_inactive_disposition,omitempty"`
	DiskGrowthAlert                *maat.DiskGrowthAlert                `json:"disk_growth_alert,omitempty"`
}

// Node and Edge form a deliberately small evidence graph. The dashboard can
// render it or use it to drill from a decision to its actors and evidence.
type Node struct {
	ID    string `json:"id"`
	Kind  string `json:"kind"`
	Label string `json:"label"`
}

type Edge struct {
	From string `json:"from"`
	To   string `json:"to"`
	Kind string `json:"kind"`
}

type Graph struct {
	Nodes []Node `json:"nodes"`
	Edges []Edge `json:"edges"`
}

type Summary struct {
	Total    int `json:"total"`
	Open     int `json:"open"`
	Urgent   int `json:"urgent"`
	High     int `json:"high"`
	Resolved int `json:"resolved"`
}

type View struct {
	Cases   []Case  `json:"cases"`
	Summary Summary `json:"summary"`
	Graph   Graph   `json:"graph"`
}

type Query struct {
	Text   string
	Kind   string
	Status Status
	Limit  int
}

// HistoryQuery adds a journal snapshot and continuation to the ordinary
// in-memory Search helper. The file journal applies scope, identity, kind,
// text and same-snapshot linked status before its bounded result window.
type HistoryQuery struct {
	Query
	Scope    string
	Evidence string
	Cursor   string
	Context  context.Context
}

type HistoryWindow struct {
	Scope                    string `json:"scope"`
	QueryID                  string `json:"query_id"`
	Snapshot                 string `json:"snapshot"`
	Returned                 int    `json:"returned"`
	CandidateMatches         int    `json:"candidate_matches"`
	CountScope               string `json:"count_scope"`
	EvidenceMatches          *int64 `json:"evidence_matches,omitempty"`
	EvidenceMatchesComplete  bool   `json:"evidence_matches_complete,omitempty"`
	CandidateMatchesComplete bool   `json:"candidate_matches_complete"`
	PageSize                 int    `json:"page_size"`
	Coverage                 string `json:"coverage"`
	HasMore                  bool   `json:"has_more"`
	HasMoreKnown             bool   `json:"has_more_known"`
	NextCursor               string `json:"next_cursor,omitempty"`
	TotalComplete            bool   `json:"total_complete"`
	Total                    *int   `json:"total,omitempty"`
	ScannedBytes             int64  `json:"scanned_bytes"`
	VerificationBytes        int64  `json:"verification_bytes,omitempty"`
	ScannedRecords           int    `json:"scanned_records"`
}

type HistorySearchResult struct {
	View      View                  `json:"view"`
	Integrity maat.JournalIntegrity `json:"journal_integrity"`
	Window    HistoryWindow         `json:"history"`
}

// Build faithfully projects decisions; classification is descriptive and is
// never used to change the source decision's determination.
func Build(decisions []maat.Decision) View {
	states := linkedCaseStates(decisions, nil, nil)
	cases := make([]Case, 0, len(decisions))
	for _, decision := range decisions {
		if decision.Kind == "release review attempt" && decision.ReleaseReview != nil {
			continue
		}
		if isBinaryDriftDispositionArtifact(decision, states) {
			continue
		}
		if decision.Kind == "diagnostic owner acceptance" && decision.ResolutionFor != "" {
			if hasOwnerReview(decisions, decision.ResolutionFor) {
				continue
			}
		}
		c := projectLinkedCase(decision, states[decision.Evidence])
		cases = append(cases, c)
	}
	sort.SliceStable(cases, func(i, j int) bool { return cases[i].Time > cases[j].Time })
	return viewFor(cases)
}

// One overlay supplies in-memory, pre-window filtering, and history-page
// projection. An updater receipt is narrower than an owner acceptance.
func projectLinkedCase(decision maat.Decision, linked maat.HistoryMatchState) Case {
	c := project(decision)
	resolution := linked.Resolution
	if resolution != nil && resolution.BinaryDriftInactiveDisposition != nil &&
		(decision.Kind != "system one screen" || linked.SystemOneSourceCount != 1 || linked.EvidenceMatchCount != 1 ||
			resolution.OriginEvidence != decision.Evidence || resolution.ResolutionFor != decision.Evidence ||
			maat.ValidateBinaryDriftInactiveSource(decision, decision.Evidence, resolution.Host) != nil) {
		resolution = nil
	}
	if resolution != nil {
		c.Status = StatusResolved
		c.Resolution = resolution.Why
		c.BinaryDriftInactiveDisposition = resolution.BinaryDriftInactiveDisposition
	} else if repair := linked.RepairOutcome; repair != nil {
		c.RepairOutcomeEvidence = repair.Evidence
		if repair.Determination == "resolved" {
			c.VerifiedRepairEvidence = repair.Evidence
			if binaryRepairDischargesScreen(decision.SystemOne) {
				c.Status = StatusResolved
			}
		}
	} else if linked.RepairAttempt != nil {
		c.PendingRepairAttemptEvidence = linked.RepairAttempt.Evidence
	}
	c.NextAction = resolutionPath(c)
	return c
}

func linkedCaseStates(decisions []maat.Decision, exactSourceCounts, exactEvidenceCounts map[string]int) map[string]maat.HistoryMatchState {
	states := make(map[string]maat.HistoryMatchState)
	screens := make(map[string]maat.Decision)
	screenCounts := make(map[string]int)
	evidenceCounts := make(map[string]int)
	for _, row := range decisions {
		if row.Evidence != "" {
			evidenceCounts[row.Evidence]++
		}
		if row.Kind == "system one screen" && row.SystemOne != nil {
			screens[row.Evidence] = row
			screenCounts[row.Evidence]++
		}
	}
	for evidence, count := range exactSourceCounts {
		if count > screenCounts[evidence] {
			screenCounts[evidence] = count
		}
	}
	for evidence, count := range exactEvidenceCounts {
		if count > evidenceCounts[evidence] {
			evidenceCounts[evidence] = count
		}
	}
	for _, decision := range decisions {
		row := decision
		if row.Kind == "diagnostic owner acceptance" && row.ResolutionFor != "" {
			if row.BinaryDriftInactiveDisposition != nil {
				source, ok := screens[row.ResolutionFor]
				if ok && screenCounts[row.ResolutionFor] == 1 && evidenceCounts[row.ResolutionFor] == 1 && row.OriginEvidence == row.ResolutionFor && maat.ValidateBinaryDriftInactiveSource(source, row.ResolutionFor, row.Host) == nil {
					state := states[row.ResolutionFor]
					if state.Resolution == nil || row.Time > state.Resolution.Time {
						state.Resolved, state.Resolution = true, &row
					}
					states[row.ResolutionFor] = state
				}
			} else {
				state := states[row.ResolutionFor]
				if state.Resolution == nil || row.Time > state.Resolution.Time {
					state.Resolved, state.Resolution = true, &row
				}
				states[row.ResolutionFor] = state
			}
		}
		if row.Resource != "binary-drift" || row.OriginEvidence == "" {
			continue
		}
		state := states[row.OriginEvidence]
		switch row.Kind {
		case "diagnostic verified repair":
			if state.RepairOutcome == nil || row.Time > state.RepairOutcome.Time {
				state.RepairOutcome = &row
			}
		case "diagnostic repair attempt":
			if state.RepairAttempt == nil || row.Time > state.RepairAttempt.Time {
				state.RepairAttempt = &row
			}
		}
		states[row.OriginEvidence] = state
	}
	for evidence, count := range screenCounts {
		state := states[evidence]
		state.SystemOneSourceCount = count
		state.EvidenceMatchCount = evidenceCounts[evidence]
		states[evidence] = state
	}
	for evidence, count := range evidenceCounts {
		state := states[evidence]
		state.EvidenceMatchCount = count
		states[evidence] = state
	}
	return states
}

func isBinaryDriftDispositionArtifact(decision maat.Decision, states map[string]maat.HistoryMatchState) bool {
	if decision.BinaryDriftInactiveDisposition == nil || decision.ResolutionFor == "" || decision.OriginEvidence != decision.ResolutionFor {
		return false
	}
	resolution := states[decision.ResolutionFor].Resolution
	return resolution != nil && resolution.Evidence == decision.Evidence
}

func hasOwnerReview(decisions []maat.Decision, evidence string) bool {
	for _, decision := range decisions {
		if decision.Kind == "diagnostic owner review" && decision.Evidence == evidence {
			return true
		}
	}
	return false
}

func Search(decisions []maat.Decision, query Query) View {
	if query.Limit <= 0 {
		query.Limit = 50
	}
	needle := strings.ToLower(strings.TrimSpace(query.Text))
	kind := strings.ToLower(strings.TrimSpace(query.Kind))
	var matched []Case
	for _, c := range Build(decisions).Cases {
		if kind != "" && strings.ToLower(c.Kind) != kind && strings.ToLower(c.Category) != kind {
			continue
		}
		if query.Status != "" && c.Status != query.Status {
			continue
		}
		if needle != "" && !matches(c, needle) {
			continue
		}
		matched = append(matched, c)
		if len(matched) == query.Limit {
			break
		}
	}
	return viewFor(matched)
}

// SearchHistory performs a bounded, snapshot-bound journal query. Scope,
// kind, text and linked status qualify records before the result window; the
// journal query resolves one candidate's bounded links before top-K insertion.
func SearchHistory(journal *maat.FileDecisionJournal, query HistoryQuery) (HistorySearchResult, error) {
	if query.Limit <= 0 {
		query.Limit = 50
	}
	if query.Scope == "" {
		query.Scope = maat.HistoryScopeAll
	}
	kind := strings.ToLower(strings.TrimSpace(query.Kind))
	text := strings.ToLower(strings.TrimSpace(query.Text))
	exactCaseID := ""
	if isCanonicalCaseID(text) {
		exactCaseID = text
	}
	status := Status(strings.ToLower(strings.TrimSpace(string(query.Status))))
	// Bind continuation to the projection/filter semantics as well as operands.
	// Older cursors cannot silently retain the old case-ID search semantics.
	keyBytes, err := json.Marshal(struct {
		ProjectionVersion, Scope, Evidence, Kind, Text, Status string
		Limit                                                  int
	}{"casebook-local-prevention-v5", query.Scope, query.Evidence, kind, text, string(status), query.Limit})
	if err != nil {
		return HistorySearchResult{}, err
	}
	keySum := sha256.Sum256(keyBytes)
	queryID := "sha256:" + hex.EncodeToString(keySum[:])
	page, err := journal.QueryHistory(maat.HistoryQuery{
		Scope: query.Scope, Evidence: query.Evidence,
		QueryKey: queryID, Limit: query.Limit,
		Cursor: query.Cursor, Context: query.Context,
		Match: func(decision maat.Decision) bool {
			if decision.Kind == "release review attempt" && decision.ReleaseReview != nil {
				return false
			}
			projected := project(decision)
			if kind != "" && !strings.EqualFold(projected.Kind, kind) && !strings.EqualFold(projected.Category, kind) {
				return false
			}
			return exactCaseID == "" || projected.ID == exactCaseID
		},
		NeedsState: func(decision maat.Decision) bool {
			return status != "" || text != "" || decision.Kind == "diagnostic owner acceptance"
		},
		MatchState: func(decision maat.Decision, linked maat.HistoryMatchState) bool {
			if linked.Hidden {
				return false
			}
			projected := projectLinkedCase(decision, linked)
			if status != "" && projected.Status != status {
				return false
			}
			if exactCaseID != "" {
				return true
			}
			return text == "" || matches(projected, text)
		},
	})
	if err != nil {
		return HistorySearchResult{}, err
	}
	window := HistoryWindow{
		Scope: query.Scope, QueryID: queryID, Snapshot: page.Snapshot, Returned: 0, PageSize: query.Limit,
		Coverage: page.Coverage, HasMore: page.HasMore,
		CountScope:   "query",
		HasMoreKnown: page.Coverage == maat.HistoryCoverageComplete && (page.HasMore || page.Integrity.InvalidCount == 0),
		ScannedBytes: page.ScannedBytes, VerificationBytes: page.VerificationBytes, ScannedRecords: page.ScannedRecords,
	}
	if page.AfterCursor {
		window.CountScope = "after-cursor"
	}
	if query.Evidence != "" {
		count := page.EvidenceMatches
		window.EvidenceMatches = &count
		window.EvidenceMatchesComplete = page.Coverage == maat.HistoryCoverageComplete && page.Integrity.InvalidCount == 0 && !page.AfterCursor
	}
	if page.Coverage == maat.HistoryCoveragePartial {
		window.NextCursor = page.Cursor
		window.CandidateMatches = int(page.MatchCount)
		window.CountScope = "scanned-so-far"
		if page.AfterCursor {
			window.CountScope = "after-cursor-scanned-so-far"
		}
		return HistorySearchResult{
			View:      View{Cases: []Case{}, Graph: Graph{Nodes: []Node{}, Edges: []Edge{}}},
			Integrity: page.Integrity, Window: window,
		}, nil
	}
	window.NextCursor = page.NextPageCursor
	window.CandidateMatches = int(page.MatchCount)
	window.CandidateMatchesComplete = page.Coverage == maat.HistoryCoverageComplete && page.Integrity.InvalidCount == 0 && !page.AfterCursor
	related := append(append(append([]maat.Decision{}, page.Links.Acceptances...), page.Links.RepairOutcomes...), page.Links.RepairAttempts...)
	exactSourceCounts := make(map[string]int)
	exactEvidenceCounts := make(map[string]int)
	for _, candidate := range page.Candidates {
		if candidate.Decision.Kind == "system one screen" {
			exactSourceCounts[candidate.Decision.Evidence] = candidate.SystemOneSourceCount
			exactEvidenceCounts[candidate.Decision.Evidence] = candidate.EvidenceMatchCount
		}
	}
	view := buildPage(historyDecisions(page.Candidates), related, page.Links.ReviewedResolutionFor, exactSourceCounts, exactEvidenceCounts)
	view = viewFor(append([]Case{}, view.Cases...))
	window.Returned = len(view.Cases)
	window.TotalComplete = page.Coverage == maat.HistoryCoverageComplete && page.Integrity.InvalidCount == 0 && !page.AfterCursor
	if window.TotalComplete {
		total := int(page.MatchCount)
		window.Total = &total
	}
	return HistorySearchResult{View: view, Integrity: page.Integrity, Window: window}, nil
}

func historyDecisions(candidates []maat.HistoryCandidate) []maat.Decision {
	decisions := make([]maat.Decision, 0, len(candidates))
	for _, candidate := range candidates {
		decisions = append(decisions, candidate.Decision)
	}
	return decisions
}

// BuildPage projects only the selected cases while using related outcomes to
// compute their status. Related records never become extra rows in the page.
func BuildPage(decisions, related []maat.Decision, reviewedResolutionFor []string) View {
	return buildPage(decisions, related, reviewedResolutionFor, nil, nil)
}

func buildPage(decisions, related []maat.Decision, reviewedResolutionFor []string, exactSourceCounts, exactEvidenceCounts map[string]int) View {
	allDecisions := append(append([]maat.Decision(nil), decisions...), related...)
	states := linkedCaseStates(allDecisions, exactSourceCounts, exactEvidenceCounts)
	reviewed := make(map[string]bool, len(reviewedResolutionFor))
	for _, evidence := range reviewedResolutionFor {
		reviewed[evidence] = true
	}
	cases := make([]Case, 0, len(decisions))
	for _, decision := range decisions {
		if decision.Kind == "release review attempt" && decision.ReleaseReview != nil {
			continue
		}
		if isBinaryDriftDispositionArtifact(decision, states) {
			continue
		}
		if decision.Kind == "diagnostic owner acceptance" && reviewed[decision.ResolutionFor] {
			continue
		}
		projected := projectLinkedCase(decision, states[decision.Evidence])
		cases = append(cases, projected)
	}
	sort.SliceStable(cases, func(i, j int) bool { return cases[i].Time > cases[j].Time })
	return viewFor(cases)
}

func project(d maat.Decision) Case {
	determination := strings.ToLower(strings.TrimSpace(d.Determination))
	c := Case{
		Time: d.Time, Host: d.Host, Kind: d.Kind, Category: classify(d),
		ReleaseReview: d.ReleaseReview,
		Requester:     d.Requester, Resource: d.Resource, Affected: d.Affected,
		Determination: d.Determination, Assessed: d.Assessed, Why: d.Why, Evidence: d.Evidence,
		SystemOne: d.SystemOne, SystemOneCalibration: d.SystemOneCalibration, FailureMemoryReceipt: d.FailureMemoryReceipt, FailureMemoryIncidentKeys: d.FailureMemoryIncidentKeys,
		SourceQualification: d.SourceQualification, DiskGrowthAlert: d.DiskGrowthAlert,
		Status: statusFor(determination), Priority: priorityFor(determination),
	}
	// A calibration is a completed historical comparison between an existing
	// auto-pass and an independent outcome. A block can be urgent in the
	// original screen's case; it is not an unresolved action on this receipt.
	if d.SystemOneCalibration != nil {
		c.Status = StatusResolved
		c.Priority = PriorityNormal
	}
	// This closed receipt completes only the owner's recorded disposition.
	// The original unhealthy screen and any future action remain independent.
	if d.Kind == "local prevention owner disposition" && determination == "accepted_not_repaired" {
		c.Status = StatusResolved
		c.Priority = PriorityNormal
	}
	if d.SourceQualification != nil {
		c.Determination = "unqualified"
		c.Status = StatusOpen
		c.Priority = PriorityNormal
		c.Why = "Retained lifecycle observation, not current verified acceptance. Preview the exact receipt/repository/head to replay current state. Recorded reason: " + d.Why
	}
	sum := sha256.Sum256([]byte(strings.Join([]string{d.Time, d.Host, d.Kind, d.Requester, d.Resource, d.Determination, d.Evidence}, "\x00")))
	c.ID = "maat-case-" + hex.EncodeToString(sum[:8])
	return c
}

func classify(d maat.Decision) string {
	if d.SourceQualification != nil {
		return "governance"
	}
	kind := strings.ToLower(d.Kind)
	switch {
	case strings.Contains(kind, "system one"):
		return "governance"
	case strings.Contains(kind, "cede"):
		return "allocation"
	case strings.Contains(kind, "reservation"):
		return "allocation"
	case strings.Contains(kind, "conflict"):
		return "contention"
	case strings.Contains(kind, "guard"), strings.Contains(kind, "window"), strings.Contains(kind, "ci"):
		return "governance"
	default:
		return "assessment"
	}
}

func statusFor(determination string) Status {
	switch determination {
	case "grant", "granted", "release", "released", "pass", "passed", "resolved", "complete", "completed", "accepted":
		return StatusResolved
	default:
		return StatusOpen
	}
}

func priorityFor(determination string) Priority {
	switch determination {
	case "fail", "failed", "block", "blocked", "refuse", "refused", "decline", "declined":
		return PriorityUrgent
	case "pending", "queue", "queued", "counter":
		return PriorityHigh
	default:
		return PriorityNormal
	}
}

func resolutionPath(c Case) *ResolutionPath {
	if c.Status == StatusResolved {
		return nil
	}
	if c.Kind == "failure memory preflight" && c.Evidence != "" {
		return &ResolutionPath{
			Kind: "failure_memory_recheck", Title: "Resolve the retained failure-memory finding",
			Detail:               "Use the exact retained preflight receipt and its guidance. Ma'at does not execute a producer-supplied repair or treat a historical observation as current.",
			Evidence:             c.Evidence,
			RequiresConfirmation: true,
			Steps: []ResolutionStep{
				{Level: 1, Title: "Inspect the retained evidence", Detail: "Open the exact failure-memory receipt and confirm its component, profile, operation, incident identity, and recovery guidance.", Evidence: c.Evidence},
				{Level: 2, Title: "Use the authorized bounded recovery", Detail: "Choose the approved recovery path for this operation; recovery guidance is evidence, not an executable command or blanket permission.", Evidence: c.Evidence, RequiresConfirmation: true},
				{Level: 3, Title: "Run a fresh exact-scope preflight", Detail: "Re-run the same failure-memory preflight after the bounded recovery and explicitly retain the new factual result in Casebook.", Evidence: c.Evidence, RequiresConfirmation: true},
			},
		}
	}
	if c.Kind == "diagnostic owner review" && c.Evidence != "" {
		return &ResolutionPath{
			Kind: "owner_acceptance", Title: "Record an owner acceptance",
			Detail:   "Review the exact diagnostic evidence, document the owner conclusion, and confirm it. This records a conclusion; it does not claim a system repair.",
			Evidence: c.Evidence, RequiresConfirmation: true,
		}
	}
	if c.PendingRepairAttemptEvidence != "" {
		return &ResolutionPath{
			Kind: "system_one_review", ActionID: "inspect_binary_drift_attempt", Title: "Inspect the unresolved updater attempt",
			Detail:   "Use `sirsi maat repair binary-drift --inspect-attempt --case-evidence " + c.Evidence + "` for a read-only current binary observation tied to this exact screen. The durable launch claim means Ma'at will not replay this updater; review the retained attempt and take a fresh System One screen before any new consent.",
			Evidence: c.Evidence,
		}
	}
	if c.VerifiedRepairEvidence != "" {
		return &ResolutionPath{
			Kind: "system_one_review", ActionID: "rescreen_system_one", Title: "Re-screen the remaining System One findings",
			Detail:   "The binary-drift repair outcome is retained, but it does not discharge this screen's other findings or failed floor checks. Run a fresh System One observation and review its exact evidence; no updater will be replayed from this route.",
			Evidence: c.Evidence,
		}
	}
	if c.RepairOutcomeEvidence != "" {
		return &ResolutionPath{
			Kind: "system_one_review", ActionID: "rescreen_system_one", Title: "Review the failed updater result and re-screen",
			Detail:   "The failed or unverified updater outcome is retained as evidence. Run a fresh System One observation; no updater will be replayed from this route.",
			Evidence: c.Evidence,
		}
	}
	if c.SystemOne != nil && !c.SystemOne.Floor.Passed {
		return failedFloorRecovery(c)
	}
	if c.SystemOne != nil && c.SystemOne.Gate == maat.GateEscalate {
		return &ResolutionPath{
			Kind: "system_one_review", Title: "Open an evidence-bound review",
			Detail:   "This System One screen cannot bind a sensitive or uncertain result. Record a review for the exact screen evidence, then explicitly accept its documented conclusion.",
			Evidence: c.Evidence,
		}
	}
	if repair, ok := systemOneRepair(c.SystemOne, c.Evidence); ok {
		return repair
	}
	return &ResolutionPath{
		Kind: "owner_review", Title: "Create an evidence-bound owner review",
		Detail:   "Record the exact evidence and owner review before accepting a conclusion. Ma'at does not close an open case by assumption.",
		Evidence: c.Evidence,
	}
}

// A binary-only receipt can close only the exact binary-only screen with a
// passed deterministic floor. Other findings and floor failures remain open
// for a fresh System One observation even when the updater itself verified.
func binaryRepairDischargesScreen(verdict *maat.MaatVerdict) bool {
	if verdict == nil || !verdict.Floor.Passed || len(verdict.Findings) != 1 {
		return false
	}
	finding := verdict.Findings[0]
	return maat.IsCanonicalHostDiagnosticFinding(*verdict, finding, "binary-drift")
}

// systemOneRepair projects only a singular, closed Ma'at repair reference. A
// screen with no repair, a mismatched reference, or multiple independent
// repairs still receives the evidence-bound review route above; Casebook never
// turns a producer hint into an executable command.
func systemOneRepair(verdict *maat.MaatVerdict, evidence string) (*ResolutionPath, bool) {
	if verdict == nil {
		return nil, false
	}
	if len(verdict.Findings) > 0 {
		legacyBinaryDrift, hasClosedRepair := 0, false
		for _, finding := range verdict.Findings {
			hasClosedRepair = hasClosedRepair || finding.RepairID != ""
			if finding.RepairID == "" && maat.IsCanonicalHostDiagnosticFinding(*verdict, finding, "binary-drift") {
				legacyBinaryDrift++
			}
		}
		if !hasClosedRepair && legacyBinaryDrift == 1 {
			return binaryDriftRepair(evidence), true
		}
	}
	ids := map[string]bool{}
	for _, finding := range verdict.Findings {
		if finding.RepairID != "" {
			ids[finding.RepairID] = true
		}
	}
	if len(ids) != 1 {
		return nil, false
	}
	if ids[maat.SystemOneRepairLaunchdDisabled] {
		return &ResolutionPath{
			Kind: "maat_repair", ActionID: maat.SystemOneRepairLaunchdDisabled,
			Title: "Restore the managed launchd labels", Evidence: evidence,
			Detail:               "Ma'at will re-read the currently disabled Sirsi labels, restore only the verified managed set, re-check the same diagnostic, and retain the outcome. Then create a fresh System One screen.",
			RequiresConfirmation: true,
			Steps: []ResolutionStep{
				{Level: 1, Title: "Review the retained finding", Detail: "Confirm this screen describes the disabled managed LaunchAgent state.", RequiresConfirmation: true},
				{Level: 2, Title: "Apply Ma'at's bounded recovery", Detail: "Enable and bootstrap only labels that are both managed and disabled at preflight.", RequiresConfirmation: true},
				{Level: 3, Title: "Re-screen the Mac", Detail: "Inspect the recorded recovery receipt, then create a new System One screen so the original observation is not treated as current."},
			},
		}, true
	}
	if ids[maat.SystemOneRepairLivenessWatch] {
		return &ResolutionPath{
			Kind: "maat_repair", ActionID: maat.SystemOneRepairLivenessWatch,
			Title: "Install the local liveness watch", Evidence: evidence,
			Detail:               "Review the exact watch finding. If this is genuine first use, explicitly initialize private local failure memory in the Ma'at app; incomplete state is inspected, never reset. Then Ma'at preflights and records this exact repair before installing Pantheon's managed per-user LaunchAgent.",
			RequiresConfirmation: true,
			Steps: []ResolutionStep{
				{Level: 1, Title: "Review the retained finding", Detail: "Confirm this screen describes an absent local liveness watch.", RequiresConfirmation: true},
				{Level: 2, Title: "Initialize local failure memory if needed", Detail: "The Ma'at app offers a separate, confirmed private genesis action only for genuine first use; no prior incidents are imported and interrupted state is never reset."},
				{Level: 3, Title: "Apply Ma'at's bounded recovery", Detail: "After a fresh exact finding, passing failure-memory preflight, and durable attempt record, install only the managed per-user watch from the canonical executable.", RequiresConfirmation: true},
				{Level: 4, Title: "Re-screen the Mac", Detail: "Inspect the durable attempt and exact positive plist/launchd observation, then create a new System One screen."},
			},
		}, true
	}
	if ids[maat.SystemOneRepairBinaryDrift] {
		count := 0
		for _, finding := range verdict.Findings {
			if finding.RepairID != maat.SystemOneRepairBinaryDrift {
				continue
			}
			count++
			if !maat.IsCanonicalHostDiagnosticFinding(*verdict, finding, "binary-drift") {
				return nil, false
			}
		}
		if count != 1 {
			return nil, false
		}
		return binaryDriftRepair(evidence), true
	}
	return nil, false
}

func binaryDriftRepair(evidence string) *ResolutionPath {
	return &ResolutionPath{
		Kind: "maat_repair", ActionID: maat.SystemOneRepairBinaryDrift,
		Title: "Update the Homebrew-managed Sirsi installation", Evidence: evidence,
		Detail:               "Ma'at will prepare a fresh read-only preview of the exact drifted Homebrew targets. After you review and confirm that preview, it will call Pantheon's existing Homebrew updater, re-check binary drift, and retain the outcome. Raw, unmanaged, changed, or mixed-install targets are refused; Ma'at never re-signs or replaces them.",
		RequiresConfirmation: true,
		Steps: []ResolutionStep{
			{Level: 1, Title: "Review the current installation evidence", Detail: "Inspect the retained System One finding and Ma'at's fresh target/version/hash preview. The finding text and suggested command are evidence only.", Evidence: evidence},
			{Level: 2, Title: "Confirm the supported updater", Detail: "Run only the existing Homebrew package updater for the exact preview binding. A changed preview or any non-Homebrew target is refused; no ad-hoc signing, app-bundle replacement, trust change, or service/process action is performed.", Evidence: evidence, RequiresConfirmation: true},
			{Level: 3, Title: "Inspect the fresh post-update result", Detail: "Ma'at re-runs the binary-drift diagnostic and records a separate factual receipt. The original observation stays preserved; it is not owner-accepted or marked repaired unless the fresh check is clear.", Evidence: evidence},
		},
	}
}

func failedFloorRecovery(c Case) *ResolutionPath {
	failed := make([]string, 0, len(c.SystemOne.Floor.Checks))
	for _, check := range c.SystemOne.Floor.Checks {
		if check.Passed {
			continue
		}
		item := check.Name
		if detail := strings.TrimSpace(check.Detail); detail != "" {
			item += ": " + detail
		}
		failed = append(failed, item)
	}
	sort.Strings(failed)
	correction := "Use the retained floor-check detail to make the bounded correction; Ma'at will not execute a producer-supplied command."
	for _, finding := range c.SystemOne.Findings {
		if hint := strings.TrimSpace(finding.FixHint); hint != "" {
			correction = hint
			break
		}
	}
	return &ResolutionPath{
		Kind: "system_one_floor_recovery", Title: "Resolve failed deterministic checks",
		Detail:   "Follow the three recovery levels against the retained evidence, then record the result. The original screen remains open until a new evidence-bound decision is recorded.",
		Evidence: c.Evidence, RequiresConfirmation: true,
		Steps: []ResolutionStep{
			{Level: 1, Title: "Inspect the failed evidence", Detail: strings.Join(failed, "; "), Evidence: c.Evidence},
			{Level: 2, Title: "Apply the bounded correction", Detail: correction, Evidence: c.Evidence},
			{Level: 3, Title: "Re-screen and record review", Detail: "Re-run the exact System One screen after the correction, inspect the new evidence, then explicitly record an owner review or acceptance.", Evidence: c.Evidence, RequiresConfirmation: true},
		},
	}
}

func matches(c Case, needle string) bool {
	return strings.Contains(strings.ToLower(strings.Join([]string{
		c.ID, c.Time, c.Host, c.Kind, c.Category, c.Requester, c.Resource,
		c.Affected, c.Determination, c.Assessed, c.Why, c.Evidence, c.Resolution,
		c.VerifiedRepairEvidence, c.RepairOutcomeEvidence, c.PendingRepairAttemptEvidence, resolutionText(c.NextAction),
		calibrationText(c.SystemOneCalibration), failureMemoryIncidentText(c.FailureMemoryIncidentKeys),
	}, "\n")), needle)
}

func isCanonicalCaseID(value string) bool {
	const prefix = "maat-case-"
	if len(value) != len(prefix)+16 || !strings.HasPrefix(value, prefix) {
		return false
	}
	_, err := hex.DecodeString(strings.TrimPrefix(value, prefix))
	return err == nil && value == strings.ToLower(value)
}

func failureMemoryIncidentText(keys *[]string) string {
	if keys == nil {
		return ""
	}
	return strings.Join(*keys, "\n")
}

func calibrationText(record *maat.CalibrationRecord) string {
	if record == nil {
		return ""
	}
	return strings.Join([]string{record.ScreenEvidence, record.FrontierEvidence, string(record.ScreenGate), string(record.FrontierGate)}, "\n")
}

func resolutionText(action *ResolutionPath) string {
	if action == nil {
		return ""
	}
	parts := []string{action.Kind, action.Title, action.Detail, action.Evidence}
	for _, step := range action.Steps {
		parts = append(parts, step.Title, step.Detail, step.Evidence)
	}
	return strings.Join(parts, "\n")
}

func viewFor(cases []Case) View {
	if cases == nil {
		cases = []Case{}
	}
	v := View{Cases: cases, Graph: graphFor(cases)}
	for _, c := range cases {
		v.Summary.Total++
		if c.Status == StatusResolved {
			v.Summary.Resolved++
		} else {
			v.Summary.Open++
		}
		if c.Priority == PriorityUrgent {
			v.Summary.Urgent++
		}
		if c.Priority == PriorityHigh {
			v.Summary.High++
		}
	}
	return v
}

func graphFor(cases []Case) Graph {
	nodes := map[string]Node{}
	edges := make([]Edge, 0)
	add := func(id, kind, label string) {
		if id != "" && label != "" {
			nodes[id] = Node{ID: id, Kind: kind, Label: label}
		}
	}
	for _, c := range cases {
		caseID := "decision:" + c.ID
		add(caseID, "decision", c.Kind+" · "+c.Determination)
		for _, relation := range []struct{ kind, prefix, label string }{
			{"requested_by", "agent:", c.Requester},
			{"affects", "agent:", c.Affected},
			{"assesses", "resource:", c.Resource},
			{"evidenced_by", "evidence:", c.Evidence},
		} {
			if relation.label == "" {
				continue
			}
			to := relation.prefix + relation.label
			kind := strings.TrimSuffix(relation.prefix, ":")
			add(to, kind, relation.label)
			edges = append(edges, Edge{From: caseID, To: to, Kind: relation.kind})
		}
		if calibration := c.SystemOneCalibration; calibration != nil {
			for _, evidence := range []string{calibration.ScreenEvidence, calibration.FrontierEvidence} {
				if evidence == "" {
					continue
				}
				to := "evidence:" + evidence
				add(to, "evidence", evidence)
				edges = append(edges, Edge{From: caseID, To: to, Kind: "calibrated_against"})
			}
		}
	}
	keys := make([]string, 0, len(nodes))
	for key := range nodes {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	result := Graph{Nodes: make([]Node, 0, len(keys)), Edges: edges}
	for _, key := range keys {
		result.Nodes = append(result.Nodes, nodes[key])
	}
	return result
}
