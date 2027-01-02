package routerstore

// Lane-scoped host tokens (schema v25). A token with a scope may mint sessions for, and act as, ONLY the
// listed agents, through a deny-by-default lane API: any store method not named in laneAPI is refused, so
// a new method is closed to scoped tokens until someone decides what scoping means for it.
//
// Why: a host token is a host-wide credential and the agent id is client-supplied, so a token placed in a
// cloud sandbox could otherwise act as ANY lane (including ra), send as any sender, and read the whole
// ledger (ListAll, Get). A scoped token confines a cloud lane to its own identity: it may send to anyone
// (messaging is the point), read and work only what is addressed to it, and see only items it is a party to.

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
)

// ErrLaneScope: a scoped token tried something outside its lane.
var ErrLaneScope = errors.New("routerstore: lane scope: this token is confined to its listed agents")

// laneRule says which arguments of a method must be inside the token's scope.
type laneRule struct {
	agents []int // positions in the decoded arg list (context.Context included) whose string value must be an in-scope agent
	item   int   // position of an item id the caller must be a party to; -1 = none
	toOnly bool  // with item: the caller must be the RECIPIENT (work on it), not merely the sender
	custom func(scope map[string]bool, s *server, in []reflect.Value) error
}

var noItem = -1

// laneAPI is the complete set of methods a scoped token may call. Everything else is refused.
var laneAPI = map[string]laneRule{
	"ObserveSessionThread": {item: noItem},
	"LaneClaimBarrier":     {item: noItem},
	// Exact finite role/session/token binding is additionally mandatory inside
	// DesktopSleep. This entry grants no role and exposes no management method.
	"DesktopSleep": {item: noItem},
	// This typed operation validates a separately bootstrap-approved finite
	// manifest using its server-derived actor. It grants no generic foreign read.
	"ReconcileMailboxNotice": {item: noItem},
	// Nested manifest ownership is additionally enforced by the operation for
	// every token class, including operator tokens; this grants no foreign rows.
	"RelocateTaskEvidence": {item: noItem},
	// Nested own-lane identity and fresh principal enforced inside for EVERY
	// token class. No foreign operator override or generic lifecycle grant.
	"ResumeTaskClaim": {item: noItem},
	// identity and registration
	"MintSession":              {agents: []int{1}, item: noItem},
	"MintSessionForThread":     {agents: []int{1}, item: noItem},
	"RegisterAgent":            {agents: []int{0}, item: noItem},
	"Heartbeat":                {agents: []int{0}, item: noItem},
	"ThreadBinding":            {item: noItem},
	"ListThreads":              {item: noItem},
	"ScanRetirementReceiptIDs": {agents: []int{1}, item: noItem},
	"ListNonTerminalThreads":   {item: noItem},
	"ListThreadsSince":         {item: noItem},
	"GetThreadRecord":          {item: noItem}, // actual returned row is scope-checked before serialization
	"ListAgents":               {item: noItem},
	"GetAgent":                 {item: noItem},
	"OperationalAgents":        {item: noItem},
	"LedgerSchemaVersion":      {item: noItem}, // read-only constant of the service: the app-update schema-ceiling gate
	"ClassifyLane":             {item: noItem}, // read-only liveness of any lane: needed to see where a send will land
	"ClassifyLanes":            {item: noItem}, // batched ClassifyLane: same read, one call
	"RecipientLoad":            {item: noItem}, // read-only backlog counts of any lane: the sender's warn band
	"UpsertThreadCAS":          {item: noItem, custom: threadRecordsInScope},
	"UpsertThreads":            {item: noItem, custom: threadRecordsInScope},
	"ResumeThreadCAS":          {item: noItem, custom: threadRecordsInScope},
	"DeleteThreadCAS":          {item: noItem, custom: deleteThreadInScope},
	// messaging: send to anyone, read and work only what is yours
	"Send":        {agents: []int{0}, item: noItem},
	"SendGuarded": {item: noItem, custom: sendReqInScope},
	"Inbox":       {agents: []int{0}, item: noItem},
	"Get":         {item: 0},
	"Render":      {item: 0},
	"AckItem":     {item: 0, toOnly: true},
	"CloseItem":   {item: 0, toOnly: true},
	// Convert only an item addressed to you, onto your own ledger. A fabric-wide @ledger-editor
	// capability (board PR) is meant to bypass this rule for ConvertItemToTask; until it lands, no token does.
	"ConvertItemToTask": {agents: []int{1}, item: 0, toOnly: true},
	"ClaimItem":         {agents: []int{0}, item: 1, toOnly: true},
	"ClaimNext":         {agents: []int{0}, item: noItem},
	"Complete":          {item: 0, toOnly: true},
	"Fail":              {item: 0, toOnly: true},
	"Block":             {item: 0, toOnly: true},
	"StartWork":         {item: 0, toOnly: true},
	"RenewLease":        {item: 0, toOnly: true},
	"VerifyLease":       {item: 0, toOnly: true},
	"SetBlockedBy":      {item: 0, toOnly: true},
	"ReassignItem":      {agents: []int{1}, item: 0, toOnly: true},
	// waiting and nudging
	"Wait":         {agents: []int{1}, item: noItem},
	"ListenNotify": {agents: []int{1}, item: noItem},
	"NotifyAgent":  {item: noItem}, // a wake nudge for any recipient
	"NotifyPath":   {item: noItem},
	// the lane's own task registry
	"AddTask":               {item: noItem, custom: taskAgentInScope},
	"GetTask":               {agents: []int{0}, item: noItem},
	"ListTasks":             {agents: []int{0}, item: noItem},
	"ClaimTask":             {agents: []int{0}, item: noItem},
	"ClaimNextTask":         {agents: []int{0}, item: noItem},
	"CompleteTaskLease":     {agents: []int{0}, item: noItem},
	"TaskYieldCapabilities": {agents: []int{0}, item: noItem},
	"YieldTaskLease":        {agents: []int{0}, item: noItem},
	"ReleaseTaskLease":      {agents: []int{0}, item: noItem},
	"RenewTaskLease":        {agents: []int{0}, item: noItem},
	"UpdateTask":            {agents: []int{0}, item: noItem},
	"WithdrawTask":          {agents: []int{0}, item: noItem},
	"WithdrawTaskLease":     {agents: []int{0}, item: noItem},
	"LaneCancelTask":        {agents: []int{0}, item: noItem},
	"LaneCancelTaskLease":   {agents: []int{0}, item: noItem},
	"ResetTaskAttempts":     {agents: []int{0}, item: noItem},
	"TaskEligibility":       {agents: []int{0}, item: noItem},
	"TaskLeaseEventsSince":  {agents: []int{0}, item: noItem},
	"VerifyCompletion":      {agents: []int{0}, item: noItem},
	"RunnableFor":           {agents: []int{0}, item: noItem},
	// The successor may absorb or reverse only aliases the service registry maps to it.
	"TransferAliasTasks": {agents: []int{1}, item: noItem},
	"ReverseAliasTasks":  {agents: []int{1}, item: noItem},
}

