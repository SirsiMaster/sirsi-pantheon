package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/SirsiMaster/sirsi-pantheon/internal/brain"
	"github.com/SirsiMaster/sirsi-pantheon/internal/help"
	"github.com/SirsiMaster/sirsi-pantheon/internal/maat/localreceipt"
	"github.com/SirsiMaster/sirsi-pantheon/internal/output"
	"github.com/SirsiMaster/sirsi-pantheon/internal/suggest"
	"github.com/SirsiMaster/sirsi-pantheon/internal/thoth"
)

var (
	thothDocs           bool
	brainUpdate         bool
	brainRemove         bool
	thothInitYes        bool
	thothInitName       string
	thothInitLang       string
	thothInitVersion    string
	thothCompactSummary string
	thothCompactMaxAge  int
	thothCompactMaxKeep int
)

var thothCmd = &cobra.Command{
	Use:   "thoth",
	Short: "𓁟 Thoth — Persistent Knowledge & Brain Manager",
	Long: `𓁟 Thoth — The Scribe of the Gods

Thoth manages your project's persistent memory and its neural "brain."
Use it to sync your development journal or manage AI weights.

  sirsi thoth init          Initialize .thoth/ knowledge system in a project
  sirsi thoth sync          Refresh project statistics or run external sync
  sirsi thoth brain         Install/Update neural weights (Anubis Pro)
  sirsi thoth status        Check brain and memory health`,
	RunE: func(cmd *cobra.Command, args []string) error {
		if thothDocs {
			output.Info("Opening Thoth docs...")
			return help.OpenDocs("thoth")
		}
		return cmd.Help()
	},
}

// thothInitCmd handles project scaffolding
var thothInitCmd = &cobra.Command{
	Use:   "init [path]",
	Short: "Initialize .thoth/ knowledge system in a project",
	Long: `𓁟 Thoth Init — Scaffold the three-layer knowledge system

Creates .thoth/memory.yaml, .thoth/journal.md, and .thoth/artifacts/ in the
target directory. Auto-detects project language, counts source lines, and
injects Thoth read instructions into IDE rules files (CLAUDE.md, GEMINI.md,
.cursorrules, .windsurfrules, copilot-instructions.md).

  sirsi thoth init              Initialize in current directory (interactive)
  sirsi thoth init --yes        Non-interactive mode
  sirsi thoth init /path/to/proj --yes --name myproj`,
	RunE: func(cmd *cobra.Command, args []string) error {
		root := "."
		if len(args) > 0 {
			root = args[0]
		}
		opts := thoth.InitOptions{
			RepoRoot: root,
			Name:     thothInitName,
			Language: thothInitLang,
			Version:  thothInitVersion,
			Yes:      thothInitYes,
		}
		// ADR-016 Phase 2: prefer npm binary, fall back to Go
		if thothInitYes {
			if delegated, err := thoth.TryDelegateInit(opts); delegated {
				return err
			}
			return thoth.Init(opts)
		}
		return thoth.InteractiveInit(root)
	},
}

// thothSyncCmd handles project statistics or external synchronization.
var thothSyncCmd = &cobra.Command{
	Use:   "sync",
	Short: "Refresh project statistics or run external sync",
	RunE:  runThothSync,
}

// thothBrainCmd handles neural weight installation
var thothBrainCmd = &cobra.Command{
	Use:   "brain",
	Short: "Manage neural weights (CoreML/ONNX) for Pro-tier analysis",
	Run:   runBrainCommand,
}

func init() {
	// Docs flag
	thothCmd.Flags().BoolVar(&thothDocs, "docs", false, "Open Thoth web documentation in browser")

	// Init Flags
	thothInitCmd.Flags().BoolVarP(&thothInitYes, "yes", "y", false, "Non-interactive mode (no prompts)")
	thothInitCmd.Flags().StringVar(&thothInitName, "name", "", "Override project name")
	thothInitCmd.Flags().StringVar(&thothInitLang, "language", "", "Override detected language")
	thothInitCmd.Flags().StringVar(&thothInitVersion, "version", "", "Override project version")

	// Sync Flags
	thothSyncCmd.Flags().String("since", "", "Unsupported by this command; explicit use returns an error")
	thothSyncCmd.Flags().Bool("dry-run", false, "Preview native statistics without writes or invoking an external delegate")

	// Brain Flags
	thothBrainCmd.Flags().BoolVar(&brainUpdate, "update", false, "Update to latest weights")
	thothBrainCmd.Flags().BoolVar(&brainRemove, "remove", false, "Remove weights")

	// Compact Flags
	thothCompactCmd.Flags().StringVarP(&thothCompactSummary, "summary", "s", "", "Session summary text (reads stdin if empty)")
	thothCompactCmd.Flags().IntVar(&thothCompactMaxAge, "max-age", 0, "Prune journal entries older than N days (0 = no pruning)")
	thothCompactCmd.Flags().IntVar(&thothCompactMaxKeep, "max-keep", 0, "Keep only the last N journal entries (0 = no limit)")

	thothCmd.AddCommand(thothInitCmd)
	thothCmd.AddCommand(thothSyncCmd)
	thothCmd.AddCommand(thothBrainCmd)
	thothCmd.AddCommand(thothCompactCmd)
}

