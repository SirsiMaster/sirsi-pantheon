package main

// `sirsi maat submit --kind tag|release|release-edit|merge --repo OWNER/REPO
// --ref REF` — Ma'at admission and attribution for GitHub submissions
// (Phase 1, owner directive 2026-09-27, router item 20260928-021707). Every
// agent pushes to GitHub as the one SirsiMaster account, so GitHub itself
// cannot tell lanes apart; this is the layer that can. The requester is
// derived from the caller's registered session→agent marker
// (internal/router.ReadSessionAgentMarker), then checked against the
// declared agent registry (dispatch.ValidateAgent, ADR-054) — never a flag
// or self-declared name.
//
// Scope honestly (codex-pantheon review 20260930-231226, item
// 20260930-230911): this is registry-declaration eligibility, the same
// boundary dispatch.ValidateAgent enforces everywhere else in this codebase
// — NOT live-thread/session authentication. A forged local marker file
// naming a real registered agent id still passes. Phase 1 is attribution
// against local host state, not a cryptographic identity proof; strengthen
// this later only alongside the rest of the router's session-binding work,
// not invented ad hoc here.
//
// Phase 1 scope only: admission + attribution. No watcher, no automatic
// release/tag mutation — those are explicitly deferred to a later phase with
// their own independent review (router item 20260930-225059).

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"

	"github.com/SirsiMaster/sirsi-pantheon/internal/dispatch"
	"github.com/SirsiMaster/sirsi-pantheon/internal/maat/decision"
	"github.com/SirsiMaster/sirsi-pantheon/internal/router"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
	"github.com/spf13/cobra"
)

var (
	submitKind string
	submitRepo string
	submitRef  string
)

// submitRepoPolicy is the Phase 1 allowlist: canonical lowercase "owner/repo"
// -> the only agent ids permitted to submit tag/release/release-edit/merge
// admissions for it. Repos not listed here have no restriction defined yet
// and are admitted with a recorded decision rather than refused — Phase 1
// does not invent policy the owner hasn't stated (see router item
// 20260930-225059).
var submitRepoPolicy = map[string][]string{
	"sirsimaster/sirsi-mercury": {"mercury"},
	"sirsimaster/sirsi-photon":  {"mercury"},
}

var submitValidKinds = map[string]bool{
	"tag": true, "release": true, "release-edit": true, "merge": true,
}

// canonicalRepo lowercases "OWNER/REPO" so GitHub's case-insensitive naming
// can't be used to slip past a case-sensitive policy lookup (codex-pantheon
// finding 2, item 20260930-231226: "sirsimaster/SIRSI-MERCURY" must match the
// same policy row as "SirsiMaster/sirsi-mercury"). Also validates the shape.
func canonicalRepo(repo string) (string, error) {
	repo = strings.TrimSpace(repo)
	owner, name, ok := strings.Cut(repo, "/")
	owner = strings.TrimSpace(owner)
	name = strings.TrimSpace(name)
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return "", fmt.Errorf("--repo must be OWNER/REPO, got %q", repo)
	}
	return strings.ToLower(owner) + "/" + strings.ToLower(name), nil
}

