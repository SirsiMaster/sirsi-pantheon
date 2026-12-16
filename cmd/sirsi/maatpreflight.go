package main

import (
	"encoding/hex"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/SirsiMaster/sirsi-pantheon/internal/maat"
	"github.com/SirsiMaster/sirsi-pantheon/internal/output"
)

var (
	maatPreflightRoot                 string
	maatPreflightConfirm              bool
	maatPreflightExpectedReviewDigest string
	maatPreflightAttemptID            string
	maatPreflightRecoverPrepared      bool
)

// maatPreflightCmd owns non-executing Ma'at observations. Each child must
// construct typed local evidence without launching the assessed workflow; a
// separate --confirm is required before the shared decision journal remembers
// it and Casebook projects it everywhere else.
var maatPreflightCmd = &cobra.Command{
	Use:   "preflight",
	Short: "Construct non-executing Ma'at evidence from local sources",
}

var maatPreflightReleaseCmd = &cobra.Command{
	Use:   "release",
	Short: "Preflight Pantheon's commercial release source contract",
	Long: `Observe and hash the local release-artifact sources without executing a build,
package, signing, notarization, network, or release command.

The result is a delivery-bound System One verdict: a green deterministic floor
still requires the separate credentialed release proof. --confirm records a
fresh evaluation. Pass the reviewed --expected-review-digest to refuse a
different root, observation or verdict before recording it in Casebook.`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		expected := maatPreflightExpectedReviewDigest
		if maatPreflightRecoverPrepared && (!maatPreflightConfirm || maatPreflightAttemptID == "") {
			return fmt.Errorf("maat release preflight: --recover-prepared requires --confirm, --attempt-id and the reviewed digest")
		}
		if cmd.Flags().Changed("expected-review-digest") || expected != "" {
			if !maatPreflightConfirm {
				return fmt.Errorf("maat release preflight: --expected-review-digest requires --confirm")
			}
			if !strings.HasPrefix(expected, "sha256=") || len(expected) != len("sha256=")+64 {
				return fmt.Errorf("maat release preflight: invalid expected review digest")
			}
			if _, err := hex.DecodeString(strings.TrimPrefix(expected, "sha256=")); err != nil || expected != strings.ToLower(expected) {
				return fmt.Errorf("maat release preflight: invalid expected review digest")
			}
		}
		if cmd.Flags().Changed("attempt-id") || maatPreflightAttemptID != "" {
			if !maatPreflightConfirm || expected == "" || maatPreflightAttemptID == "" {
				return fmt.Errorf("maat release preflight: --attempt-id requires --confirm and a reviewed digest")
			}
			journal, err := newMaatDecisionJournal()
			if err != nil {
				return fmt.Errorf("open Ma'at decision journal: %w", err)
			}
			recorder, ok := journal.(interface {
				RecordReviewedRelease(string, string, string) (maat.ReviewedReleaseReceipt, error)
			})
			if !ok {
				return fmt.Errorf("maat release preflight: journal does not support idempotent recording")
			}
			var decision maat.ReviewedReleaseReceipt
			if maatPreflightRecoverPrepared {
				recovery, ok := journal.(interface {
					RecoverPreparedReleaseIntent(string, string, string) (maat.ReviewedReleaseReceipt, error)
				})
				if !ok {
					return fmt.Errorf("maat release preflight: journal does not support prepared-attempt recovery")
				}
				decision, err = recovery.RecoverPreparedReleaseIntent(maatPreflightRoot, expected, maatPreflightAttemptID)
			} else {
				decision, err = recorder.RecordReviewedRelease(maatPreflightRoot, expected, maatPreflightAttemptID)
			}
			if err != nil {
				return err
			}
			evidence := decision.Evidence
			if decision.Kind == "release review attempt" {
				evidence = decision.OriginEvidence
			}
			receipt := struct {
				Root             string `json:"root"`
				AttemptID        string `json:"attempt_id"`
				ReviewDigest     string `json:"review_digest"`
				DecisionEvidence string `json:"decision_evidence"`
				RecordedAt       string `json:"recorded_at"`
				ScreenCount      int    `json:"screen_count"`
				ScreenAmbiguous  bool   `json:"screen_ambiguous"`
				Replayed         bool   `json:"replayed"`
			}{maatPreflightRoot, maatPreflightAttemptID, expected, evidence, decision.Time, decision.ScreenCount, decision.ScreenCount > 1, decision.Replayed}
			if JsonOutput || maatJSON {
				if err := emitJSON(receipt); err != nil {
					return fmt.Errorf("maat release preflight: record succeeded but receipt output failed; retain and reconcile the same attempt ID: %w", err)
				}
				return nil
			}
			ambiguity := "unique at observation"
			if receipt.ScreenAmbiguous {
				ambiguity = "ambiguous: multiple matching screens"
			}
			_, err = fmt.Fprintf(os.Stdout, "Ma'at matching review record retained (%s; matching screens: %d; replayed: %t).\nRecorded at: %s\nAttempt: %s\nReview digest: %s\nCasebook evidence: %s\n", ambiguity, receipt.ScreenCount, receipt.Replayed, receipt.RecordedAt, receipt.AttemptID, receipt.ReviewDigest, receipt.DecisionEvidence)
			if err != nil {
				return fmt.Errorf("maat release preflight: record succeeded but receipt output failed; retain and reconcile the same attempt ID: %w", err)
			}
			return nil
		}
		preflight, err := maat.PreflightReleaseContract(maatPreflightRoot)
		if err != nil {
			return err
		}
		if expected != "" && expected != preflight.ReviewDigest {
			return fmt.Errorf("maat release preflight: reviewed observation changed; inspect again before recording")
		}
		decisionEvidence := ""
		if maatPreflightConfirm {
			journal, journalErr := newMaatDecisionJournal()
			if journalErr != nil {
				return fmt.Errorf("open Ma'at decision journal: %w", journalErr)
			}
			decision, recordErr := maat.RecordSystemOne(journal, "sirsi maat preflight release", preflight.Verdict)
			if recordErr != nil {
				return recordErr
			}
			decisionEvidence = decision.Evidence
		}
		if JsonOutput || maatJSON {
			return emitJSON(struct {
				maat.ReleaseContractPreflight
				DecisionEvidence string `json:"decision_evidence,omitempty"`
			}{ReleaseContractPreflight: preflight, DecisionEvidence: decisionEvidence})
		}

		result := &output.CommandResult{
			Command: "sirsi maat preflight release", BriefTitle: "Ma'at release-contract preflight",
			Status: string(preflight.Verdict.Gate), Summary: systemOneSummary(preflight.Verdict),
			Evidence: []output.Evidence{
				{Label: "Source fingerprint", Value: preflight.Fingerprint},
				{Label: "Review digest", Value: preflight.ReviewDigest},
				{Label: "Deterministic floor", Value: floorLabel(preflight.Verdict.Floor.Passed)},
				{Label: "Observed files", Value: fmt.Sprintf("%d", len(preflight.Files))},
			},
		}
		if decisionEvidence == "" {
			result.NextActions = append(result.NextActions, output.NextAction{
				Label: "Record in Ma'at Casebook", Command: releaseReviewRecordCommand(preflight.Root, preflight.ReviewDigest),
				Description: "After reviewing the evidence, set MAAT_RELEASE_ATTEMPT_ID to a retained UUID. Reuse that same ID to reconcile an uncertain result.",
			})
		} else {
			result.Evidence = append(result.Evidence, output.Evidence{Label: "Casebook evidence", Value: decisionEvidence})
			result.NextActions = append(result.NextActions, output.NextAction{
				Label: "Review Ma'at Casebook", Command: "sirsi maat casebook --kind governance --status open",
				Description: "Inspect this evidence with its guided recovery route; it does not authorize a release.",
			})
		}
		for _, finding := range preflight.Verdict.Findings {
			result.AddEvidence("Finding: "+finding.ID, finding.Claim)
		}
		result.Render()
		return nil
	},
}

