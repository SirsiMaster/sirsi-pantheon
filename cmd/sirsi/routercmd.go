package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/completionproof"
	"github.com/SirsiMaster/sirsi-pantheon/internal/dispatch"
	"github.com/SirsiMaster/sirsi-pantheon/internal/logging"
	"github.com/SirsiMaster/sirsi-pantheon/internal/router"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routercfg"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
	"github.com/SirsiMaster/sirsi-pantheon/internal/setup"
	"github.com/SirsiMaster/sirsi-pantheon/internal/work"
	"github.com/spf13/cobra"
)

// workRoot resolves the router directory for the current repo without
// creating it. Read-only verbs (status, pull, show) use this so audits and
// sandboxed checks don't materialize an items/ directory as a side effect.
func workRoot() (string, error) {
	repoRoot, err := router.FindRepoRoot()
	if err != nil {
		return "", fmt.Errorf("no .agents/idea-router/ found: %w", err)
	}
	return filepath.Join(repoRoot, ".agents", "idea-router"), nil
}

// workRootEnsure is workRoot plus mkdir of items/. Writers (send, close) use it.
func workRootEnsure() (string, error) {
	root, err := workRoot()
	if err != nil {
		return "", err
	}
	if err := work.EnsureRoot(root); err != nil {
		return "", err
	}
	return root, nil
}

// inlineBodyLimit is the length above which a body MUST come from a file.
//
// Router bodies are composed in a shell. A backtick or $(...) inside a
// double-quoted argument is EVALUATED BY THE SHELL before this binary ever
// runs, so the text that arrives is already mangled — silently, with the
// evaluated span replaced by command output or by nothing. It has corrupted a
// stored record (an owner-gate row rewritten by an evaluated backtick) and, in
// one session, blanked command names out of three separate item bodies written
// by an author who knew about the hazard and had a memory note describing it.
//
// Discipline demonstrably does not fix this, so the safe path is made the only
// path for bodies long enough to contain prose. Short bodies stay inline
// because "ack" and "merged as abc123" are not worth a temp file.
const inlineBodyLimit = 280

// loadOrLiteral returns the literal value, or the contents of the file if it
// starts with @.
//
// Refuses a long inline body rather than storing text the shell may already
// have rewritten. The refusal is the feature: a truncated record looks
// plausible, which is precisely what makes it dangerous.
//
// Also refuses an empty (or whitespace-only) result from EITHER path, for the
// same reason: a literal body that is entirely a shell substitution —
// `--instructions "$(true)"` — is invisible to the length guard above. The
// shell collapses it to "" before this process ever starts, so the argument
// that arrives is genuinely empty and no length is ever exceeded. This
// reached production (SSA-hardware-admin, PR delivery to claude-io,
// 2026-09-13): a valid title, an empty Instructions body, no error, no way
// for the recipient to tell "the sender wanted no body" from "the shell ate
// it." Applied to the @file path too: a zero-byte or whitespace-only file is
// the same silent-corruption shape (a truncated write, an empty heredoc) and
// deserves the same loud refusal.
//
// This function ONLY validates a value the caller actually intends to use —
// it has no way to see whether the flag was passed at all. Callers where an
// OMITTED flag is legitimate (e.g. `router close <id>` with no --result, an
// idempotent no-op re-close) MUST check cmd.Flags().Changed(name) themselves
// and skip this call entirely when false — see loadOrLiteralIfSet. Calling
// this directly on a flag's zero-value default would refuse a case that was
// never dangerous, only unset.
// bodyFileRootEnv, when set, confines every @file the router CLI reads to that
// directory. A lane whose input is untrusted (claude-mail reads email) sets it in
// its consumer env so a mail-injected `--result @~/.config/gcloud/...` cannot
// copy a key into a router item. Unset = unchanged behavior for every other lane.
const bodyFileRootEnv = "SIRSI_ROUTER_FILE_ROOT"

// readBodyFile reads an @file body. Under SIRSI_ROUTER_FILE_ROOT the path must
// stay inside that root (os.Root refuses absolute paths, "..", and symlinks
// that escape it) and name a regular file; O_NONBLOCK keeps a FIFO from hanging.
func readBodyFile(path string) ([]byte, error) {
	root := os.Getenv(bodyFileRootEnv)
	if root == "" {
		return os.ReadFile(path)
	}
	r, err := os.OpenRoot(root)
	if err != nil {
		return nil, fmt.Errorf("%s=%s: %w", bodyFileRootEnv, root, err)
	}
	defer r.Close()
	f, err := r.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("refused: @file must be inside %s: %w", root, err)
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return nil, fmt.Errorf("refused: @%s is not a regular file", path)
	}
	data, err := io.ReadAll(io.LimitReader(f, bodyFileRootMax+1))
	if err == nil && len(data) > bodyFileRootMax {
		return nil, fmt.Errorf("refused: @%s exceeds %d bytes", path, bodyFileRootMax)
	}
	return data, err
}

// confineProofPath refuses a --proof path outside SIRSI_ROUTER_FILE_ROOT. It
// must be absolute (relative proofs resolve against the repo root, not the lane
// root) and, after symlink resolution, inside the resolved root.
// ponytail: check-then-use gap (EvalSymlinks, then completionproof opens later);
// acceptable because a confined lane cannot create symlinks. Upgrade path: have
// completionproof read via os.Root.
func confineProofPath(proof string) error {
	root := os.Getenv(bodyFileRootEnv)
	if root == "" || proof == "" {
		return nil
	}
	refuse := fmt.Errorf("refused: --proof must be a file inside %s", root)
	if !filepath.IsAbs(proof) {
		return refuse
	}
	rr, err := filepath.EvalSymlinks(root)
	if err != nil {
		return refuse
	}
	rp, err := filepath.EvalSymlinks(proof)
	if err != nil {
		return refuse
	}
	rel, err := filepath.Rel(rr, rp)
	if err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
		return refuse
	}
	return nil
}

// bodyFileRootMax caps a confined @file read, matching sirsi-mail's draft-body cap.
const bodyFileRootMax = 1 << 20

func loadOrLiteral(v string) (string, error) {
	if strings.HasPrefix(v, "@") {
		path := strings.TrimPrefix(v, "@")
		data, err := readBodyFile(path)
		if err != nil {
			return "", err
		}
		if strings.TrimSpace(string(data)) == "" {
			return "", fmt.Errorf(
				"%s is empty (or whitespace-only); refusing to store a blank body.\n"+
					"  A zero-byte file usually means a truncated write or an empty heredoc\n"+
					"  — write the real content and retry.", path)
		}
		return string(data), nil
	}
	if len(v) > inlineBodyLimit {
		return "", fmt.Errorf(
			"body is %d chars; anything over %d must be passed as @file.\n"+
				"  Shells evaluate backticks and $(...) inside a quoted argument BEFORE sirsi sees it,\n"+
				"  so a long inline body can arrive silently rewritten and be stored that way.\n"+
				"  Write it to a file and pass @that-file.",
			len(v), inlineBodyLimit)
	}
	if strings.TrimSpace(v) == "" {
		return "", fmt.Errorf(
			"body is empty (or whitespace-only); refusing to store a blank body.\n" +
				"  Shells evaluate backticks and $(...) inside a quoted argument BEFORE sirsi sees it,\n" +
				"  so a literal body that is ENTIRELY a substitution (e.g. \"$(true)\") arrives here\n" +
				"  as \"\" with no error and no way to tell intent from corruption\n" +
				"  (SSA-hardware-admin, 2026-09-13: a valid title, a silently blanked body).\n" +
				"  Pass real text, or @file if the content is generated.")
	}
	return v, nil
}

// loadOrLiteralIfSet is loadOrLiteral, gated on whether the caller actually
// passed --<flagName>. An omitted flag is a deliberate, legitimate "no body"
// (a bare `router close <id>` re-closing an already-closed item, an ack-only
// respond) and must pass straight through as "" — it never reached a shell
// substitution, there is nothing to have silently lost. Only a flag that WAS
// passed and resolved to empty is the dangerous case loadOrLiteral exists to
// catch. Every send/respond/close/dismiss call site must use this, not
// loadOrLiteral directly, or an omitted flag's zero-value default gets
// refused as if it were a corrupted one.
func loadOrLiteralIfSet(cmd *cobra.Command, flagName, v string) (string, error) {
	if !cmd.Flags().Changed(flagName) {
		return "", nil
	}
	return loadOrLiteral(v)
}

var routerCmd = &cobra.Command{
	Use:   "router",
	Short: "Pull-model work queue between agent threads",
	Long: `Ra's durable work router: send, pull, show, close, status, ledger,
and task-registry verbs. The message loop and task commitments share one
offline-first store; ledger joins them with thread heartbeat/current-item truth.

Thread registration is handled separately by sirsi thread register.`,
}

var statusStaleHours int

