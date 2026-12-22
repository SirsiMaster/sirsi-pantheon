package routerstore

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
)

// TaskStalledAfter is the single liveness threshold consumed by every ledger
// surface. Liveness is always derived and is never persisted.
const TaskStalledAfter = 4 * time.Hour

type TimelineEntry struct {
	Day   string  `json:"day"`
	Owner string  `json:"owner"`
	Hours float64 `json:"hours"`
	Label string  `json:"label"`
}

type TaskLink struct {
	Kind  string `json:"kind"`
	Label string `json:"label"`
	URL   string `json:"url"`
}

// Task is an agent's durable execution commitment. Router items are messages;
// tasks are the normalized registry that says who owns what and its state.
type Task struct {
	Agent            string          `json:"agent"`
	TaskID           string          `json:"task_id"`
	Subject          string          `json:"subject"`
	Status           string          `json:"status"`
	Phase            string          `json:"phase"`
	ResponsibleParty string          `json:"responsible_party"`
	BlockedBy        string          `json:"blocked_by"`
	Created          string          `json:"created"`
	Updated          string          `json:"updated"`
	Charter          *string         `json:"charter"`
	CommissionedAt   string          `json:"commissioned_at"`
	CommissionedBy   string          `json:"commissioned_by"`
	Outline          *string         `json:"outline"`
	Timeline         []TimelineEntry `json:"timeline"`
	Links            []TaskLink      `json:"links"`
	Liveness         string          `json:"liveness"`
	TestState        string          `json:"test_state"`
	Stage            string          `json:"stage"`
	TokensConsumed   int64           `json:"tokens_consumed"`
	DurationSeconds  int64           `json:"duration_seconds"`
	ResultRef        string          `json:"result_ref,omitempty"`
}

var ErrTaskExists = errors.New("routerstore: task already exists")

func validTaskStatus(status string) bool {
	switch status {
	case "pending", "in-progress", "blocked", "done", "canceled", "withdrawn":
		return true
	}
	return false
}

// terminalTaskStatus: done (verified receipt), canceled (owner, with reason) or
// withdrawn (the lane, naming the task that supersedes it). None is reachable
// through AddTask or UpdateTask.
func terminalTaskStatus(status string) bool {
	return status == "done" || status == "canceled" || status == "withdrawn"
}

// IsTerminalTaskStatus is the one terminal list for every open/closed count outside this package. A reader that
// tests only "done" counts canceled and withdrawn tasks as open work.
func IsTerminalTaskStatus(status string) bool { return terminalTaskStatus(status) }

func validTestState(state string) bool {
	switch state {
	case "untested", "tested", "passed", "failed":
		return true
	}
	return false
}

var stageRank = map[string]int{"spec": 0, "build": 1, "review": 2, "verify": 3, "shipped": 4}

func validLinkKind(kind string) bool {
	switch kind {
	case "canon", "repo", "pr", "owner-instruction", "evidence":
		return true
	}
	return false
}

