package routerstore

// receipts.go — a ledger task reaches `done` only on a receipt the router
// verifies itself (owner decision 2026-11-02, "Router-checked receipt").
//
//	pr:owner/repo#N             GitHub says merged; merge commit is on the default branch, or on the
//	                            repo's one release line in SIRSI_ROUTER_RELEASE_LINES
//	ci:owner/repo#RUN@SHA       the Actions run concluded success on exactly SHA
//	tag:owner/repo@TAG          the tag exists on origin; its commit has a passing CI check
//	maat:RESERVATION-ID         the router's own Ma'at ledger records that a host-token
//	                            holder released, with exit 0, a reservation held under the
//	                            task agent's name. NOT proof the run happened: the exit code
//	                            is what the releaser reported. Scoped cloud tokens cannot
//	                            reserve or release.
//	router:ITEM-ID              a read-only review delivered as a router response: the item
//	                            exists, is from the task agent, is delivered, and is tied to
//	                            this task (verifyRouterItemReceipt). Proves delivery, not truth.
//
// Repos are bound to ReceiptRepoOwners and a receipt proves one task only. The
// one exception: a pr receipt already used by another task may be used again by
// a task the merged PR's description names (receiptnaming.go).
// Owner sign-off is not a receipt string; it is CompleteTaskByOwner, served
// remotely only to the IAP board's @ledger-editor token (serve.go ownerTerminals).
// Every path that can write status='done' routes through verifyReceipt or that
// method — nothing else sets done.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/maat/schedule"
)

var (
	// ErrReceiptInvalid: the receipt was checked and is false (not merged, failed, missing).
	ErrReceiptInvalid = errors.New("routerstore: completion receipt invalid")
	// ErrReceiptUnverifiable: the router could not check it (no token, API down).
	// Fail closed — the task stays not-done — but a re-check never reopens on it.
	ErrReceiptUnverifiable = errors.New("routerstore: completion receipt unverifiable")
	// errReceiptNotFound is a bare GitHub 404/422. At completion it refuses (the
	// thing must exist); on a re-check it is NOT proof of falsity — run
	// retention and token scope both produce it — so it never reopens a task.
	errReceiptNotFound = fmt.Errorf("%w: not found", ErrReceiptInvalid)
)

// ReceiptRepoOwners are the GitHub owners a pr/ci/tag receipt may name
// (compared case-insensitively, as GitHub does).
var ReceiptRepoOwners = []string{"SirsiMaster"}

// Receipt is the verified proof recorded beside a done task (state row
// "task-receipt:<agent>/<task>"), so a re-check can test it again later.
type Receipt struct {
	Kind       string `json:"kind"`
	Value      string `json:"value"`
	Tier       string `json:"tier"` // "router-verified" | "owner"
	VerifiedAt string `json:"verified_at"`
	Actor      string `json:"actor,omitempty"`
	Reason     string `json:"reason,omitempty"`
}

func (r Receipt) String() string { return r.Kind + ":" + r.Value }

const receiptStatePrefix = "task-receipt:"

func receiptKey(agent, taskID string) string { return receiptStatePrefix + agent + "/" + taskID }

// ReceiptVerifier checks the network-verifiable kinds (pr, ci, tag). It returns
// nil, ErrReceiptInvalid (wrapped) or ErrReceiptUnverifiable (wrapped).
type ReceiptVerifier interface {
	Verify(ctx context.Context, kind, value string) error
}

var (
	receiptVerifierMu sync.RWMutex
	receiptVerifier   ReceiptVerifier = newGitHubVerifier(os.Getenv("SIRSI_ROUTER_GITHUB_TOKEN"))
)

// SetReceiptVerifier installs a verifier (tests, service wiring). nil restores
// the GitHub default read from SIRSI_ROUTER_GITHUB_TOKEN.
func SetReceiptVerifier(v ReceiptVerifier) {
	receiptVerifierMu.Lock()
	defer receiptVerifierMu.Unlock()
	if v == nil {
		v = newGitHubVerifier(os.Getenv("SIRSI_ROUTER_GITHUB_TOKEN"))
	}
	receiptVerifier = v
}

func getReceiptVerifier() ReceiptVerifier {
	receiptVerifierMu.RLock()
	defer receiptVerifierMu.RUnlock()
	return receiptVerifier
}