// ObserverScope is a reserved scope entry (no agent id starts with "@"). A token whose scope includes it is a
// read-only observer — the hosted router board: it may read the whole ledger through observerReads, and may
// register and heartbeat only its own listed agent's thread (the Rule of Ra applies to it like any thread).
// Every other method is refused, including the lane API's messaging and work verbs for its own agent.
const ObserverScope = "@observer"

// Observer data contract (SSA PR #1310 review, 20261102-050808). The board is the owner's console for sirsi.ai
// accounts behind IAP, so it sees the work: item titles, senders, recipients, types, ages and instructions, and
// task subjects and status — that drill-down is what the owner asked for. It never sees a thread's continuation
// or session state: ListThreads returns each row projected to observerThreadKeys, exactly the fields lane
// verdicts read (router.PingLane, betterWorker), so suspend payloads (ResumePrompt, OwnedOpenItems, ThothRef),
// current item, last error, repo, session id and process identity stay on the Macs.
var observerThreadKeys = []string{
	"thread_id", "agent_id", "surface", "status", "started_at", "last_seen_at", "watches",
	"wake_mechanism", "consumer_capable", "lane", "host", "machine_id",
}

// observerThreadView projects one thread row to the observer contract. A payload that does not decode is
// dropped to "{}" rather than passed through: an unreadable row must never leak by failing to parse.
func observerThreadView(r ThreadRecord) ThreadRecord {
	var full map[string]json.RawMessage
	kept := map[string]json.RawMessage{}
	if json.Unmarshal(r.Payload, &full) == nil {
		for _, k := range observerThreadKeys {
			if v, ok := full[k]; ok {
				kept[k] = v
			}
		}
	}
	r.Payload, _ = json.Marshal(kept)
	return r
}

