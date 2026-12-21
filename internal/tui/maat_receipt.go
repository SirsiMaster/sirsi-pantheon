package tui

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/SirsiMaster/sirsi-pantheon/internal/maat"
	"github.com/google/uuid"
)

type historicalReceiptIdentity struct{ receipt, action, registry string }

func parseHistoricalReceiptIdentity(evidence string) (historicalReceiptIdentity, error) {
	parts := strings.Split(evidence, ";")
	prefixes := []string{"maat-failure-memory:receipt-sha256=", "action-sha256=", "registry-sha256="}
	if len(parts) != len(prefixes) {
		return historicalReceiptIdentity{}, errors.New("no exact historical receipt reference")
	}
	values := make([]string, len(parts))
	for i, part := range parts {
		if !strings.HasPrefix(part, prefixes[i]) {
			return historicalReceiptIdentity{}, errors.New("invalid historical receipt reference")
		}
		values[i] = strings.TrimPrefix(part, prefixes[i])
		if len(values[i]) != 64 || strings.ToLower(values[i]) != values[i] {
			return historicalReceiptIdentity{}, errors.New("invalid historical receipt reference")
		}
		if _, err := hex.DecodeString(values[i]); err != nil {
			return historicalReceiptIdentity{}, errors.New("invalid historical receipt reference")
		}
	}
	return historicalReceiptIdentity{values[0], values[1], values[2]}, nil
}

// readHistoricalReceipt consults only the running sirsi's canonical read path.
// It never requests recovery or treats a historical pass as authorization.
func readHistoricalReceipt(ctx context.Context, runner Runner, c maatCase) (maat.PreflightReceiptRead, error) {
	var read maat.PreflightReceiptRead
	identity, err := parseHistoricalReceiptIdentity(c.Evidence)
	if err != nil {
		return read, err
	}
	if err = ctx.Err(); err != nil {
		return read, err
	}
	raw, err := runner.RunJSON(ctx, "maat", "failure-memory", "receipt", "--sha256", identity.receipt, "--no-wait")
	if err != nil {
		return read, errors.New("historical receipt unavailable")
	}
	if err = ctx.Err(); err != nil {
		return read, err
	}
	var envelope map[string]json.RawMessage
	if json.Unmarshal(raw, &envelope) != nil || string(envelope["action_authorized"]) != "false" || envelope["store_binding"] == nil || string(envelope["store_binding"]) == "null" || envelope["receipt"] == nil || string(envelope["receipt"]) == "null" || json.Unmarshal(raw, &read) != nil {
		return read, errors.New("historical receipt unavailable")
	}
	r := read.Receipt
	digest, err := r.Digest()
	identityMismatch := err != nil || digest != identity.receipt || read.ReceiptSHA256 != identity.receipt ||
		read.Schema != maat.PreflightReceiptReadSchema || r.Schema != "sirsi.maat.failure-memory.v1" ||
		r.ActionManifestSHA256 != identity.action || r.RegistrySnapshotSHA256 != identity.registry
	invalidHistory := read.Freshness != "historical" || read.ActionAuthorized || read.ReadAtUTC.IsZero() || r.EvaluatedAtUTC.IsZero() ||
		(read.RegistryRelation != "same" && read.RegistryRelation != "changed" && read.RegistryRelation != "unverifiable") ||
		(r.RegistrySnapshotVersion != 0 && r.RegistrySnapshotVersion != 2) ||
		(string(r.Decision) != "pass" && string(r.Decision) != "reject" && string(r.Decision) != "unverifiable")
	caseMismatch := string(r.Decision) != c.Determination || r.Action.Component != c.Resource ||
		r.Action.Profile != c.Affected || r.Action.Operation != c.Assessed
	if identityMismatch || invalidHistory || caseMismatch {
		return maat.PreflightReceiptRead{}, errors.New("historical receipt identity mismatch or unverifiable")
	}
	binding := read.StoreBinding
	parsedUUID, parseErr := uuid.Parse(binding.StoreUUID)
	validBinding := binding.State == "legacy-explicit" && binding.StoreUUID == "" || binding.State == "initialized" && parseErr == nil && parsedUUID.String() == binding.StoreUUID
	if !validBinding {
		return maat.PreflightReceiptRead{}, errors.New("historical receipt custody mismatch or unavailable")
	}
	if ref := c.FailureMemoryReceipt; ref != nil && (ref.ReceiptSHA256 != identity.receipt || ref.ActionSHA256 != identity.action || ref.RegistrySHA256 != identity.registry || ref.Action != r.Action || ref.RegistrySnapshotVersion != r.RegistrySnapshotVersion || ref.StoreBinding != binding) {
		return maat.PreflightReceiptRead{}, errors.New("historical receipt custody mismatch or unavailable")
	}
	if err := ctx.Err(); err != nil {
		return maat.PreflightReceiptRead{}, err
	}
	return read, nil
}