func validateTask(t Task) error {
	if strings.TrimSpace(t.Agent) == "" || strings.TrimSpace(t.TaskID) == "" || strings.TrimSpace(t.Subject) == "" {
		return fmt.Errorf("%w: routerstore: task agent, task-id, and subject are required", ErrInvalidInput)
	}
	if !validTaskStatus(t.Status) {
		return fmt.Errorf("%w: routerstore: invalid task status %q (want pending, in-progress, blocked, done, canceled or withdrawn)", ErrInvalidInput, t.Status)
	}
	if strings.TrimSpace(t.ResponsibleParty) == "" {
		return fmt.Errorf("%w: routerstore: task responsible-party is required", ErrInvalidInput)
	}
	if !validTestState(t.TestState) {
		return fmt.Errorf("%w: routerstore: invalid test-state %q", ErrInvalidInput, t.TestState)
	}
	if _, ok := stageRank[t.Stage]; !ok {
		return fmt.Errorf("%w: routerstore: invalid stage %q", ErrInvalidInput, t.Stage)
	}
	if t.TokensConsumed < 0 || t.DurationSeconds < 0 {
		return fmt.Errorf("%w: routerstore: task accounting values cannot be negative", ErrInvalidInput)
	}
	if _, err := time.Parse(time.RFC3339, t.CommissionedAt); err != nil {
		return fmt.Errorf("%w: routerstore: commissioned-at must be RFC3339 UTC: %w", ErrInvalidInput, err)
	}
	for i, entry := range t.Timeline {
		if strings.TrimSpace(entry.Day) == "" || strings.TrimSpace(entry.Owner) == "" || strings.TrimSpace(entry.Label) == "" || entry.Hours < 0 || math.IsNaN(entry.Hours) || math.IsInf(entry.Hours, 0) {
			return fmt.Errorf("%w: routerstore: invalid timeline entry %d", ErrInvalidInput, i)
		}
	}
	hasEvidence := false
	for i, link := range t.Links {
		if !validLinkKind(link.Kind) || strings.TrimSpace(link.Label) == "" || strings.TrimSpace(link.URL) == "" {
			return fmt.Errorf("%w: routerstore: invalid task link %d", ErrInvalidInput, i)
		}
		hasEvidence = hasEvidence || link.Kind == "evidence"
	}
	if t.TestState == "passed" && !hasEvidence {
		// Name the required KIND, not just "an evidence link". Callers who have
		// already attached a pr:/repo:/canon: link read the old wording as "the
		// gate is broken" — two agents independently recorded it as unsatisfiable
		// and adopted "close without test-state" as the workaround, which discards
		// the completion signal this gate exists to preserve.
		return fmt.Errorf("%w: routerstore: test-state passed requires a link of kind %q, but none of the %d attached link(s) has that kind (kinds present: %s); attach one with --link 'evidence:<label>:<url>'",
			ErrInvalidInput, "evidence", len(t.Links), linkKindsPresent(t.Links))
	}
	return nil
}

// linkKindsPresent renders the distinct kinds already attached to a task, so a
// rejected evidence gate can show the caller what they actually have rather
// than only what they lack. Returns "none" for a task with no links.
func linkKindsPresent(links []TaskLink) string {
	if len(links) == 0 {
		return "none"
	}
	seen := make(map[string]bool, len(links))
	kinds := make([]string, 0, len(links))
	for _, l := range links {
		if !seen[l.Kind] {
			seen[l.Kind] = true
			kinds = append(kinds, l.Kind)
		}
	}
	return strings.Join(kinds, ", ")
}

func deriveTaskLiveness(t Task, now time.Time) string {
	if strings.TrimSpace(t.BlockedBy) != "" {
		return "blocked"
	}
	updated, err := time.Parse(time.RFC3339, t.Updated)
	if err != nil {
		return "unknown"
	}
	age := now.Sub(updated)
	if t.Status == "in-progress" && age < TaskStalledAfter {
		return "active"
	}
	if (t.Status == "pending" || t.Status == "in-progress") && age >= TaskStalledAfter {
		return "stalled"
	}
	return "unknown"
}

func (s *SQLiteStore) AddTask(t Task) error { return s.insertTask(s.exec, t) }

// insertTask is AddTask over any executor, so ConvertItemToTask can run it inside its transaction.
func (s *SQLiteStore) insertTask(exec func(string, ...any) (sql.Result, error), t Task) error {
	if t.Status == "" {
		t.Status = "pending"
	}
	if t.ResponsibleParty == "" {
		t.ResponsibleParty = "self"
	}
	if t.TestState == "" {
		t.TestState = "untested"
	}
	if t.Stage == "" {
		t.Stage = "spec"
	}
	if t.Timeline == nil {
		t.Timeline = []TimelineEntry{}
	}
	if t.Links == nil {
		t.Links = []TaskLink{}
	}
	now := s.clock().UTC().Format(time.RFC3339)
	if t.Created == "" {
		t.Created = now
	}
	if t.Updated == "" {
		t.Updated = now
	}
	if t.CommissionedAt == "" {
		t.CommissionedAt = t.Created
	}
	if t.CommissionedBy == "" {
		t.CommissionedBy = t.Agent
	}
	if err := validateTask(t); err != nil {
		return err
	}
	if terminalTaskStatus(t.Status) {
		return fmt.Errorf("%w: routerstore: a task cannot be created %s; done needs a verified receipt (task complete) and cancel is owner-only", ErrInvalidInput, t.Status)
	}
	timeline, err := json.Marshal(t.Timeline)
	if err != nil {
		return fmt.Errorf("routerstore: encode timeline: %w", err)
	}
	links, err := json.Marshal(t.Links)
	if err != nil {
		return fmt.Errorf("routerstore: encode links: %w", err)
	}
	_, err = exec(`INSERT INTO tasks(agent,task_id,subject,status,phase,responsible_party,blocked_by,created,updated,charter,commissioned_at,commissioned_by,outline,timeline,links,test_state,stage,tokens_consumed,duration_seconds) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?);`,
		t.Agent, t.TaskID, strings.TrimSpace(t.Subject), t.Status, strings.TrimSpace(t.Phase), t.ResponsibleParty, strings.TrimSpace(t.BlockedBy), t.Created, t.Updated, t.Charter, t.CommissionedAt, t.CommissionedBy, t.Outline, string(timeline), string(links), t.TestState, t.Stage, t.TokensConsumed, t.DurationSeconds)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			return ErrTaskExists
		}
		return fmt.Errorf("routerstore: AddTask %s/%s: %w", t.Agent, t.TaskID, err)
	}
	return nil
}

