package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/SirsiMaster/sirsi-pantheon/internal/guard"
	"github.com/SirsiMaster/sirsi-pantheon/internal/help"
	"github.com/SirsiMaster/sirsi-pantheon/internal/jackal"
	"github.com/SirsiMaster/sirsi-pantheon/internal/jackal/rules"
	"github.com/SirsiMaster/sirsi-pantheon/internal/ka"
	"github.com/SirsiMaster/sirsi-pantheon/internal/liveness"
	"github.com/SirsiMaster/sirsi-pantheon/internal/mirror"
	"github.com/SirsiMaster/sirsi-pantheon/internal/output"
	"github.com/SirsiMaster/sirsi-pantheon/internal/platform"
	"github.com/SirsiMaster/sirsi-pantheon/internal/ra"
	"github.com/SirsiMaster/sirsi-pantheon/internal/reaper"
	"github.com/SirsiMaster/sirsi-pantheon/internal/selfupdate"
	"github.com/SirsiMaster/sirsi-pantheon/internal/stele"
	"github.com/SirsiMaster/sirsi-pantheon/internal/suggest"
)

var (
	anubisSudo           bool
	anubisAll            bool
	anubisDryRun         bool
	anubisConfirm        bool
	anubisYes            bool
	anubisIncludeCaution bool
	anubisOnly           []string
	anubisDocs           bool

	// apps subcommand flags
	appsGhosts    bool
	appsUnused    int
	appsSize      bool
	appsUninstall string
	appsComplete  bool
	appsWindow    bool
	appsYes       bool
)

var anubisCmd = &cobra.Command{
	Use:   "anubis",
	Short: "𓁢 Anubis — Infrastructure & Digital Hygiene Engine",
	Long: `Anubis — Scan, clean, and manage disk space.

  sirsi anubis scan           Find infrastructure waste
  sirsi anubis ghosts         Find remnants of uninstalled apps
  sirsi anubis clean          Preview and remove safe items
  sirsi anubis duplicates     Find duplicate files
  sirsi anubis monitor        Watch processes and RAM pressure`,
	RunE: func(cmd *cobra.Command, args []string) error {
		if anubisDocs {
			output.Info("Opening Anubis docs...")
			return help.OpenDocs("anubis")
		}
		return cmd.Help()
	},
}

var anubisWeighCmd = &cobra.Command{
	Use:     "scan",
	Aliases: []string{"weigh"},
	Short:   "Scan your workstation for infrastructure waste",
	RunE:    func(cmd *cobra.Command, args []string) error { return runWeigh(cmd.Context()) },
}

var anubisJudgeCmd = &cobra.Command{
	Use:     "clean",
	Aliases: []string{"judge"},
	Short:   "Clean artifacts and reclaim storage space",
	RunE:    func(cmd *cobra.Command, args []string) error { return runJudge(cmd.Context()) },
}

var anubisKaCmd = &cobra.Command{
	Use:     "ghosts",
	Aliases: []string{"ka"},
	Short:   "Find remnants of uninstalled apps",
	RunE:    func(cmd *cobra.Command, args []string) error { return runKa(cmd.Context()) },
}

var anubisMirrorCmd = &cobra.Command{
	Use:     "duplicates [directories...]",
	Aliases: []string{"mirror", "dedup"},
	Short:   "Find duplicate files",
	RunE:    runAnubisMirror,
}

var anubisGuardCmd = &cobra.Command{
	Use:     "monitor",
	Aliases: []string{"guard"},
	Short:   "Watch processes and RAM pressure",
	RunE:    runAnubisGuard,
}

var anubisAppsCmd = &cobra.Command{
	Use:   "apps",
	Short: "𓃣 List all installed applications and detect ghost residuals",
	Long: `Enumerate ALL software on macOS from multiple sources:
  - /Applications and ~/Applications
  - Homebrew casks
  - Mac App Store (via system_profiler)
  - Ka ghost scan for orphaned residuals

Flags:
  --ghosts             Show only apps with ghost residuals
  --unused <days>      Show apps not used in N+ days
  --size               Sort by size (largest first)
  --uninstall <name>   Uninstall an app (dry-run first, then confirm)
  --complete           Full removal including all residuals
  --json               JSON output
  --window             Open in a new Terminal.app window`,
	RunE: runAnubisApps,
}

func init() {
	anubisCmd.Flags().BoolVar(&anubisDocs, "docs", false, "Open Anubis web documentation in browser")

	anubisWeighCmd.Flags().BoolVar(&anubisAll, "all", false, "Scan all categories")
	anubisJudgeCmd.Flags().BoolVar(&anubisDryRun, "dry-run", true, "Preview mode")
	anubisJudgeCmd.Flags().BoolVar(&anubisConfirm, "confirm", false, "Confirm and apply (does NOT change scope — preview matches apply)")
	anubisJudgeCmd.Flags().BoolVar(&anubisYes, "yes", false, "Skip the interactive [y/N] prompt (with --confirm; for dispatchers that confirmed already)")
	anubisJudgeCmd.Flags().BoolVar(&anubisIncludeCaution, "include-caution", false, "Also target caution-tier items (applies to BOTH preview and apply)")
	anubisJudgeCmd.Flags().StringArrayVar(&anubisOnly, "only", nil, "Restrict cleanup to these exact paths (repeatable). Can only NARROW scope, never widen — lets a UI clean a user-curated subset. Applies to BOTH preview and apply.")
	anubisKaCmd.Flags().BoolVar(&anubisSudo, "sudo", false, "Enable sudo access")

	anubisAppsCmd.Flags().BoolVar(&appsGhosts, "ghosts", false, "Show only apps with ghost residuals")
	anubisAppsCmd.Flags().IntVar(&appsUnused, "unused", 0, "Show apps not used in N+ days (0 = show all)")
	anubisAppsCmd.Flags().BoolVar(&appsSize, "size", false, "Sort by size (largest first)")
	anubisAppsCmd.Flags().StringVar(&appsUninstall, "uninstall", "", "Uninstall an app by name")
	anubisAppsCmd.Flags().BoolVar(&appsComplete, "complete", false, "Full removal including all residuals (use with --uninstall)")
	anubisAppsCmd.Flags().BoolVar(&appsWindow, "window", false, "Open output in a new Terminal.app window")
	anubisAppsCmd.Flags().BoolVar(&appsYes, "yes", false, "Skip confirmation prompt (use with --uninstall)")

	anubisCmd.AddCommand(anubisWeighCmd)
	anubisCmd.AddCommand(anubisJudgeCmd)
	anubisCmd.AddCommand(anubisKaCmd)
	anubisCmd.AddCommand(anubisMirrorCmd)
	anubisCmd.AddCommand(anubisGuardCmd)
	anubisCmd.AddCommand(anubisAppsCmd)
}

func markFullScanCoverage(res *jackal.ScanResult, scanErr, ghostErr, contextErr error) {
	for _, stage := range []struct {
		name string
		err  error
	}{{"scan engine", scanErr}, {"ghost scan", ghostErr}, {"scan interrupted", contextErr}} {
		if stage.err != nil {
			res.Errors = append(res.Errors, jackal.RuleError{RuleName: stage.name, Err: stage.err})
		}
	}
	res.FullScan = true
}

