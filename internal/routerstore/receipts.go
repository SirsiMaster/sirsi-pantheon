package routerstore

// receipts.go — a ledger task reaches `done` only on a receipt the router
// verifies itself (owner decision 2026-11-02, "Router-checked receipt").
//
//	pr:owner/repo#N             GitHub says merged; merge commit is on the default branch
//	ci:owner/repo#RUN@SHA       the Actions run concluded success on exactly SHA
//	tag:owner/repo@TAG          the tag exists on origin; its commit has a passing CI check
//	maat:RESERVATION-ID         the router's own Ma'at ledger records that a host-token
//	                            holder released, with exit 0, a reservation held under the
//	                            task agent's name. NOT proof the run happened: the exit code
//	                            is what the releaser reported. Scoped cloud tokens cannot
//	                            reserve or release.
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
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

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

// Reject ambiguous JSON before either struct decoding or rewriting a receipt.
// Go treats case variants of tagged fields as aliases, while maps do not.
func validateReceiptJSON(raw string) error {
	if !utf8.ValidString(raw) {
		return errors.New("receipt JSON contains invalid UTF-8")
	}
	// encoding/json replaces unpaired UTF-16 surrogates. Reject them before
	// decoding so a refresh cannot silently change an unknown field or value.
	inString := false
	for i := 0; i < len(raw); i++ {
		if !inString {
			if raw[i] == '"' {
				inString = true
			}
			continue
		}
		if raw[i] == '"' {
			inString = false
			continue
		}
		if raw[i] != '\\' {
			continue
		}
		i++
		if i >= len(raw) {
			break
		}
		if raw[i] != 'u' {
			continue
		}
		if i+4 >= len(raw) {
			return errors.New("invalid receipt Unicode escape")
		}
		n, err := strconv.ParseUint(raw[i+1:i+5], 16, 16)
		if err != nil {
			return errors.New("invalid receipt Unicode escape")
		}
		i += 4
		if n >= 0xdc00 && n <= 0xdfff {
			return errors.New("unpaired receipt Unicode surrogate")
		}
		if n >= 0xd800 && n <= 0xdbff {
			if i+6 >= len(raw) || raw[i+1] != '\\' || raw[i+2] != 'u' {
				return errors.New("unpaired receipt Unicode surrogate")
			}
			low, err := strconv.ParseUint(raw[i+3:i+7], 16, 16)
			if err != nil || low < 0xdc00 || low > 0xdfff {
				return errors.New("unpaired receipt Unicode surrogate")
			}
			i += 6
		}
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	var readValue func(int, bool) error
	readValue = func(depth int, root bool) error {
		if depth > 128 {
			return errors.New("receipt JSON exceeds nesting limit")
		}
		token, err := dec.Token()
		if err != nil {
			return err
		}
		delim, isDelim := token.(json.Delim)
		if root && (!isDelim || delim != '{') {
			return errors.New("receipt JSON must be an object")
		}
		if !isDelim {
			return nil
		}
		switch delim {
		case '{':
			seen := map[string]bool{}
			for dec.More() {
				keyToken, err := dec.Token()
				if err != nil {
					return err
				}
				key, ok := keyToken.(string)
				if !ok || seen[key] {
					return errors.New("receipt JSON contains a duplicate or invalid key")
				}
				seen[key] = true
				if root {
					for _, canonical := range []string{"kind", "value", "tier", "verified_at", "actor", "reason"} {
						if key != canonical && strings.EqualFold(key, canonical) {
							return fmt.Errorf("receipt JSON contains noncanonical field %q", key)
						}
					}
				}
				if err := readValue(depth+1, false); err != nil {
					return err
				}
			}
			end, err := dec.Token()
			if err != nil || end != json.Delim('}') {
				return errors.New("invalid receipt JSON object")
			}
		case '[':
			for dec.More() {
				if err := readValue(depth+1, false); err != nil {
					return err
				}
			}
			end, err := dec.Token()
			if err != nil || end != json.Delim(']') {
				return errors.New("invalid receipt JSON array")
			}
		default:
			return errors.New("invalid receipt JSON delimiter")
		}
		return nil
	}
	if err := readValue(0, true); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("receipt JSON has trailing data")
	}
	return nil
}