func releaseReviewRecordCommand(root, digest string) string {
	return "sirsi maat preflight release --root " + shellQuote(root) + " --confirm --expected-review-digest " + shellQuote(digest) + ` --attempt-id "$MAAT_RELEASE_ATTEMPT_ID"`
}

var maatPreflightCredentialsCmd = &cobra.Command{
	Use:   "credentials",
	Short: "Check local Developer ID readiness without reading secrets",
	Long: `Observe public local Developer ID certificate metadata without reading private keys,
keychain passwords, notarization credentials, or contacting Apple.

This check names the exact missing release prerequisite. It never signs, packages,
notarizes, publishes, or authorizes a release. Notarization readiness remains a
separate protected-workflow proof.`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		if maatPreflightRecoverPrepared && (!maatPreflightConfirm || maatPreflightAttemptID == "") {
			return fmt.Errorf("maat credential preflight: --recover-prepared requires --confirm, --attempt-id and the reviewed digest")
		}
		if cmd.Flags().Changed("attempt-id") || cmd.Flags().Changed("expected-review-digest") || maatPreflightAttemptID != "" || maatPreflightExpectedReviewDigest != "" {
			expected := maatPreflightExpectedReviewDigest
			if !maatPreflightConfirm || maatPreflightAttemptID == "" || !strings.HasPrefix(expected, "sha256=") || len(expected) != 71 || expected != strings.ToLower(expected) {
				return fmt.Errorf("maat credential preflight: --attempt-id and reviewed digest require --confirm")
			}
			if _, err := hex.DecodeString(strings.TrimPrefix(expected, "sha256=")); err != nil {
				return fmt.Errorf("maat credential preflight: invalid expected review digest")
			}
			journal, err := newMaatDecisionJournal()
			if err != nil {
				return fmt.Errorf("open Ma'at decision journal: %w", err)
			}
			recorder, ok := journal.(interface {
				RecordReviewedCredentials(string, string) (maat.ReviewedReleaseReceipt, error)
			})
			if !ok {
				return fmt.Errorf("maat credential preflight: journal does not support idempotent recording")
			}
			var decision maat.ReviewedReleaseReceipt
			if maatPreflightRecoverPrepared {
				recovery, ok := journal.(interface {
					RecoverPreparedCredentialsIntent(string, string) (maat.ReviewedReleaseReceipt, error)
				})
				if !ok {
					return fmt.Errorf("maat credential preflight: journal does not support prepared-attempt recovery")
				}
				decision, err = recovery.RecoverPreparedCredentialsIntent(expected, maatPreflightAttemptID)
			} else {
				decision, err = recorder.RecordReviewedCredentials(expected, maatPreflightAttemptID)
			}
			if err != nil {
				return err
			}
			evidence := decision.Evidence
			if decision.Kind == "release review attempt" {
				evidence = decision.OriginEvidence
			}
			receipt := struct {
				AttemptID        string `json:"attempt_id"`
				ReviewDigest     string `json:"review_digest"`
				DecisionEvidence string `json:"decision_evidence"`
				RecordedAt       string `json:"recorded_at"`
				ScreenCount      int    `json:"screen_count"`
				ScreenAmbiguous  bool   `json:"screen_ambiguous"`
				Replayed         bool   `json:"replayed"`
			}{maatPreflightAttemptID, expected, evidence, decision.Time, decision.ScreenCount, decision.ScreenCount > 1, decision.Replayed}
			if JsonOutput || maatJSON {
				if err := emitJSON(receipt); err != nil {
					return fmt.Errorf("maat credential preflight: record succeeded but receipt output failed; retain and reconcile the same attempt ID: %w", err)
				}
				return nil
			}
			_, err = fmt.Fprintf(os.Stdout, "Ma'at credential review retained; matching screens: %d; ambiguous: %t; replayed: %t\nRecorded at: %s\nAttempt: %s\nReview digest: %s\nCasebook evidence: %s\n", receipt.ScreenCount, receipt.ScreenAmbiguous, receipt.Replayed, receipt.RecordedAt, receipt.AttemptID, receipt.ReviewDigest, receipt.DecisionEvidence)
			if err != nil {
				return fmt.Errorf("maat credential preflight: record succeeded but receipt output failed; retain and reconcile the same attempt ID: %w", err)
			}
			return nil
		}
		preflight, err := maat.PreflightReleaseCredentials()
		if err != nil {
			return err
		}
		decisionEvidence := ""
		if maatPreflightConfirm {
			journal, journalErr := newMaatDecisionJournal()
			if journalErr != nil {
				return fmt.Errorf("open Ma'at decision journal: %w", journalErr)
			}
			decision, recordErr := maat.RecordSystemOne(journal, "sirsi maat preflight credentials", preflight.Verdict)
			if recordErr != nil {
				return recordErr
			}
			decisionEvidence = decision.Evidence
		}
		if JsonOutput || maatJSON {
			return emitJSON(struct {
				maat.ReleaseCredentialPreflight
				DecisionEvidence string `json:"decision_evidence,omitempty"`
			}{ReleaseCredentialPreflight: preflight, DecisionEvidence: decisionEvidence})
		}

		result := &output.CommandResult{
			Command: "sirsi maat preflight credentials", BriefTitle: "Ma'at release credential readiness",
			Status: string(preflight.Verdict.Gate), Summary: systemOneSummary(preflight.Verdict),
			Evidence: []output.Evidence{
				{Label: "Observation fingerprint", Value: preflight.Fingerprint},
				{Label: "Developer ID identities", Value: fmt.Sprintf("%d", len(preflight.DeveloperIdentities))},
				{Label: "Observed non-Developer ID types", Value: observedCredentialIdentityTypes(preflight.ObservedNonDeveloperIdentityTypes)},
				{Label: "Notarization material", Value: "not inspected"},
			},
		}
		if decisionEvidence == "" {
			result.NextActions = append(result.NextActions, output.NextAction{
				Label: "Record in Ma'at Casebook", Command: "sirsi maat preflight credentials --confirm --expected-review-digest " + shellQuote(preflight.ReviewDigest) + ` --attempt-id "$MAAT_RELEASE_ATTEMPT_ID"`,
				Description: "After reviewing the public evidence, set MAAT_RELEASE_ATTEMPT_ID to a retained UUID. Reuse the same ID to reconcile an uncertain result.",
			})
		} else {
			result.Evidence = append(result.Evidence, output.Evidence{Label: "Casebook evidence", Value: decisionEvidence})
		}
		for _, finding := range preflight.Verdict.Findings {
			result.AddEvidence("Finding: "+finding.ID, finding.Claim)
		}
		for index, step := range preflight.RecoveryPlan {
			result.AddEvidence(fmt.Sprintf("Recovery step %d", index+1), step)
		}
		result.Render()
		return nil
	},
}