var (
	reRepo   = `[A-Za-z0-9._-]+/[A-Za-z0-9._-]+`
	rePR     = regexp.MustCompile(`^(` + reRepo + `)#([1-9][0-9]*)$`)
	reCI     = regexp.MustCompile(`^(` + reRepo + `)#([1-9][0-9]*)@([0-9a-f]{40})$`)
	reTag    = regexp.MustCompile(`^(` + reRepo + `)@([A-Za-z0-9._/+-]+)$`)
	reMaat   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,255}$`)
	receipts = "pr:owner/repo#N, ci:owner/repo#RUN@SHA40, tag:owner/repo@TAG, maat:RESERVATION-ID or router:ITEM-ID"
	// reRespondedItem finds the request id a `router respond` body names ("your item <id>, closed ...").
	reRespondedItem = regexp.MustCompile(`your item ([A-Za-z0-9][A-Za-z0-9._-]*)`)
)

// cleanSegments refuses empty, "." and ".." path segments, so a receipt can
// never steer an API path outside the repo it names.
func cleanSegments(s string) bool {
	for _, seg := range strings.Split(s, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

func allowedRepo(repo string) bool {
	owner, _, _ := strings.Cut(repo, "/")
	for _, o := range ReceiptRepoOwners {
		if strings.EqualFold(o, owner) {
			return true
		}
	}
	return false
}

// ParseReceipt splits and syntax-checks "kind:value".
func ParseReceipt(raw string) (kind, value string, err error) {
	bad := func(why string) (string, string, error) {
		return "", "", fmt.Errorf("%w: %q %s (want %s)", ErrReceiptInvalid, raw, why, receipts)
	}
	kind, value, ok := strings.Cut(strings.TrimSpace(raw), ":")
	if !ok || value == "" {
		return bad("is not a receipt")
	}
	re := map[string]*regexp.Regexp{"pr": rePR, "ci": reCI, "tag": reTag, "maat": reMaat, "router": reMaat}[kind]
	if re == nil {
		return bad("is not a receipt")
	}
	m := re.FindStringSubmatch(value)
	if m == nil {
		return bad("is not a receipt")
	}
	if kind == "maat" || kind == "router" {
		return kind, value, nil
	}
	if !cleanSegments(m[1]) || (kind == "tag" && !cleanSegments(m[2])) {
		return bad("has an empty, . or .. path segment")
	}
	if !allowedRepo(m[1]) {
		return bad(fmt.Sprintf("names a repo outside %v", ReceiptRepoOwners))
	}
	return kind, value, nil
}

// verifyReceipt is the one gate in front of status='done' for lane completions.
// agent is the task's ledger agent: a maat receipt must be its own reservation.
func (s *SQLiteStore) verifyReceipt(agent, taskID, raw string, now time.Time) (Receipt, error) {
	kind, value, err := ParseReceipt(raw)
	if err != nil {
		return Receipt{}, err
	}
	r := Receipt{Kind: kind, Value: value, Tier: "router-verified", VerifiedAt: now.UTC().Format(time.RFC3339)}
	switch kind {
	case "maat":
		return r, s.verifyMaatReceipt(agent, value)
	case "router":
		return r, s.verifyRouterItemReceipt(agent, taskID, value)
	}
	v := getReceiptVerifier()
	if v == nil {
		return Receipt{}, fmt.Errorf("%w: no verifier configured", ErrReceiptUnverifiable)
	}
	ctx, cancel := context.WithTimeout(context.Background(), receiptVerifyTimeout)
	defer cancel()
	if err := v.Verify(ctx, kind, value); err != nil {
		return Receipt{}, err
	}
	return r, nil
}

// verifyMaatReceipt reads the router's own reservation ledger: the run every
// sirsi-maat-run books, heartbeats and releases there.
func (s *SQLiteStore) verifyMaatReceipt(agent, id string) error {
	rows, err := s.MaatRead("reservation", id)
	if err != nil {
		return fmt.Errorf("%w: Ma'at ledger read: %v", ErrReceiptUnverifiable, err)
	}
	if len(rows) != 1 {
		return fmt.Errorf("%w: no Ma'at reservation %s", ErrReceiptInvalid, id)
	}
	r := rows[0]
	switch {
	case r.Holder != agent:
		return fmt.Errorf("%w: reservation %s is held by %s, not %s", ErrReceiptInvalid, id, r.Holder, agent)
	case r.Status != schedule.StatusReleased && r.Status != schedule.StatusDone:
		return fmt.Errorf("%w: reservation %s is %s, not released", ErrReceiptInvalid, id, r.Status)
	case r.ExitCode == nil:
		return fmt.Errorf("%w: reservation %s was released without an exit outcome (launcher must release with --exit-code)", ErrReceiptUnverifiable, id)
	case *r.ExitCode != 0:
		return fmt.Errorf("%w: reservation %s run exited %d", ErrReceiptInvalid, id, *r.ExitCode)
	}
	return nil
}

// verifyRouterItemReceipt proves a read-only review whose verdict was delivered
// as a router response (`router respond` sends a fresh RESPONSE item from the
// responder to the requester). The item must exist, come from the completing
// agent, be delivered (a response, or a closed item; never a dead letter or a
// still-open request) and be tied to THIS task by one of two links:
//
//  1. strongest: the response names the request it answers ("your item R") and
//     the router's own item-convert link records R → this agent/task;
//  2. the response is addressed to the task's requester (commissioned_by),
//     when that is someone other than the agent itself;
//  3. the response names a request ("your item R") that exists, was addressed
//     to this agent, and R is the task's id (a task added by hand after the
//     request was answered).
//
// Like maat:, this proves the router holds that message, not that its verdict
// is right: the agent authored it.
func (s *SQLiteStore) verifyRouterItemReceipt(agent, taskID, id string) error {
	it, err := s.Get(id)
	if errors.Is(err, ErrNotFound) {
		return fmt.Errorf("%w: no router item %s", ErrReceiptInvalid, id)
	}
	if err != nil {
		return fmt.Errorf("%w: router item read: %v", ErrReceiptUnverifiable, err)
	}
	if it.From != agent {
		return fmt.Errorf("%w: router item %s is from %s, not %s", ErrReceiptInvalid, id, it.From, agent)
	}
	response := strings.HasPrefix(it.Title, "RESPONSE: ") && it.Type == "decision"
	switch {
	case it.Status == StatusDeadLetter:
		return fmt.Errorf("%w: router item %s is a dead letter, never delivered", ErrReceiptInvalid, id)
	case !response && it.Status != StatusClosed && it.Status != StatusCompleted:
		return fmt.Errorf("%w: router item %s is %s and is not a response: only a delivered response or a closed item counts", ErrReceiptInvalid, id, it.Status)
	}
	t, err := s.GetTask(agent, taskID)
	if err != nil {
		return fmt.Errorf("%w: read task %s/%s: %v", ErrReceiptUnverifiable, agent, taskID, err)
	}
	m := reRespondedItem.FindStringSubmatch(it.Instructions)
	if m != nil {
		var raw string
		if s.db.QueryRow(`SELECT value FROM state WHERE key=?;`, convertLinkPrefix+m[1]).Scan(&raw) == nil {
			var l convertLink
			if json.Unmarshal([]byte(raw), &l) == nil && l.Agent == agent && l.TaskID == taskID {
				return nil
			}
		}
	}
	if t.CommissionedBy != "" && t.CommissionedBy != agent && it.To == t.CommissionedBy {
		return nil
	}
	// 3. a manually added task (no convert link) whose id IS the request id: the
	// response names that request and the request was addressed to this lane.
	// The task id may also be a SHORT id: the tail of the request id after a "-"
	// (guarded: >=12 chars with a dash, so a tiny id cannot match by accident).
	// ponytail: task links carry no router-item form.
	if m != nil && (m[1] == taskID || (len(taskID) >= 12 && strings.Contains(taskID, "-") && strings.HasSuffix(m[1], "-"+taskID))) {
		if req, err := s.Get(m[1]); err == nil && req.To == agent {
			return nil
		}
	}
	return fmt.Errorf("%w: router item %s is not tied to task %s/%s (it must answer the request converted into this task, answer a request addressed to %s whose id is this task's id or ends in \"-\"+this task's id, or be addressed to its requester %q)", ErrReceiptInvalid, id, agent, taskID, agent, t.CommissionedBy)
}

// githubVerifier checks receipts against the GitHub REST API with a read-only token.
type githubVerifier struct {
	token string
	base  string
	http  *http.Client
	lines map[string]string // lower-case owner/repo -> its release line branch
}

func newGitHubVerifier(token string) *githubVerifier {
	return &githubVerifier{token: strings.TrimSpace(token), base: "https://api.github.com", http: &http.Client{Timeout: 15 * time.Second},
		lines: parseReleaseLines(os.Getenv("SIRSI_ROUTER_RELEASE_LINES"))}
}

var (
	reReleaseRepo   = regexp.MustCompile(`^` + reRepo + `$`)
	reReleaseBranch = regexp.MustCompile(`^[A-Za-z0-9._/+-]+$`)
)

// parseReleaseLines reads "owner/repo=branch,owner/repo=branch". A malformed
// entry, or a repo listed with two different branches, grants nothing.
func parseReleaseLines(raw string) map[string]string {
	lines, conflict := map[string]string{}, map[string]bool{}
	for _, entry := range strings.Split(raw, ",") {
		if entry = strings.TrimSpace(entry); entry == "" {
			continue
		}
		repo, branch, _ := strings.Cut(entry, "=")
		if !reReleaseRepo.MatchString(repo) || !cleanSegments(repo) ||
			!reReleaseBranch.MatchString(branch) || !cleanSegments(branch) || strings.Contains(branch, "..") {
			log.Printf("routerstore: SIRSI_ROUTER_RELEASE_LINES: ignoring malformed entry %q (want owner/repo=branch)", entry)
			continue
		}
		key := strings.ToLower(repo)
		if prev, ok := lines[key]; ok && prev != branch {
			conflict[key] = true
		}
		lines[key] = branch
	}
	for key := range conflict {
		log.Printf("routerstore: SIRSI_ROUTER_RELEASE_LINES: ignoring %s, listed with two branches", key)
		delete(lines, key)
	}
	return lines
}

// get decodes one API object. 404/422 → errReceiptNotFound; no token,
// transport error, auth or 5xx → unverifiable.
func (g *githubVerifier) get(ctx context.Context, path string, out any) error {
	if g.token == "" {
		return fmt.Errorf("%w: SIRSI_ROUTER_GITHUB_TOKEN is not set on the router service", ErrReceiptUnverifiable)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, g.base+path, nil)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrReceiptUnverifiable, err)
	}
	req.Header.Set("Authorization", "Bearer "+g.token)
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := g.http.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrReceiptUnverifiable, err)
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusUnprocessableEntity:
		return fmt.Errorf("%w: GitHub has no %s, or the router token cannot read that repo", errReceiptNotFound, path)
	case resp.StatusCode != http.StatusOK:
		return fmt.Errorf("%w: GitHub %s answered %d", ErrReceiptUnverifiable, path, resp.StatusCode)
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("%w: decode %s: %v", ErrReceiptUnverifiable, path, err)
	}
	return nil
}

// released: sha is on the default branch, or else on the repo's release line.
// Only a definite "not on the default branch" looks at the line.
func (g *githubVerifier) released(ctx context.Context, repo, sha string) error {
	var meta struct {
		DefaultBranch string `json:"default_branch"`
	}
	if err := g.get(ctx, "/repos/"+repo, &meta); err != nil {
		return err
	}
	err := g.onBranch(ctx, repo, meta.DefaultBranch, sha)
	line := g.lines[strings.ToLower(repo)]
	if line == "" || !errors.Is(err, ErrReceiptInvalid) || errors.Is(err, errReceiptNotFound) {
		return err
	}
	switch lerr := g.onBranch(ctx, repo, line, sha); {
	case lerr == nil:
		return nil
	case errors.Is(lerr, errReceiptNotFound):
		// Still "not found", so a re-check never reopens a task over a setting.
		return fmt.Errorf("%w: %s is not on %s/%s, and the release line %q set for it in SIRSI_ROUTER_RELEASE_LINES does not exist there", errReceiptNotFound, sha, repo, meta.DefaultBranch, line)
	case errors.Is(lerr, ErrReceiptInvalid):
		return fmt.Errorf("%w, nor on its release line %s", err, line)
	default:
		return lerr
	}
}

// onBranch: sha is the branch head or an ancestor of it.
func (g *githubVerifier) onBranch(ctx context.Context, repo, branch, sha string) error {
	var cmp struct {
		Status string `json:"status"`
	}
	if err := g.get(ctx, "/repos/"+repo+"/compare/"+url.PathEscape(branch)+"..."+sha, &cmp); err != nil {
		return err
	}
	// compare base...head: "behind"/"identical" means sha is already contained in base.
	if cmp.Status != "behind" && cmp.Status != "identical" {
		return fmt.Errorf("%w: %s is not on %s/%s (compare %s)", ErrReceiptInvalid, sha, repo, branch, cmp.Status)
	}
	return nil
}

// maxCheckRunPages bounds the tag check-run walk (100 per page).
const maxCheckRunPages = 10

func (g *githubVerifier) Verify(ctx context.Context, kind, value string) error {
	switch kind {
	case "pr":
		m := rePR.FindStringSubmatch(value)
		var pr struct {
			Merged         bool   `json:"merged"`
			MergeCommitSHA string `json:"merge_commit_sha"`
		}
		if err := g.get(ctx, "/repos/"+m[1]+"/pulls/"+m[2], &pr); err != nil {
			return err
		}
		if !pr.Merged || pr.MergeCommitSHA == "" {
			return fmt.Errorf("%w: %s is not merged", ErrReceiptInvalid, value)
		}
		return g.released(ctx, m[1], pr.MergeCommitSHA)
	case "ci":
		m := reCI.FindStringSubmatch(value)
		var run struct {
			Status     string `json:"status"`
			Conclusion string `json:"conclusion"`
			HeadSHA    string `json:"head_sha"`
		}
		if err := g.get(ctx, "/repos/"+m[1]+"/actions/runs/"+m[2], &run); err != nil {
			return err
		}
		if run.HeadSHA != m[3] {
			return fmt.Errorf("%w: run %s ran on %s, not %s", ErrReceiptInvalid, m[2], run.HeadSHA, m[3])
		}
		if run.Status != "completed" || run.Conclusion != "success" {
			return fmt.Errorf("%w: run %s is %s/%s", ErrReceiptInvalid, m[2], run.Status, run.Conclusion)
		}
		return nil
	case "tag":
		return g.verifyTag(ctx, value)
	}
	return fmt.Errorf("%w: kind %q is not network-verifiable", ErrReceiptInvalid, kind)
}

func (g *githubVerifier) verifyTag(ctx context.Context, value string) error {
	m := reTag.FindStringSubmatch(value)
	repo, name := m[1], m[2]
	var ref struct {
		Object struct{ Type, SHA string } `json:"object"`
	}
	if err := g.get(ctx, "/repos/"+repo+"/git/ref/tags/"+name, &ref); err != nil {
		if !errors.Is(err, errReceiptNotFound) {
			return err
		}
		// A missing tag is proof only if the repo itself is readable; otherwise
		// the 404 may just be this token's scope.
		var meta struct{}
		if rerr := g.get(ctx, "/repos/"+repo, &meta); rerr != nil {
			return err
		}
		return fmt.Errorf("%w: tag %s no longer exists in readable %s", ErrReceiptInvalid, name, repo)
	}
	sha := ref.Object.SHA
	if ref.Object.Type == "tag" { // annotated tag → its commit
		var tag struct {
			Object struct{ SHA string } `json:"object"`
		}
		if err := g.get(ctx, "/repos/"+repo+"/git/tags/"+sha, &tag); err != nil {
			return err
		}
		sha = tag.Object.SHA
	}
	total, success := -1, 0
	seen := 0
	for page := 1; page <= maxCheckRunPages && (total < 0 || seen < total); page++ {
		var runs struct {
			Total int `json:"total_count"`
			Runs  []struct {
				Status     string `json:"status"`
				Conclusion string `json:"conclusion"`
			} `json:"check_runs"`
		}
		if err := g.get(ctx, "/repos/"+repo+"/commits/"+sha+"/check-runs?per_page=100&page="+strconv.Itoa(page), &runs); err != nil {
			return err
		}
		total = runs.Total
		if len(runs.Runs) == 0 {
			break
		}
		for _, r := range runs.Runs {
			seen++
			switch {
			case r.Status != "completed":
				return fmt.Errorf("%w: tag %s commit %s has an unfinished check run", ErrReceiptInvalid, name, sha)
			case r.Conclusion == "success":
				success++
			case r.Conclusion == "skipped" || r.Conclusion == "neutral":
			default:
				return fmt.Errorf("%w: tag %s commit %s has a %s check run", ErrReceiptInvalid, name, sha, r.Conclusion)
			}
		}
	}
	if seen < total {
		return fmt.Errorf("%w: read %d of %d check runs for tag %s", ErrReceiptUnverifiable, seen, total, name)
	}
	if success == 0 {
		return fmt.Errorf("%w: tag %s commit %s has no successful CI check run", ErrReceiptInvalid, name, sha)
	}
	return nil
}

// CompleteTaskByOwner is owner sign-off for work with nothing to build. Over the
// wire only the @ledger-editor board token may call it, for a board:<email>
// actor its IAP check verified. Any retained custody, even expired or malformed,
// refuses atomically; the original claim must be reconciled before sign-off.
func (s *SQLiteStore) CompleteTaskByOwner(agent, taskID, actor, reason string) error {
	return s.ownerTerminal(agent, taskID, actor, reason, "done")
}

// CancelTask ends a task that will not be done. Canceled never counts as done.
// It is owner-only and refuses any retained custody fields atomically, even
// expired custody: reconcile the original lease before administrative retirement.
func (s *SQLiteStore) CancelTask(agent, taskID, actor, reason string) error {
	return s.ownerTerminal(agent, taskID, actor, reason, "canceled")
}

// WithdrawTask is a lane retiring its own task because other work carries it:
// a duplicate, or a task superseded by a newer one. It never counts as done.
// supersededBy ("agent/task-id") must name a different task that is not itself
// withdrawn or canceled, so the work it stood for still lives on the ledger.
// The audit trail is the result_ref (superseded:<agent/task>), the reason, and
// a timeline entry naming the actor (over the wire, the authenticated session).
func (s *SQLiteStore) WithdrawTask(agent, taskID, supersededBy, actor, reason string) error {
	return s.withdrawTask(agent, taskID, "", supersededBy, actor, reason, false, false)
}

// LaneCancelTask is a lane ending its own task that will simply not be done,
// with no successor. Same authorization, lease rules and audit as WithdrawTask;
// the terminal status is canceled and the reason is required. It never counts
// as done. (CancelTask above is the owner-only board route.)
func (s *SQLiteStore) LaneCancelTask(agent, taskID, actor, reason string) error {
	return s.withdrawTask(agent, taskID, "", "", actor, reason, false, true)
}

// LaneCancelTaskLease cancels under the caller's live task fence.
func (s *SQLiteStore) LaneCancelTaskLease(agent, taskID, token, actor, reason string) error {
	if token == "" {
		return ErrLeaseInvalid
	}
	return s.withdrawTask(agent, taskID, token, "", actor, reason, true, true)
}

// WithdrawTaskLease withdraws under the caller's live task fence. Unlike an
// owner completion, it never creates a completion receipt.
func (s *SQLiteStore) WithdrawTaskLease(agent, taskID, token, supersededBy, actor, reason string) error {
	if token == "" {
		return ErrLeaseInvalid
	}
	return s.withdrawTask(agent, taskID, token, supersededBy, actor, reason, true, false)
}

// withdrawTask retires a lane's own task. With cancel it ends the task with no
// successor (status canceled); otherwise it needs a live successor (withdrawn).
func (s *SQLiteStore) withdrawTask(agent, taskID, token, supersededBy, actor, reason string, fenced, cancel bool) error {
	actor, reason, supersededBy = strings.TrimSpace(actor), strings.TrimSpace(reason), strings.TrimSpace(supersededBy)
	verb, status := "withdraw", "withdrawn"
	if cancel {
		verb, status = "cancel", "canceled"
	}
	if actor == "" || reason == "" {
		return fmt.Errorf("%w: %s needs an actor and a reason", ErrReasonRequired, verb)
	}
	toAgent, toTask, ok := strings.Cut(supersededBy, "/")
	if !cancel && (!ok || toAgent == "" || toTask == "" || (toAgent == agent && toTask == taskID)) {
		return fmt.Errorf("%w: withdraw needs --superseded-by <agent>/<task-id> naming another task", ErrInvalidInput)
	}
	tx, err := s.beginImmediate()
	if err != nil {
		return fmt.Errorf("routerstore: withdraw begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	// A zero-row write obtains SQLite's writer reservation before either read;
	// Postgres instead locks both rows explicitly in a stable order below.
	if s.dialect().name == "sqlite" {
		if _, err = tx.Exec(`UPDATE tasks SET result_ref=result_ref WHERE 0;`); err != nil {
			return fmt.Errorf("routerstore: withdraw write lock: %w", err)
		}
	}
	type taskKey struct{ agent, id string }
	keys := []taskKey{{agent, taskID}}
	if !cancel {
		keys = append(keys, taskKey{toAgent, toTask})
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].agent != keys[j].agent {
			return keys[i].agent < keys[j].agent
		}
		return keys[i].id < keys[j].id
	})
	rows := make(map[taskKey]Task, len(keys))
	lock := ""
	if s.dialect().name == "postgres" {
		lock = " FOR UPDATE"
	}
	for _, key := range keys {
		row, _, readErr := scanTaskWithRawLinks(tx.QueryRow(taskSelect+` WHERE agent=? AND task_id=?`+lock+`;`, key.agent, key.id))
		if readErr != nil {
			if errors.Is(readErr, sql.ErrNoRows) && key == (taskKey{toAgent, toTask}) {
				return fmt.Errorf("%w: superseding task %s not found", ErrInvalidInput, supersededBy)
			}
			if errors.Is(readErr, sql.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("routerstore: withdraw read: %w", readErr)
		}
		rows[key] = row
	}
	if !cancel {
		successor := rows[taskKey{toAgent, toTask}]
		if successor.Status == "withdrawn" || successor.Status == "canceled" {
			return fmt.Errorf("%w: superseding task %s is itself %s", ErrInvalidInput, supersededBy, successor.Status)
		}
	}
	t := rows[taskKey{agent, taskID}]
	if terminalTaskStatus(t.Status) {
		return fmt.Errorf("%w: %s/%s is already %s", ErrNotFound, agent, taskID, t.Status)
	}
	now := s.clock().UTC()
	label, resultRef := "withdrawn, superseded by "+supersededBy+": "+reason, "superseded:"+supersededBy
	if cancel {
		label, resultRef = "canceled by lane: "+reason, "canceled:"+actor
	}
	t.Timeline = append(t.Timeline, TimelineEntry{Day: now.Format("2006-01-02"), Owner: actor, Label: label})
	timeline, err := json.Marshal(t.Timeline)
	if err != nil {
		return err
	}
	// Read the clock after lock acquisition so waiting cannot extend a fence.
	nowS := now.Format(time.RFC3339)
	query := `UPDATE tasks SET status=?,result_ref=?,failure_reason=?,timeline=?,lease_token='',lease_expires='',claimed_by='',thread_id='',updated=? WHERE agent=? AND task_id=? AND status=?`
	args := []any{status, resultRef, reason, string(timeline), nowS, agent, taskID, t.Status}
	// A process can be paused after reading the host clock. The database must
	// independently check its wall clock at the mutation, after row locks.
	dbNow := `strftime('%Y-%m-%dT%H:%M:%SZ','now')`
	if s.dialect().name == "postgres" {
		dbNow = `to_char(clock_timestamp() AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS"Z"')`
	}
	if fenced {
		query += taskLeaseFence + ` AND lease_expires>` + dbNow
		args = append(args, token, nowS)
	} else {
		query += ` AND (lease_token='' OR (lease_expires<=? AND lease_expires<=` + dbNow + `))`
		args = append(args, nowS)
	}
	res, err := tx.Exec(query+`;`, args...)
	if err != nil {
		return fmt.Errorf("routerstore: %s %s/%s: %w", verb, agent, taskID, err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		if fenced {
			return ErrLeaseInvalid
		}
		var holder, expires string
		if tx.QueryRow(`SELECT claimed_by,lease_expires FROM tasks WHERE agent=? AND task_id=? AND lease_token<>'' AND (lease_expires>? OR lease_expires>`+dbNow+`);`, agent, taskID, nowS).Scan(&holder, &expires) == nil {
			return fmt.Errorf("%w: %s/%s is leased to %q until %s; %s refused while a worker holds it", ErrLeaseHeld, agent, taskID, holder, expires, verb)
		}
		return fmt.Errorf("%w: %s/%s changed while %sing; retry", ErrNotFound, agent, taskID, verb)
	}
	return tx.Commit()
}