// receiptObservation identifies a receipt instance and task as seen before
// external verification. It does not itself authorize a later mutation.
type receiptObservation struct {
	key, value, generation, epoch, rowIdentity string
}

func isRecheckableReceipt(r Receipt) bool {
	return r.Tier == "router-verified" && (r.Kind == "pr" || r.Kind == "ci" || r.Kind == "tag")
}

func (s *SQLiteStore) observeBoundReceipt(agent, taskID string) (receiptObservation, error) {
	key := receiptKey(agent, taskID)
	var obs receiptObservation
	var bound, status, result string
	err := s.db.QueryRow(`SELECT st.value,g.generation,g.bound_identity,e.epoch,t.row_identity,t.status,t.result_ref
		FROM state st JOIN receipt_check_generation g ON g.key=st.key
		CROSS JOIN receipt_check_epoch e JOIN tasks t ON t.agent=? AND t.task_id=?
		WHERE st.key=?`, agent, taskID, key).Scan(&obs.value, &obs.generation, &bound, &obs.epoch, &obs.rowIdentity, &status, &result)
	if errors.Is(err, sql.ErrNoRows) {
		return receiptObservation{}, fmt.Errorf("%w: receipt or task identity is unavailable", ErrReceiptUnverifiable)
	}
	if err != nil {
		return receiptObservation{}, fmt.Errorf("routerstore: observe receipt identity: %w", err)
	}
	var receipt Receipt
	if obs.generation == "" || obs.epoch == "" || obs.rowIdentity == "" || bound != obs.rowIdentity || status != "done" || validateReceiptJSON(obs.value) != nil ||
		json.Unmarshal([]byte(obs.value), &receipt) != nil || receipt.String() != result {
		return receiptObservation{}, fmt.Errorf("%w: receipt is not bound to the current completed task", ErrReceiptUnverifiable)
	}
	obs.key = key
	return obs, nil
}