// observerReads are the whole-ledger reads an observer may make, regardless of agent. Each is a read: adding a
// method here grants every observer token a view of it, so a new entry needs the same review as laneAPI.
var observerReads = map[string]bool{
	"ClassifyLane": true, "ClassifyLanes": true, "ListThreads": true, "ListNonTerminalThreads": true, "ListActive": true, "CountClosed": true,
	"OperationalAgents": true, "ListTasks": true, "ListOpenTasks": true, "Inbox": true, // ListOpenTasks is a subset of ListTasks("")
}

// observerOwnThread are the lane-API methods an observer keeps, for its own agent only: identity and thread
// registration, so it can satisfy the Rule of Ra. Their laneAPI rules still apply.
var observerOwnThread = map[string]bool{
	"MintSession": true, "MintSessionForThread": true, "RegisterAgent": true, "Heartbeat": true,
	"ThreadBinding": true, "GetThreadRecord": true, "UpsertThreadCAS": true, "UpsertThreads": true,
	"ResumeThreadCAS": true,
}

// LedgerEditorScope is the second reserved capability (owner decision 2026-11-02, "full ledger edit"): the
// hosted board edits the ledger on behalf of the signed-in sirsi.ai account. It permits exactly ledgerEdits,
// on any agent's items and tasks, and nothing else — never Send, thread control for another lane, token or
// session administration, or deletion. Like ObserverScope it is a capability, never an identity. The board
// records its actor ("board:<email>") in each result, reason or timeline entry it writes.
const LedgerEditorScope = "@ledger-editor"

// ledgerEdits are the ledger mutations (and the reads they need) a ledger editor may make fabric-wide.
// ConvertItemToTask is the atomic item→task RPC; it is allowed here so the capability covers it the moment
// the store serves it. Adding a method here grants every editor token that write on every lane.
//
// Task leases (ClaimTask/Renew/Release/CompleteTaskLease) are deliberately absent: a lease is bound to the
// claiming agent's own authenticated thread (serve.go task-claim binding), so an editor claiming another
// lane's task would be impersonating that lane. UpdateTask likewise still refuses in-progress/done without
// a fenced lease; the editor relabels (pending/blocked), reassigns and rewrites, it does not execute.
//
// CompleteTaskByOwner/CancelTask are the owner's sign-off and cancel; serve.go additionally refuses them to
// every token without this capability, scoped or not, and to any actor that is not board:<email>.
var ledgerEdits = map[string]bool{
	"Get": true, "GetTask": true, "CloseItem": true, "ReassignItem": true, "ConvertItemToTask": true,
	"AddTask": true, "UpdateTask": true, "CompleteTaskByOwner": true, "CancelTask": true,
}

// splitCapabilities separates the reserved capability markers from a token's agent scope. A marker is a
// capability, never an identity: the returned scope never contains one, so nothing may mint, register or act
// as "@observer" or "@ledger-editor".
func splitCapabilities(scope map[string]bool) (agents map[string]bool, observer, editor bool) {
	observer, editor = scope[ObserverScope], scope[LedgerEditorScope]
	if !observer && !editor {
		return scope, false, false
	}
	agents = make(map[string]bool, len(scope))
	for a := range scope {
		if a != ObserverScope && a != LedgerEditorScope {
			agents[a] = true
		}
	}
	return agents, observer, editor
}