// resolveSubmitRequester derives the caller's identity from its registered
// provider session marker, then confirms that identity is a declared agent in
// the repo's agent registry (dispatch.ValidateAgent, ADR-054) — the same
// eligibility boundary used everywhere else in this codebase.
//
// Only when the marker path yields no agent does it fall back to the identity
// the sirsi-maat-run wrapper exports (SIRSI_AGENT_ID + SIRSI_THREAD_ID), and
// never on env alone: the router's registration row for that thread must be
// active/idle and name that agent and thread, and the row's anchor pid must be
// this process or an ancestor with the recorded start signature. On macOS that
// signature has one-second resolution, so it reduces PID-reuse risk rather
// than uniquely proving a process generation. A bare env var is not enough.
func resolveSubmitRequester() (string, error) {
	sid := router.CurrentSessionID()
	agent := ""
	if sid != "" {
		agent = router.ReadSessionAgentMarker(sid)
	}
	envAgent := strings.TrimSpace(os.Getenv("SIRSI_AGENT_ID"))
	envThread := strings.TrimSpace(os.Getenv("SIRSI_THREAD_ID"))
	if agent == "" && (envAgent == "" || envThread == "") {
		if sid == "" {
			return "", fmt.Errorf("no active provider session key (%s, CODEX_THREAD_ID or legacy CODEX_SESSION_ID) and no wrapper thread (SIRSI_AGENT_ID and SIRSI_THREAD_ID); refusing to guess requester identity", router.SessionIDEnv)
		}
		return "", fmt.Errorf("session %s has no registered local agent marker (sirsi thread register); refusing to guess requester identity", sid)
	}
	repoRoot, err := router.FindRepoRoot()
	if err != nil {
		return "", fmt.Errorf("resolve router repo root: %w", err)
	}
	f, err := dispatch.Open(repoRoot)
	if err != nil {
		return "", fmt.Errorf("open router facade: %w", err)
	}
	defer func() { _ = f.Close() }()
	if agent != "" {
		if err := f.ValidateAgent("requester", agent); err != nil {
			return "", fmt.Errorf("session %s marker names %q, which is not a declared agent: %w", sid, agent, err)
		}
		return agent, nil
	}
	row, err := getSubmitThreadRow()(f, envThread)
	if err != nil {
		return "", fmt.Errorf("verify wrapper thread %s: %w", envThread, err)
	}
	if err := verifySubmitThread(row, envThread, envAgent); err != nil {
		return "", fmt.Errorf("wrapper thread %s: %w", envThread, err)
	}
	if err := f.ValidateAgent("requester", envAgent); err != nil {
		return "", fmt.Errorf("wrapper thread %s names %q, which is not a declared agent: %w", envThread, envAgent, err)
	}
	// Registration may change while the local process ancestry is inspected.
	// Re-read before deciding; this reduces the window but is not a transactional
	// fence across the later decision-ledger append.
	latest, err := getSubmitThreadRow()(f, envThread)
	if err != nil {
		return "", fmt.Errorf("recheck wrapper thread %s: %w", envThread, err)
	}
	if latest.PID != row.PID || latest.StartTime != row.StartTime || latest.MachineID != row.MachineID || latest.Host != row.Host {
		return "", fmt.Errorf("wrapper thread %s registration changed during verification", envThread)
	}
	if err := verifySubmitThread(latest, envThread, envAgent); err != nil {
		return "", fmt.Errorf("recheck wrapper thread %s: %w", envThread, err)
	}
	return envAgent, nil
}

func verifySubmitThread(row router.Thread, thread, agent string) error {
	if row.ThreadID != thread || row.AgentID != agent || (row.Status != router.ThreadStatusActive && row.Status != router.ThreadStatusIdle) {
		return fmt.Errorf("not an active registration for agent %q", agent)
	}
	if err := verifySubmitMachine(row); err != nil {
		return err
	}
	return verifyThreadAnchor(row, submitAnchorMaxHops)
}

// submitThreadRowFunc fetches one thread's registration row from the router
// the facade already opened. Injectable for tests (Rule A16/A21).
type submitThreadRowFunc func(f *dispatch.Facade, threadID string) (router.Thread, error)

var (
	submitThreadRowMu sync.RWMutex
	submitThreadRowFn submitThreadRowFunc = func(f *dispatch.Facade, id string) (router.Thread, error) {
		rec, err := f.Store().GetThreadRecord(id)
		if err != nil {
			return router.Thread{}, err
		}
		return decodeSubmitThreadRecord(rec)
	}
)

// The store envelope is authoritative for lifecycle and owner fields. Do not
// accept a more permissive payload if it differs from that envelope.
func decodeSubmitThreadRecord(rec routerstore.ThreadRecord) (router.Thread, error) {
	var t router.Thread
	if err := json.Unmarshal(rec.Payload, &t); err != nil {
		return t, fmt.Errorf("malformed thread row: %w", err)
	}
	if rec.ThreadID == "" || rec.Agent == "" || rec.Host == "" || t.Host == "" ||
		rec.ThreadID != t.ThreadID || rec.Agent != t.AgentID || rec.Status != string(t.Status) || rec.Host != t.Host {
		return router.Thread{}, fmt.Errorf("thread envelope and payload disagree or lack host identity")
	}
	return t, nil
}

// MachineID is a local identifier, not a cryptographic attestation. Blank or
// foreign identities cannot support this fallback. Host aliases and logical
// cloud identities need a separately authenticated server-side binding.
func verifySubmitMachine(t router.Thread) error {
	machine := router.MachineID()
	host, err := os.Hostname()
	if err != nil || machine == "" || t.MachineID == "" || t.MachineID != machine || host == "" || (t.Host != host && t.Host != machine) {
		return fmt.Errorf("registration does not match this machine's identity and OS host")
	}
	return nil
}

func getSubmitThreadRow() submitThreadRowFunc {
	submitThreadRowMu.RLock()
	defer submitThreadRowMu.RUnlock()
	return submitThreadRowFn
}

func setSubmitThreadRow(fn submitThreadRowFunc) {
	submitThreadRowMu.Lock()
	defer submitThreadRowMu.Unlock()
	submitThreadRowFn = fn
}