func runWeigh(ctx context.Context) error {
	start := time.Now()

	if !JsonOutput {
		output.Banner()
		output.Header("Infrastructure Scan")
	}

	engine := jackal.DefaultEngine()
	engine.RegisterAll(rules.AllRules()...)

	stopSpin := output.Spinner("Scanning for infrastructure waste...")
	res, scanErr := engine.Scan(ctx, jackal.ScanOptions{})
	stopSpin()
	if res == nil {
		return fmt.Errorf("scan returned no findings: %v", scanErr)
	}
	if scanErr != nil {
		output.Warn("Scan error (partial results may follow): %v", scanErr)
	}

	// Ghost scan is part of a full scan — dead app remnants are waste too.
	stopSpin = output.Spinner("Scanning for ghost app remnants...")
	ghostScanner := ka.NewScanner()
	ghosts, ghostErr := ghostScanner.Scan(ctx, false)
	stopSpin()
	if ghostErr != nil {
		output.Warn("Ghost scan error: %v", ghostErr)
	}
	markFullScanCoverage(res, scanErr, ghostErr, ctx.Err())
	ghostFindings := 0
	for _, g := range ghosts {
		// Add ghost findings to the scan result so they appear in persisted output.
		for _, r := range g.Residuals {
			// Caches and logs are safe to delete. Preferences and app data need review.
			sev := jackal.SeveritySafe
			rType := string(r.Type)
			if rType == "preferences" || rType == "application_support" || rType == "containers" || rType == "group_containers" {
				sev = jackal.SeverityCaution
			}
			res.Findings = append(res.Findings, jackal.Finding{
				RuleName:    "ka_ghost",
				Category:    jackal.CategoryGeneral,
				Description: fmt.Sprintf("Ghost: %s (%s)", g.AppName, rType),
				Path:        r.Path,
				SizeBytes:   r.SizeBytes,
				FileCount:   r.FileCount,
				Severity:    sev,
				IsDir:       true,
			})
			ghostFindings++
		}
	}
	if ghostFindings > 0 {
		res.RulesWithFindings++
	}
	// Ghost scan runs after the rule engine. Normalize once all producers have
	// contributed so the same physical path cannot inflate the cleanup total or
	// appear twice with competing actions.
	jackal.NormalizeFindings(res)

	// Enrich every finding with advisory intelligence.
	jackal.EnrichAdvisory(res)

	elapsed := time.Since(start)

	// Persist findings to disk so dashboard/judge can read them.
	if err := jackal.Persist(res, elapsed); err != nil {
		return fmt.Errorf("scan persistence: %w", err)
	}
	if len(res.Errors) > 0 {
		output.Warn("Scan is incomplete: %d stage(s) failed; findings are partial", len(res.Errors))
	}

	// Inscribe to Stele for dashboard awareness.
	catBreakdown := make(map[string]string)
	for cat, summary := range res.ByCategory {
		catBreakdown[string(cat)] = fmt.Sprintf("%d findings, %s", summary.Findings, jackal.FormatSize(summary.TotalSize))
	}
	catBreakdown["total_size"] = fmt.Sprintf("%d", res.TotalSize)
	catBreakdown["total_findings"] = fmt.Sprintf("%d", len(res.Findings))
	catBreakdown["rules_ran"] = fmt.Sprintf("%d", res.RulesRan)
	stele.Inscribe("anubis", stele.TypeAnubisScan, "", catBreakdown)

	// JSON output mode — full structured results.
	if JsonOutput {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(res)
	}

	// Terminal output — summary table + top findings.
	dashMap := map[string]string{
		"Ready for Review":   jackal.FormatSize(res.ReclaimableSize),
		"Inventory Reviewed": jackal.FormatSize(res.TotalSize),
		"Pillars Ran":        fmt.Sprintf("%d", res.RulesRan),
		"Findings":           fmt.Sprintf("%d", len(res.Findings)),
	}
	if len(ghosts) > 0 {
		dashMap["Ghosts"] = fmt.Sprintf("%d", len(ghosts))
	}
	output.Dashboard(dashMap)

	// Show category breakdown.
	if len(res.ByCategory) > 0 {
		var catRows [][]string
		for cat, summary := range res.ByCategory {
			catRows = append(catRows, []string{
				string(cat),
				fmt.Sprintf("%d", summary.Findings),
				jackal.FormatSize(summary.TotalSize),
			})
		}
		sort.Slice(catRows, func(i, j int) bool { return catRows[i][2] > catRows[j][2] })
		output.Table([]string{"Category", "Findings", "Size"}, catRows)
	}

	// Show top 10 individual findings with advisories.
	limit := 10
	if len(res.Findings) < limit {
		limit = len(res.Findings)
	}
	if limit > 0 {
		output.Info("Top %d findings:", limit)
		for _, f := range res.Findings[:limit] {
			sev := "🟢"
			if f.Severity == jackal.SeverityCaution {
				sev = "🟡"
			} else if f.Severity == jackal.SeverityWarning {
				sev = "🟠"
			}
			fix := ""
			if f.CanFix {
				fix = " → " + f.Remediation
			}
			output.Dim("  %s %s — %s (%s)", sev, f.Description, output.ShortenPath(f.Path), jackal.FormatSize(f.SizeBytes))
			if f.Advisory != "" {
				output.Dim("    %s%s", f.Advisory, fix)
			}
		}
		if len(res.Findings) > limit {
			output.Dim("  ... and %d more findings.", len(res.Findings)-limit)
		}
	}

	// Structured result contract
	result := &output.CommandResult{
		Command:  "sirsi scan",
		Summary:  fmt.Sprintf("Found %s ready for review across %d findings", jackal.FormatSize(res.ReclaimableSize), len(res.Findings)),
		Duration: elapsed,
	}
	result.AddEvidence("Ready for review", jackal.FormatSize(res.ReclaimableSize))
	result.AddEvidence("Inventory reviewed", jackal.FormatSize(res.TotalSize))
	result.AddEvidence("Rules ran", fmt.Sprintf("%d", res.RulesRan))
	result.AddEvidence("Findings", fmt.Sprintf("%d", len(res.Findings)))
	if len(ghosts) > 0 {
		result.AddEvidence("Ghost apps", fmt.Sprintf("%d", len(ghosts)))
	}
	if scanErr != nil {
		result.AddWarning("Scan completed with errors: %v", scanErr)
	}
	if ghostErr != nil {
		result.AddWarning("Ghost scan completed with errors: %v", ghostErr)
	}
	safeCount := 0
	for _, f := range res.Findings {
		if f.Severity == jackal.SeveritySafe && f.CanFix {
			safeCount++
		}
	}
	if safeCount > 0 {
		result.AddNextAction("sirsi clean", fmt.Sprintf("Remove %d safe items (moved to Trash)", safeCount))
	}
	if len(ghosts) > 0 {
		result.AddNextAction("sirsi ghosts", "Review and exorcise ghost app remnants")
	}
	result.AddNextAction("sirsi purge", "Remove stale build artifacts (node_modules, target, etc.)")
	result.AddNextAction("sirsi diagnose", "Check system health (RAM, disk, kernel panics)")
	result.Render()
	return nil
}

// selectCleanTargets returns the findings `sirsi clean` targets, given whether
// caution-tier items are included. Scope is a function of severity + the
// include-caution toggle ONLY — there is deliberately NO `confirm` parameter,
// so the dry-run preview and the --confirm apply operate on the IDENTICAL set
// (Rule A1: preview must match apply; apply cannot widen scope). SeverityWarning
// findings are never auto-cleaned.
func selectCleanTargets(findings []jackal.Finding, includeCaution bool) []jackal.Finding {
	var safe, caution []jackal.Finding
	nonTrash := map[string]bool{"docker_dangling_images": true}
	for _, rule := range rules.AllRules() {
		if capability, ok := rule.(interface{ TrashCompatible() bool }); ok && !capability.TrashCompatible() {
			nonTrash[rule.Name()] = true
		}
	}
	for _, f := range findings {
		// Exclude persisted findings for known non-Trash operations from both
		// preview and apply, including scans recorded by older versions.
		if nonTrash[f.RuleName] {
			continue
		}
		switch f.Severity {
		case jackal.SeveritySafe:
			safe = append(safe, f)
		case jackal.SeverityCaution:
			caution = append(caution, f)
		}
	}
	target := safe
	if includeCaution {
		target = append(target, caution...)
	}
	return target
}

// narrowToPaths restricts an already-selected clean target to the exact paths in
// `only`. It is a pure INTERSECTION: the result is always a subset of `target`,
// so it can only reduce scope, never widen it — the safety property that lets a
// UI hand the user a per-item selection without ever expanding what `clean`
// touches. An empty `only` means "no restriction" and returns target unchanged.
// A path in `only` that isn't in target is simply ignored (can't add findings).
func narrowToPaths(target []jackal.Finding, only []string) []jackal.Finding {
	if len(only) == 0 {
		return target
	}
	want := make(map[string]bool, len(only))
	for _, p := range only {
		want[p] = true
	}
	var out []jackal.Finding
	for _, f := range target {
		if want[f.Path] {
			out = append(out, f)
		}
	}
	return out
}

// cleanAction is what runJudge does after target selection.
type cleanAction int

const (
	cleanActionPreview cleanAction = iota // dry-run: render the plan, change nothing
	cleanActionPrompt                     // interactive [y/N] on stdin, then apply
	cleanActionApply                      // apply without the prompt (--yes)
)