// laneScope returns nil when the call is inside the token's scope, ErrLaneScope otherwise.
func (s *server) laneScope(scope map[string]bool, observer, editor bool, sess Session, name string, in []reflect.Value) error {
	if editor && ledgerEdits[name] {
		if sess.Agent != "" && !scope[sess.Agent] {
			return fmt.Errorf("%w: session agent %q is outside the token's scope", ErrLaneScope, sess.Agent)
		}
		return nil
	}
	// A capability token is confined to its capabilities: ledgerEdits (editor), observerReads (observer), and
	// its own agent's thread registration. It never falls through to the lane API's messaging or work verbs,
	// so an editor-only token cannot Send even as its own listed agent.
	if observer || editor {
		if sess.Agent != "" && !scope[sess.Agent] {
			return fmt.Errorf("%w: session agent %q is outside the token's scope", ErrLaneScope, sess.Agent)
		}
		if observer && observerReads[name] {
			return nil
		}
		if !observerOwnThread[name] {
			return fmt.Errorf("%w: %s is not permitted for an observer or ledger-editor token", ErrLaneScope, name)
		}
	}
	rule, ok := laneAPI[name]
	if !ok {
		return fmt.Errorf("%w: %s is not part of the lane API", ErrLaneScope, name)
	}
	if sess.Agent != "" && !scope[sess.Agent] {
		return fmt.Errorf("%w: session agent %q is outside the token's scope", ErrLaneScope, sess.Agent)
	}
	for _, i := range rule.agents {
		if i >= len(in) {
			return fmt.Errorf("%w: %s: missing agent argument", ErrLaneScope, name)
		}
		if a := in[i].String(); !scope[a] {
			return fmt.Errorf("%w: %s as %q", ErrLaneScope, name, a)
		}
	}
	if rule.item >= 0 {
		if rule.item >= len(in) {
			return fmt.Errorf("%w: %s: missing item argument", ErrLaneScope, name)
		}
		// One error for "no such item" and "not yours", so a scoped token cannot probe which ids exist.
		it, err := s.store.Get(in[rule.item].String())
		if err != nil {
			return fmt.Errorf("%w: item not visible to this token", ErrLaneScope)
		}
		if !scope[it.To] && (rule.toOnly || !scope[it.From]) {
			return fmt.Errorf("%w: item not visible to this token", ErrLaneScope)
		}
	}
	if rule.custom != nil {
		return rule.custom(scope, s, in)
	}
	return nil
}