type maatReceiptLoaded struct {
	generation uint64
	index      int
	evidence   string
	read       maat.PreflightReceiptRead
	err        error
}

func (s *activityScreen) cancelHistoricalReceipt() {
	s.receiptGeneration++
	if s.receiptCancel != nil {
		s.receiptCancel()
		s.receiptCancel = nil
	}
	s.receiptLoading = false
	s.receiptResult = nil
	s.receiptError = ""
}

func (s *activityScreen) loadHistoricalReceipt(index int) tea.Cmd {
	s.cancelHistoricalReceipt()
	c := s.maatReport.Cases[index]
	if _, err := parseHistoricalReceiptIdentity(c.Evidence); err != nil {
		s.receiptError = "No exact historical receipt reference."
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), runTimeout)
	s.receiptCancel = cancel
	s.receiptLoading = true
	s.maatDetailScroll = 0
	generation := s.receiptGeneration
	runner := getRunner()
	return func() tea.Msg {
		defer cancel()
		read, err := readHistoricalReceipt(ctx, runner, c)
		return maatReceiptLoaded{generation: generation, index: index, evidence: c.Evidence, read: read, err: err}
	}
}

// Receipt text comes from local evidence and may contain terminal control bytes.
// Quote it as ASCII and split it so every byte remains visible at minimum width.
func receiptTextLines(label, value string) []string {
	text := strconv.QuoteToASCII(value)
	lines := []string{"  " + label + ":"}
	for len(text) > 60 {
		lines = append(lines, "  "+text[:60])
		text = text[60:]
	}
	return append(lines, "  "+text)
}

func historicalReceiptLines(read *maat.PreflightReceiptRead, c maatCase) []string {
	if read == nil {
		return nil
	}
	r := read.Receipt
	custody := "case-to-store custody verified"
	if c.FailureMemoryReceipt == nil || read.StoreBinding.State != "initialized" {
		custody = "case-to-store custody unverified"
	}
	lines := []string{"  historical only · no action authorized", "  " + custody,
		"  receipt sha256:", "  " + read.ReceiptSHA256,
		"  action sha256:", "  " + r.ActionManifestSHA256,
		"  registry sha256:", "  " + r.RegistrySnapshotSHA256,
		"  decision: " + string(r.Decision) + " · registry: " + read.RegistryRelation,
		"  evaluated: " + r.EvaluatedAtUTC.Format(time.RFC3339Nano),
		fmt.Sprintf("  registry version: %d", r.RegistrySnapshotVersion)}
	lines = append(lines, receiptTextLines("component", r.Action.Component)...)
	lines = append(lines, receiptTextLines("profile", r.Action.Profile)...)
	lines = append(lines, receiptTextLines("operation", r.Action.Operation)...)
	for _, guard := range r.EvaluatedGuards {
		lines = append(lines, receiptTextLines("guard id", guard.ID)...)
		lines = append(lines, receiptTextLines("guard version", guard.Version)...)
		lines = append(lines, "  guard sha256:", "  "+guard.SHA256)
	}
	for _, check := range r.MeasuredChecks {
		lines = append(lines, "  incident key:", "  "+check.IncidentKey, "  evidence sha256:", "  "+check.EvidenceSHA256)
		lines = append(lines, receiptTextLines("check status", check.Status)...)
		lines = append(lines, receiptTextLines("check outcome", check.Outcome)...)
	}
	for _, incident := range r.IncidentKeys {
		lines = append(lines, "  incident key:", "  "+incident)
	}
	for _, action := range r.RecoveryActions {
		lines = append(lines, receiptTextLines("recovery id", action.ID)...)
		lines = append(lines, receiptTextLines("recovery label", action.Label)...)
		lines = append(lines, receiptTextLines("recovery instruction", action.Instruction)...)
	}
	if r.RecoveryReference != "" {
		lines = append(lines, receiptTextLines("recovery reference", r.RecoveryReference)...)
	}
	return lines
}