// decideCleanAction is the pure gate for the clean flow (TUI design proof gap
// V2). --yes ONLY suppresses the interactive stdin prompt — for programmatic
// dispatchers (TUI/menubar/dashboard) that rendered their OWN confirmation and
// would otherwise deadlock on the [y/N] read. It never changes WHAT is cleaned:
// scope stays a function of severity + --include-caution alone (Rule A1,
// selectCleanTargets), and --yes without --confirm remains a dry-run.
func decideCleanAction(dryRun, confirm, yes bool) cleanAction {
	if dryRun && !confirm {
		return cleanActionPreview
	}
	if yes {
		return cleanActionApply
	}
	return cleanActionPrompt
}

func runJudge(ctx context.Context) error {
	start := time.Now()
	action := decideCleanAction(anubisDryRun, anubisConfirm, anubisYes)
	if JsonOutput && action == cleanActionPrompt {
		message := "Interactive cleanup confirmation is unavailable with --json. Review the preview, then use --confirm --yes only after separately confirming the selection."
		return reportCleanJSONError(start, message, errors.New("interactive confirmation unavailable in JSON mode"))
	}
	if !JsonOutput {
		output.Banner()
		output.Header("Cleanup")
		// State the safety boundary before reading a scan or returning an empty
		// plan. A dry run may legitimately find nothing cleanable, but it must
		// never look like an apply operation to either a person or an automation.
		if action == cleanActionPreview {
			output.Info("Dry run: preview only; nothing will be moved or deleted.")
		}
	}

	// Load latest scan results.
	persisted, err := jackal.LoadLatest()
	if err == nil && persisted.Findings == nil {
		err = errors.New("invalid scan: missing findings array")
	}
	if err != nil {
		message := "The latest scan could not be read or parsed. Run `sirsi scan` to refresh."
		if errors.Is(err, os.ErrNotExist) {
			message = "No scan results found. Run `sirsi scan` first."
		}
		if JsonOutput {
			return reportCleanJSONError(start, message, fmt.Errorf("load findings: %w", err))
		}
		output.Error("%s", message)
		return fmt.Errorf("load findings: %w", err)
	}

	if len(persisted.Findings) == 0 {
		if JsonOutput {
			return renderEmptyCleanJSON(action, start, "No findings in the latest scan.")
		}
		output.Success("No findings to judge. System is clean.")
		return nil
	}

	if !JsonOutput {
		output.Info("Loaded %d findings from scan at %s (%s waste)",
			len(persisted.Findings),
			persisted.Timestamp.Format("15:04:05"),
			jackal.FormatSize(persisted.TotalSize))
	}

	// Rebuild Finding structs from persisted data for the engine.
	var findings []jackal.Finding
	for _, pf := range persisted.Findings {
		f := jackal.Finding{
			RuleName:    pf.RuleName,
			Category:    pf.Category,
			Description: pf.Description,
			Path:        pf.Path,
			SizeBytes:   pf.SizeBytes,
			Severity:    pf.Severity,
			IsDir:       pf.IsDir,
			FileCount:   pf.FileCount,
		}
		if pf.LastModified != "" {
			f.LastModified, _ = time.Parse(time.RFC3339, pf.LastModified)
		}
		findings = append(findings, f)
	}

	// The selector does not depend on --confirm. A later invocation may read a
	// newer scan, and selected files may change or fail before a move completes.
	target := selectCleanTargets(findings, anubisIncludeCaution)
	// --only narrows the set to a UI-curated subset. It runs BEFORE the
	// dry-run/confirm split, so preview and apply target the identical set
	// (Rule A1). Intersection-only: it can never widen scope.
	target = narrowToPaths(target, anubisOnly)

	if len(target) == 0 {
		if JsonOutput {
			message := "No findings eligible for Trash cleanup."
			if len(anubisOnly) > 0 {
				message = "None of the selected paths are cleanable in the latest scan."
			}
			return renderEmptyCleanJSON(action, start, message)
		}
		if len(anubisOnly) > 0 {
			output.Info("None of the selected paths are cleanable in the latest scan. Run `sirsi scan` to refresh.")
			return nil
		}
		output.Info("No findings eligible for Trash cleanup. Use --include-caution to also target caution items.")
		return nil
	}

	// Show what would be cleaned.
	var totalCleanable int64
	for _, f := range target {
		totalCleanable += f.SizeBytes
	}

	if JsonOutput && action == cleanActionPreview {
		return renderCleanPreviewJSON(target, totalCleanable, start, "")
	}
	if !JsonOutput {
		output.Info("Cleaning %d findings (%s):", len(target), jackal.FormatSize(totalCleanable))
		limit := 10
		if len(target) < limit {
			limit = len(target)
		}
		for _, f := range target[:limit] {
			output.Dim("  %s — %s (%s)", f.Description, output.ShortenPath(f.Path), jackal.FormatSize(f.SizeBytes))
		}
		if len(target) > limit {
			output.Dim("  ... and %d more", len(target)-limit)
		}
	}

	// The gate: dry-run preview, interactive prompt, or prompt-free apply.
	// --yes only skips the stdin read — the target set above is already final.
	switch action {
	case cleanActionPreview:
		// Dry-run mode (default) — just show the plan.
		cr := &output.CommandResult{
			Command:  "sirsi clean",
			Summary:  fmt.Sprintf("Dry run: %d items (%s) would be cleaned", len(target), jackal.FormatSize(totalCleanable)),
			Duration: time.Since(start),
		}
		cr.AddEvidence("Cleanable items", fmt.Sprintf("%d", len(target)))
		cr.AddEvidence("Estimated target size", jackal.FormatSize(totalCleanable))
		cr.AddNextAction("sirsi clean --confirm", "Apply cleanup (items moved to Trash)")
		cr.AddNextAction("sirsi scan", "Run a fresh scan to update findings")
		cr.Render()
		return nil

	case cleanActionPrompt:
		// Confirm interactively.
		fmt.Fprintf(os.Stderr, "\n  Proceed? Items will be moved to Trash. [y/N] ")
		reader := bufio.NewReader(os.Stdin)
		response, _ := reader.ReadString('\n')
		response = strings.TrimSpace(strings.ToLower(response))
		if response != "y" && response != "yes" {
			output.Info("Canceled.")
			return nil
		}
	}

	// Execute cleanup. Safety here is real, not a demo brake: scan-derived
	// findings only, filtered to safe (or caution via --include-caution),
	// protected paths hardcoded in internal/cleaner, the user confirmed
	// ([y/N] above, or their dispatcher's own confirmation via --yes), and
	// every move is trash-first (recoverable).
	engine := jackal.DefaultEngine()
	engine.RegisterAll(rules.AllRules()...)

	cleanResult, err := engine.Clean(ctx, target, jackal.CleanOptions{
		DryRun:   false,
		Confirm:  true,
		UseTrash: true,
	})
	if err != nil {
		return fmt.Errorf("clean failed: %w", err)
	}

	// Inscribe judgment to Stele.
	stele.Inscribe("anubis", stele.TypeAnubisJudge, "", map[string]string{
		"cleaned":               fmt.Sprintf("%d", cleanResult.Cleaned),
		"bytes_target_estimate": fmt.Sprintf("%d", cleanResult.BytesFreed),
		"skipped":               fmt.Sprintf("%d", cleanResult.Skipped),
		"errors":                fmt.Sprintf("%d", len(cleanResult.Errors)),
	})

	cr, outcomeErr := cleanApplyOutcome(cleanResult, time.Since(start))
	cr.Render()
	return outcomeErr
}

// cleanJSONReportedError preserves the nonzero exit without printing a second,
// styled error after the structured result has already been written.
type cleanJSONReportedError struct{ err error }

func (e cleanJSONReportedError) Error() string { return e.err.Error() }
func (e cleanJSONReportedError) Unwrap() error { return e.err }

type cleanPreviewTarget struct {
	Path      string          `json:"path"`
	Rule      string          `json:"rule"`
	Severity  jackal.Severity `json:"severity"`
	SizeBytes int64           `json:"size_bytes"`
}

const (
	maxCleanPreviewTargets = 10000
	maxCleanPreviewBytes   = 4 << 20
)

func cleanPreviewTooLarge(start time.Time) error {
	message := "The preview is too large to return as JSON; narrow the selection with --only."
	return reportCleanJSONError(start, message, errors.New("clean preview exceeds JSON limit"))
}