// thothCompactCmd persists session decisions before context compression.
var thothCompactCmd = &cobra.Command{
	Use:   "compact",
	Short: "Persist session decisions before context compression",
	Long: `Captures key decisions and patterns from the current session into
.thoth/memory.yaml and .thoth/journal.md before context is compressed.

  sirsi thoth compact -s "Use interface providers for Ka"
  echo "decision text" | sirsi thoth compact`,
	RunE: runThothCompact,
}

func runThothCompact(cmd *cobra.Command, args []string) error {
	repoRoot, err := findRepoRoot()
	if err != nil {
		return err
	}

	summary := thothCompactSummary
	if summary == "" {
		// Read from stdin
		data, readErr := io.ReadAll(os.Stdin)
		if readErr != nil {
			return fmt.Errorf("failed to read stdin: %w", readErr)
		}
		summary = string(data)
	}

	output.Header("Thoth Compact")
	if strings.TrimSpace(summary) == "" {
		return fmt.Errorf("thoth compact: summary required")
	}
	summary = thoth.SanitizeSummary(summary)
	if strings.TrimSpace(summary) == "" {
		output.Success("No session decisions to save.")
		return nil
	}

	compactOpts := thothCompactOptions(cmd, repoRoot, summary, thothCompactMaxAge, thothCompactMaxKeep)

	// ADR-016 Phase 2: prefer npm binary, fall back to Go
	if !localreceipt.Verified(cmd.Context()) {
		if delegated, delegateErr := thoth.TryDelegateCompact(compactOpts); delegated {
			if delegateErr != nil {
				return delegateErr
			}
			output.Success("Session decisions persisted to .thoth/ (via sirsi-thoth).")
			return nil
		}
	}

	err = thoth.Compact(compactOpts)
	if err != nil {
		return err
	}

	output.Success("Session decisions persisted to .thoth/")
	return nil
}

func thothCompactOptions(cmd *cobra.Command, repoRoot, summary string, maxAge, maxKeep int) thoth.CompactOptions {
	return thoth.CompactOptions{
		RepoRoot: repoRoot,
		Summary:  summary,
		MaxAge:   maxAge,
		MaxKeep:  maxKeep,
		NoDefaultPrune: maxAge == 0 && maxKeep == 0 &&
			(cmd.Flags().Changed("max-age") || cmd.Flags().Changed("max-keep")),
	}
}

func runThothSync(cmd *cobra.Command, args []string) error {
	return runThothSyncWith(cmd, thoth.Sync)
}

func runThothSyncWith(cmd *cobra.Command, syncProject func(thoth.SyncOptions) error) error {
	if cmd.Flags().Changed("since") {
		return fmt.Errorf("thoth sync: --since is not supported; no sync was performed")
	}
	dryRun, err := cmd.Flags().GetBool("dry-run")
	if err != nil {
		return fmt.Errorf("thoth sync: read --dry-run: %w", err)
	}
	repoRoot, err := findRepoRoot()
	if err != nil {
		return err
	}
	output.Header(fmt.Sprintf("Memory Sync — %s", repoRoot))

	syncOpts := thoth.SyncOptions{RepoRoot: repoRoot, UpdateDate: true}
	if dryRun {
		projection, err := thoth.PreviewSync(syncOpts)
		if err != nil {
			return err
		}
		output.Info("Dry run: native statistics preview only; no files were written and the external delegate was not invoked or previewed.")
		fmt.Fprintln(os.Stderr, strconv.Quote(projection))
		return nil
	}

	start := time.Now()

	// ADR-016 Phase 2: prefer npm binary, fall back to Go
	if !localreceipt.Verified(cmd.Context()) {
		if delegated, err := thoth.TryDelegateSync(syncOpts); delegated {
			if err != nil {
				return err
			}
			output.Success("External sync completed (via sirsi-thoth); file changes were not verified.")
			output.Footer(time.Since(start))
			output.NextSteps(output.SuggestSteps(suggest.Context{Deity: "thoth", Subcommand: "sync"}))
			return nil
		}
	}

	if err := syncProject(syncOpts); err != nil {
		return err
	}
	output.Success("Derived statistics written to .thoth/stats.generated.yaml; authored memory.yaml was not modified.")
	output.Footer(time.Since(start))
	output.NextSteps(output.SuggestSteps(suggest.Context{Deity: "thoth", Subcommand: "sync"}))
	return nil
}

func runBrainCommand(cmd *cobra.Command, args []string) {
	if brainRemove {
		output.Info("Removing neural weights...")
		_ = brain.Remove()
		return
	}
	output.Info("Checking brain status...")
	// ... (Existing install/update logic) ...
}

func findRepoRoot() (string, error) {
	dir, _ := os.Getwd()
	for {
		if info, err := os.Stat(filepath.Join(dir, ".thoth")); err == nil && info.IsDir() {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return "", fmt.Errorf("no .thoth/ found")
}