type TaskUpdate struct {
	Subject, Status, Phase, ResponsibleParty, BlockedBy string
	BlockedBySet                                        bool
	Charter, Outline                                    string
	CharterSet, OutlineSet                              bool
	Timeline                                            []TimelineEntry
	TimelineSet                                         bool
	Links                                               []TaskLink
	TestState, Stage                                    string
	AddTokens, AddSeconds                               int64
}

func mergeLinks(existing, added []TaskLink) []TaskLink {
	out := append([]TaskLink(nil), existing...)
	seen := make(map[string]bool, len(out))
	for _, link := range out {
		seen[link.URL] = true
	}
	for _, link := range added {
		if !seen[link.URL] {
			out = append(out, link)
			seen[link.URL] = true
		}
	}
	return out
}

func hasOwnerInstruction(links []TaskLink) bool {
	for _, link := range links {
		if link.Kind == "owner-instruction" {
			return true
		}
	}
	return false
}

// taskLeaseSnapshot reads lease_token and whether that lease is still live
// (unexpired) for one row, without exposing either through the public Task
// type — lease_token is a capability, never safe to round-trip through the
// JSON API that Task backs.
func (s *SQLiteStore) taskLeaseSnapshot(agent, taskID string) (token, leaseExpires string, live bool, err error) {
	if err := s.db.QueryRow(`SELECT lease_token, lease_expires FROM tasks WHERE agent=? AND task_id=?;`, agent, taskID).Scan(&token, &leaseExpires); err != nil {
		return "", "", false, fmt.Errorf("routerstore: read task lease state: %w", err)
	}
	if token == "" {
		return "", leaseExpires, false, nil
	}
	if leaseExpires == "" {
		return token, leaseExpires, true, nil
	}
	expires, parseErr := time.Parse(time.RFC3339, leaseExpires)
	if parseErr != nil {
		return token, leaseExpires, true, nil // malformed expiry: treat conservatively as live
	}
	return token, leaseExpires, expires.After(s.clock().UTC()), nil
}

var errTaskLinksChanged = errors.New("routerstore: task links changed since read")

func (s *SQLiteStore) UpdateTask(agent, taskID string, u TaskUpdate) (Task, error) {
	// Existing clients send the same TaskUpdate. Only a reference-only lost CAS
	// is retried internally, deriving a fresh merge each time. Failed attempts
	// never increment accounting; status/ownership conflicts still refuse.
	for attempt := 0; attempt < 4; attempt++ {
		t, err := s.updateTaskOnce(agent, taskID, u)
		if !errors.Is(err, errTaskLinksChanged) {
			return t, err
		}
	}
	return Task{}, fmt.Errorf("routerstore: UpdateTask %s/%s: %w (reference contention after bounded remerge)", agent, taskID, ErrConcurrentTaskUpdate)
}