func reportCleanJSONError(start time.Time, message string, cause error) error {
	report := &output.CommandResult{Command: "sirsi clean", Status: "error", Summary: message, Duration: time.Since(start)}
	report.AddError("%s", message)
	if err := json.NewEncoder(os.Stdout).Encode(report); err != nil {
		return fmt.Errorf("write clean error JSON: %w", err)
	}
	return cleanJSONReportedError{err: cause}
}

func renderEmptyCleanJSON(action cleanAction, start time.Time, message string) error {
	if action == cleanActionPreview {
		return renderCleanPreviewJSON(nil, 0, start, message)
	}
	report := &output.CommandResult{Command: "sirsi clean", Status: "no_action", Summary: message, Duration: time.Since(start)}
	return json.NewEncoder(os.Stdout).Encode(report)
}

// Keep the established CommandResult fields while adding exact target rows.
// The result is an estimate from the saved scan, not an execution receipt.
func renderCleanPreviewJSON(target []jackal.Finding, total int64, start time.Time, reason string) error {
	if len(target) > maxCleanPreviewTargets {
		return cleanPreviewTooLarge(start)
	}
	summary := fmt.Sprintf("Dry run: %d items (%s) would be cleaned", len(target), jackal.FormatSize(total))
	if reason != "" {
		summary = "Dry run: " + reason
	}
	report := &output.CommandResult{Command: "sirsi clean", Status: "preview", Summary: summary, Duration: time.Since(start)}
	report.AddEvidence("Cleanable items", fmt.Sprintf("%d", len(target)))
	report.AddEvidence("Estimated target size", jackal.FormatSize(total))
	report.AddNextAction("sirsi scan", "Run a fresh scan to update findings")
	data, err := json.Marshal(report)
	if err != nil {
		return fmt.Errorf("marshal clean preview: %w", err)
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(data, &object); err != nil {
		return fmt.Errorf("prepare clean preview: %w", err)
	}
	var rows bytes.Buffer
	_ = rows.WriteByte('[')
	for _, finding := range target {
		if len(finding.Path)+len(finding.RuleName) > maxCleanPreviewBytes {
			return cleanPreviewTooLarge(start)
		}
		row, err := json.Marshal(cleanPreviewTarget{Path: finding.Path, Rule: finding.RuleName, Severity: finding.Severity, SizeBytes: finding.SizeBytes})
		if err != nil {
			return fmt.Errorf("marshal clean target: %w", err)
		}
		if rows.Len()+len(row)+2 > maxCleanPreviewBytes {
			return cleanPreviewTooLarge(start)
		}
		if rows.Len() > 1 {
			_ = rows.WriteByte(',')
		}
		_, _ = rows.Write(row)
	}
	_ = rows.WriteByte(']')
	object["targets"] = rows.Bytes()
	document, err := json.Marshal(object)
	if err != nil {
		return fmt.Errorf("marshal clean preview: %w", err)
	}
	// The native caller caps stdout and stderr together at 4 MiB. JSON mode
	// writes no human diagnostics, and the newline is part of stdout's budget.
	if len(document)+1 > maxCleanPreviewBytes {
		return cleanPreviewTooLarge(start)
	}
	_, err = os.Stdout.Write(append(document, '\n'))
	return err
}

// cleanApplyOutcome reports operation results without treating a move to Trash
// as measured free disk space. Error text may contain sensitive local paths, so
// the result reports a count rather than copying it into other surfaces.
func cleanApplyOutcome(result *jackal.CleanResult, duration time.Duration) (*output.CommandResult, error) {
	summary := fmt.Sprintf("Cleanup processed %d items (%s estimated).", result.Cleaned, jackal.FormatSize(result.BytesFreed))
	if len(result.Errors) > 0 {
		summary = fmt.Sprintf("Cleanup incomplete: %d items processed; %d errors.", result.Cleaned, len(result.Errors))
	}
	cr := &output.CommandResult{
		Command:  "sirsi clean",
		Summary:  summary,
		Duration: duration,
	}
	cr.AddEvidence("Items processed", fmt.Sprintf("%d", result.Cleaned))
	cr.AddEvidence("Estimated target size", jackal.FormatSize(result.BytesFreed))
	if result.Skipped > 0 {
		cr.AddWarning("Skipped %d items (protected or errors)", result.Skipped)
	}
	if len(result.Errors) > 0 {
		cr.AddError("%d cleanup errors; details are not included in this result", len(result.Errors))
	}
	cr.AddNextAction("sirsi scan", "Verify cleanup with a fresh scan")
	cr.AddNextAction("sirsi ghosts", "Hunt remaining ghost app residuals")
	cr.AddNextAction("sirsi diagnose", "Check overall system health")
	if len(result.Errors) > 0 {
		return cr, fmt.Errorf("cleanup incomplete: %d errors; review the result and rescan", len(result.Errors))
	}
	return cr, nil
}

func cleanupApplyPaused() bool {
	return os.Getenv("SIRSI_ALLOW_CLEAN_APPLY") != "1"
}

// ghostResidualJSON is one residual path in the structured ghosts contract —
// field names match the dashboard's /api/ghosts shape (the established
// structured-ghost convention in this repo).
type ghostResidualJSON struct {
	Path      string   `json:"path"`
	Type      string   `json:"type"`
	SizeBytes int64    `json:"size_bytes"`
	FileCount int      `json:"file_count"`
	Members   []string `json:"members"`
}

// ghostJSON is one ghost app with its residuals.
type ghostJSON struct {
	AppName          string              `json:"app_name"`
	BundleID         string              `json:"bundle_id"`
	TotalSizeBytes   int64               `json:"total_size_bytes"`
	TotalFiles       int                 `json:"total_files"`
	InLaunchServices bool                `json:"in_launch_services"`
	Residuals        []ghostResidualJSON `json:"residuals"`
}

// ghostReport is the `sirsi ghosts --json` contract (TUI design proof gap V3):
// real paths, kinds, and sizes for per-app drill-in and per-item toggles —
// not display strings. Follows the scan --json convention of emitting the
// structured payload directly (jackal.ScanResult), not CommandResult evidence.
type ghostReport struct {
	Command         string      `json:"command"`
	Summary         string      `json:"summary"`
	GhostCount      int         `json:"ghost_count"`
	TotalWasteBytes int64       `json:"total_waste_bytes"`
	TotalWaste      string      `json:"total_waste"`
	Ghosts          []ghostJSON `json:"ghosts"`
	ReviewID        string      `json:"review_id,omitempty"`
	Warnings        []string    `json:"warnings,omitempty"`
}

// buildGhostReport assembles the structured contract from a ka scan — pure,
// so tests pin the shape without scanning a real filesystem. Ghosts are
// sorted by size (largest waste first, ties by name) because the scanner
// merges from a map: a stable order is part of the contract.
func buildGhostReport(ghosts []ka.Ghost, scanErr error) ghostReport {
	r := ghostReport{
		Command: "sirsi ghosts",
		Ghosts:  []ghostJSON{},
	}
	for _, g := range ghosts {
		gj := ghostJSON{
			AppName:          g.AppName,
			BundleID:         g.BundleID,
			TotalSizeBytes:   g.TotalSize,
			TotalFiles:       g.TotalFiles,
			InLaunchServices: g.InLaunchServices,
			Residuals:        []ghostResidualJSON{},
		}
		for _, res := range g.Residuals {
			gj.Residuals = append(gj.Residuals, ghostResidualJSON{
				Path:      res.Path,
				Type:      string(res.Type),
				SizeBytes: res.SizeBytes,
				FileCount: res.FileCount,
				Members:   []string{},
			})
		}
		r.Ghosts = append(r.Ghosts, gj)
		r.TotalWasteBytes += g.TotalSize
	}
	sort.SliceStable(r.Ghosts, func(i, j int) bool {
		if r.Ghosts[i].TotalSizeBytes != r.Ghosts[j].TotalSizeBytes {
			return r.Ghosts[i].TotalSizeBytes > r.Ghosts[j].TotalSizeBytes
		}
		return r.Ghosts[i].AppName < r.Ghosts[j].AppName
	})
	r.GhostCount = len(r.Ghosts)
	r.TotalWaste = jackal.FormatSize(r.TotalWasteBytes)
	if r.GhostCount == 0 {
		r.Summary = "No ghost app remnants detected"
	} else {
		r.Summary = fmt.Sprintf("Found %d ghost apps with %s of reclaimable waste", r.GhostCount, r.TotalWaste)
	}
	if scanErr != nil {
		r.Warnings = append(r.Warnings, fmt.Sprintf("Scan completed with errors: %v", scanErr))
	}
	return r
}

func runKa(ctx context.Context) error {
	scanner := ka.NewScanner()
	return runKaWith(ctx, scanner.Scan)
}

func runKaWith(ctx context.Context, scan func(context.Context, bool) ([]ka.Ghost, error)) error {
	start := time.Now()
	if !JsonOutput {
		output.Banner()
		output.Header("Ghost App Detection")
	}

	stopSpin := output.Spinner("Detecting ghost app remnants...")
	ghosts, err := scan(ctx, anubisSudo)
	stopSpin()
	if err != nil {
		return fmt.Errorf("ghost scan unavailable: %w", err)
	}

	var totalWaste int64
	for _, g := range ghosts {
		if g.TotalSize < 0 || g.TotalSize > math.MaxInt64-totalWaste {
			return fmt.Errorf("ghost scan totals are invalid or too large")
		}
		totalWaste += g.TotalSize
	}

	// JSON mode — the structured contract (paths + kinds + sizes), not
	// CommandResult display strings (TUI design proof gap V3).
	if JsonOutput {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		report := buildGhostReport(ghosts, nil)
		var snapshots map[string]ghostPathSnapshot
		report.ReviewID, snapshots, err = ghostReview(ghosts, "", os.Lstat)
		if err != nil {
			report.Warnings = append(report.Warnings, "A complete bounded cleanup review is unavailable. No cleanup can be authorized from this report; check permissions or narrow the scope.")
			return enc.Encode(report)
		}
		for i := range report.Ghosts {
			for j := range report.Ghosts[i].Residuals {
				residual := &report.Ghosts[i].Residuals[j]
				for _, member := range snapshots[residual.Path].Members {
					residual.Members = append(residual.Members, member.Path)
				}
			}
		}
		return enc.Encode(report)
	}

	elapsed := time.Since(start)

	result := &output.CommandResult{
		Command:  "sirsi ghosts",
		Duration: elapsed,
	}
	if len(ghosts) == 0 {
		result.Summary = "No ghost app remnants detected"
	} else {
		result.Summary = fmt.Sprintf("Found %d ghost apps with %s of reclaimable waste", len(ghosts), jackal.FormatSize(totalWaste))
	}
	result.AddEvidence("Ghost apps", fmt.Sprintf("%d", len(ghosts)))
	result.AddEvidence("Waste", jackal.FormatSize(totalWaste))
	for _, g := range ghosts {
		result.AddEvidence(g.AppName, fmt.Sprintf("%d residuals, %s", len(g.Residuals), jackal.FormatSize(g.TotalSize)))
	}
	if len(ghosts) > 0 {
		result.AddNextAction("sirsi scan", "Run a full scan, then sirsi clean --confirm to remove (trash-first)")
	}
	result.AddNextAction("sirsi scan", "Full infrastructure waste scan")
	result.AddNextAction("sirsi diagnose", "Check system health")
	result.Render()
	return nil
}

// ghostsCleanConfirm/App back the `sirsi ghosts clean` flags. Rule A1: clean is
// DRY-RUN by default (preview), trash-first (recoverable), protected-path aware,
// and never touches a residual that needs admin rights.
var (
	ghostsCleanConfirm  bool
	ghostsCleanApp      string
	ghostsCleanReviewID string
)

var ghostsCleanCmd = &cobra.Command{
	Use:   "clean",
	Short: "Move ghost app remnants to Trash (safe: dry-run default, trash-first, protected-path aware)",
	Long: `Reclaim the residual files left by uninstalled apps that 'sirsi ghosts'
found. SAFE BY DEFAULT (Rule A1): previews unless --confirm; moves to Trash
(recoverable) rather than deleting; skips protected system paths and anything
that needs admin rights.

  sirsi ghosts clean                 preview what would be trashed
  sirsi ghosts clean --confirm --review-id ID   move only the reviewed findings to Trash
  sirsi ghosts clean --app "Sky"     scope to one ghost app`,
	RunE: runGhostsClean,
}

// underProtected reports whether absPath is at/under any protected prefix — the
// hardcoded safety set the cleaner uses (Rule A1: never removable by flag/input).
func underProtected(absPath string, prefixes []string) bool {
	for _, prefix := range prefixes {
		prefix = filepath.Clean(prefix)
		if absPath == prefix || strings.HasPrefix(absPath, strings.TrimRight(prefix, "/")+"/") {
			return true
		}
	}
	return false
}

// ghostUnderProtected also resolves existing ancestors and fails closed if
// they cannot be checked. The lexical helper remains useful for pure checks.
func ghostUnderProtected(absPath string, prefixes []string) bool {
	if !filepath.IsAbs(absPath) || filepath.Clean(absPath) != absPath {
		return true
	}
	// Resolve ancestors, not the final component: moving a symlink moves the
	// link itself. Unresolvable ancestors or protected prefixes fail closed.
	parent, err := filepath.EvalSymlinks(filepath.Dir(absPath))
	if err != nil {
		return true
	}
	resolved := filepath.Join(parent, filepath.Base(absPath))
	within := func(path, prefix string) bool {
		return path == prefix || strings.HasPrefix(path, strings.TrimRight(prefix, "/")+"/")
	}
	for _, p := range prefixes {
		p = filepath.Clean(p)
		if !filepath.IsAbs(p) || within(absPath, p) || within(resolved, p) {
			return true
		}
		canonical, err := filepath.EvalSymlinks(p)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return true
		}
		if within(absPath, canonical) || within(resolved, canonical) {
			return true
		}
	}
	return false
}