// checkSubmitPolicy evaluates submitRepoPolicy for repo/requester. repo must
// already be canonicalRepo-normalized. A repo with no entry is granted
// (Phase 1 doesn't invent policy the owner hasn't stated); a repo with an
// entry grants only a listed requester.
func checkSubmitPolicy(repo, requester string) (determination, why string) {
	allowed, policyDefined := submitRepoPolicy[repo]
	if !policyDefined {
		return "grant", "no policy defined for repo; admitted with attribution"
	}
	for _, a := range allowed {
		if a == requester {
			return "grant", fmt.Sprintf("requester %q matches repo policy %v", requester, allowed)
		}
	}
	return "refuse", fmt.Sprintf("requester %q not in repo policy %v", requester, allowed)
}

// appendSubmitDecision writes the outcome to the Ma'at decision ledger and
// returns any write failure instead of swallowing it (codex-pantheon finding
// 4, item 20260930-231226): a ledger append failure must not be reported
// alongside a successful grant.
func appendSubmitDecision(requester, resource, repo, kind, determination, why string) error {
	return decision.Append("", decision.New("submit-admission", requester, resource, repo, kind, determination, why, ""))
}

var maatSubmitCmd = &cobra.Command{
	Use:   "submit",
	Short: "𓆄 Ma'at admission for a GitHub tag/release/merge submission (Phase 1: attribution only)",
	Long: `𓆄 Ma'at Submit — attribution layer for GitHub submissions (Phase 1)

Every Sirsi agent pushes to GitHub as the one SirsiMaster account, so GitHub
cannot distinguish which lane tagged, released, or merged something. This
records who actually did it and checks it against any per-repo policy.

Phase 1 is admission and attribution only: it derives the requester from your
registered session, confirms that identity is a declared agent (registry
eligibility, not live-session authentication — see dispatch.ValidateAgent),
checks repo policy, and writes a decision record. It does not watch GitHub
and does not mutate any tag, release, or PR.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		kind := strings.ToLower(strings.TrimSpace(submitKind))
		ref := strings.TrimSpace(submitRef)

		if !submitValidKinds[kind] {
			return fmt.Errorf("--kind must be one of tag|release|release-edit|merge, got %q", submitKind)
		}
		if ref == "" {
			return fmt.Errorf("--ref is required")
		}
		repo, err := canonicalRepo(submitRepo)
		if err != nil {
			return err
		}

		resource := fmt.Sprintf("%s#%s@%s", repo, kind, ref)

		requester, err := resolveSubmitRequester()
		if err != nil {
			// codex-pantheon review (router item 20261001-041706): this branch
			// discarded the ledger-append error while the policy branch below
			// correctly propagates it, making the documented "every grant/
			// refusal is written" contract false specifically for identity
			// refusals. The determination itself stays refuse either way (a
			// denied operation stays denied) — but an append failure must be
			// VISIBLE, not silently coexist with a clean-looking refusal.
			appendErr := appendSubmitDecision("unknown", resource, repo, kind, "refuse", err.Error())
			if maatJSON {
				payload := map[string]any{"determination": "refuse", "why": err.Error()}
				if appendErr != nil {
					payload["ledger_error"] = appendErr.Error()
				}
				if jsonErr := emitJSON(payload); jsonErr != nil {
					fmt.Fprintf(os.Stderr, "𓆄 WARNING: failed to emit JSON result: %s\n", jsonErr.Error())
				}
			} else {
				fmt.Printf("𓆄 refuse: %s\n", err.Error())
				if appendErr != nil {
					fmt.Printf("𓆄 WARNING: decision ledger append failed, this refusal was NOT recorded: %s\n", appendErr.Error())
				}
			}
			os.Exit(admissionRefusedExit)
		}

		determination, why := checkSubmitPolicy(repo, requester)
		if err := appendSubmitDecision(requester, resource, repo, kind, determination, why); err != nil {
			return fmt.Errorf("append decision ledger (determination was %q): %w", determination, err)
		}

		if maatJSON {
			if err := emitJSON(map[string]any{
				"requester":     requester,
				"repo":          repo,
				"kind":          kind,
				"ref":           ref,
				"determination": determination,
				"why":           why,
			}); err != nil {
				return err
			}
		} else {
			fmt.Printf("𓆄 %s: %s %s %s@%s — %s\n", determination, requester, repo, kind, ref, why)
		}

		if determination == "refuse" {
			os.Exit(admissionRefusedExit)
		}
		return nil
	},
}

func init() {
	maatSubmitCmd.Flags().StringVar(&submitKind, "kind", "", "tag|release|release-edit|merge")
	maatSubmitCmd.Flags().StringVar(&submitRepo, "repo", "", "OWNER/REPO")
	maatSubmitCmd.Flags().StringVar(&submitRef, "ref", "", "the tag, release, or ref being submitted")
	maatSubmitCmd.Flags().BoolVar(&maatJSON, "json", false, "JSON output")
	maatCmd.AddCommand(maatSubmitCmd)
}