func threadRecordsInScope(scope map[string]bool, s *server, in []reflect.Value) error {
	for _, v := range in {
		switch r := v.Interface().(type) {
		case ThreadRecord:
			if err := threadRecordInScope(scope, s, r); err != nil {
				return err
			}
		case []ThreadRecord:
			for _, t := range r {
				if err := threadRecordInScope(scope, s, t); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// threadRecordInScope refuses a write whose new agent OR current row owner is outside the token's scope.
// Checking only the incoming agent (as the original PR #1079 did) let a scoped token overwrite an existing
// blank-host or same-host row it did not own, by naming a thread id and claiming it for an in-scope agent;
// the pre-existing host check in threadAuthority only protects a row already bound to a DIFFERENT host
// (SSA PR #1079 review, P1).
func threadRecordInScope(scope map[string]bool, s *server, r ThreadRecord) error {
	if !scope[r.Agent] {
		return fmt.Errorf("%w: thread record for %q", ErrLaneScope, r.Agent)
	}
	existing, err := s.store.ThreadBinding(r.ThreadID)
	if err == nil && !scope[existing.Agent] {
		return fmt.Errorf("%w: thread %q is owned by %q", ErrLaneScope, r.ThreadID, existing.Agent)
	}
	if err != nil && !errors.Is(err, ErrThreadUnknown) {
		return fmt.Errorf("%w: thread lookup failed: %v", ErrLaneScope, err)
	}
	return nil
}

// scopedThreadWriter is implemented by the one store that owns real thread rows. Lane scope is enforced
// server-side only, so RemoteStore (the wire client) never needs it.
type scopedThreadWriter interface {
	UpsertThreadsScoped(records []ThreadRecord, scope []string) error
	UpsertThreadCASScoped(r ThreadRecord, scope []string) (bool, error)
	ResumeThreadCASScoped(record ThreadRecord, suspendedAt string, scope []string) error
	DeleteThreadCASScoped(threadID, status, lastSeenAt, host string, scope []string) (bool, error)
}

// scopedThreadWrite runs a scoped token's UpsertThreads/UpsertThreadCAS/ResumeThreadCAS through the
// atomic store methods above instead of the plain ones, so the existing-owner scope check happens as
// part of the write itself. A recognized scoped mutation never falls back to an
// unscoped write: missing backend capability or malformed arguments fail closed.
func (s *server) scopedThreadWrite(scope map[string]bool, name string, in []reflect.Value) (result []any, handled bool, err error) {
	switch name {
	case "UpsertThreads", "UpsertThreadCAS", "ResumeThreadCAS", "DeleteThreadCAS":
	default:
		return nil, false, nil
	}
	w, ok := s.store.(scopedThreadWriter)
	if !ok {
		return nil, true, fmt.Errorf("%w: atomic scoped thread writes unavailable", ErrLaneScope)
	}
	agents := make([]string, 0, len(scope))
	for a := range scope {
		agents = append(agents, a)
	}
	switch name {
	case "UpsertThreads":
		if len(in) < 1 {
			return nil, true, ErrLaneScope
		}
		records, ok := in[0].Interface().([]ThreadRecord)
		if !ok {
			return nil, true, ErrLaneScope
		}
		for _, r := range records {
			if !scope[r.Agent] {
				return nil, true, fmt.Errorf("%w: thread record for %q", ErrLaneScope, r.Agent)
			}
		}
		return []any{}, true, w.UpsertThreadsScoped(records, agents)
	case "UpsertThreadCAS":
		if len(in) < 1 {
			return nil, true, ErrLaneScope
		}
		r, ok := in[0].Interface().(ThreadRecord)
		if !ok {
			return nil, true, ErrLaneScope
		}
		if !scope[r.Agent] {
			return nil, true, fmt.Errorf("%w: thread record for %q", ErrLaneScope, r.Agent)
		}
		accepted, werr := w.UpsertThreadCASScoped(r, agents)
		return []any{accepted}, true, werr
	case "ResumeThreadCAS":
		if len(in) < 2 {
			return nil, true, ErrLaneScope
		}
		r, ok := in[0].Interface().(ThreadRecord)
		if !ok {
			return nil, true, ErrLaneScope
		}
		suspendedAt, ok := in[1].Interface().(string)
		if !ok {
			return nil, true, ErrLaneScope
		}
		if !scope[r.Agent] {
			return nil, true, fmt.Errorf("%w: thread record for %q", ErrLaneScope, r.Agent)
		}
		return []any{}, true, w.ResumeThreadCASScoped(r, suspendedAt, agents)
	case "DeleteThreadCAS":
		if len(in) != 4 {
			return nil, true, ErrLaneScope
		}
		args := make([]string, 4)
		for i := range in {
			value, ok := in[i].Interface().(string)
			if !ok {
				return nil, true, ErrLaneScope
			}
			args[i] = value
		}
		deleted, err := w.DeleteThreadCASScoped(args[0], args[1], args[2], args[3], agents)
		return []any{deleted}, true, err
	default:
		return nil, false, nil
	}
}

func deleteThreadInScope(scope map[string]bool, s *server, in []reflect.Value) error {
	if len(in) == 0 {
		return fmt.Errorf("%w: missing thread id", ErrLaneScope)
	}
	b, err := s.store.ThreadBinding(in[0].String())
	if err != nil || !scope[b.Agent] {
		return fmt.Errorf("%w: thread not visible to this token", ErrLaneScope)
	}
	return nil
}

func sendReqInScope(scope map[string]bool, _ *server, in []reflect.Value) error {
	if len(in) == 0 {
		return fmt.Errorf("%w: missing send request", ErrLaneScope)
	}
	r, ok := in[0].Interface().(SendReq)
	if !ok || !scope[r.From] {
		return fmt.Errorf("%w: send as %q", ErrLaneScope, r.From)
	}
	return nil
}

func taskAgentInScope(scope map[string]bool, _ *server, in []reflect.Value) error {
	if len(in) == 0 {
		return fmt.Errorf("%w: missing task", ErrLaneScope)
	}
	t, ok := in[0].Interface().(Task)
	if !ok || !scope[t.Agent] {
		return fmt.Errorf("%w: task for %q", ErrLaneScope, t.Agent)
	}
	return nil
}

// scopeSet turns a token's agent list into a lookup set; nil/empty means unscoped (returns nil).
func scopeSet(agents []string) map[string]bool {
	if len(agents) == 0 {
		return nil
	}
	m := make(map[string]bool, len(agents))
	for _, a := range agents {
		m[a] = true
	}
	return m
}