func runGhostsClean(cmd *cobra.Command, args []string) error {
	scanner := ka.NewScanner()
	return runGhostsCleanWith(cmd, scanner.Scan, platform.Current().MoveToTrash)
}

func runGhostsCleanWith(cmd *cobra.Command, scan func(context.Context, bool) ([]ka.Ghost, error), move func(string) error) error {
	return runGhostsCleanWithPolicy(cmd, scan, move, platform.Current().ProtectedPrefixes())
}

func runGhostsCleanWithPolicy(cmd *cobra.Command, scan func(context.Context, bool) ([]ka.Ghost, error), move func(string) error, protected []string) error {
	start := time.Now()
	ghosts, scanErr := scan(cmd.Context(), false) // never sudo in the one-click path
	if scanErr != nil {
		return fmt.Errorf("ghost scan unavailable; no cleanup attempted: %w", scanErr)
	}

	var toTrash []ka.Residual
	var skippedSudo, skippedProtected int
	for _, g := range ghosts {
		if ghostsCleanApp != "" && !strings.EqualFold(g.AppName, ghostsCleanApp) {
			continue
		}
		for _, r := range g.Residuals {
			switch {
			case r.RequiresSudo:
				skippedSudo++
			case ghostUnderProtected(r.Path, protected):
				skippedProtected++
			default:
				toTrash = append(toTrash, r)
			}
		}
	}
	reviewID, snapshots, err := ghostReview(ghosts, ghostsCleanApp, os.Lstat)
	if err != nil {
		return fmt.Errorf("ghost review unavailable; no cleanup attempted: %w", err)
	}
	if ghostsCleanConfirm {
		if !validGhostReviewID(ghostsCleanReviewID) {
			return fmt.Errorf("ghost review required; no cleanup attempted; preview and supply --review-id")
		}
		if ghostsCleanReviewID != reviewID {
			return fmt.Errorf("ghost review changed; no cleanup attempted; refresh and review again")
		}
	}
	var bytes int64
	for _, r := range toTrash {
		if r.SizeBytes > math.MaxInt64-bytes {
			return fmt.Errorf("ghost cleanup totals overflow; no cleanup attempted")
		}
		bytes += r.SizeBytes
	}

	res := &output.CommandResult{Command: "sirsi ghosts clean", BriefTitle: "Clean Ghost Remnants", Status: "ok"}
	res.Duration = time.Since(start)

	if len(toTrash) == 0 {
		res.Summary = "No safe ghost remnants to clean — nothing to do."
		if skippedProtected+skippedSudo > 0 {
			res.AddWarning("%d item(s) skipped (protected path or need admin rights).", skippedProtected+skippedSudo)
		}
		res.Render()
		return nil
	}

	if !ghostsCleanConfirm {
		// DRY-RUN (default): show what WOULD move to Trash.
		res.Summary = fmt.Sprintf("Would move %d ghost remnant(s) to Trash — %s reclaimable. Review every path, then use --confirm --review-id with the ID shown and the same --app scope, if any.", len(toTrash), jackal.FormatSize(bytes))
		res.AddEvidence("Review ID", reviewID)
		for _, r := range toTrash {
			res.AddEvidence(r.Path, jackal.FormatSize(r.SizeBytes))
			for _, member := range snapshots[r.Path].Members {
				res.AddEvidence(member.Path, "inside reviewed folder")
			}
		}
		if skippedProtected+skippedSudo > 0 {
			res.AddWarning("%d item(s) will be left alone (protected path or need admin rights).", skippedProtected+skippedSudo)
		}
		res.AddWarning("After reviewing the complete list, use --confirm --review-id with this ID and the same --app scope, if any.")
		res.Render()
		return nil
	}

	// CONFIRM: trash-first (recoverable), one item at a time so one failure
	// never aborts the rest.
	var trashed int
	var freed int64
	for _, r := range toTrash {
		if ghostUnderProtected(r.Path, protected) {
			res.AddError("A reviewed path is protected or could not be resolved; stop and rescan.")
			break
		}
		current, snapshotErr := ghostRecheckPath(r.Path, os.Lstat)
		if snapshotErr != nil || !reflect.DeepEqual(current, snapshots[r.Path]) {
			res.AddError("A reviewed residual or its contents changed; stop and rescan.")
			break
		}
		if err := move(r.Path); err != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("%s: %v", output.ShortenPath(r.Path), err))
			continue
		}
		trashed++
		freed += r.SizeBytes
	}
	if len(res.Errors) > 0 {
		res.Status = "error"
	}
	res.Summary = fmt.Sprintf("Moved %d ghost remnant(s) to Trash — %s reclaimed (recoverable until you empty it).", trashed, jackal.FormatSize(freed))
	if skippedProtected+skippedSudo > 0 {
		res.AddWarning("%d item(s) left alone (protected path or need admin rights).", skippedProtected+skippedSudo)
	}
	res.NextActions = append(res.NextActions,
		output.NextAction{Label: "Re-scan", Command: "sirsi ghosts", Description: "Confirm the remnants are gone."},
	)
	res.Render()
	if len(res.Errors) > 0 {
		return fmt.Errorf("ghost cleanup incomplete; inspect the result and rescan")
	}
	return nil
}