func (s *SQLiteStore) ownerTerminal(agent, taskID, actor, reason, status string) error {
	actor, reason = strings.TrimSpace(actor), strings.TrimSpace(reason)
	if actor == "" || reason == "" {
		return fmt.Errorf("%w: owner %s needs an actor and a reason", ErrReasonRequired, status)
	}
	now := s.clock().UTC()
	tx, err := s.beginImmediate()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	ref := "owner:" + actor
	guard := ""
	if status == "canceled" || status == "done" {
		// The final UPDATE is the fence, not an earlier UI read or status edit.
		// A concurrent claim either wins first (this predicate refuses) or sees
		// the committed terminal status and cannot claim. Owner sign-off is not
		// authority to settle another worker's claim. Unknown/expired lease
		// fields are retained rather than interpreted as permission to interrupt.
		guard = ` AND status IN ('pending','blocked','in-progress') AND lease_token='' AND lease_expires='' AND claimed_by='' AND thread_id=''`
	}
	res, err := tx.Exec(`UPDATE tasks SET status=?,result_ref=?,failure_reason=?,lease_token='',lease_expires='',claimed_by='',thread_id='',updated=?
		WHERE agent=? AND task_id=? AND status NOT IN ('done','canceled','withdrawn')`+guard+`;`, status, ref, reason, now.Format(time.RFC3339), agent, taskID)
	if err != nil {
		return fmt.Errorf("routerstore: owner %s %s/%s: %w", status, agent, taskID, err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return fmt.Errorf("%w: %s/%s is missing or already terminal", ErrNotFound, agent, taskID)
	}
	if status == "done" {
		if err = s.putReceiptTx(tx, agent, taskID, Receipt{Kind: "owner", Value: actor, Tier: "owner", VerifiedAt: now.Format(time.RFC3339), Actor: actor, Reason: reason}, false); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// receiptLockKey is the row every receipt uniqueness check locks first. It is
// outside receiptStatePrefix so receipt scans never see it.
const receiptLockKey = "task-receipt-lock"

// putReceiptTx records the receipt beside its task. A pr/ci/tag/maat receipt
// proves one task: the same receipt recorded for any other task is refused.
//
// reuseOK lifts that refusal for a pr receipt only; the caller sets it after
// the service itself proved the merged PR body names this task
// (receiptnaming.go). The scan still runs under the lock either way.
func (s *SQLiteStore) putReceiptTx(tx *txHandle, agent, taskID string, r Receipt, reuseOK bool) error {
	key := receiptKey(agent, taskID)
	if r.Kind != "owner" {
		// Serialize scan+insert across service replicas. Under PostgreSQL READ
		// COMMITTED two completions naming the same receipt would otherwise both
		// see "unused" and both commit; SQLite's BEGIN IMMEDIATE already serializes.
		if _, err := tx.Exec(`INSERT INTO state(key,value) VALUES(?,'') ON CONFLICT(key) DO NOTHING;`, receiptLockKey); err != nil {
			return fmt.Errorf("routerstore: receipt lock: %w", err)
		}
		if s.dialect().name == "postgres" {
			var k string
			if err := tx.QueryRow(`SELECT key FROM state WHERE key=? FOR UPDATE;`, receiptLockKey).Scan(&k); err != nil {
				return fmt.Errorf("routerstore: receipt lock: %w", err)
			}
		}
		// ponytail: O(receipts) scan inside the tx; add an indexed receipt column if the ledger grows large.
		rows, err := tx.Query(`SELECT key, value FROM state WHERE key LIKE ? AND key <> ?;`, receiptStatePrefix+"%", key)
		if err != nil {
			return fmt.Errorf("routerstore: receipt uniqueness: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var k, v string
			if err := rows.Scan(&k, &v); err != nil {
				return err
			}
			var other Receipt
			if json.Unmarshal([]byte(v), &other) == nil && other.Kind == r.Kind && other.Value == r.Value {
				if reuseOK && r.Kind == "pr" {
					continue
				}
				return &receiptUsedError{fmt.Sprintf("%s: receipt already used by task %s: %s (one receipt proves one task)", ErrReceiptInvalid, strings.TrimPrefix(k, receiptStatePrefix), r)}
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
	}
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if _, err = tx.Exec(`INSERT INTO state (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value=excluded.value;`, key, string(b)); err != nil {
		return fmt.Errorf("routerstore: record receipt: %w", err)
	}
	return nil
}

// ReceiptRecheck is one re-check outcome.
type ReceiptRecheck struct {
	Agent    string `json:"agent"`
	TaskID   string `json:"task_id"`
	Receipt  string `json:"receipt"`
	Reopened bool   `json:"reopened"`
	Error    string `json:"error,omitempty"`
	// Checked and Remaining are set only on the trailing summary entry (empty
	// Agent/TaskID) a call appends when its time budget stopped it early.
	Checked   int `json:"checked,omitempty"`
	Remaining int `json:"remaining,omitempty"`
}

const (
	// receiptRecheckCursorKey is outside receiptStatePrefix so receipt scans
	// never see it. It holds the last receipt key attempted.
	receiptRecheckCursorKey = "task-receipt-recheck-cursor"
	// receiptRecheckBudget keeps one RecheckTaskReceipts call well inside the
	// 90 s service limit; receiptVerifyTimeout is verifyReceipt's own bound.
	receiptRecheckBudget = 60 * time.Second
	receiptVerifyTimeout = 20 * time.Second
)

// receiptRecheckNow is the budget clock (a variable so tests can drive it).
var receiptRecheckNow = time.Now

// RecheckTaskReceipts re-verifies pr/ci/tag/router receipts last verified more than
// olderThan ago. Only a receipt now positively proven false reopens its task
// (to pending, with a timeline note). Unverifiable answers and bare 404s — run
// retention, token scope — are left alone: unknown is not invalid. Ma'at and
// owner receipts are ledger facts and are never re-checked.
func (s *SQLiteStore) RecheckTaskReceipts(olderThan time.Duration) ([]ReceiptRecheck, error) {
	now := s.clock().UTC()
	rows, err := s.db.Query(`SELECT key, value FROM state WHERE key LIKE ?;`, receiptStatePrefix+"%")
	if err != nil {
		return nil, fmt.Errorf("routerstore: list receipts: %w", err)
	}
	type row struct{ key, value string }
	var all []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.key, &r.value); err != nil {
			rows.Close()
			return nil, err
		}
		all = append(all, r)
	}
	rows.Close()
	// Eligible receipts in key order, starting after the persisted cursor: repeated calls walk the whole set even when some receipts stay
	// unverifiable (those never refresh verified_at, so age order would starve
	// the rest behind them).
	type eligible struct {
		row
		rc Receipt
	}
	var queue []eligible
	for _, r := range all {
		var rc Receipt
		if json.Unmarshal([]byte(r.value), &rc) != nil || rc.Tier != "router-verified" || rc.Kind == "maat" { // router: items are re-checked: the router can prove them false locally
			continue
		}
		if at, perr := time.Parse(time.RFC3339, rc.VerifiedAt); perr == nil && now.Sub(at) < olderThan {
			continue
		}
		queue = append(queue, eligible{r, rc})
	}
	sort.Slice(queue, func(i, j int) bool { return queue[i].key < queue[j].key })
	cursor, _, _ := s.GetState(receiptRecheckCursorKey)
	start := sort.Search(len(queue), func(i int) bool { return queue[i].key > cursor })
	if start == len(queue) {
		start = 0 // the cursor is past the last receipt: begin a new pass
	}
	queue = queue[start:] // a call never wraps: it ends at the end of the pass

	var out []ReceiptRecheck
	began := receiptRecheckNow()
	attempted := 0
	for _, e := range queue {
		// Never start a verification that could outlive the call's budget: one
		// verification is bounded by receiptVerifyTimeout. Skipped receipts are
		// untouched (never reopened) and picked up by the next call.
		if receiptRecheckNow().Sub(began)+receiptVerifyTimeout > receiptRecheckBudget {
			break
		}
		attempted++
		r, rc := e.row, e.rc
		cursor = r.key
		agent, taskID, _ := strings.Cut(strings.TrimPrefix(r.key, receiptStatePrefix), "/")
		res := ReceiptRecheck{Agent: agent, TaskID: taskID, Receipt: rc.String()}
		fresh, verr := s.verifyReceipt(agent, taskID, rc.String(), now)
		switch {
		case verr == nil:
			b, _ := json.Marshal(fresh)
			// Refresh only the row we read; a concurrent reopen or re-completion wins.
			if _, err := s.exec(`UPDATE state SET value=? WHERE key=? AND value=?;`, string(b), r.key, r.value); err != nil {
				res.Error = err.Error()
			}
		case errors.Is(verr, errReceiptNotFound) || !errors.Is(verr, ErrReceiptInvalid):
			res.Error = "unverifiable (left done): " + verr.Error()
		default:
			res.Error = verr.Error()
			reopened, err := s.reopenForReceipt(agent, taskID, r.key, r.value, rc.String(), verr, now)
			if err != nil {
				res.Error += "; reopen: " + err.Error()
			}
			res.Reopened = reopened
		}
		out = append(out, res)
	}
	remaining := len(queue) - attempted
	next := cursor
	if remaining == 0 {
		next = "" // full pass done: start over at the first receipt
	}
	if _, err := s.exec(`INSERT INTO state(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value;`, receiptRecheckCursorKey, next); err != nil {
		return out, fmt.Errorf("routerstore: save receipt recheck cursor: %w", err)
	}
	if remaining > 0 {
		// In-band report, only when truncated, so a complete pass is unchanged.
		out = append(out, ReceiptRecheck{Checked: attempted, Remaining: remaining, Error: fmt.Sprintf("time budget reached: checked %d, %d remain for the next call", attempted, remaining)})
	}
	return out, nil
}

// reopenForReceipt flips done→pending only if the task still carries the exact
// receipt that was checked, and drops only the receipt row that was read.
func (s *SQLiteStore) reopenForReceipt(agent, taskID, key, storedValue, receipt string, why error, now time.Time) (bool, error) {
	t, err := s.GetTask(agent, taskID)
	if err != nil {
		return false, err
	}
	if t.Status != "done" || t.ResultRef != receipt {
		return false, nil
	}
	t.Timeline = append(t.Timeline, TimelineEntry{Day: now.Format("2006-01-02"), Owner: "router", Label: "receipt no longer valid: " + why.Error()})
	timeline, err := json.Marshal(t.Timeline)
	if err != nil {
		return false, err
	}
	tx, err := s.beginImmediate()
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.Exec(`UPDATE tasks SET status='pending',result_ref='',timeline=?,updated=? WHERE agent=? AND task_id=? AND status='done' AND result_ref=?;`,
		string(timeline), now.Format(time.RFC3339), agent, taskID, receipt)
	if err != nil {
		return false, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return false, nil
	}
	if _, err = tx.Exec(`DELETE FROM state WHERE key=? AND value=?;`, key, storedValue); err != nil {
		return false, err
	}
	return true, tx.Commit()
}