func (s *SQLiteStore) updateTaskOnce(agent, taskID string, u TaskUpdate) (Task, error) {
	if u.AddTokens < 0 || u.AddSeconds < 0 {
		return Task{}, fmt.Errorf("%w: routerstore: accounting increments cannot be negative", ErrInvalidInput)
	}
	t, observedLinks, err := s.taskWithRawLinks(agent, taskID)
	if err != nil {
		return Task{}, err
	}
	// Status observed at read time. Every decision below — including whether the
	// row may legally shed lease ownership — is derived from this value, so the
	// write must refuse to land if it changed underneath us (see the CAS guard).
	observedStatus := t.Status
	observedLeaseToken, observedLeaseExpires, leaseLive, err := s.taskLeaseSnapshot(agent, taskID)
	if err != nil {
		return Task{}, err
	}
	if afterTaskReadHook != nil {
		afterTaskReadHook()
	}
	// Clearing the reason on a blocked row means "runnable": claim only reads
	// status pending/in-progress, so a blocked row with no reason is stranded
	// silently. An explicit status wins. blocked->pending is the same relabel
	// --status pending already performs without a lease.
	if u.BlockedBySet && strings.TrimSpace(u.BlockedBy) == "" && u.Status == "" && t.Status == "blocked" {
		u.Status = "pending"
	}
	// A terminal task (done/canceled/withdrawn) cannot be moved out of terminal by
	// status or blocked_by: with the lease cleared there is no lease-free way back,
	// and clearing blocked_by would make it claimable as a second attempt.
	if terminalTaskStatus(t.Status) && ((u.Status != "" && u.Status != t.Status) || u.BlockedBySet) {
		return Task{}, fmt.Errorf("%w: routerstore: task is %s (receipt %s); terminal tasks cannot be re-blocked. Use 'router task recheck-receipts' if the receipt is wrong, or add a new task.", ErrInvalidInput, t.Status, t.ResultRef)
	}
	if u.Status != "" && u.Status != t.Status {
		// Claiming (->in-progress) or completing (->done) real work must always
		// go through ClaimTask/CompleteTaskLease, never this generic path.
		// Leaving in-progress for a non-executable status (blocked, pending) is
		// an administrative relabel, not work: it only needs fencing while a
		// lease is actually LIVE, i.e. a worker could be holding real work right
		// now. A task stuck "in-progress" with no lease or an expired one is not
		// held by anyone — refusing to relabel it leaves a correctly-blocked
		// task's status permanently wrong (rs-43).
		if terminalTaskStatus(u.Status) || u.Status == "in-progress" || (t.Status == "in-progress" && leaseLive) {
			return Task{}, fmt.Errorf("%w: routerstore: executable task transition %q -> %q requires a fenced task lease", ErrInvalidInput, t.Status, u.Status)
		}
	}
	oldStage, oldSubject, oldCharter := t.Stage, t.Subject, t.Charter
	if u.Subject != "" {
		t.Subject = u.Subject
	}
	if u.Status != "" {
		t.Status = u.Status
	}
	if u.Phase != "" {
		t.Phase = u.Phase
	}
	if u.ResponsibleParty != "" {
		t.ResponsibleParty = u.ResponsibleParty
	}
	if u.BlockedBySet {
		t.BlockedBy = strings.TrimSpace(u.BlockedBy)
	}
	if u.CharterSet {
		value := u.Charter
		t.Charter = &value
	}
	if u.OutlineSet {
		value := u.Outline
		t.Outline = &value
	}
	if u.TimelineSet {
		t.Timeline = u.Timeline
	}
	for i, link := range u.Links {
		if !validLinkKind(link.Kind) || strings.TrimSpace(link.Label) == "" || strings.TrimSpace(link.URL) == "" {
			return Task{}, fmt.Errorf("%w: routerstore: invalid task link %d", ErrInvalidInput, i)
		}
	}
	t.Links = mergeLinks(t.Links, u.Links)
	if u.TestState != "" {
		t.TestState = u.TestState
	}
	if u.Stage != "" {
		t.Stage = u.Stage
	}
	if stageRank[t.Stage] < stageRank[oldStage] && (strings.TrimSpace(u.Subject) == "" || strings.TrimSpace(u.Subject) == strings.TrimSpace(oldSubject)) {
		return Task{}, fmt.Errorf("%w: routerstore: stage regression requires a replacement subject stating why", ErrInvalidInput)
	}
	if u.CharterSet && oldCharter != nil && *oldCharter != u.Charter && !hasOwnerInstruction(u.Links) {
		return Task{}, fmt.Errorf("%w: routerstore: charter amendment requires an owner-instruction link", ErrInvalidInput)
	}
	t.TokensConsumed += u.AddTokens
	t.DurationSeconds += u.AddSeconds
	if validationErr := validateTask(t); validationErr != nil {
		return Task{}, validationErr
	}
	t.Updated = s.clock().UTC().Format(time.RFC3339)
	timeline, err := json.Marshal(t.Timeline)
	if err != nil {
		return Task{}, fmt.Errorf("routerstore: encode timeline: %w", err)
	}
	links, err := json.Marshal(t.Links)
	if err != nil {
		return Task{}, fmt.Errorf("routerstore: encode links: %w", err)
	}
	// Only an in-progress row may hold a lease. Enforce that at the write
	// boundary rather than trusting callers: a row left non-active while still
	// carrying lease ownership is excluded from both lease reclaim and
	// claimableTaskPredicate, making it permanently unclaimable. ClaimTask also
	// repairs already-poisoned rows; this stops new ones being created.
	leaseClear := ""
	if t.Status != "in-progress" {
		leaseClear = `,lease_token='',lease_expires='',claimed_by='',thread_id=''`
	}
	// Compare-and-swap on the observed status. Read and write are separate
	// statements, so a concurrent ClaimTask can install a valid fenced lease and
	// flip the row to in-progress in between. Without this guard the write would
	// land a stale status AND — because leaseClear was decided from the stale
	// read — strip the newly valid ownership fields, silently un-fencing live
	// work. That is a worse failure than the poison this clearing exists to
	// prevent, so the update refuses rather than clobbers.
	//
	// The relabel-out-of-in-progress path above is only reachable when the
	// observed lease was not live; also pin the write to the exact observed
	// lease_token so a ClaimTask that installs a brand-new live lease in the
	// gap between that read and this write loses the CAS (0 rows) and errors,
	// instead of this write silently clobbering the new owner's lease.
	whereExtra := ""
	args := []any{t.Subject, t.Status, t.Phase, t.ResponsibleParty, t.BlockedBy, t.Updated, t.Charter, t.Outline, string(timeline), string(links), t.TestState, t.Stage, u.AddTokens, u.AddSeconds, agent, taskID, observedStatus, observedLinks}
	if observedStatus == "in-progress" && t.Status != observedStatus {
		// A renewal keeps its token but changes expiry: do not clear a lease
		// renewed after this read merely because the old expiry had elapsed.
		whereExtra = ` AND lease_token=? AND lease_expires=?`
		args = append(args, observedLeaseToken, observedLeaseExpires)
	}
	res, err := s.exec(`UPDATE tasks SET subject=?,status=?,phase=?,responsible_party=?,blocked_by=?,updated=?,charter=?,outline=?,timeline=?,links=?,test_state=?,stage=?,tokens_consumed=tokens_consumed+?,duration_seconds=duration_seconds+?`+leaseClear+` WHERE agent=? AND task_id=? AND status=? AND links=?`+whereExtra+`;`,
		args...)
	if err != nil {
		return Task{}, fmt.Errorf("routerstore: UpdateTask %s/%s: %w", agent, taskID, err)
	}
	if n, rowsErr := res.RowsAffected(); rowsErr == nil && n == 0 {
		var currentStatus, currentLinks, currentToken, currentExpires string
		readErr := s.db.QueryRow(`SELECT status,links,lease_token,lease_expires FROM tasks WHERE agent=? AND task_id=?`, agent, taskID).Scan(&currentStatus, &currentLinks, &currentToken, &currentExpires)
		if readErr == nil && currentStatus == observedStatus && currentToken == observedLeaseToken && currentExpires == observedLeaseExpires && currentLinks != observedLinks {
			return Task{}, errTaskLinksChanged
		}
		return Task{}, fmt.Errorf("routerstore: UpdateTask %s/%s: %w (status changed from %q since read)", agent, taskID, ErrConcurrentTaskUpdate, observedStatus)
	}
	return s.GetTask(agent, taskID)
}