func runAnubisMirror(cmd *cobra.Command, args []string) error {
	start := time.Now()
	output.Banner()
	output.Header("Duplicate File Detection")

	// Default to the CURRENT DIRECTORY when no path is given. Duplicate
	// detection (3-phase hash) over all of $HOME can take minutes and read as
	// "hung" with no visible completion — a command should scope to where you
	// are and finish promptly. Pass directories to widen (e.g.
	// `sirsi duplicates ~`). Without any path, mirror.Scan returns "no paths
	// specified" and the discarded error left res nil → panic on first deref.
	paths := args
	spinMsg := "Scanning for duplicate files..."
	if len(paths) == 0 {
		if cwd, err := os.Getwd(); err == nil {
			paths = []string{cwd}
			spinMsg = "Scanning current directory for duplicates (pass a path to widen)..."
		}
	}

	stopSpin := output.Spinner(spinMsg)
	opts := mirror.ScanOptions{Paths: paths, DryRun: true}
	res, err := mirror.Scan(opts)
	stopSpin()

	elapsed := time.Since(start)

	if err != nil || res == nil {
		cr := &output.CommandResult{Command: "sirsi duplicates", Duration: elapsed}
		cr.Summary = "Duplicate scan could not run"
		if err != nil {
			cr.AddWarning("scan error: %v", err)
		}
		cr.AddNextAction("sirsi duplicates ~/Downloads", "Scan a specific directory")
		cr.Render()
		return nil
	}

	cr := &output.CommandResult{
		Command:  "sirsi duplicates",
		Duration: elapsed,
	}
	if res.TotalDuplicates == 0 {
		cr.Summary = "No duplicate files found"
	} else {
		cr.Summary = fmt.Sprintf("Found %d duplicate files wasting %s", res.TotalDuplicates, mirror.FormatBytes(res.TotalWasteBytes))
	}
	cr.AddEvidence("Duplicates", fmt.Sprintf("%d", res.TotalDuplicates))
	cr.AddEvidence("Wasted space", mirror.FormatBytes(res.TotalWasteBytes))
	if res.TotalDuplicates > 0 {
		cr.AddNextAction("sirsi scan", "Run a full scan, then sirsi clean --confirm to remove (trash-first)")
	}
	cr.AddNextAction("sirsi scan", "Full infrastructure waste scan")
	cr.AddNextAction("sirsi clean", "Clean safe items from last scan")
	cr.Render()
	return nil
}

func runAnubisGuard(cmd *cobra.Command, args []string) error {
	start := time.Now()
	output.Banner()
	output.Header("Resource Monitor")
	stats, _ := guard.GetStats()

	elapsed := time.Since(start)

	cr := &output.CommandResult{
		Command:  "sirsi monitor",
		Summary:  fmt.Sprintf("RAM: %s / %s — Pressure: %s", stats.UsedMemory, stats.TotalMemory, stats.PressureLevel),
		Duration: elapsed,
	}
	cr.AddEvidence("RAM usage", stats.UsedMemory)
	cr.AddEvidence("Total RAM", stats.TotalMemory)
	cr.AddEvidence("Pressure", stats.PressureLevel)
	cr.AddNextAction("sirsi status", "Live system dashboard with real-time updates")
	cr.AddNextAction("sirsi diagnose", "Full system health diagnostic")
	cr.AddNextAction("sirsi scan", "Scan for infrastructure waste")
	cr.Render()
	return nil
}

func runAnubisApps(cmd *cobra.Command, args []string) error {
	ctx := cmd.Context()

	// --window: spawn in a new terminal and exit
	if appsWindow {
		cwd, _ := os.Getwd()
		raDir, _ := os.UserHomeDir()
		raDir = raDir + "/.config/ra"

		// Rebuild the command without --window
		shellArgs := []string{"sirsi", "anubis", "apps"}
		if appsGhosts {
			shellArgs = append(shellArgs, "--ghosts")
		}
		if appsUnused > 0 {
			shellArgs = append(shellArgs, fmt.Sprintf("--unused=%d", appsUnused))
		}
		if appsSize {
			shellArgs = append(shellArgs, "--size")
		}
		if JsonOutput {
			shellArgs = append(shellArgs, "--json")
		}

		_ = shellArgs // used to build the command for the spawned window
		_, err := ra.SpawnWindow(ra.SpawnConfig{
			Name:       "anubis-apps",
			Title:      "\U000130C3 Anubis \u2014 Application Registry",
			WorkDir:    cwd,
			LogFile:    raDir + "/logs/anubis-apps.log",
			ExitFile:   raDir + "/exits/anubis-apps.exit",
			PIDFile:    raDir + "/pids/anubis-apps.pid",
			PromptFile: "", // Not using claude --print; we need a direct command
		})
		if err != nil {
			return fmt.Errorf("ka apps: failed to spawn window: %w", err)
		}
		output.Info("Opened Anubis Apps in a new terminal window.")
		return nil
	}

	// Handle uninstall flow
	if appsUninstall != "" {
		return runAnubisUninstall(ctx, appsUninstall, appsComplete)
	}

	start := time.Now()

	if !JsonOutput {
		output.Banner()
		output.Header("Application Registry")
	}

	apps, err := ka.EnumerateApps(ctx)
	if err != nil {
		return fmt.Errorf("ka apps: enumeration failed: %w", err)
	}

	// Apply filters
	if appsGhosts {
		var filtered []ka.InstalledApp
		for _, app := range apps {
			if app.HasGhosts {
				filtered = append(filtered, app)
			}
		}
		apps = filtered
	}

	if appsUnused > 0 {
		cutoff := time.Now().AddDate(0, 0, -appsUnused)
		var filtered []ka.InstalledApp
		for _, app := range apps {
			if app.LastUsed.IsZero() || app.LastUsed.Before(cutoff) {
				filtered = append(filtered, app)
			}
		}
		apps = filtered
	}

	// Apply sorting
	if appsSize {
		sort.Slice(apps, func(i, j int) bool {
			return apps[i].Size > apps[j].Size
		})
	}

	// JSON output mode
	if JsonOutput {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(apps)
	}

	// Build styled table
	var rows [][]string
	var ghostAppCount int
	var totalGhostSize int64

	for _, app := range apps {
		version := app.Version
		if version == "" {
			version = "\u2014"
		}

		sizeStr := "\u2014"
		if app.Size > 0 {
			sizeStr = jackal.FormatSize(app.Size)
		}

		lastUsed := "Never"
		if !app.LastUsed.IsZero() {
			ago := time.Since(app.LastUsed)
			switch {
			case ago < 24*time.Hour:
				lastUsed = "Today"
			case ago < 48*time.Hour:
				lastUsed = "Yesterday"
			case ago < 7*24*time.Hour:
				lastUsed = fmt.Sprintf("%d days ago", int(ago.Hours()/24))
			case ago < 30*24*time.Hour:
				lastUsed = fmt.Sprintf("%d weeks ago", int(ago.Hours()/(24*7)))
			case ago < 365*24*time.Hour:
				lastUsed = fmt.Sprintf("%d months ago", int(ago.Hours()/(24*30)))
			default:
				lastUsed = fmt.Sprintf("%d years ago", int(ago.Hours()/(24*365)))
			}
		}

		ghostStr := "\u2014"
		if app.HasGhosts {
			ghostAppCount++
			totalGhostSize += app.GhostSize
			ghostStr = fmt.Sprintf("%d files (%s)", app.GhostCount, jackal.FormatSize(app.GhostSize))
		}

		name := app.Name
		if app.IsRunning {
			name = name + " *"
		}

		rows = append(rows, []string{
			name,
			version,
			sizeStr,
			lastUsed,
			app.Source,
			ghostStr,
		})
	}

	headers := []string{"NAME", "VERSION", "SIZE", "LAST USED", "SOURCE", "GHOSTS"}
	output.Table(headers, rows)

	// Summary line
	output.Info("Total: %d apps | %d with ghosts | %s ghost residuals",
		len(apps), ghostAppCount, jackal.FormatSize(totalGhostSize))

	output.Footer(time.Since(start))
	output.NextSteps(output.SuggestSteps(suggest.Context{Deity: "anubis", Subcommand: "apps"}))
	return nil
}

