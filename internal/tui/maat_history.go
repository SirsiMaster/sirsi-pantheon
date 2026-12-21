package tui

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"github.com/SirsiMaster/sirsi-pantheon/internal/maat"
)

// Preserve the rest of a casebook page if a newer or malformed advisory is
// encountered; never infer measurements from an unknown format.
func growthAdvisoryLines(raw json.RawMessage) []string {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var fields map[string]json.RawMessage
	var schema string
	if json.Unmarshal(raw, &fields) != nil || json.Unmarshal(fields["schema"], &schema) != nil || schema == "" {
		return []string{"disk growth: malformed advisory; inspect the CLI receipt"}
	}
	if schema != "sirsi.maat.disk-growth-alert.v1" {
		return []string{"disk growth: unsupported advisory format; inspect the CLI receipt"}
	}
	for _, key := range []string{"alert_key", "before_sha256", "after_sha256", "report_sha256", "before_at", "after_at", "before_allocated_bytes", "after_allocated_bytes", "bytes_per_day", "threshold_bytes_per_day", "max_depth", "excluded_count"} {
		if value, ok := fields[key]; !ok || string(value) == "null" {
			return []string{"disk growth: incomplete advisory; inspect the CLI receipt"}
		}
	}
	var g maat.DiskGrowthAlert
	if json.Unmarshal(raw, &g) != nil || g.Schema != schema {
		return []string{"disk growth: malformed advisory; inspect the CLI receipt"}
	}
	for _, digest := range []string{g.AlertKey, g.BeforeSHA256, g.AfterSHA256, g.ReportSHA256} {
		if len(digest) != 64 || strings.ToLower(digest) != digest {
			return []string{"disk growth: malformed advisory; inspect the CLI receipt"}
		}
		if _, err := hex.DecodeString(digest); err != nil {
			return []string{"disk growth: malformed advisory; inspect the CLI receipt"}
		}
	}
	if g.BeforeAt.IsZero() || !g.AfterAt.After(g.BeforeAt) || g.BeforeAllocatedBytes < 0 || g.AfterAllocatedBytes < 0 || g.ThresholdBytesPerDay <= 0 || g.MaxDepth < 0 || g.ExcludedCount < 0 {
		return []string{"disk growth: malformed advisory; inspect the CLI receipt"}
	}
	elapsed := g.AfterAt.Sub(g.BeforeAt)
	if elapsed < time.Hour || !g.BeforeAt.Add(elapsed).Equal(g.AfterAt) {
		return []string{"disk growth: malformed advisory; inspect the CLI receipt"}
	}
	rate := new(big.Int).Mul(big.NewInt(g.AfterAllocatedBytes-g.BeforeAllocatedBytes), big.NewInt(int64(24*time.Hour)))
	rate.Quo(rate, big.NewInt(int64(elapsed)))
	if !rate.IsInt64() || rate.Int64() != g.BytesPerDay || g.BytesPerDay < g.ThresholdBytesPerDay {
		return []string{"disk growth: malformed advisory; inspect the CLI receipt"}
	}
	return []string{
		"observed before: " + g.BeforeAt.Format(time.RFC3339Nano),
		"observed after: " + g.AfterAt.Format(time.RFC3339Nano),
		fmt.Sprintf("allocated: %d → %d bytes", g.BeforeAllocatedBytes, g.AfterAllocatedBytes),
		fmt.Sprintf("growth: %d bytes/day", g.BytesPerDay),
		fmt.Sprintf("threshold: %d bytes/day", g.ThresholdBytesPerDay),
		fmt.Sprintf("depth: %d (0 is unlimited) · exclusions: %d", g.MaxDepth, g.ExcludedCount),
		"estimates may not be reclaimable; no cleanup is authorized",
		"SHA-256 correlates supplied snapshots; it does not authenticate them",
		"key: " + g.AlertKey,
		"before: " + g.BeforeSHA256,
		"after: " + g.AfterSHA256,
		"report: " + g.ReportSHA256,
	}
}