var routerStatusCmd = &cobra.Command{
	Use:   "status",
	Short: "Summarize the work queue (read-only)",
	Long: `Read-only summary over items/. Does not create the directory if it is
missing — safe to run in sandboxed or audit-only contexts. Use --stale to
list open items older than N hours (default 24).`,
	RunE: func(cmd *cobra.Command, args []string) error {
		// Summarize through the facade (files ∪ store) so the counts are accurate
		// after the cutover, when open items live only as store rows.
		repoRoot, err := router.FindRepoRoot()
		if err != nil {
			return fmt.Errorf("no .agents/idea-router/ found: %w", err)
		}
		f, err := dispatch.Open(repoRoot)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		all, closedTotal, err := f.ListActive()
		if err != nil {
			return err
		}
		now := time.Now().UTC()
		threshold := time.Duration(statusStaleHours) * time.Hour
		open, closed := 0, closedTotal
		perAgent := map[string]int{}
		type openItem struct {
			it  work.Item
			age time.Duration
		}
		var opens []openItem
		for _, it := range all {
			if it.Status == "closed" {
				closed++
				continue
			}
			open++
			perAgent[it.To]++
			age := time.Duration(0)
			if t, perr := time.Parse(time.RFC3339, it.Opened); perr == nil {
				age = now.Sub(t)
			}
			opens = append(opens, openItem{it, age})
		}
		fmt.Printf("  Items: %d open, %d closed\n", open, closed)
		if open > 0 {
			fmt.Println("\n  Open by recipient:")
			recipients := make([]string, 0, len(perAgent))
			for a := range perAgent {
				recipients = append(recipients, a)
			}
			sort.Strings(recipients)
			for _, agent := range recipients {
				fmt.Printf("    %s: %d\n", agent, perAgent[agent])
			}
		}
		// Oldest open item is always useful — surfaces a stuck queue without flags.
		if len(opens) > 0 {
			sort.Slice(opens, func(i, j int) bool { return opens[i].age > opens[j].age })
			oldest := opens[0]
			fmt.Printf("\n  Oldest open: %s (%s, → %s)\n", humanAge(oldest.age), oldest.it.ID, oldest.it.To)
		}
		// --stale lists items past the threshold (default 24h).
		if statusStaleHours > 0 {
			var stale []openItem
			for _, o := range opens {
				if o.age >= threshold {
					stale = append(stale, o)
				}
			}
			if len(stale) > 0 {
				fmt.Printf("\n  Stale (>%dh):\n", statusStaleHours)
				for _, o := range stale {
					fmt.Printf("    • %s  age=%s  → %s\n", o.it.ID, humanAge(o.age), o.it.To)
				}
			}
		}
		return nil
	},
}

// humanAge renders a duration as a compact "5h12m" or "3d4h" string.
func humanAge(d time.Duration) string {
	if d < time.Minute {
		return "<1m"
	}
	days := int(d / (24 * time.Hour))
	hours := int(d%(24*time.Hour)) / int(time.Hour)
	minutes := int(d%time.Hour) / int(time.Minute)
	if days > 0 {
		return fmt.Sprintf("%dd%dh", days, hours)
	}
	if hours > 0 {
		return fmt.Sprintf("%dh%dm", hours, minutes)
	}
	return fmt.Sprintf("%dm", minutes)
}

type routerSendOperation func(from, to, title, msgType, instructions string) (dispatch.SendResult, func(bool), error)

type routerSendJSON struct {
	ID      string `json:"id"`
	From    string `json:"from"`
	To      string `json:"to"`
	Deduped bool   `json:"deduped"`
	Warning string `json:"warning,omitempty"`
}

func newRouterSendCmd(load func(string) (string, error), send routerSendOperation) *cobra.Command {
	var from, to, title, msgType, instructions string
	cmd := &cobra.Command{
		Use:   "send",
		Short: "Send a work item from one agent to another",
		Long: `Commits a new open work item to the canonical router service.
The recipient picks it up on sirsi router pull <their-id>, or wakes on it
immediately if they are blocked in sirsi router wait <their-id>.

Before the store cutover this also wrote an items/<id>.md audit view; with the
cutover live the store row IS the record.

  sirsi router send --from claude-pantheon --to codex-pantheon \
    --title "review canon-sync" --instructions @proposal.md`,
		RunE: func(cmd *cobra.Command, args []string) error {
			defer warnUndelivered(cmd)
			if from == "" || to == "" {
				return fmt.Errorf("--from and --to are required")
			}
			if title == "" {
				return fmt.Errorf("--title is required")
			}
			// Unlike close/respond/dismiss, an omitted body here is not a
			// legitimate no-op — send is creating a NEW item, and a title with no
			// instructions leaves the recipient with no ask at all. Required
			// explicitly (not just via loadOrLiteral's non-empty check) so the
			// error names the right flag before ever touching its value.
			if !cmd.Flags().Changed("instructions") {
				return fmt.Errorf("--instructions is required")
			}
			instr, err := load(instructions)
			if err != nil {
				return fmt.Errorf("--instructions: %w", err)
			}
			res, finish, err := send(from, to, title, msgType, instr)
			finished := false
			if finish != nil {
				defer func() {
					if !finished {
						finish(false)
					}
				}()
			}
			if err != nil {
				if res.ID != "" {
					return fmt.Errorf("router send committed item %s; reconcile by ID and do not retry: %w", res.ID, err)
				}
				return err
			}
			if JsonOutput {
				if err := json.NewEncoder(cmd.OutOrStdout()).Encode(routerSendJSON{ID: res.ID, From: from, To: res.To, Deduped: res.Deduped, Warning: res.Warning}); err != nil {
					return fmt.Errorf("router send committed item %s but JSON response write failed; reconcile by ID and do not retry: %w", res.ID, err)
				}
				return nil
			}
			if res.Warning != "" {
				_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "  ⚠ %s\n", res.Warning)
			}
			if res.Deduped {
				if _, err := fmt.Fprintf(cmd.OutOrStdout(), "  Deduped %s → %s: %s (same logical send this window — nothing appended)\n", from, to, res.ID); err != nil {
					return fmt.Errorf("router send committed item %s but output write failed; reconcile by ID and do not retry: %w", res.ID, err)
				}
			} else {
				if _, err := fmt.Fprintf(cmd.OutOrStdout(), "  Sent %s → %s: %s\n", from, to, res.ID); err != nil {
					return fmt.Errorf("router send committed item %s but output write failed; reconcile by ID and do not retry: %w", res.ID, err)
				}
				if finish != nil {
					finish(true)
					finished = true
				}
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&from, "from", "", "Sender agent id (e.g., claude-pantheon)")
	cmd.Flags().StringVar(&to, "to", "", "Recipient agent id (e.g., codex-pantheon)")
	cmd.Flags().StringVar(&title, "title", "", "Short title for the work item")
	cmd.Flags().StringVar(&msgType, "type", "", "Message type: proposal|review|decision (ADR-024 §5 — one inbox, no reviews/ or decisions/ dirs)")
	cmd.Flags().StringVar(&instructions, "instructions", "", "Instructions body (literal text, or @file)")
	return cmd
}

var routerSendCmd = newRouterSendCmd(loadOrLiteral, func(from, to, title, msgType, instructions string) (dispatch.SendResult, func(bool), error) {
	// Router v2 Phase 3: THE send facade (store-first guards — idempotency,
	// quotas, breakers — then the items/*.md audit view; §2b axiom 8).
	repoRoot, err := router.FindRepoRoot()
	if err != nil {
		return dispatch.SendResult{}, nil, fmt.Errorf("no .agents/idea-router/ found: %w", err)
	}
	f, err := dispatch.Open(repoRoot)
	if err != nil {
		return dispatch.SendResult{}, nil, err
	}
	res, err := f.Send(from, to, title, msgType, instructions)
	if err != nil {
		_ = f.Close()
		return res, nil, err
	}
	return res, func(showVerdict bool) {
		if showVerdict {
			printSendVerdict(f, repoRoot, to)
		}
		_ = f.Close()
	}, nil
})

// readRouterPullInbox preserves the canonical facade's validation, authority
// and store/file cutover behavior. Output selection never opens another reader.
func readRouterPullInbox(agent string) ([]work.Item, error) {
	repoRoot, err := router.FindRepoRoot()
	if err != nil {
		return nil, fmt.Errorf("no .agents/idea-router/ found: %w", err)
	}
	f, err := dispatch.Open(repoRoot)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return f.Inbox(agent)
}

var routerPullCmd = newRouterPullCmd(readRouterPullInbox)

// The per-command reader seam permits inert command fixtures; the production
// command always uses readRouterPullInbox, with no alternate CLI/config path.
func newRouterPullCmd(readInbox func(string) ([]work.Item, error)) *cobra.Command {
	var buildFilter, unackedOnly bool
	cmd := &cobra.Command{
		Use:   "pull <agent>",
		Short: "Pull open work items addressed to an agent",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) (rerr error) {
			defer warnUndelivered(cmd)
			defer func() {
				if rerr == nil && !JsonOutput {
					printSameIDThreads(cmd.OutOrStdout(), args[0])
				}
			}()
			items, err := readInbox(args[0])
			if err != nil {
				return err
			}

			if buildFilter {
				// Keep the existing predicate, ordering and deferred-item guidance.
				var buildable, nonBuildable []work.Item
				for _, it := range items {
					if it.IsBuildable() {
						buildable = append(buildable, it)
					} else {
						nonBuildable = append(nonBuildable, it)
					}
				}
				if len(nonBuildable) > 0 {
					warnings := cmd.OutOrStdout()
					if JsonOutput {
						warnings = cmd.ErrOrStderr()
					}
					if _, err := fmt.Fprintf(warnings, "  ⚠ %d item(s) skipped — not build-shaped (type: decision/review/proposal):\n", len(nonBuildable)); err != nil {
						return err
					}
					for _, it := range nonBuildable {
						if _, err := fmt.Fprintf(warnings, "    • %s  type:%s  from:%s\n      → route to human/agent lane: sirsi router respond %s --result \"<answer>\"\n\n", it.ID, it.Type, it.From, it.ID); err != nil {
							return err
						}
					}
				}
				items = buildable
			}

			// --unacked narrows to items the recipient has not acknowledged
			// (acked_at is already on every inbox read, local or remote).
			open := len(items)
			if unackedOnly {
				unacked := make([]work.Item, 0, len(items))
				for _, it := range items {
					if it.AckedAt == "" {
						unacked = append(unacked, it)
					}
				}
				items = unacked
			}

			out := cmd.OutOrStdout()
			if JsonOutput {
				// Match the canonical item array used by wait's items member;
				// never fetch show/body/dump data beyond this same inbox read.
				if items == nil {
					items = []work.Item{}
				}
				encoder := json.NewEncoder(out)
				encoder.SetIndent("", "  ")
				return encoder.Encode(items)
			}
			if len(items) == 0 {
				if unackedOnly && open > 0 {
					_, err := fmt.Fprintf(out, "  No unacknowledged items for %s (0 unacknowledged of %d open).\n", args[0], open)
					return err
				}
				_, err := fmt.Fprintf(out, "  No open items for %s.\n", args[0])
				return err
			}
			header := fmt.Sprintf("%d open items for %s:", len(items), args[0])
			if unackedOnly {
				header = fmt.Sprintf("%d unacknowledged of %d open items for %s:", len(items), open, args[0])
			}
			if _, err := fmt.Fprintf(out, "  %s\n\n", header); err != nil {
				return err
			}
			for _, it := range items {
				typeHint := ""
				if it.Type != "" {
					typeHint = fmt.Sprintf("  type: %s\n    ", it.Type)
				}
				acked := ""
				if it.AckedAt != "" {
					acked = "      acked: " + it.AckedAt + "\n"
				}
				if _, err := fmt.Fprintf(out, "  • %s\n    %sfrom: %s\n      title: %s\n      opened: %s\n%s\n", it.ID, typeHint, it.From, it.Title, it.Opened, acked); err != nil {
					return err
				}
			}
			if _, err := fmt.Fprint(out, "  Read full: sirsi router show <id>\n"); err != nil {
				return err
			}
			_, err = fmt.Fprint(out, "  Close when done: sirsi router close <id> --result @path/to/result.md\n")
			return err
		},
	}
	cmd.Flags().BoolVar(&buildFilter, "build-filter", false, "Skip non-build items (decision/review/proposal) — safe for headless build workers")
	cmd.Flags().BoolVar(&unackedOnly, "unacked", false, "List only items the recipient has not acknowledged, with an \"N unacknowledged of M open\" count")
	return cmd
}