func runAnubisUninstall(ctx context.Context, appName string, complete bool) error {
	output.Banner()
	output.Header("Application Removal")

	// First, enumerate to find the app
	apps, err := ka.EnumerateApps(ctx)
	if err != nil {
		return fmt.Errorf("ka uninstall: enumeration failed: %w", err)
	}

	// Find matching app (case-insensitive)
	var target *ka.InstalledApp
	nameLower := strings.ToLower(appName)
	for i, app := range apps {
		if strings.ToLower(app.Name) == nameLower {
			target = &apps[i]
			break
		}
	}
	if target == nil {
		// Try partial match
		for i, app := range apps {
			if strings.Contains(strings.ToLower(app.Name), nameLower) {
				target = &apps[i]
				break
			}
		}
	}
	if target == nil {
		return fmt.Errorf("ka uninstall: app %q not found", appName)
	}

	output.Info("Found: %s (v%s) at %s", target.Name, target.Version, target.Path)
	if target.IsRunning {
		output.Warn("App is currently running. Please quit it before uninstalling.")
		return fmt.Errorf("ka uninstall: %s is running", target.Name)
	}

	// Phase 1: Dry run
	output.Info("Performing dry-run scan...")
	opts := ka.UninstallOptions{
		AppPath:  target.Path,
		BundleID: target.BundleID,
		AppName:  target.Name,
		Complete: complete,
		DryRun:   true,
		UseTrash: true,
	}

	dryResult, err := ka.Uninstall(opts)
	if err != nil {
		return fmt.Errorf("ka uninstall dry-run: %w", err)
	}

	// Show what would be removed
	output.Info("Dry-run complete. Would remove %d items (%s):",
		dryResult.FilesRemoved, jackal.FormatSize(dryResult.BytesReclaimed))
	for _, p := range dryResult.Residuals {
		output.Dim("  %s", output.ShortenPath(p))
	}

	if len(dryResult.Errors) > 0 {
		output.Warn("Skipped %d protected paths:", len(dryResult.Errors))
		for _, e := range dryResult.Errors {
			output.Dim("  %s", e)
		}
	}

	// Ask for confirmation (skip if --yes)
	if !appsYes {
		fmt.Fprintf(os.Stderr, "\n  Proceed with removal? Items will be moved to Trash. [y/N] ")
		reader := bufio.NewReader(os.Stdin)
		response, _ := reader.ReadString('\n')
		response = strings.TrimSpace(strings.ToLower(response))

		if response != "y" && response != "yes" {
			output.Info("Canceled.")
			return nil
		}
	}

	// Phase 2: Actual removal
	opts.DryRun = false
	result, err := ka.Uninstall(opts)
	if err != nil {
		return fmt.Errorf("ka uninstall: %w", err)
	}

	output.Success("Removed %d items. Reclaimed %s (moved to Trash).",
		result.FilesRemoved, jackal.FormatSize(result.BytesReclaimed))

	return nil
}

func runDoctor(cmd *cobra.Command, args []string) error {
	start := time.Now()

	report, err := guard.Doctor()
	if err != nil {
		return fmt.Errorf("doctor failed: %w", err)
	}

	applyPantheonDoctorPostChecks(report)

	if JsonOutput {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(report)
	}

	elapsed := time.Since(start)

	result := &output.CommandResult{
		Command:    "sirsi diagnose",
		BriefTitle: "Pantheon System Brief",
		Summary:    fmt.Sprintf("%d signals checked", len(report.Findings)),
		Status:     doctorStatus(report),
		Confidence: "High",
		Duration:   elapsed,
	}
	result.AddEvidence("Health", fmt.Sprintf("%d/100", report.Score))
	result.AddEvidence("Signals", fmt.Sprintf("%d checked", len(report.Findings)))

	warnCount := 0
	for _, f := range report.Findings {
		if f.Check == "mercury-rdma-pool" { // Info-level, so it would never reach Priority; the owner asked to see it.
			result.AddEvidence("Mercury", strings.TrimPrefix(f.Message, "Mercury "))
		}
		if f.Severity >= guard.SeverityWarn {
			warnCount++
			result.Priority = append(result.Priority, fmt.Sprintf("%s: %s", f.Check, f.Message))
		}
	}
	if warnCount == 0 {
		result.Priority = append(result.Priority, "No immediate action required.")
	}

	// Recommended action = a concrete, runnable remediation for the WORST actual
	// finding — not "go read the JSON". The brief surfaces NextActions[0], so add
	// Critical findings first, then Warn; dedup commands. Every command is
	// verified to exist (A23: never recommend a broken command).
	// Order remediations by how much they RESOLVE, not by finding order — so the
	// headline (NextActions[0]) is the most useful action. clean/monitor actually
	// fix things; `diagnose --json` only inspects (last resort, e.g. kernel panics).
	rank := map[string]int{
		"sirsi clean":                   0,
		"sirsi clean --include-caution": 0,
		"sirsi monitor":                 1,
		"brew upgrade sirsi-pantheon":   2,
		"sirsi diagnose --json":         3,
	}
	type remedy struct{ cmd, desc string }
	var rems []remedy
	seen := map[string]bool{}
	for _, f := range report.Findings {
		if f.Severity < guard.SeverityWarn {
			continue
		}
		cmd, desc := remediationForFinding(f)
		if cmd == "" || seen[cmd] {
			continue
		}
		seen[cmd] = true
		rems = append(rems, remedy{cmd, desc})
	}
	sort.SliceStable(rems, func(i, j int) bool { return rank[rems[i].cmd] < rank[rems[j].cmd] })
	for _, r := range rems {
		result.AddNextAction(r.cmd, r.desc)
	}
	if len(result.NextActions) == 0 {
		result.AddNextAction("sirsi scan", "Run a workstation hygiene scan when ready.")
	}
	result.Render()
	return nil
}