// Each read owns an immutable filter/cursor tuple and generation. Canceling a
// read invalidates late success AND late failure; it never rewinds newer data.
func (s *activityScreen) loadMaat(cursor string) tea.Cmd {
	s.cancelHistoricalReceipt()
	if s.maatCancel != nil {
		s.maatCancel()
	}
	s.maatGeneration++
	generation := s.maatGeneration
	ctx, cancel := context.WithTimeout(context.Background(), runTimeout)
	s.maatCancel = cancel
	scope := s.maatScope
	if scope == "" {
		scope = "all"
	}
	args := []string{"casebook", "--limit", "50", "--scope", scope}
	if s.maatStatus != "" {
		args = append(args, "--status", s.maatStatus)
	}
	if cursor != "" {
		args = append(args, "--cursor", cursor)
	}
	if s.maatQuery != "" {
		args = append(args, "--", s.maatQuery)
	}
	snapshot, queryID := s.maatReport.History.Snapshot, s.maatReport.History.QueryID
	if cursor == "" {
		s.maatReport = maatCasebookReport{}
	}
	s.maatCursor = cursor
	s.maatState = stateLoading
	s.maatErr = nil
	runner := getRunner()
	return func() tea.Msg {
		defer cancel()
		report, err := readMaatReport(ctx, runner, args)
		return maatCasebookLoaded{generation: generation, cursor: cursor, snapshot: snapshot, queryID: queryID, report: report, err: err}
	}
}

func readMaatReport(ctx context.Context, runner Runner, args []string) (maatCasebookReport, error) {
	var report maatCasebookReport
	if err := ctx.Err(); err != nil {
		return report, err
	}
	raw, err := runner.RunJSON(ctx, "maat", args...)
	if err != nil {
		return report, err
	}
	if err = ctx.Err(); err != nil {
		return report, err
	}
	var envelope map[string]json.RawMessage
	if json.Unmarshal(raw, &envelope) != nil || envelope["cases"] == nil || string(envelope["cases"]) == "null" || envelope["history"] == nil {
		return report, errors.New("canonical history projection unavailable")
	}
	if err = json.Unmarshal(raw, &report); err != nil {
		return report, errors.New("invalid canonical history projection")
	}
	switch report.History.Coverage {
	case "complete", "partial", "unavailable":
	default:
		return report, errors.New("history coverage unavailable")
	}
	if report.History.Coverage != "complete" && len(report.Cases) != 0 {
		return report, errors.New("provisional history cases refused")
	}
	return report, nil
}

func (s *activityScreen) CancelRead() {
	s.cancelHistoricalReceipt()
	s.maatGeneration++
	if s.maatCancel != nil {
		s.maatCancel()
		s.maatCancel = nil
	}
	if s.maatState == stateLoading {
		s.maatState = stateIdle
	}
}
func (s *activityScreen) ResumeRead() tea.Cmd {
	if s.showMaat && s.maatState == stateIdle {
		return s.loadMaat("")
	}
	return nil
}
func (s *activityScreen) HandleTextKey(key string) (bool, tea.Cmd) {
	if !s.showMaat || !s.maatEditing {
		return false, nil
	}
	switch key {
	case "esc":
		s.maatEditing = false
		return true, s.ResumeRead()
	case "enter":
		s.maatEditing = false
		s.maatQuery = s.maatDraft
		return true, s.loadMaat("")
	case "backspace":
		if s.maatDraft != "" {
			_, n := utf8.DecodeLastRuneInString(s.maatDraft)
			s.maatDraft = s.maatDraft[:len(s.maatDraft)-n]
		}
	case "space":
		if len(s.maatDraft) < 512 {
			s.maatDraft += " "
		}
	default:
		if utf8.RuneCountInString(key) == 1 && !strings.ContainsAny(key, "\x00\r\n") && len(s.maatDraft)+len(key) <= 512 {
			s.maatDraft += key
		}
	}
	return true, nil
}
func (s *activityScreen) maatHistoryLabel() string {
	h := s.maatReport.History
	count := fmt.Sprintf("%d page cases; %d candidate matches (%s)", h.Returned, h.CandidateMatches, h.CountScope)
	if h.TotalComplete && h.Total != nil {
		count += fmt.Sprintf("; query total %d", *h.Total)
	}
	if h.NextCursor != "" {
		count += "; n load older/continue"
	}
	if s.maatReport.Integrity.InvalidCount > 0 {
		count += fmt.Sprintf("; %d invalid records: no absence proof", s.maatReport.Integrity.InvalidCount)
	}
	return count
}

func (s *activityScreen) maatQueryLabel() string {
	scope := s.maatScope
	if scope == "" {
		scope = "all"
	}
	status := s.maatStatus
	if status == "" {
		status = "all"
	}
	return fmt.Sprintf("scope=%s status=%s query=%q", scope, status, s.maatQuery)
}