func observedCredentialIdentityTypes(types []string) string {
	if len(types) == 0 {
		return "none"
	}
	return strings.Join(types, ", ")
}

func shellQuote(value string) string {
	if value == "" {
		return "."
	}
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}

func init() {
	maatPreflightReleaseCmd.Flags().StringVar(&maatPreflightRoot, "root", ".", "Pantheon checkout root to inspect")
	maatPreflightReleaseCmd.Flags().BoolVar(&maatPreflightConfirm, "confirm", false, "confirm recording this typed preflight in Ma'at's Casebook")
	maatPreflightReleaseCmd.Flags().StringVar(&maatPreflightExpectedReviewDigest, "expected-review-digest", "", "require the reviewed sha256= digest when recording")
	maatPreflightReleaseCmd.Flags().StringVar(&maatPreflightAttemptID, "attempt-id", "", "retain a UUID for reviewed recording and recovery; --root must be the absolute resolved root returned by inspection")
	maatPreflightReleaseCmd.Flags().BoolVar(&maatPreflightRecoverPrepared, "recover-prepared", false, "explicitly recover the exact prepared attempt from its retained sidecar")
	maatPreflightReleaseCmd.Flags().BoolVar(&maatJSON, "json", false, "JSON output")
	maatPreflightCredentialsCmd.Flags().BoolVar(&maatPreflightConfirm, "confirm", false, "confirm recording this typed readiness result in Ma'at's Casebook")
	maatPreflightCredentialsCmd.Flags().StringVar(&maatPreflightExpectedReviewDigest, "expected-review-digest", "", "require the reviewed credential observation digest")
	maatPreflightCredentialsCmd.Flags().StringVar(&maatPreflightAttemptID, "attempt-id", "", "retain a UUID for reviewed recording and recovery")
	maatPreflightCredentialsCmd.Flags().BoolVar(&maatPreflightRecoverPrepared, "recover-prepared", false, "explicitly recover the exact prepared attempt from its retained sidecar")
	maatPreflightCredentialsCmd.Flags().BoolVar(&maatJSON, "json", false, "JSON output")
	maatPreflightCmd.AddCommand(maatPreflightReleaseCmd, maatPreflightCredentialsCmd)
	maatCmd.AddCommand(maatPreflightCmd)
}