// pantheonDoctor is the complete local diagnostic projection. It deliberately
// adds Pantheon-owned observations after guard.Doctor so every surface —
// Diagnose, Ma'at System One, Casebook repair preflight, the Swift app, and the
// menubar — reasons over the exact same finding set.
func pantheonDoctor() (*guard.DoctorReport, error) {
	report, err := guard.Doctor()
	if err != nil {
		return nil, fmt.Errorf("doctor failed: %w", err)
	}
	applyPantheonDoctorPostChecks(report)
	return report, nil
}

// mercuryPoolDaemons matches Mercury's RDMA pool LaunchDaemons: the survey daemon its signed pkg sets up, and the
// per-peer tx/rx pools (ai.sirsi.mercury-rdma-pool-m5-studio-tx.plist, ...) set up on cabled Macs.
const mercuryPoolDaemons = "/Library/LaunchDaemons/ai.sirsi.mercury-rdma-pool-*.plist"

// mercuryPoolFinding reports whether Mercury's RDMA pool is on this Mac (owner 11-28: on every Sirsi Mac). Report
// only: Pantheon's pkg stays script-free, so Mercury's own signed pkg does the root setup.
func mercuryPoolFinding(pattern string) guard.DiagnosticFinding {
	f := guard.DiagnosticFinding{Check: "mercury-rdma-pool", Severity: guard.SeverityOK, Message: "Mercury RDMA pool: present"}
	if found, _ := filepath.Glob(pattern); len(found) == 0 {
		f.Severity = guard.SeverityInfo
		f.Message = "Mercury RDMA pool: missing"
		f.Detail = "no " + pattern + "; multi-Mac Apollo and Mercury transport need it. Install Mercury's signed pkg (its installer sets the pool up), or Apollo › Fleet Care › Install Mercury"
	}
	f.Resolution = guard.ResolutionFor(f)
	return f
}

func applyPantheonDoctorPostChecks(report *guard.DoctorReport) {
	// Binary-drift check (ADR-023): local, no network. Surfaces the CTR
	// deploy-drift class — a stale sibling binary (e.g. sirsi-menubar) running
	// old internal/router code while source is fixed. Flows into the
	// SessionStart health line via the standard findings surface.
	drift, derr := selfupdate.ScanHost()
	report.Findings = append(report.Findings, pantheonBinaryDriftFindingResult(drift, derr))

	// Liveness-watch lever (A32 durability): the launchd safety net must be
	// installed so the gemma/menubar/memory-death watch survives a reboot with no
	// Claude app. Not-installed is a Warn with an instant fix; installed is OK.
	{
		lw := guard.DiagnosticFinding{
			Check:    "liveness-watch",
			Severity: guard.SeverityOK,
			Message:  "launchd liveness watch installed",
		}
		if !liveness.Installed() {
			lw.Severity = guard.SeverityWarn
			lw.Message = "launchd liveness watch not installed"
			lw.Detail = "the OS-level gemma/menubar/memory-death safety net is absent — a reboot without the Claude app leaves the load-bearing surfaces unwatched"
			lw.Fix = "sirsi liveness-watch install"
			lw.FixKind = guard.FixInstant
		}
		lw.Resolution = guard.ResolutionFor(lw)
		report.Findings = append(report.Findings, lw)
	}

	report.Findings = append(report.Findings, mercuryPoolFinding(mercuryPoolDaemons))

	// Leaked-session pileup (A32 leak source): count leaked claude-desktop
	// runners (read-only; the caller's own ancestry is never counted) and surface
	// the reap lever when the pileup is large or memory is already dying. The reap
	// is owner/doctor-invoked only — never auto-run from a headless task (no safe
	// signature to distinguish the owner's live session).
	if plan, perr := reaper.Plan(reaper.Options{}, reaper.RealDeps()); perr == nil {
		n := len(plan.Candidates)
		md := guard.SampleMemoryDeath()
		ls := guard.DiagnosticFinding{
			Check:    "leaked-sessions",
			Severity: guard.SeverityOK,
			Message:  fmt.Sprintf("no leaked claude-desktop session pileup (%d reclaimable)", n),
		}
		if n >= 8 || (n > 0 && md.Dying) {
			ls.Severity = guard.SeverityWarn
			ls.Message = fmt.Sprintf("%d leaked claude-desktop sessions (~%d MB reclaimable)", n, plan.ReclaimMBEst)
			ls.Detail = "scheduled-task/wakeup runs leave resident sessions that drive swap-death — reclaim them (your live session is protected)"
			ls.Fix = "sirsi reap-sessions --apply"
			ls.FixKind = guard.FixInstant
		}
		ls.Resolution = guard.ResolutionFor(ls)
		report.Findings = append(report.Findings, ls)
	}

}

// pantheonBinaryDriftFinding is the canonical projection shared by full
// Doctor output and the bounded Ma'at binary-drift pre/postcheck. Keeping the
// builder pure prevents the repair path from invoking unrelated platform
// probes in guard.Doctor.
func pantheonBinaryDriftFindingResult(drift *selfupdate.DriftReport, err error) guard.DiagnosticFinding {
	if err != nil {
		return pantheonBinaryDriftFinding(nil)
	}
	return pantheonBinaryDriftFinding(drift)
}

func pantheonBinaryDriftFinding(drift *selfupdate.DriftReport) guard.DiagnosticFinding {
	f := guard.DiagnosticFinding{Check: "binary-drift", Severity: guard.SeverityWarn, Message: "Sirsi binary inventory unavailable"}
	if drift == nil {
		f.Unverified = true
		f.Detail = "The local binary inventory could not be read; retry before deciding whether a repair is needed"
		f.Resolution = guard.ResolutionFor(f)
		return f
	}
	if drift.Incomplete {
		f.Message = "Sirsi binary inventory could not be verified"
		f.Detail = drift.Summary() + "; retry the inventory before deciding whether a repair is needed"
		f.Unverified = true
		f.Resolution = guard.ResolutionFor(f)
		return f
	}
	f.Severity = guard.SeverityOK
	f.Message = "Sirsi binaries " + drift.Summary()
	if !drift.Healthy {
		f.Severity = guard.SeverityWarn
		f.Message = "Sirsi binary drift detected"
		f.Detail = drift.Summary() + " → run `brew upgrade sirsi-pantheon` to update the Sirsi binaries"
		f.Fix = "sirsi self-update"
		f.FixKind = guard.FixInstant
	}
	f.Resolution = guard.ResolutionFor(f)
	return f
}

// remediationFor maps a diagnostic check to a concrete, runnable remediation
// command + description. Empty command = no automatic remediation (skipped).
// Commands MUST exist (verified: clean, monitor, diagnose, scan, brew upgrade).
func remediationForFinding(f guard.DiagnosticFinding) (string, string) {
	if f.Unverified {
		return "", ""
	}
	return remediationFor(f.Check)
}

func remediationFor(check string) (string, string) {
	switch {
	case strings.Contains(check, "App Crash"), strings.Contains(check, "Crash Report"):
		return "sirsi clean --include-caution", "Preview crash-report cleanup (caution tier); re-run with --confirm to move them to Trash"
	case strings.Contains(check, "Jetsam"), strings.Contains(check, "RAM"),
		strings.Contains(check, "Swap"), strings.Contains(check, "Memory"):
		// NOT "quit the worst offenders". The largest process on a Pantheon host
		// is routinely load-bearing — the Gemma broker, or the Colima VM that
		// anchors the sovereign consensus ledger — and quitting it destroys
		// state that no amount of reclaimed RAM buys back. The honest advice is
		// to inspect the pressure and right-size the reservation; killing by RSS
		// rank is never the routine move (PANTHEON_RULES A32, ADR-040).
		return "sirsi monitor", "Inspect what is driving memory pressure, then right-size its reservation — load-bearing services are capped, never quit"
	case strings.Contains(check, "Disk"):
		return "sirsi clean", "Reclaim disk space from caches, logs, and old installers"
	case strings.Contains(check, "Kernel Panic"):
		return "sirsi diagnose --json", "Inspect the panic reports for the faulting driver or hardware"
	case strings.Contains(check, "drift"):
		return "brew upgrade sirsi-pantheon", "Update the Sirsi binaries to clear version drift"
	default:
		return "", ""
	}
}

// doctorStatus renders the canonical green/amber/red roll-up (the rubric lives in
// guard.HealthStatus) for a CommandResult Status line. Driven by report.Status,
// not a raw score threshold, so historical trends don't read as "Critical".
func doctorStatus(r *guard.DoctorReport) string {
	return r.Status.Icon() + " " + r.Status.Label()
}