var routerWaitCmd = newRouterWaitCmdWithKernel(strictCodexAnchor)

func newRouterWaitCmdWithKernel(observe func() (int, string, error)) *cobra.Command {
	var routerWaitTimeout int
	var ensure bool
	var explicitThread string
	cmd := &cobra.Command{
		Use:   "wait <agent>",
		Short: "Block until open work is addressed to an agent (store event-wake, <250ms)",
		Long: `Block until the agent has open work, print the inbox, and return.

This is the store-backed counterpart to 'pull'. Instead of watching the items/
directory on a timer, it parks on the dispatch store's per-agent wake FIFO and
returns within ~250ms of a matching send (PRD /goal #1). A '/loop' watcher can
call this in place of watching items/, so agent wake rides the store — and
therefore survives the Router v2 file-write cutover (ADR-036), where a send is
a store row with no items/<id>.md to watch. The work-check is the dual-read
union (store rows ∪ legacy file items), and a bounded re-check still catches
legacy file-only sends. Returns after --timeout seconds even with no work
(exit 0), so a shell loop calls it repeatedly.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if explicitThread != "" && !ensure {
				return fmt.Errorf("wait --thread requires explicit --ensure")
			}
			repoRoot, err := router.FindRepoRoot()
			if err != nil {
				return fmt.Errorf("no .agents/idea-router/ found: %w", err)
			}
			var ensured *router.Thread
			if ensure {
				if args[0] != router.ReadSessionAgentMarker(router.CurrentSessionID()) {
					return fmt.Errorf("attended wait may ensure only this exact session's own inbox")
				}
				ensured, err = runAttendedEnsure(filepath.Join(repoRoot, ".agents", "idea-router"), explicitThread, router.HeartbeatUpdate{}, observe)
				if err != nil {
					return err
				}
				// Never hide an explicit caller binding behind a process-global env
				// rewrite. The controller consumes the returned/persisted successor.
				if pinned := strings.TrimSpace(os.Getenv("SIRSI_THREAD_ID")); pinned != "" && pinned != ensured.ThreadID {
					return fmt.Errorf("attended binding changed to %s; consume that binding before waiting with SIRSI_THREAD_ID", ensured.ThreadID)
				}
			}
			f, err := dispatch.Open(repoRoot)
			if err != nil {
				return err
			}
			defer func() { _ = f.Close() }()

			// Honor Ctrl-C / SIGTERM so a supervised loop can stop the wait cleanly.
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()

			items, err := f.Wait(ctx, args[0], time.Duration(routerWaitTimeout)*time.Second)
			if err != nil {
				return err
			}
			if ensure && JsonOutput {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(struct {
					Thread *router.Thread `json:"thread"`
					Items  []work.Item    `json:"items"`
				}{ensured, items})
			}
			if len(items) == 0 {
				fmt.Fprintf(cmd.OutOrStdout(), "  No open items for %s after %ds.\n", args[0], routerWaitTimeout)
				return nil
			}
			fmt.Printf("  %d open items for %s:\n\n", len(items), args[0])
			for _, it := range items {
				fmt.Printf("  • %s\n      from: %s\n      title: %s\n      opened: %s\n\n", it.ID, it.From, it.Title, it.Opened)
			}
			fmt.Printf("  Read full: sirsi router show <id>\n")
			fmt.Printf("  Close when done: sirsi router close <id> --result @path/to/result.md\n")
			return nil
		},
	}
	cmd.Flags().IntVar(&routerWaitTimeout, "timeout", 50, "Max seconds to block before returning empty (a shell loop calls wait repeatedly)")
	cmd.Flags().BoolVar(&ensure, "ensure", false, "Verify this exact Codex session's generation before heartbeat and own-inbox wait")
	cmd.Flags().StringVar(&explicitThread, "thread", "", "Exact existing caller thread for --ensure; unrelated IDs are refused")
	return cmd
}

func newRouterShowCmd(show func(string) (string, error), get func(string) (work.Item, error)) *cobra.Command {
	return &cobra.Command{
		Use:   "show <id>",
		Short: "Print the full text of a work item",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if os.Getenv(bodyFileRootEnv) != "" {
				me := strings.TrimSpace(os.Getenv("SIRSI_AGENT_ID"))
				item, err := get(args[0])
				if err != nil {
					return err
				}
				if me == "" || (item.To != me && item.From != me) {
					return fmt.Errorf("refused: confined lane %q may only show its own items", me)
				}
			}
			if JsonOutput {
				item, err := get(args[0])
				if err != nil {
					return err
				}
				return json.NewEncoder(cmd.OutOrStdout()).Encode(item)
			}
			md, err := show(args[0])
			if err != nil {
				return err
			}
			_, err = fmt.Fprint(cmd.OutOrStdout(), md)
			return err
		},
	}
}

var routerShowCmd = newRouterShowCmd(readRouterItemMarkdown, readRouterItem)

func readRouterItemMarkdown(id string) (string, error) {
	repoRoot, err := router.FindRepoRoot()
	if err != nil {
		return "", fmt.Errorf("no .agents/idea-router/ found: %w", err)
	}
	f, err := dispatch.Open(repoRoot)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	return f.Show(id)
}

func readRouterItem(id string) (work.Item, error) {
	repoRoot, err := router.FindRepoRoot()
	if err != nil {
		return work.Item{}, fmt.Errorf("no .agents/idea-router/ found: %w", err)
	}
	f, err := dispatch.Open(repoRoot)
	if err != nil {
		return work.Item{}, err
	}
	defer func() { _ = f.Close() }()
	return f.Get(id)
}

var routerAcknowledgeCmd = &cobra.Command{
	Use:   "acknowledge <id>",
	Short: "Record that you, the recipient, have read an item — never closes it",
	Long: `Persists the FIRST acknowledgement timestamp on an item and surfaces it as
acked_at in 'router show'. Recipient-only and idempotent: a repeat is a no-op,
any agent other than the recipient is refused, and it never closes the item
or changes completion semantics — close/respond still do that.

Distinct from two older verbs that share the word: 'router ack <agent> <id>'
is a legacy state.json migration helper, and 'router close --ack' is a
CLOSING acknowledgement. This one asserts only "I read this".

  sirsi router acknowledge 20260913-071315-sirsi-hardware-admin-ra-approve-narrow-a2a-acknowledgement-hardening`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		repoRoot, err := router.FindRepoRoot()
		if err != nil {
			return fmt.Errorf("no .agents/idea-router/ found: %w", err)
		}
		f, err := dispatch.Open(repoRoot)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		actor, reason := resolveCurrentAgent(filepath.Join(repoRoot, ".agents", "idea-router"), acknowledgeAgent)
		if actor == "" {
			return fmt.Errorf("resolve acting agent: %s", reason)
		}
		if err := f.AckItem(actor, args[0]); err != nil {
			return err
		}
		fmt.Printf("  Acknowledged %s\n", args[0])
		return nil
	},
}

var routerAckCmd = &cobra.Command{
	Use:   "ack <agent> <id> [<id> ...]",
	Short: "Acknowledge legacy state.json pending entries",
	Long: `Removes one or more legacy pending stems from state.json for an agent.
This is a migration helper for dispatchers while item files are becoming the
canonical queue. It is idempotent and does not close items/*.md.`,
	Args: cobra.MinimumNArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		root, err := workRoot()
		if err != nil {
			return err
		}
		if err := ackLegacyPending(root, args[0], args[1:]); err != nil {
			return err
		}
		fmt.Printf("  Acked %d legacy pending item(s) for %s\n", len(args)-1, args[0])
		return nil
	},
}

func ackLegacyPending(root, agent string, ids []string) error {
	statePath := filepath.Join(root, "state.json")
	data, err := os.ReadFile(statePath)
	if err != nil {
		return fmt.Errorf("read state.json: %w", err)
	}

	var state map[string]any
	if jerr := json.Unmarshal(data, &state); jerr != nil {
		return fmt.Errorf("parse state.json: %w", jerr)
	}

	idSet := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if strings.TrimSpace(id) != "" {
			idSet[id] = struct{}{}
		}
	}
	if len(idSet) == 0 {
		return nil
	}

	if pending, ok := state["pending"].(map[string]any); ok {
		pending[agent] = removeLegacyIDs(pending[agent], idSet)
	}
	for _, key := range []string{"pending_for_codex", "pending_for_claude"} {
		state[key] = removeLegacyIDs(state[key], idSet)
	}

	state[legacyReadKey(agent)] = time.Now().UTC().Format(time.RFC3339)

	updated, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return fmt.Errorf("encode state.json: %w", err)
	}
	updated = append(updated, '\n')
	return os.WriteFile(statePath, updated, 0o644)
}

func removeLegacyIDs(value any, ids map[string]struct{}) []any {
	list, ok := value.([]any)
	if !ok {
		return []any{}
	}
	out := make([]any, 0, len(list))
	for _, v := range list {
		s, ok := v.(string)
		if !ok {
			out = append(out, v)
			continue
		}
		if _, drop := ids[s]; !drop {
			out = append(out, s)
		}
	}
	return out
}

func legacyReadKey(agent string) string {
	family := agent
	if before, _, ok := strings.Cut(agent, "-"); ok {
		family = before
	}
	switch family {
	case "claude":
		return "last_claude_read"
	case "codex":
		return "last_codex_read"
	default:
		return "last_" + strings.ReplaceAll(agent, "-", "_") + "_read"
	}
}

var (
	closeResult  string
	closeProof   string
	closeBlocked bool
	closeAck     bool
	closeAgent   string
	closeLease   string
)

var acknowledgeAgent string

var (
	dismissResult string
	dismissAgent  string
)

var (
	respondResult string
	respondTitle  string
	respondAgent  string
	respondLease  string
)

// routerRespondCmd is the atomic request→response primitive (owner rule
// 2026-06-15: a request ALWAYS requires a response). A close-with-Result is
// audit-only — the sender is not notified; only a fresh inbound wakes them.
// This verb does both: close the item with the Result, then route a
// type:decision inbound back to the requester carrying the same Result. It
// goes through the facade, so it works for file items AND store-only items
// (the post-cutover steady state, where the file-based sirsi-respond.sh
// wrapper found nothing to read).
var routerRespondCmd = &cobra.Command{
	Use:   "respond <id>",
	Short: "Send a Result to the requester, then close the original request",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		result, err := loadOrLiteralIfSet(cmd, "result", respondResult)
		if err != nil {
			return fmt.Errorf("--result: %w", err)
		}
		if strings.TrimSpace(result) == "" {
			return fmt.Errorf("--result is required: a response with no body answers nothing")
		}
		repoRoot, err := router.FindRepoRoot()
		if err != nil {
			return fmt.Errorf("no .agents/idea-router/ found: %w", err)
		}
		f, err := dispatch.Open(repoRoot)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()

		item, err := f.Get(args[0])
		if err != nil {
			return err
		}
		if item.From == "" {
			return fmt.Errorf("item %s has no from: — cannot notify the requester", args[0])
		}
		me, reason := resolveCurrentAgent(filepath.Join(repoRoot, ".agents", "idea-router"), respondAgent)
		if me == "" {
			return fmt.Errorf("resolve acting agent: %s", reason)
		}
		if actorErr := f.ValidateAgent("acting agent", me); actorErr != nil {
			return actorErr
		}
		// A headless worker answers only with its lead lane's answering role. The service refuses the close;
		// checking here too keeps the reply itself from reaching the requester before that refusal.
		if tid := os.Getenv("SIRSI_THREAD_ID"); tid != "" {
			// Point read of this thread's own row; an absent row means "unregistered" (the service refuses it).
			var threads []routerstore.ThreadRecord
			rec, terr := f.Store().GetThreadRecord(tid)
			if terr == nil {
				threads = []routerstore.ThreadRecord{rec}
			} else if !errors.Is(terr, routerstore.ErrThreadUnknown) {
				return fmt.Errorf("respond: cannot check this thread's answering role, nothing sent: %w", terr)
			}
			if !routerstore.WorkerMayAnswer(threads, tid) {
				return fmt.Errorf("%w (thread %s) — nothing sent; the item stays open for the lead lane", routerstore.ErrWorkerAnswers, tid)
			}
		}
		// A lease that expired or moved must be refused before the reply is delivered.
		if respondLease != "" {
			ok, verr := f.Store().VerifyLease(args[0], respondLease)
			if verr != nil {
				return fmt.Errorf("respond: cannot verify the lease, nothing sent: %w", verr)
			}
			if !ok {
				return fmt.Errorf("respond: %w — nothing sent", routerstore.ErrLeaseInvalid)
			}
		} else if lerr := f.RefuseLeased(args[0]); lerr != nil {
			return fmt.Errorf("respond: %w — nothing sent", lerr)
		}
		// Authority is checked BEFORE the send: a refused close must not follow a delivered reply.
		if _, authErr := f.CheckCloseAuthority(me, item); authErr != nil {
			return fmt.Errorf("respond: %w — nothing sent; %s stays open", authErr, args[0])
		}
		// An item whose auto-close was already replaced by an answer is refused
		// before the send, so a second respond cannot deliver twice.
		if row, rerr := f.Store().Get(args[0]); rerr == nil && row.Status == "closed" && routerstore.Answered(row.Result) {
			return fmt.Errorf("respond: %s is already answered — nothing sent. See it with 'sirsi router show %s'; to add something, use 'sirsi router send --to %s'",
				args[0], args[0], item.From)
		} else if rerr != nil && !errors.Is(rerr, routerstore.ErrNotFound) {
			return fmt.Errorf("respond: cannot check whether %s is already answered, nothing sent: %w", args[0], rerr)
		}
		// NOTIFY FIRST, then close. There is no cross-row transaction here (the
		// file era has no transaction at all), so one of the two orders has to
		// be the survivable one — and only this order is. Closing first can
		// strand the requester: the request is gone from their queue and the
		// notification never arrives, with nothing left open to retry from.
		// Notifying first fails safe — the request stays OPEN until it is
		// answered, so a retry is always available, and the retry is harmless
		// because the store's idem_key dedupes an identical resend
		// (SendGuarded → deduped=true) instead of double-notifying.
		title := respondTitle
		if title == "" {
			t := item.Title
			if len(t) > 80 {
				t = t[:80]
			}
			title = "RESPONSE: " + t
		}
		body := fmt.Sprintf("RESPONSE to your request %q (your item %s, closed with this as the Result).\n\n%s",
			item.Title, args[0], result)
		res, err := f.Send(me, item.From, title, "decision", body)
		if err != nil {
			return fmt.Errorf("notifying %s FAILED — %s left OPEN, nothing lost, rerun respond: %w",
				item.From, args[0], err)
		}
		if res.Deduped {
			fmt.Printf("  Notified %s (response %s already sent this window — deduped, not resent)\n", item.From, res.ID)
		} else {
			fmt.Printf("  Notified %s (fresh inbound %s)\n", item.From, res.ID)
		}

		// Close with the Result (audit trail). A respond close is by definition
		// an acknowledgement — the notification above IS the response — so it
		// carries --ack semantics past the ADR-037 proof gate.
		closeItem := func() error { return f.CloseItem(me, args[0], result) }
		if respondLease != "" {
			closeItem = func() error { return f.CompleteItem(me, args[0], respondLease, result) }
		}
		if cerr := closeItem(); cerr != nil {
			return fmt.Errorf("%s notified via %s but closing %s FAILED — rerun respond, the resend dedupes: %w",
				item.From, res.ID, args[0], cerr)
		}
		// closeRaw reads "already closed" as success, so look at what the item holds.
		if row, rerr := f.Store().Get(args[0]); rerr == nil && !strings.Contains(row.Result, strings.TrimSpace(result)) {
			if routerstore.AutoClosed(row.Result) {
				// Only a service older than this client leaves the note in place.
				fmt.Fprintf(os.Stderr, "  WARNING: the reply %s was delivered, but %s still shows %q: the router service needs an update to record the Result. Do not resend.\n",
					res.ID, args[0], row.Result)
			} else {
				fmt.Printf("  %s was already closed; its first Result is kept\n", args[0])
			}
			return nil
		}
		fmt.Printf("  Closed %s (Result recorded)\n", args[0])
		return nil
	},
}

var routerCloseCmd = &cobra.Command{
	Use:   "close <id>",
	Short: "Mark a work item closed (the sender is NOT notified; use 'router respond' to answer them)",
	Long: `Mark a work item closed and record --result on it. This is audit-only: the
sender is not told. To answer a request, use 'sirsi router respond <id> --result ...',
which notifies the sender and closes the item. A close with a result prints a
note on stderr when the sender is another agent.`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		result, err := loadOrLiteralIfSet(cmd, "result", closeResult)
		if err != nil {
			return fmt.Errorf("--result: %w", err)
		}
		// Phase 3: the facade closes the canonical file AND mirrors the close
		// into the store, so the durable index never lies about liveness.
		repoRoot, err := router.FindRepoRoot()
		if err != nil {
			return fmt.Errorf("no .agents/idea-router/ found: %w", err)
		}
		if err := confineProofPath(closeProof); err != nil {
			return err
		}
		// ADR-037 completion-proof gate (restored after the Router v2 facade
		// rewrite dropped it — codex-home closure audit 2026-07-22). A close in
		// a repo with .agents/completion.contract.json must carry --proof,
		// --blocked, or --ack; a bare close is a done-claim without evidence.
		if gateErr := completionproof.EnforceCurrentCaller(repoRoot, args[0], closeProof, closeBlocked, closeAck, result); gateErr != nil {
			return gateErr
		}
		f, err := dispatch.Open(repoRoot)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		actor, reason := resolveCurrentAgent(filepath.Join(repoRoot, ".agents", "idea-router"), closeAgent)
		if actor == "" {
			return fmt.Errorf("resolve acting agent: %s", reason)
		}
		// Read the sender before closing; a failed read only drops the note,
		// CloseItem below reports any real error.
		item, _ := f.Get(args[0])
		if closeLease != "" {
			err = f.CompleteItem(actor, args[0], closeLease, result)
		} else {
			err = f.CloseItem(actor, args[0], result)
		}
		if err != nil {
			return err
		}
		fmt.Printf("  Closed %s\n", args[0])
		// close records the Result but never tells the sender (only respond does).
		// No note for a RESPONSE item: answering an answer would loop.
		if strings.TrimSpace(result) != "" && !quietMode && !JsonOutput &&
			item.From != "" && item.From != actor && !strings.HasPrefix(item.Title, "RESPONSE: ") {
			fmt.Fprintf(os.Stderr, "  Note: %s was not told. To answer them, send: sirsi router respond %s --result ...\n", item.From, args[0])
		}
		return nil
	},
}

var routerDismissCmd = &cobra.Command{
	Use:   "dismiss <id>",
	Short: "Retire the owner's own item — the sole exemption to the owner-recipient close guard",
	Long: `An item addressed to the owner cannot be closed by 'router close' — that guard
exists so no agent can silently remove a decision request from the owner's
board (defect 20260807-211340). dismiss is the one path around it: it only
succeeds when BOTH the acting agent AND the item's recipient resolve to an
owner alias (owner, user, cylton, sirsimaster, cylton-collymore), so it is
useless as a general-purpose close:any bypass.

Run this as the owner, naming yourself explicitly:
  sirsi router dismiss <id> --agent owner --result "reviewed, no action needed"`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		result, err := loadOrLiteralIfSet(cmd, "result", dismissResult)
		if err != nil {
			return fmt.Errorf("--result: %w", err)
		}
		repoRoot, err := router.FindRepoRoot()
		if err != nil {
			return fmt.Errorf("no .agents/idea-router/ found: %w", err)
		}
		f, err := dispatch.Open(repoRoot)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		actor := strings.TrimSpace(dismissAgent)
		if actor == "" {
			return fmt.Errorf("--agent is required and must be an owner alias (owner, user, cylton, sirsimaster, cylton-collymore) — dismiss is not auto-resolved from the session, only the owner may run it")
		}
		if err := f.DismissOwnerItem(actor, args[0], result); err != nil {
			return err
		}
		fmt.Printf("  Dismissed %s\n", args[0])
		return nil
	},
}

// routerWakeInstallCmd installs the per-agent pull-loop LaunchAgent (PR#2,
// constraint 2). The loop polls the agent's inbox and heartbeats on a bounded
// interval — a pull-loop watcher armed by heartbeat freshness, not the
// loop-monitor pgrep gate. Idempotent: re-running reports "already installed".
var routerWakeInstallCmd = &cobra.Command{
	Use:   "wake-install <agent>",
	Short: "Install a worker/headless agent's pull-loop wake LaunchAgent (macOS)",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		root, err := workRoot()
		if err != nil {
			return err
		}
		reg, err := router.LoadRegistry(root)
		if err != nil {
			return fmt.Errorf("load agents: %w", err)
		}
		cfg, err := reg.Lookup(args[0])
		if err != nil {
			return err
		}
		// LEAK GUARD (owner finding 2026-07-10): refuse only when the agent
		// already has an ARMED watcher. A merely live-but-loop-dead interactive
		// session is precisely the state wake-install repairs; blocking on any
		// live thread strands work until the owner manually types /loop.
		force, _ := cmd.Flags().GetBool("force")
		if wakeInstallBlocked(root, cfg.ID, force) {
			fmt.Printf("⚠️  %s already has an armed watcher — not arming a duplicate background wake channel.\n", cfg.ID)
			fmt.Printf("   A second pull-loop on top of an armed watcher spawns duplicate processes\n")
			fmt.Printf("   each tick (the wake-loop leak). Use --force only for deliberate repair.\n")
			return nil
		}
		changed, path, err := router.InstallWakeLaunchAgent(*cfg, "")
		if err != nil {
			return err
		}
		// Writing the plist is not arming the lane. Load it and then ASK
		// launchd, because "installed" previously meant "a file exists" —
		// 18 lanes reported installed on 2026-08-07 with launchd holding none
		// of them, which is what made every surface disagree with the board.
		if changed {
			fmt.Printf("✔ Installed wake LaunchAgent: %s\n", path)
		} else {
			fmt.Printf("✓ Wake LaunchAgent plist already present: %s\n", path)
		}
		loaded, detail := router.LoadWakeAgent(cfg.ID, path)
		if !loaded {
			fmt.Printf("✗ %s is NOT armed — the plist is on disk but launchd did not load it.\n", cfg.ID)
			if detail != "" {
				fmt.Printf("   launchctl: %s\n", detail)
			}
			fmt.Printf("   Nothing will wake this lane until that clears. Retry, or `launchctl bootout gui/$(id -u)/ai.sirsi.router.wake.%s` first.\n", cfg.ID)
			return fmt.Errorf("wake agent %s not loaded", cfg.ID)
		}
		fmt.Printf("✔ %s is ARMED — launchd reports the job loaded.\n", cfg.ID)
		return nil
	},
}

func wakeInstallBlocked(root, agentID string, force bool) bool {
	return !force && router.AgentArmed(root, agentID)
}

// routerCutoverCmd manages the ADR-036/037 store-authority cutover as a
// deterministic, doctor-visible lever — NOT a manual env-var. `enable` drops the
// persistent marker (routercfg.MarkerPath) so every new process on the host
// treats the store as the sole authority, and (with --rearm) reinstalls the
// headless wake LaunchAgents so they restart in store-wake mode. This is the
// "owner-visible deploy step" ADR-036 named, now a shipped verb + a doctor check.
var routerCutoverCmd = &cobra.Command{
	Use:   "cutover",
	Short: "Store-authority cutover (ADR-036/037): show/enable/disable store-only dispatch",
	RunE:  func(cmd *cobra.Command, args []string) error { return cmd.Help() },
}

// cutoverModeLine reports the effective mode and where the setting came from.
func cutoverModeLine() string {
	on := routercfg.StoreWake()
	src := "default (legacy dual-write + items/ watch)"
	if v, ok := os.LookupEnv(routercfg.StoreWakeEnv); ok {
		src = fmt.Sprintf("env %s=%q", routercfg.StoreWakeEnv, v)
	} else if p := routercfg.MarkerPath(); p != "" {
		if _, err := os.Stat(p); err == nil {
			src = "marker " + p
		}
	}
	if on {
		return "STORE-ONLY (cutover active) — source: " + src
	}
	return "LEGACY (files + store) — source: " + src
}

var routerCutoverStatusCmd = &cobra.Command{
	Use:   "status",
	Short: "Show the current cutover mode and its source",
	RunE: func(cmd *cobra.Command, args []string) error {
		fmt.Printf("  Cutover mode: %s\n", cutoverModeLine())
		if root, err := workRoot(); err == nil {
			if reg, rErr := router.LoadRegistry(root); rErr == nil {
				fmt.Printf("  Registered agents: %d (durable watchers re-arm on restart)\n", len(reg.Agents))
			}
		}
		return nil
	},
}

var routerCutoverEnableCmd = &cobra.Command{
	Use:   "enable",
	Short: "Flip the fabric to store-only dispatch (drops the persistent marker) + re-arm watchers",
	Long: `Enable the ADR-036/037 store-authority cutover on this host.

Writes the persistent marker so every NEW process (launchd watchers, CLI,
sessions) reads the store as the sole dispatch + wake authority: sends stop
writing items/<id>.md, and wake rides 'sirsi router wait'. Already-running
durable watchers pick up the new mode when they restart; --rearm reinstalls the
headless wake LaunchAgents now. Live interactive sessions re-arm on their next
loop tick (the arm instruction is regenerated store-aware). Reversible with
'sirsi router cutover disable'.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		p := routercfg.MarkerPath()
		if p == "" {
			return fmt.Errorf("cannot resolve home directory for the cutover marker")
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return fmt.Errorf("create marker dir: %w", err)
		}
		if err := os.WriteFile(p, []byte("ADR-036/037 store-authority cutover active\n"), 0o644); err != nil {
			return fmt.Errorf("write marker: %w", err)
		}
		if !routercfg.StoreWake() {
			// An explicit env override can still force it off — say so plainly
			// rather than claiming a flip that isn't in effect.
			fmt.Printf("⚠️  Marker written (%s) but %s forces it OFF for this process — unset it to take effect.\n", p, routercfg.StoreWakeEnv)
			return nil
		}
		fmt.Printf("✔ Cutover ENABLED — %s\n", cutoverModeLine())

		rearm, _ := cmd.Flags().GetBool("rearm")
		if rearm {
			root, err := workRoot()
			if err != nil {
				return err
			}
			reg, err := router.LoadRegistry(root)
			if err != nil {
				return fmt.Errorf("load agents: %w", err)
			}
			rearmed, skipped := 0, 0
			for _, a := range reg.Agents {
				// Same leak guard as `router wake-install`: skip agents that already
				// have an armed watcher, but allow loop-dead live sessions to be
				// repaired by installing the pull-loop.
				if wakeInstallBlocked(root, a.ID, false) {
					skipped++
					continue
				}
				if changed, _, iErr := router.InstallWakeLaunchAgent(a, ""); iErr == nil && changed {
					rearmed++
				}
			}
			fmt.Printf("  Re-armed %d headless wake LaunchAgent(s) into store-wake mode", rearmed)
			if skipped > 0 {
				fmt.Printf("; skipped %d with an armed watcher", skipped)
			}
			fmt.Println(".")
		}
		fmt.Printf("  Live sessions re-arm on their next loop tick; run `sirsi router cutover status` to verify.\n")
		return nil
	},
}

var routerCutoverDisableCmd = &cobra.Command{
	Use:   "disable",
	Short: "Revert to legacy files + store dual-write (removes the marker)",
	RunE: func(cmd *cobra.Command, args []string) error {
		p := routercfg.MarkerPath()
		if p == "" {
			return fmt.Errorf("cannot resolve home directory for the cutover marker")
		}
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("remove marker: %w", err)
		}
		fmt.Printf("✔ Cutover DISABLED — %s\n", cutoverModeLine())
		if _, ok := os.LookupEnv(routercfg.StoreWakeEnv); ok {
			fmt.Printf("  Note: %s is still set in this environment and overrides the marker.\n", routercfg.StoreWakeEnv)
		}
		return nil
	},
}

// routerWakeLoopCmd runs a worker/headless agent's bounded pull-loop (A27). It is
// the long-lived foreground loop the wake LaunchAgent (`router wake-install`)
// invokes via KeepAlive — NOT a self-daemonizing verb (it blocks; launchd owns
// the lifecycle). Hidden because it is machine-run, not a human-facing command.
// It registers a concrete pull-loop thread, heartbeats each interval, and closes
// the thread on SIGINT/SIGTERM.
var routerWakeLoopCmd = &cobra.Command{
	Use:    "wake-loop <agent>",
	Short:  "Run a worker agent's bounded pull-loop (machine-run by the wake LaunchAgent)",
	Hidden: true,
	Args:   cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		// launchd runs this without -v, and the default level (Warn) drops every
		// log.Printf in the loop — the wake-*.log files sat at 0 bytes while the
		// loops ran. This loop's stderr IS its dedicated log file, so Info is the
		// correct floor for it. Honors --quiet.
		logging.EnableDaemonLogging()
		root, err := workRootEnsure()
		if err != nil {
			return err
		}
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
		defer stop()
		// This process exists only to run one wake loop, so process-wide GC settings are safe here.
		router.ApplyWakeLoopMemoryDiscipline()
		return router.RunWakeLoop(ctx, root, args[0], router.DefaultWakeLoopInterval)
	},
}

// routerInformerCmd runs the EXPERIMENTAL node-side informer (ADR-065) in the
// foreground. Default off: it serves only lanes whose registry row sets
// delivery.informer=true, and nothing installs, boots or schedules it.
var routerInformerCmd = &cobra.Command{
	Use:    "informer",
	Short:  "Run the experimental node-side informer in the foreground (default off; opt-in per lane)",
	Hidden: true,
	Args:   cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		logging.EnableDaemonLogging()
		root, err := workRootEnsure()
		if err != nil {
			return err
		}
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
		defer stop()
		return router.RunInformer(ctx, root)
	},
}

// routerInstallDaemonsCmd ensures the single-backstop router automation
// (backlog ruling 20260629-230327): the ONE resident supervisor LaunchAgent
// installed and loaded, and the three legacy per-duty LaunchAgents migrated
// away when present. The duties those agents carried (dispatch pump, hourly
// sweep, registry police) now run inside `sirsi horus supervise` — see
// internal/router/supervisorduties.go. Idempotent; macOS only.
var routerInstallDaemonsCmd = &cobra.Command{
	Use:   "install-daemons",
	Short: "Ensure the single router supervisor and migrate away legacy per-duty agents — macOS",
	Long: `Ensures the single-backstop router automation:

  1. Installs (or confirms) the ONE resident supervisor LaunchAgent
     (ai.sirsi.horus.agent-router). Its loop now carries the dispatch pump,
     the hourly queue sweep, and the registry-police pass — cadence-gated
     and error-isolated.
  2. Migrates away the three legacy per-duty LaunchAgents when present
     (com.sirsi.idea-router, com.sirsi.idea-router-sweep,
     ai.sirsi.registry-police): each is unloaded and its plist removed,
     and the migration is reported.

Idempotent — a second run confirms the supervisor and finds nothing to
migrate. macOS only.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		res := setup.InstallRouterDaemons()
		switch res.Status {
		case setup.StatusOK:
			fmt.Printf("✔ %s\n", res.Message)
		case setup.StatusSkipped:
			fmt.Printf("• Skipped: %s\n", res.Message)
		default:
			return fmt.Errorf("%s", res.Message)
		}
		return nil
	},
}

// routerQuarantineWorkerCmd is 𓁵 Sekhmet's kill switch for the runaway-executor
// class (ADR-035; the 2026-07-03/04 incident: 19,195 sessions spawned, 0 closed,
// 1.3 TB of orphaned build trees). It stops every claude build-worker LaunchAgent
// now (bootout) and keeps it stopped across logins (plist → .quarantined rename).
// It is the remediation behind the doctor's "Runaway Executor" finding, and the
// OFF state the Dispatch Contract requires until the Phase-2 acceptance bar
// passes (PRD ROUTER_V2_DURABLE_DISPATCH §2b). Wake-loop watchers and the router
// supervisor are NEVER touched — the incident's watchers were healthy.
var quarantineWorkerDryRun bool

var routerQuarantineWorkerCmd = &cobra.Command{
	Use:   "quarantine-worker",
	Short: "𓁵 Stop every claude build-worker LaunchAgent — bootout now, quarantine its plist (macOS)",
	Long: `Stops the claude build-worker executor tier, durably:

  1. Boots every loaded ai.sirsi.claude-worker.* job out of launchd (stops it now).
  2. Renames its plist to *.plist.quarantined so login/RunAtLoad cannot bring it
     back. Rename it back by hand to re-arm — but per the Dispatch Contract
     (docs/prd/ROUTER_V2_DURABLE_DISPATCH.md §2b) the worker stays OFF until the
     Phase-2 acceptance bar passes.

Wake-loop watchers (ai.sirsi.router.wake.*) and the router supervisor are never touched.
Idempotent; --dry-run reports the full plan without changing anything.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		res, err := router.QuarantineWorkers(quarantineWorkerDryRun, nil)
		if err != nil {
			return err
		}
		if len(res.BootedOut) == 0 && len(res.Quarantined) == 0 {
			fmt.Println("✓ No claude build-worker LaunchAgents found — nothing to quarantine.")
			return nil
		}
		verb := ""
		if res.DryRun {
			verb = "would be "
		}
		for _, label := range res.BootedOut {
			fmt.Printf("✔ %sbooted out: %s\n", verb, label)
		}
		for _, p := range res.Quarantined {
			fmt.Printf("✔ %squarantined: %s → %s.quarantined\n", verb, p, filepath.Base(p))
		}
		fmt.Println("  Wake-loops and the supervisor were not touched.")
		return nil
	},
}

// routerQuarantineCmd is the fabric-wide operator off-switch (R7/G6),
// generalized from `sirsi gemma quarantine` (gemma_quarantine.go). Unlike
// quarantine-worker (one-shot bootout + plist rename, claude-worker labels
// only), this writes a durable marker every dispatcher in the fabric checks
// BEFORE acting — the wake-loop's own consumer dispatch (wake.go) and the
// dead-label kickstart duty (launchdkickstart.go) — so it holds against
// exactly the three revival paths that defeated `bootout`/`disable` on
// 2026-08-06 (liveness-watch re-bootstrap in 40s, print-disabled silently
// cleared, horus.agent-router KeepAlive reinstalling all 24 lanes).
var routerQuarantineCmd = &cobra.Command{
	Use:   "quarantine",
	Short: "Stand the whole fabric down — no dispatcher may start a new lane or consumer",
	Args:  cobra.NoArgs, // `quarantine <id>` must not stand the whole fabric down
	Long: `Writes the fabric quarantine marker every dispatcher checks BEFORE
reviving a dead launchd label or spawning a new inbox consumer.

  sirsi router quarantine
  sirsi router unquarantine

With --agent, holds one lane on this Mac only (an owner-approved action):

  sirsi router quarantine --agent <id> --reason "<why>"
  sirsi router unquarantine --agent <id>

The lane's wake loop keeps running and starts nothing; messages stay in its
inbox.

Does not stop anything already running — pair with quarantine-worker for that.
This is the durable OFF switch: it holds across a supervisor restart, unlike
launchctl bootout/disable.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		home, err := os.UserHomeDir()
		if err != nil {
			return fmt.Errorf("router quarantine: %w", err)
		}
		agentID, _ := cmd.Flags().GetString("agent")
		reason, _ := cmd.Flags().GetString("reason")
		// Changed, not non-empty: `--agent ""` must never fall through to the fabric.
		if cmd.Flags().Changed("agent") {
			root, err := workRoot()
			if err != nil {
				return err
			}
			if err := router.QuarantineLane(root, home, agentID, reason); err != nil {
				return fmt.Errorf("router quarantine: %w", err)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Lane %s quarantined on this Mac until `sirsi router unquarantine --agent %s`.\n", agentID, agentID)
			return nil
		}
		if cmd.Flags().Changed("reason") {
			return errors.New("router quarantine: --reason needs --agent")
		}
		path := router.FabricQuarantineMarkerPath(home)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return fmt.Errorf("router quarantine: %w", err)
		}
		if err := os.WriteFile(path, []byte(time.Now().UTC().Format(time.RFC3339)+"\n"), 0o600); err != nil {
			return fmt.Errorf("router quarantine: %w", err)
		}
		fmt.Fprintf(cmd.OutOrStdout(), "Fabric quarantined. No dispatcher will start a new lane or consumer until `sirsi router unquarantine`.\n")
		return nil
	},
}

var routerUnquarantineCmd = &cobra.Command{
	Use:   "unquarantine",
	Short: "Clear the fabric quarantine marker so dispatch resumes",
	Args:  cobra.NoArgs, // `unquarantine <id>` must not lift a fabric hold
	Long: `Clears the fabric quarantine marker. With --agent, clears only that lane's
marker on this Mac (an owner-approved action).`,
	RunE: func(cmd *cobra.Command, args []string) error {
		home, err := os.UserHomeDir()
		if err != nil {
			return fmt.Errorf("router unquarantine: %w", err)
		}
		if cmd.Flags().Changed("agent") {
			agentID, _ := cmd.Flags().GetString("agent")
			if err := router.UnquarantineLane(home, agentID); err != nil {
				return fmt.Errorf("router unquarantine: %w", err)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Lane %s released on this Mac. Dispatch resumes on the next tick.\n", agentID)
			return nil
		}
		path := router.FabricQuarantineMarkerPath(home)
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("router unquarantine: %w", err)
		}
		fmt.Fprintf(cmd.OutOrStdout(), "Fabric quarantine cleared. Dispatch resumes on the next tick.\n")
		return nil
	},
}

// routerMigrateCmd is the Phase-4 one-shot importer (PRD /goal #4): every
// canonical items/*.md lands in the durable store with count and sample checks.
// Remote imports retain a batch identity and never overwrite existing rows.
// Local legacy migration still requires an exclusive authority boundary.
var routerMigrateCmd = &cobra.Command{
	Use:   "migrate",
	Short: "Import every items/*.md into the durable router store (idempotent, verified)",
	RunE: func(cmd *cobra.Command, args []string) error {
		repoRoot, err := router.FindRepoRoot()
		if err != nil {
			return fmt.Errorf("no .agents/idea-router/ found: %w", err)
		}
		f, err := dispatch.Open(repoRoot)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		batchID, err := cmd.Flags().GetString("batch-id")
		if err != nil {
			return err
		}
		var rep dispatch.MigrateReport
		if remoteStore, remote := f.Store().(*routerstore.RemoteStore); remote {
			home, homeErr := os.UserHomeDir()
			if homeErr != nil {
				return fmt.Errorf("retain import batch: %w", homeErr)
			}
			var snapshot []routerstore.Item
			var authorityID string
			if batchID == "" {
				authorityID, err = remoteStore.ImportAuthorityID()
				if err != nil {
					return err
				}
				snapshot, err = f.PrepareMigration()
				if err != nil {
					return err
				}
				batchID, err = routerstore.NewImportBatchID()
				if err != nil {
					return err
				}
				marker, retainErr := dispatch.RetainImportBatch(home, batchID, authorityID, snapshot)
				if retainErr != nil {
					return retainErr
				}
				fmt.Fprintf(cmd.ErrOrStderr(), "Import batch %s retained at %s\n", batchID, marker)
			} else {
				if err := routerstore.ValidateImportBatchID(batchID); err != nil {
					return err
				}
				authorityID, snapshot, err = dispatch.LoadImportBatch(home, batchID)
				if err != nil {
					return err
				}
				current, err := remoteStore.ImportAuthorityID()
				if err != nil {
					return err
				}
				if current != authorityID {
					return fmt.Errorf("retained batch belongs to a different router ledger")
				}
				fmt.Fprintf(cmd.ErrOrStderr(), "Import batch %s\n", batchID)
			}
			rep, err = f.MigrateWithBatch(batchID, authorityID, snapshot)
		} else {
			if batchID != "" {
				return fmt.Errorf("--batch-id requires a remote receipt-backed router")
			}
			rep, err = f.Migrate()
		}
		if err != nil {
			return err
		}
		fmt.Printf("  Files seen:   %d\n", rep.FilesSeen)
		fmt.Printf("  Imported:     %d new, %d refreshed, %d unchanged (count-out %d)\n", rep.Inserted, rep.Updated, rep.Unchanged, rep.CountOut())
		fmt.Printf("  Spot-checked: %d item(s), selected fields compared\n", rep.SpotChecked)
		if len(rep.Errors) > 0 {
			for _, e := range rep.Errors {
				fmt.Printf("  ✗ %s\n", e)
			}
			return fmt.Errorf("migration completed with %d error(s) — zero-loss NOT proven", len(rep.Errors))
		}
		if rep.CountOut() != rep.FilesSeen {
			return fmt.Errorf("count-in %d != count-out %d — zero-loss NOT proven", rep.FilesSeen, rep.CountOut())
		}
		fmt.Println("  ✔ Counts match; sampled item fields match.")
		return nil
	},
}

var routerImportReceiptCmd = &cobra.Command{
	Use:   "import-receipt BATCH_ID",
	Short: "Read a bounded page of a remote import receipt",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		repoRoot, err := router.FindRepoRoot()
		if err != nil {
			return fmt.Errorf("no .agents/idea-router/ found: %w", err)
		}
		f, err := dispatch.Open(repoRoot)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		var expectedAuthority string
		if remoteStore, ok := f.Store().(*routerstore.RemoteStore); ok {
			home, err := os.UserHomeDir()
			if err != nil {
				return err
			}
			expected, _, err := dispatch.LoadImportBatch(home, args[0])
			if err != nil {
				return err
			}
			current, err := remoteStore.ImportAuthorityID()
			if err != nil {
				return err
			}
			if current != expected {
				return fmt.Errorf("retained batch belongs to a different router ledger")
			}
			expectedAuthority = expected
		}
		from, err := cmd.Flags().GetInt("from")
		if err != nil {
			return err
		}
		limit, err := cmd.Flags().GetInt("limit")
		if err != nil {
			return err
		}
		page, err := f.Store().ImportReceiptPage(args[0], from, limit)
		if err != nil {
			return err
		}
		if expectedAuthority != "" && page.Receipt.AuthorityID != expectedAuthority {
			return fmt.Errorf("receipt belongs to a different router ledger")
		}
		enc := json.NewEncoder(cmd.OutOrStdout())
		enc.SetIndent("", "  ")
		return enc.Encode(page)
	},
}

// routerBoardCmd prints the owner-actionable router board. It renders live
// NodeStatus first; the historical ~/.sirsi/router-board.md file is only a
// visibly-stale fallback when the live read-model is unavailable.
var routerBoardCmd = &cobra.Command{
	Use:   "board",
	Short: "Print the live owner-actionable router board",
	Long: `Prints the live owner-actionable router board from the router's
authoritative read-model (queue, stranded inboxes, live threads, helpers).

The old ~/.sirsi/router-board.md conduit artifact is used only as a marked
fallback when the live read-model cannot be collected.

With --json the verb emits an explicit source envelope. source=live-node-status
is current truth; source=cached-markdown is a stale fallback and includes the
cached file's modified_at.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		home, err := os.UserHomeDir()
		if err != nil {
			return fmt.Errorf("resolve home: %w", err)
		}
		boardPath := filepath.Join(home, ".sirsi", "router-board.md")
		data, err := os.ReadFile(boardPath)
		exists := err == nil
		if err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("read board: %w", err)
		}
		var modifiedAt string
		if info, serr := os.Stat(boardPath); serr == nil {
			modifiedAt = info.ModTime().UTC().Format(time.RFC3339)
		}

		live, liveErr := collectLiveRouterBoard()
		// The root --json flag must yield machine output here too — before this
		// branch existed it was silently swallowed (markdown printed, exit 0),
		// which is a contract violation for scripted callers (#147 review, minor 5).
		if JsonOutput {
			envelope := routerBoardEnvelope(boardPath, data, exists, modifiedAt, live, liveErr)
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			return enc.Encode(envelope)
		}
		if liveErr == nil {
			renderNodeStatus(live)
			return nil
		}
		if exists {
			fmt.Printf("⚠ live router board unavailable (%v); showing stale cached markdown", liveErr)
			if modifiedAt != "" {
				fmt.Printf(" from %s", modifiedAt)
			}
			fmt.Println(".")
			fmt.Println()
			fmt.Print(string(data))
			if !strings.HasSuffix(string(data), "\n") {
				fmt.Println()
			}
			return nil
		}
		return fmt.Errorf("collect live router board: %w", liveErr)
	},
}

func collectLiveRouterBoard() (*router.NodeStatus, error) {
	repoRoot, err := router.FindRepoRoot()
	if err != nil {
		return nil, fmt.Errorf("locate repo root: %w", err)
	}
	ns, err := router.CollectNodeStatus(repoRoot, nil)
	if err != nil {
		return nil, fmt.Errorf("collect node-status: %w", err)
	}
	return ns, nil
}

func routerBoardEnvelope(boardPath string, cached []byte, exists bool, modifiedAt string, live *router.NodeStatus, liveErr error) map[string]any {
	if liveErr == nil && live != nil {
		return map[string]any{
			"source":      "live-node-status",
			"stale":       false,
			"node_status": live,
		}
	}
	envelope := map[string]any{
		"source":     "cached-markdown",
		"stale":      true,
		"path":       boardPath,
		"exists":     exists,
		"content":    string(cached),
		"live_error": fmt.Sprint(liveErr),
	}
	if modifiedAt != "" {
		envelope["modified_at"] = modifiedAt
	}
	if !exists {
		envelope["hint"] = "no cached conduit board exists and live node-status collection failed"
	}
	return envelope
}

var (
	pruneDays      int
	pruneDryRun    bool
	pruneItemsOnly bool
	pruneLogsOnly  bool
	pruneNoHome    bool
)

// routerPruneCmd applies the router fabric's retention policy: closed item
// payloads, dated incident dumps, append-only logs, and terminal work records
// past the retention window are compacted/removed (age cap), and
// oversized-but-recent logs are tail-capped (size cap). Owner directive
// 2026-07-10: at most a 90-day log period; logging beyond that is wasteful.
// Dry-run first (Rule A1).
var routerPruneCmd = &cobra.Command{
	Use:   "prune",
	Short: "Apply the router retention policy (default: 90-day cap; --dry-run to preview)",
	Long: `Reclaim router byproduct storage under the retention window (default 90 days).

Compacted or removed when older than the window:
  • closed item payloads (item ids become tombstones; open items are NEVER touched)
  • dated quarantine/incident dumps (quarantine-YYYYMMDD-*)
  • stale logs, and terminal (completed/failed/blocked) work-queue records

Capped regardless of age (size policy):
  • active append-only logs tail-capped to their most recent 4 MiB
  • the regenerated process snapshot removed when it exceeds 8 MiB

Also sweeps ~/.sirsi runtime logs unless --no-home is set. Always run with
--dry-run first: it reports the exact bytes it would reclaim and mutates nothing.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		root, err := workRoot()
		if err != nil {
			return err
		}
		if pruneDays < 0 {
			return fmt.Errorf("--days must be >= 0")
		}
		cutoff := time.Now().Add(-time.Duration(pruneDays) * 24 * time.Hour)

		var reports []router.PruneReport
		switch {
		case pruneItemsOnly:
			items, perr := work.PruneItems(root, cutoff, pruneDryRun)
			if perr != nil {
				return perr
			}
			rep := router.PruneReport{Cutoff: cutoff, DryRun: pruneDryRun}
			for _, it := range items {
				rep.Actions = append(rep.Actions, router.PruneAction{Path: "items/" + it.ID + ".md", Kind: "item", Before: it.Bytes, After: it.After})
			}
			reports = append(reports, rep)
		case pruneLogsOnly:
			logDir := filepath.Join(root, "logs")
			rep := router.PruneReport{Cutoff: cutoff, DryRun: pruneDryRun}
			if lerr := router.PruneLogDirExported(logDir, cutoff, pruneDryRun, &rep); lerr != nil {
				return lerr
			}
			reports = append(reports, rep)
		default:
			rep, perr := router.PruneArtifacts(root, cutoff, pruneDryRun)
			if perr != nil {
				return perr
			}
			reports = append(reports, rep)
		}

		if !pruneItemsOnly && !pruneNoHome {
			if home, herr := os.UserHomeDir(); herr == nil {
				hrep, herr := router.PruneHomeLogs(filepath.Join(home, ".sirsi"), cutoff, pruneDryRun)
				if herr == nil {
					reports = append(reports, hrep)
				}
			}
		}

		if routerJSON, _ := cmd.Flags().GetBool("json"); routerJSON {
			return json.NewEncoder(os.Stdout).Encode(reports)
		}
		printPruneReports(reports, pruneDays, pruneDryRun)
		return nil
	},
}

// printPruneReports renders the Ma'at-styled human summary.
func printPruneReports(reports []router.PruneReport, days int, dryRun bool) {
	var total int64
	var actions int
	byKind := map[string]int64{}
	for _, r := range reports {
		for _, a := range r.Actions {
			total += a.Reclaimed()
			actions++
			byKind[a.Kind] += a.Reclaimed()
		}
	}
	verb := "Reclaimed"
	if dryRun {
		verb = "Would reclaim"
	}
	fmt.Printf("𓆄 Ma'at router retention — %d-day window\n", days)
	if actions == 0 {
		fmt.Printf("  Nothing to prune. Fabric is within retention.\n")
		return
	}
	for _, kind := range []string{"item", "quarantine", "log-deleted", "log-capped", "workqueue", "snapshot"} {
		if b, ok := byKind[kind]; ok {
			fmt.Printf("  %-12s %s\n", kind, humanBytes(b))
		}
	}
	fmt.Printf("  %s %s across %d artifact(s)%s\n", verb, humanBytes(total), actions, dryRunNote(dryRun))
}

func dryRunNote(dryRun bool) string {
	if dryRun {
		return "  (dry-run — nothing deleted; re-run without --dry-run to apply)"
	}
	return ""
}

// humanBytes formats a byte count as a compact human string.
func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for x := n / unit; x >= unit; x /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

// dumpRecord projects a router item onto the fixed H4-boundary export contract:
// exactly the nine agreed fields, keys stable, no store schema or wake state.
// Extracted so the contract is unit-testable without opening a real store.
func dumpRecord(it work.Item) map[string]string {
	return map[string]string{
		"id":     it.ID,
		"from":   it.From,
		"to":     it.To,
		"type":   it.Type,
		"title":  it.Title,
		"status": it.Status,
		"opened": it.Opened,
		"closed": it.Closed,
		"body":   it.Instructions,
	}
}

// routerDumpCmd — `sirsi router dump`: a read-only, store-aware export of every
// router item as JSONL to stdout, one JSON object per line. Built for the
// hypergraph fabric feeder (claude-home, 2026-07-24): the ADR-036/037 cutover
// stopped writing items/*.md, so a file-only reader is blind to store-only
// items — this reads through the dispatch facade (the union of file + store),
// so it sees EVERY item across the cutover boundary. H4 boundary: JSON only,
// exactly the nine agreed fields — no store schema, no internal wake/frontmatter
// state — so the export stays a stable contract the ingester can dedup on.
var routerDumpCmd = &cobra.Command{
	Use:   "dump",
	Short: "Export every router item as JSONL (store-aware; for the hypergraph feeder)",
	Long: `Streams every router item to stdout as JSONL — one JSON object per line,
with exactly: id, from, to, type, title, status, opened, closed, body.

Read-only and store-aware: it reads through the dispatch facade (file + durable
store union), so unlike a raw items/ scan it sees store-only items written after
the ADR-036/037 cutover. Intended as the hypergraph router feeder; the field set
is a fixed H4-boundary contract (JSON only, no schema exposure).`,
	RunE: func(cmd *cobra.Command, args []string) error {
		repoRoot, err := router.FindRepoRoot()
		if err != nil {
			return fmt.Errorf("no .agents/idea-router/ found: %w", err)
		}
		f, err := dispatch.Open(repoRoot)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		items, err := f.ListAll()
		if err != nil {
			return fmt.Errorf("list items: %w", err)
		}
		enc := json.NewEncoder(os.Stdout)
		for _, it := range items {
			if err := enc.Encode(dumpRecord(it)); err != nil {
				return fmt.Errorf("encode %s: %w", it.ID, err)
			}
		}
		return nil
	},
}

func init() {
	routerMigrateCmd.Flags().String("batch-id", "", "resume a previously retained remote import batch")
	routerImportReceiptCmd.Flags().Int("from", 0, "first item index")
	routerImportReceiptCmd.Flags().Int("limit", 100, "maximum number of item decisions (1–100)")
	routerCloseCmd.Flags().StringVar(&closeResult, "result", "", "Result body (literal text, or @file)")
	routerCloseCmd.Flags().StringVar(&closeAgent, "agent", "", "Acting agent id (otherwise resolved from the current session)")
	routerAcknowledgeCmd.Flags().StringVar(&acknowledgeAgent, "agent", "", "Acting agent id — must be the item's recipient (otherwise resolved from the current session)")
	routerRespondCmd.Flags().StringVar(&respondResult, "result", "", "Response body routed back to the requester (literal text, or @file)")
	routerRespondCmd.Flags().StringVar(&respondTitle, "title", "", "Title for the response inbound (default: RESPONSE: <request title>)")
	routerRespondCmd.Flags().StringVar(&respondAgent, "agent", "", "Acting agent id (otherwise resolved from the current session)")
	routerCloseCmd.Flags().StringVar(&closeProof, "proof", "", "Completion proof JSON path, relative to repo root or absolute (ADR-037)")
	routerCloseCmd.Flags().BoolVar(&closeBlocked, "blocked", false, "Close as explicitly blocked; requires --result and skips proof validation")
	routerCloseCmd.Flags().BoolVar(&closeAck, "ack", false, "Close as coordination/ack only; requires --result and skips proof validation")
	routerCloseCmd.Flags().StringVar(&closeLease, "lease", "", "Lease token from 'router claim'")
	routerRespondCmd.Flags().StringVar(&respondLease, "lease", "", "Lease token from 'router claim'")
	routerDismissCmd.Flags().StringVar(&dismissResult, "result", "", "Result body (literal text, or @file)")
	routerDismissCmd.Flags().StringVar(&dismissAgent, "agent", "", "Owner alias acting as dismisser (required: owner, user, cylton, sirsimaster, or cylton-collymore)")
	routerStatusCmd.Flags().IntVar(&statusStaleHours, "stale", 24, "Hours after which an open item is flagged as stale (0 disables)")
	routerDoctorCmd.Flags().BoolVar(&routerDoctorFix, "fix", false, "run the safe repair: reap OS-dead thread records (non-destructive)")
	routerQuarantineWorkerCmd.Flags().BoolVar(&quarantineWorkerDryRun, "dry-run", false, "report the full plan without booting out or renaming anything (Rule A1)")
	routerWakeInstallCmd.Flags().Bool("force", false, "arm even if the agent already has an armed watcher (bypasses the duplicate-spawn leak guard)")
	routerCutoverEnableCmd.Flags().Bool("rearm", false, "reinstall headless wake LaunchAgents into store-wake mode now")
	routerQuarantineCmd.Flags().String("agent", "", "hold only this registered lane on this Mac (owner-approved action)")
	routerQuarantineCmd.Flags().String("reason", "", "why the lane is held (required with --agent)")
	routerUnquarantineCmd.Flags().String("agent", "", "release only this lane (owner-approved action)")
	routerCutoverCmd.AddCommand(routerCutoverStatusCmd, routerCutoverEnableCmd, routerCutoverDisableCmd)
	routerPruneCmd.Flags().IntVar(&pruneDays, "days", router.DefaultRetentionDays, "retention window in days (older artifacts are removed)")
	routerPruneCmd.Flags().BoolVar(&pruneDryRun, "dry-run", false, "report the bytes that would be reclaimed without deleting anything (Rule A1)")
	routerPruneCmd.Flags().BoolVar(&pruneItemsOnly, "items-only", false, "prune only closed items past the window (skip logs/dumps/queue)")
	routerPruneCmd.Flags().BoolVar(&pruneLogsOnly, "logs-only", false, "prune only the router logs/ directory")
	routerPruneCmd.Flags().BoolVar(&pruneNoHome, "no-home", false, "do not sweep ~/.sirsi runtime logs")
	routerBreakersCmd.Flags().BoolVar(&routerBreakersJSON, "json", false, "emit the breaker states as JSON")
	routerCmd.AddCommand(routerStatusCmd, routerSendCmd, routerPullCmd, routerWaitCmd, routerShowCmd, routerCloseCmd, routerDismissCmd, routerRespondCmd, routerAckCmd, routerAcknowledgeCmd, routerDoctorCmd, routerWakeInstallCmd, routerWakeLoopCmd, routerInformerCmd, routerInstallDaemonsCmd, routerBoardCmd, routerFleetCmd, routerQuarantineWorkerCmd, routerQuarantineCmd, routerUnquarantineCmd, routerMigrateCmd, routerImportReceiptCmd, routerCutoverCmd, routerPruneCmd, routerDumpCmd, routerBreakersCmd, routerBreakerResetCmd)
}