const taskSelect = `SELECT agent,task_id,subject,status,phase,responsible_party,blocked_by,created,updated,charter,commissioned_at,commissioned_by,outline,timeline,links,test_state,stage,tokens_consumed,duration_seconds,result_ref FROM tasks`

func scanTask(scanner interface{ Scan(...any) error }) (Task, error) {
	t, _, err := scanTaskWithRawLinks(scanner)
	return t, err
}

func scanTaskWithRawLinks(scanner interface{ Scan(...any) error }) (Task, string, error) {
	var t Task
	var charter, outline sql.NullString
	var timeline, links string
	err := scanner.Scan(&t.Agent, &t.TaskID, &t.Subject, &t.Status, &t.Phase, &t.ResponsibleParty, &t.BlockedBy, &t.Created, &t.Updated, &charter, &t.CommissionedAt, &t.CommissionedBy, &outline, &timeline, &links, &t.TestState, &t.Stage, &t.TokensConsumed, &t.DurationSeconds, &t.ResultRef)
	if err != nil {
		return Task{}, "", err
	}
	if charter.Valid {
		t.Charter = &charter.String
	}
	if outline.Valid {
		t.Outline = &outline.String
	}
	if err := json.Unmarshal([]byte(timeline), &t.Timeline); err != nil {
		return Task{}, "", fmt.Errorf("decode timeline: %w", err)
	}
	if err := json.Unmarshal([]byte(links), &t.Links); err != nil {
		return Task{}, "", fmt.Errorf("decode links: %w", err)
	}
	if t.Timeline == nil {
		t.Timeline = []TimelineEntry{}
	}
	if t.Links == nil {
		t.Links = []TaskLink{}
	}
	return t, links, nil
}

