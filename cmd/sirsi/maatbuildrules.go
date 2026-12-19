package main

import (
	"context"
	"os"
	"time"

	"github.com/spf13/cobra"

	"github.com/SirsiMaster/sirsi-pantheon/internal/maat/buildrules"
	"github.com/SirsiMaster/sirsi-pantheon/internal/maat/trustboundary"
)

var (
	brRoot, brRange, brAgent, brEvidence string
	brDirs                               []string
	brNoCommits, brNoFolders, brSummary  bool
	brPushing, brSweep                   bool
	brTimeout, brSince                   time.Duration
)

// WARN-ONLY: this verb never blocks a push; a hook must ignore its exit status.
var maatBuildRulesCmd = &cobra.Command{
	Use:   "build-rules",
	Short: "𓆄 Ma'at build rules (warn only): reuse first, independent review, one build folder",
	Long: `𓆄 Ma'at build rules — warns, records, blocks nothing (owner decision 2026-12-19)

  1. Reuse first: new source/script files need a Reuses: or Evaluated-not-reused: trailer.
  2. A builder model writes and a DIFFERENT agent reviews: the range needs Builder-Model:
     and Reviewed-by: trailers, and the reviewer must not be the writer
     (Builder-Agent / Builder-Model / commit author; Co-Authored-By is never used).
  3. One build folder per line of work: checkouts of one repository on the same branch
     or commit under the folders given (default: the repo's parent folder) are reported
     with count and bytes. Nothing is deleted or moved.

Docs-only, changelog.d, VERSION, generated, testdata, test files and release-prep commits are exempt.
Each result is one JSON line in ~/.sirsi/evidence/build-rules/ (local only, no file contents).

  sirsi maat build-rules                        # upstream..HEAD + sibling folders
  sirsi maat build-rules --range A..B --no-folders
  sirsi maat build-rules --summary --since 168h # what the owner is shown
  sirsi maat build-rules --sweep                # merged commits new since the last sweep, every repo under ~/Development`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		ev := brEvidence
		if ev == "" {
			ev = buildrules.DefaultEvidencePath()
		}
		if brSummary {
			return buildrules.Summary(cmd.OutOrStdout(), ev, time.Now().Add(-brSince))
		}
		if brSweep { // the same read-only pass the daily Horus duty runs
			return buildrules.Sweep(cmd.Context(), buildrules.SweepOptions{Dirs: brDirs, Evidence: ev}, cmd.OutOrStdout())
		}
		ctx, cancel := context.WithTimeout(cmd.Context(), brTimeout)
		defer cancel()
		root := brRoot
		if root == "" {
			root = "."
		}
		top, err := trustboundary.RepoRoot(root)
		if err != nil {
			return err
		}
		return buildrules.Run(ctx, buildrules.Options{
			Root: top, Range: brRange, Dirs: brDirs, Evidence: ev,
			Agent:   firstNonEmpty(brAgent, os.Getenv("SIRSI_AGENT_ID")),
			Commits: !brNoCommits, Folders: !brNoFolders, Pushing: brPushing,
		}, cmd.OutOrStdout())
	},
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func init() {
	f := maatBuildRulesCmd.Flags()
	f.StringVar(&brRoot, "root", "", "repo to check (default: the enclosing git repo)")
	f.StringVar(&brRange, "range", "", "commit range (default: @{upstream}..HEAD, else origin/main..HEAD)")
	f.StringVar(&brAgent, "agent", "", "agent id to record (default: $SIRSI_AGENT_ID)")
	f.StringVar(&brEvidence, "evidence", "", "evidence file (default: ~/.sirsi/evidence/build-rules/build-rules.jsonl)")
	f.StringSliceVar(&brDirs, "dir", nil, "folder to scan for duplicate build folders (repeatable; default: the repo's parent folder)")
	f.BoolVar(&brNoCommits, "no-commits", false, "skip the commit-range rules")
	f.BoolVar(&brNoFolders, "no-folders", false, "skip the build-folder check")
	f.BoolVar(&brPushing, "pushing", false, "the range is being pushed, before review: a missing Reviewed-by is 'pending', not a warning")
	f.BoolVar(&brSweep, "sweep", false, "judge the merged commits new on every repo under --dir (default ~/Development) since the last sweep; read-only, the daily Horus duty's pass")
	f.BoolVar(&brSummary, "summary", false, "print counts per rule and repo from the evidence file")
	f.DurationVar(&brSince, "since", 7*24*time.Hour, "period for --summary")
	f.DurationVar(&brTimeout, "timeout", 8*time.Second, "overall time bound for the checks")
	maatCmd.AddCommand(maatBuildRulesCmd)
}