// validateReceiptObservationTx fences a final check against a concurrent
// import and locks task then receipt state before comparing current evidence.
// The caller must perform its mutation in this same transaction.
func validateReceiptObservationTx(tx *txHandle, agent, taskID string, obs receiptObservation) (bool, error) {
	if obs.key != receiptKey(agent, taskID) || obs.rowIdentity == "" || obs.generation == "" || obs.epoch == "" {
		return false, nil
	}
	lock := ""
	if tx.d.name == "postgres" {
		version, err := supportedSchemaVersionTx(tx)
		if err != nil {
			return false, err
		}
		if version < 31 {
			return false, fmt.Errorf("%w: receipt binding requires schema 31", ErrReceiptUnverifiable)
		}
		var isolation string
		if err := tx.QueryRow(`SELECT current_setting('transaction_isolation')`).Scan(&isolation); err != nil {
			return false, err
		}
		if isolation != "read committed" {
			return false, fmt.Errorf("routerstore: receipt observation requires read committed isolation, got %q", isolation)
		}
		if _, err := tx.Exec(`SELECT pg_advisory_xact_lock_shared(hashtextextended('sirsi-receipt-epoch',782342))`); err != nil {
			return false, err
		}
		lock = " FOR UPDATE"
	} else {
		if _, err := tx.Exec(`UPDATE state SET value=value WHERE 0`); err != nil {
			return false, err
		}
	}
	var identity, status, result string
	err := tx.QueryRow(`SELECT row_identity,status,result_ref FROM tasks WHERE agent=? AND task_id=?`+lock, agent, taskID).Scan(&identity, &status, &result)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var value string
	err = tx.QueryRow(`SELECT value FROM state WHERE key=?`+lock, obs.key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var generation, bound, epoch string
	err = tx.QueryRow(`SELECT g.generation,g.bound_identity,e.epoch FROM receipt_check_generation g CROSS JOIN receipt_check_epoch e WHERE g.key=?`, obs.key).Scan(&generation, &bound, &epoch)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var receipt Receipt
	return identity == obs.rowIdentity && bound == identity && status == "done" && value == obs.value && validateReceiptJSON(value) == nil &&
		generation == obs.generation && epoch == obs.epoch && json.Unmarshal([]byte(value), &receipt) == nil && receipt.String() == result, nil
}

// reopenObservedReceipt applies a previously verified negative result only
// while the exact bound task, receipt generation and store epoch still match.
// Network verification is intentionally outside this retryable transaction.
func (s *SQLiteStore) reopenObservedReceipt(agent, taskID string, obs receiptObservation, why error) (bool, error) {
	var reopened bool
	err := s.retryWrite(func() error {
		var attemptErr error
		reopened, attemptErr = s.reopenObservedReceiptOnce(agent, taskID, obs, why)
		return attemptErr
	})
	return reopened, err
}

// refreshObservedReceipt records a successful verification only while the
// same bound completion and receipt instance remain current.
func (s *SQLiteStore) refreshObservedReceipt(agent, taskID string, obs receiptObservation, fresh Receipt) (bool, error) {
	var refreshed bool
	err := s.retryWrite(func() error {
		var attemptErr error
		refreshed, attemptErr = s.refreshObservedReceiptOnce(agent, taskID, obs, fresh)
		return attemptErr
	})
	return refreshed, err
}

func (s *SQLiteStore) refreshObservedReceiptOnce(agent, taskID string, obs receiptObservation, fresh Receipt) (bool, error) {
	var previous Receipt
	if validateReceiptJSON(obs.value) != nil || json.Unmarshal([]byte(obs.value), &previous) != nil || !isRecheckableReceipt(previous) || previous.Kind != fresh.Kind || previous.Value != fresh.Value ||
		previous.Tier != fresh.Tier || previous.Actor != fresh.Actor || previous.Reason != fresh.Reason {
		return false, fmt.Errorf("%w: refresh may only change the receipt verification timestamp", ErrReceiptInvalid)
	}
	if _, err := time.Parse(time.RFC3339, fresh.VerifiedAt); err != nil {
		return false, fmt.Errorf("%w: invalid verification timestamp", ErrReceiptInvalid)
	}
	// Preserve fields from newer receipt formats; decoding into Receipt alone
	// would otherwise silently discard fields unknown to this binary.
	var preserved map[string]json.RawMessage
	if err := json.Unmarshal([]byte(obs.value), &preserved); err != nil || preserved == nil {
		return false, fmt.Errorf("%w: malformed receipt", ErrReceiptInvalid)
	}
	stamp, err := json.Marshal(fresh.VerifiedAt)
	if err != nil {
		return false, err
	}
	preserved["verified_at"] = stamp
	tx, err := s.beginImmediate()
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	valid, err := validateReceiptObservationTx(tx, agent, taskID, obs)
	if err != nil || !valid {
		return false, err
	}
	encoded, err := json.Marshal(preserved)
	if err != nil {
		return false, err
	}
	if tx.d.name == "postgres" {
		var refreshed bool
		if err := tx.QueryRow(`SELECT router.refresh_bound_receipt_v2(?,?,?,?,?,?,?)`, agent, taskID, obs.value, obs.generation, obs.epoch, obs.rowIdentity, string(encoded)).Scan(&refreshed); err != nil {
			return false, err
		}
		if !refreshed {
			return false, nil
		}
		if err := tx.Commit(); err != nil {
			return false, err
		}
		return true, nil
	}
	res, err := tx.Exec(`UPDATE state SET value=? WHERE key=? AND value=?`, string(encoded), obs.key, obs.value)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	if n != 1 {
		return false, nil
	}
	// The validated SQLite writer transaction is the trusted authority for the
	// refresh. The state trigger invalidated the old generation; rebind only
	// the exact newly written value to the same locked task before commit.
	res, err = tx.Exec(`UPDATE receipt_check_generation SET bound_identity=? WHERE key=? AND generation<>''
		AND EXISTS (SELECT 1 FROM state WHERE key=? AND value=?)`, obs.rowIdentity, obs.key, obs.key, string(encoded))
	if err != nil {
		return false, err
	}
	if n, err := res.RowsAffected(); err != nil {
		return false, err
	} else if n != 1 {
		return false, nil
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

func (s *SQLiteStore) reopenObservedReceiptOnce(agent, taskID string, obs receiptObservation, why error) (bool, error) {
	var receipt Receipt
	if validateReceiptJSON(obs.value) != nil || json.Unmarshal([]byte(obs.value), &receipt) != nil || !isRecheckableReceipt(receipt) {
		return false, fmt.Errorf("%w: receipt is not eligible for automatic recheck", ErrReceiptInvalid)
	}
	tx, err := s.beginImmediate()
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	valid, err := validateReceiptObservationTx(tx, agent, taskID, obs)
	if err != nil || !valid {
		return false, err
	}
	t, _, err := scanTaskWithRawLinks(tx.QueryRow(taskSelect+` WHERE agent=? AND task_id=?`, agent, taskID))
	if err != nil {
		return false, err
	}
	now := s.clock().UTC()
	t.Timeline = append(t.Timeline, TimelineEntry{Day: now.Format("2006-01-02"), Owner: "router", Label: "receipt no longer valid: " + why.Error()})
	timeline, err := json.Marshal(t.Timeline)
	if err != nil {
		return false, err
	}
	res, err := tx.Exec(`UPDATE tasks SET status='pending',result_ref='',timeline=?,updated=?
		WHERE agent=? AND task_id=? AND row_identity=? AND status='done'
		AND lease_token='' AND lease_expires='' AND claimed_by='' AND thread_id=''`,
		string(timeline), now.Format(time.RFC3339), agent, taskID, obs.rowIdentity)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	if n != 1 {
		return false, nil
	}
	res, err = tx.Exec(`DELETE FROM state WHERE key=? AND value=?`, obs.key, obs.value)
	if err != nil {
		return false, err
	}
	n, err = res.RowsAffected()
	if err != nil {
		return false, err
	}
	if n != 1 {
		return false, nil
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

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
	receipts = "pr:owner/repo#N, ci:owner/repo#RUN@SHA40, tag:owner/repo@TAG or maat:RESERVATION-ID"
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
	re := map[string]*regexp.Regexp{"pr": rePR, "ci": reCI, "tag": reTag, "maat": reMaat}[kind]
	if re == nil {
		return bad("is not a receipt")
	}
	m := re.FindStringSubmatch(value)
	if m == nil {
		return bad("is not a receipt")
	}
	if kind == "maat" {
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
func (s *SQLiteStore) verifyReceipt(agent, raw string, now time.Time) (Receipt, error) {
	kind, value, err := ParseReceipt(raw)
	if err != nil {
		return Receipt{}, err
	}
	r := Receipt{Kind: kind, Value: value, Tier: "router-verified", VerifiedAt: now.UTC().Format(time.RFC3339)}
	if kind == "maat" {
		return r, s.verifyMaatReceipt(agent, value)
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

// githubVerifier checks receipts against the GitHub REST API with a read-only token.
type githubVerifier struct {
	token string
	base  string
	http  *http.Client
}

func newGitHubVerifier(token string) *githubVerifier {
	return &githubVerifier{token: strings.TrimSpace(token), base: "https://api.github.com", http: &http.Client{Timeout: 15 * time.Second}}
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

// onDefaultBranch: sha is the default branch head or an ancestor of it.
func (g *githubVerifier) onDefaultBranch(ctx context.Context, repo, sha string) error {
	var meta struct {
		DefaultBranch string `json:"default_branch"`
	}
	if err := g.get(ctx, "/repos/"+repo, &meta); err != nil {
		return err
	}
	var cmp struct {
		Status string `json:"status"`
	}
	if err := g.get(ctx, "/repos/"+repo+"/compare/"+url.PathEscape(meta.DefaultBranch)+"..."+sha, &cmp); err != nil {
		return err
	}
	// compare base...head: "behind"/"identical" means sha is already contained in base.
	if cmp.Status != "behind" && cmp.Status != "identical" {
		return fmt.Errorf("%w: %s is not on %s/%s (compare %s)", ErrReceiptInvalid, sha, repo, meta.DefaultBranch, cmp.Status)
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
		return g.onDefaultBranch(ctx, m[1], pr.MergeCommitSHA)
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
	return s.withdrawTask(agent, taskID, "", supersededBy, actor, reason, false)
}

// WithdrawTaskLease withdraws under the caller's live task fence. Unlike an
// owner completion, it never creates a completion receipt.
func (s *SQLiteStore) WithdrawTaskLease(agent, taskID, token, supersededBy, actor, reason string) error {
	if token == "" {
		return ErrLeaseInvalid
	}
	return s.withdrawTask(agent, taskID, token, supersededBy, actor, reason, true)
}

func (s *SQLiteStore) withdrawTask(agent, taskID, token, supersededBy, actor, reason string, fenced bool) error {
	return s.retryWrite(func() error {
		return s.withdrawTaskOnce(agent, taskID, token, supersededBy, actor, reason, fenced)
	})
}

func (s *SQLiteStore) withdrawTaskOnce(agent, taskID, token, supersededBy, actor, reason string, fenced bool) error {
	actor, reason, supersededBy = strings.TrimSpace(actor), strings.TrimSpace(reason), strings.TrimSpace(supersededBy)
	if actor == "" || reason == "" {
		return fmt.Errorf("%w: withdraw needs an actor and a reason", ErrReasonRequired)
	}
	toAgent, toTask, ok := strings.Cut(supersededBy, "/")
	if !ok || toAgent == "" || toTask == "" || (toAgent == agent && toTask == taskID) {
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
	keys := []taskKey{{agent, taskID}, {toAgent, toTask}}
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
	successor := rows[taskKey{toAgent, toTask}]
	if successor.Status == "withdrawn" || successor.Status == "canceled" {
		return fmt.Errorf("%w: superseding task %s is itself %s", ErrInvalidInput, supersededBy, successor.Status)
	}
	t := rows[taskKey{agent, taskID}]
	if terminalTaskStatus(t.Status) {
		return fmt.Errorf("%w: %s/%s is already %s", ErrNotFound, agent, taskID, t.Status)
	}
	now := s.clock().UTC()
	t.Timeline = append(t.Timeline, TimelineEntry{Day: now.Format("2006-01-02"), Owner: actor, Label: "withdrawn, superseded by " + supersededBy + ": " + reason})
	timeline, err := json.Marshal(t.Timeline)
	if err != nil {
		return err
	}
	// Read the clock after lock acquisition so waiting cannot extend a fence.
	nowS := now.Format(time.RFC3339)
	query := `UPDATE tasks SET status='withdrawn',result_ref=?,failure_reason=?,timeline=?,lease_token='',lease_expires='',claimed_by='',thread_id='',updated=? WHERE agent=? AND task_id=? AND status=?`
	args := []any{"superseded:" + supersededBy, reason, string(timeline), nowS, agent, taskID, t.Status}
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
		return fmt.Errorf("routerstore: withdraw %s/%s: %w", agent, taskID, err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		if fenced {
			return ErrLeaseInvalid
		}
		var holder, expires string
		if tx.QueryRow(`SELECT claimed_by,lease_expires FROM tasks WHERE agent=? AND task_id=? AND lease_token<>'' AND (lease_expires>? OR lease_expires>`+dbNow+`);`, agent, taskID, nowS).Scan(&holder, &expires) == nil {
			return fmt.Errorf("%w: %s/%s is leased to %q until %s; withdraw refused while a worker holds it", ErrLeaseHeld, agent, taskID, holder, expires)
		}
		return fmt.Errorf("%w: %s/%s changed while withdrawing; retry", ErrNotFound, agent, taskID)
	}
	return tx.Commit()
}

func (s *SQLiteStore) ownerTerminal(agent, taskID, actor, reason, status string) error {
	return s.retryWrite(func() error {
		return s.ownerTerminalOnce(agent, taskID, actor, reason, status)
	})
}

func (s *SQLiteStore) ownerTerminalOnce(agent, taskID, actor, reason, status string) error {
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
	if err := s.checkReceiptUniqueTx(tx, agent, taskID, r, reuseOK); err != nil {
		return err
	}
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if _, err = tx.Exec(`INSERT INTO state (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value=excluded.value;`, key, string(b)); err != nil {
		return fmt.Errorf("routerstore: record receipt: %w", err)
	}
	if tx.d.name == "sqlite" {
		// SQLite's store and database file share the same trust boundary. Bind
		// only inside the completion transaction, after its task and exact
		// verified receipt were written. Ordinary state writes clear binding.
		res, err := tx.Exec(`UPDATE receipt_check_generation SET bound_identity=(
			SELECT row_identity FROM tasks WHERE agent=? AND task_id=? AND status='done' AND result_ref=?
		) WHERE key=? AND generation<>'' AND EXISTS (SELECT 1 FROM state WHERE key=? AND value=?)
		AND EXISTS (SELECT 1 FROM tasks WHERE agent=? AND task_id=? AND status='done' AND result_ref=? AND row_identity<>'')`,
			agent, taskID, r.String(), key, key, string(b), agent, taskID, r.String())
		if err != nil {
			return fmt.Errorf("routerstore: bind completed receipt: %w", err)
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return fmt.Errorf("routerstore: bind completed receipt: expected one row, got %d: %v", n, err)
		}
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

// RecheckTaskReceipts re-verifies pr/ci/tag receipts last verified more than
// olderThan ago. Only a receipt now positively proven false reopens its task
// (to pending, with a timeline note). Unverifiable answers and bare 404s — run
// retention, token scope — are left alone: unknown is not invalid. Ma'at and
// checkReceiptUniqueTx applies Go receipt decoding while holding the shared
// receipt lock. The trusted PostgreSQL service must call it in the same
// transaction as bound completion.
func (s *SQLiteStore) checkReceiptUniqueTx(tx *txHandle, agent, taskID string, r Receipt, reuseOK bool) error {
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
	return nil
}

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
		if json.Unmarshal([]byte(r.value), &rc) != nil || rc.Tier != "router-verified" || rc.Kind == "maat" {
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
		obs, observeErr := s.observeBoundReceipt(agent, taskID)
		if observeErr != nil || obs.value != r.value {
			res.Error = "unverifiable (left done): receipt identity is unavailable or changed"
			if observeErr != nil {
				res.Error += ": " + observeErr.Error()
			}
			out = append(out, res)
			continue
		}
		fresh, verr := s.verifyReceipt(agent, rc.String(), now)
		switch {
		case verr == nil:
			// Keep the observed provenance, including shared-PR reason. Only
			// the successful verifier's timestamp may change.
			refreshed := rc
			refreshed.VerifiedAt = fresh.VerifiedAt
			ok, err := s.refreshObservedReceipt(agent, taskID, obs, refreshed)
			if err != nil {
				res.Error = "unverifiable (left done): " + err.Error()
			} else if !ok {
				res.Error = "unverifiable (left done): receipt changed during verification"
			}
		case errors.Is(verr, errReceiptNotFound) || !errors.Is(verr, ErrReceiptInvalid):
			res.Error = "unverifiable (left done): " + verr.Error()
		default:
			res.Error = verr.Error()
			reopened, err := s.reopenObservedReceipt(agent, taskID, obs, verr)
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