func (s *SQLiteStore) GetTask(agent, taskID string) (Task, error) {
	t, _, err := s.taskWithRawLinks(agent, taskID)
	return t, err
}

// Decoded values and raw links MUST come from one SELECT. A later raw read
// could pair old decoded links with a new CAS baseline and resurrect old URIs.
func (s *SQLiteStore) taskWithRawLinks(agent, taskID string) (Task, string, error) {
	t, rawLinks, err := scanTaskWithRawLinks(s.db.QueryRow(taskSelect+` WHERE agent=? AND task_id=?;`, agent, taskID))
	if errors.Is(err, sql.ErrNoRows) {
		return Task{}, "", ErrNotFound
	}
	if err != nil {
		return Task{}, "", fmt.Errorf("routerstore: GetTask %s/%s: %w", agent, taskID, err)
	}
	t.Liveness = deriveTaskLiveness(t, s.clock().UTC())
	return t, rawLinks, nil
}

func (s *SQLiteStore) ListTasks(agent string) ([]Task, error) {
	query := taskSelect
	var rows *sql.Rows
	var err error
	if strings.TrimSpace(agent) == "" {
		rows, err = s.db.Query(query + ` ORDER BY agent,created,task_id;`)
	} else {
		rows, err = s.db.Query(query+` WHERE agent=? ORDER BY created,task_id;`, agent)
	}
	return s.scanTaskRows("ListTasks", rows, err)
}

// ListOpenTasks is ListTasks("") without the terminal rows (done, canceled, withdrawn), in the same
// order. Fleet-wide readers that only count live work (the Horus lane-escalation pass) used to read
// the whole ledger, terminal history included (~22 MB per call over the relay).
func (s *SQLiteStore) ListOpenTasks() ([]Task, error) {
	rows, err := s.db.Query(taskSelect + ` WHERE status NOT IN ('done','canceled','withdrawn') ORDER BY agent,created,task_id;`)
	return s.scanTaskRows("ListOpenTasks", rows, err)
}

func (s *SQLiteStore) scanTaskRows(op string, rows *sql.Rows, err error) ([]Task, error) {
	if err != nil {
		return nil, fmt.Errorf("routerstore: %s: %w", op, err)
	}
	defer rows.Close()
	out := []Task{}
	for rows.Next() {
		t, scanErr := scanTask(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("routerstore: ListTasks scan: %w", scanErr)
		}
		t.Liveness = deriveTaskLiveness(t, s.clock().UTC())
		out = append(out, t)
	}
	return out, rows.Err()
}
