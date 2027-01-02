package routerstore

// ADR-062 §2/§3 (rs-08, rs-10): the router service exposes a Store over HTTP,
// one route per method resolved by reflection against the Store interface.
//
// Every request passes an ordered chain, and the order is the security
// argument (SSA condition, ADR-062 rev 3):
//
//  1. host      — bearer token (constant-time compare)               → 401
//  2. session   — X-Sirsi-Session names a minted, unrevoked session  → 401
//  3. freshness — X-Sirsi-Nonce "unixms.random", |age| ≤ 60 s, unseen → 401
//  4. signature — X-Sirsi-Signature = HMAC-SHA256(secret, method \n nonce \n body) → 401
//  5. runtime   — X-Sirsi-Runtime equals the hash bound at MintSession → 403,
//                 and the session is revoked (a mismatch is not a retry)
//  6. ownership — lease-bearing mutations must come from the session that
//                 claimed the item/task → ErrNotOwner (sentinel)
//
// MintSession is the one method that needs only step 1: it is how a node
// obtains a session. GetSession/RevokeSession/Bind*/…Session are server-only
// and are never served over the wire.

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/maat/schedule"
)

var (
	ctxType   = reflect.TypeOf((*context.Context)(nil)).Elem()
	errType   = reflect.TypeOf((*error)(nil)).Elem()
	storeType = reflect.TypeOf((*Store)(nil)).Elem()
)

// notServed are Store methods that exist for the service's own use and must
// never be reachable from a node.
// ownerTerminals end a task on the owner's word (receipts.go ownerTerminal). Served to @ledger-editor only.
var ownerTerminals = map[string]bool{"CompleteTaskByOwner": true, "CancelTask": true}

var notServed = map[string]bool{
	"Put":        true, // remote snapshots cannot replace authoritative rows
	"GetSession": true, "RevokeSession": true, "TouchSession": true,
	"BindItemSession": true, "ItemSession": true, "BindTaskSession": true, "TaskSession": true,
	"MintHostToken": true, "MintScopedHostToken": true, "LookupHostToken": true, "RevokeHostToken": true, "ListHostTokens": true,
	"DiscardMintedToken": true,
	// Lane-to-Mac pins are the router operator's record: a lane must never set, retire or read them.
	"SetLanePin": true, "RetireLanePin": true, "ListLanePins": true, "ActiveLanePinMachines": true,
	"Close": true, "RecordAudience": true, "RecordTaskLeaseEvent": true,
	// HostIdentity is the ADR-067 identity resolver: read by threadAuthority and
	// the mint host-check, never a node-reachable RPC (it takes no credential).
	"HostIdentity": true,
	// ExportMarkdown writes every item to a caller-named directory. Over the
	// wire that directory is a path on the caller's Mac, so the service would
	// MkdirAll it on its own filesystem (500 "mkdir /Users: permission denied")
	// — and it was Rule-of-Ra exempt as a "read-only view". It has no remote
	// caller; a node that wants an audit dump renders locally from ListAll.
	"ExportMarkdown": true,
	// IngestDecision's host/session parameters are server-stamped identity,
	// not caller input (SSA gate 20261009-184021, binding requirement #1) —
	// same shape as AdoptTokenMachineID's host. Dispatch does not yet inject
	// the authenticated session in place of them (that wiring is a separate
	// slice), so leaving this reachable would let any caller claim an
	// arbitrary producer_host/producer_session verbatim. Blocked until that
	// wiring lands.
	"IngestDecision": true,
}

// itemOwnership: method → index of the item id argument. The caller's session
// must equal the session bound at claim time.
var itemOwnership = map[string]int{
	"Complete": 0, "Fail": 0, "Block": 0, "StartWork": 0, "RenewLease": 0,
}

// taskOwnership: method → indexes of (agent, taskID).
var taskOwnership = map[string][2]int{
	"YieldTaskLease": {0, 1}, "CompleteTaskLease": {0, 1}, "ReleaseTaskLease": {0, 1}, "RenewTaskLease": {0, 1}, "WithdrawTaskLease": {0, 1}, "LaneCancelTaskLease": {0, 1},
}

const nonceWindow = 60 * time.Second

// ServerOptions configure Handler.
type ServerOptions struct {
	// RecipientRegistry is the server-owned agents.json path. Optional for old embedders.
	RecipientRegistry string
	// Token is the host bearer token every request must present. Empty means
	// the handler refuses to serve at all.
	Token string
	// MaxWait caps a Wait long-poll regardless of what the client asked for.
	MaxWait time.Duration
	// CallTimeout bounds every non-Wait call server-side.
	CallTimeout time.Duration
	// TestDelay, when > 0, sleeps before every call. Evidence-run knob only
	// (ADR-062 rs-13: "service delayed to 2× p99"); off unless the operator
	// sets SIRSI_ROUTER_SERVE_TEST_DELAY, and logged at startup when on.
	TestDelay time.Duration
	// RuleOfRa is the registration gate mode (ADR-062 20b.1, owner
	// 2026-09-10): "off", "log" (default: violations are logged and allowed)
	// or "enforce" (violations are refused with 401). A mutating call passes
	// only when its session is bound to its OWN active registered thread —
	// same agent, same host, heartbeat inside RuleOfRaStale.
	RuleOfRa string
	// RuleOfRaStale is the heartbeat window; zero means ruleOfRaDefaultStale.
	RuleOfRaStale time.Duration
	// LanePinEnforce turns the lane-to-Mac pin from report-only into a refusal at a served Wait (ADR-065 rs-37,
	// option a'): a token whose adopted machine id differs from the lane's pinned machine gets 403 ErrLanePinMismatch.
	// Off by default; the service sets it once at start from SIRSI_ROUTER_LANE_PIN_ENFORCE.
	LanePinEnforce bool
	// RequireFencedThreadWrites is a deliberate post-upgrade cutover. It
	// refuses legacy served whole-row writes and imports; direct DB or file
	// writers are outside the service and must be retired separately.
	RequireFencedThreadWrites bool
	// Log receives the gate's log lines (nil → stderr).
	Log func(format string, args ...any)
	// now is injectable for the freshness tests (Rule A16).
	now func() time.Time
}

const ruleOfRaDefaultStale = 10 * time.Minute

// ruleOfRaExempt lists the methods every session may call regardless of
// registration: bootstrap (minting, registering, heartbeating), read-only
// views, waiting/notification, and the owner surface.
var ruleOfRaExempt = map[string]bool{
	"MaatRead":    true,
	"MintSession": true, "MintSessionForThread": true, "ThreadBinding": true,
	"UpsertThreads": true, "UpsertThreadCAS": true, "ResumeThreadCAS": true, "DeleteThreadCAS": true, "ImportThreadsIfEmpty": true,
	"Heartbeat": true, "RegisterAgent": true, "ListThreads": true, "ScanRetirementReceiptIDs": true, "ListNonTerminalThreads": true, "ListThreadsSince": true, "GetThreadRecord": true, "ObserveSessionThread": true, "AdoptTokenMachineID": true,
	"Get": true, "Inbox": true, "ListAll": true, "ListPage": true, "ListTasks": true, "ListOpenTasks": true, "GetTask": true, "GetAgent": true, "ListAgents": true,
	"GetState": true, "Counters": true, "Breakers": true, "Render": true, "ListWakeEvents": true, "ListIdentifiers": true,
	"ListRequirements": true, "UnmetRequirements": true, "RunnableFor": true, "ClassifyLane": true, "ClassifyLanes": true, "RecipientLoad": true, "OperationalAgents": true, "LedgerSchemaVersion": true,
	"Wait": true, "ListenNotify": true, "NotifyAgent": true, "NotifyPath": true, "ExportItem": true,
	"WakeLatencySamples": true, "TaskYieldCapabilities": true,
	"ForceOwner": true, "AudienceSince": true, "TaskLeaseEventsSince": true,
}

// ErrThreadAuthority: a session tried to write or delete a thread binding
// that is not on its own host.
var ErrThreadAuthority = errors.New("routerstore: thread authority — a session may only register, update, resume or delete threads on its own host")

// threadAuthority scopes the thread lifecycle verbs to the caller's host: every
// record in the request is stamped with the session host (a record naming
// another host is refused), and a thread that already exists must already be
// on that host (legacy rows with no host are adoptable). The lookup here only
// turns the common case into a clear 403 — the GUARANTEE is the host predicate
// inside each store mutation (threads.go), which holds across a competing
// adoption between this check and the write, and across service instances.
//
// NOTE (2026-09-15): a shape-based "hostname <-> machine id" transition
// allowance was drafted here and DELIBERATELY REJECTED before landing.
// threadAuthority has no credential tying a thread record to any particular
// session — TestThreadAuthorityIsHostScoped's "attacker" is a fully
// authenticated session on its OWN host; the whole point of this check is to
// refuse it against a DIFFERENT host's thread anyway. A shape mismatch
// (one hostname-shaped Host, one machine-id-shaped sess.Host) is
// indistinguishable, by string content alone, from that exact attack —
// proven by running this file's own existing test suite against the
// drafted version, which passed a cross-host rewrite that must be refused.
// Migrating identity safely needs an explicit, credentialed migration verb
// (proof of the OLD identity authorizing the NEW one, recorded once), not a
// runtime heuristic. See internal/machineid.InTransition's doc comment and
// ledger rs-42/rs-43 for the design this still needs.
func (s *server) threadAuthority(sess Session, name string, in []reflect.Value) error {
	// AdoptTokenMachineID is a host-bearing verb, not a thread verb: scope it to
	// the authenticated host exactly as DeleteThreadCAS is scoped below — inject
	// sess.Host so a caller can only adopt onto its OWN token (ADR-067 §3.1). The
	// client's arg[0] is never trusted.
	if name == "AdoptTokenMachineID" {
		if len(in) > 0 {
			in[0] = reflect.ValueOf(sess.Host)
		}
		return nil
	}
	// The session's canonical identity, resolved once (ADR-067 §3.3). Equal host
	// strings always match; two DIFFERENT strings match ONLY when a live, adopted
	// host token ties both to the same machine id — a fact created by an
	// authenticated act (AdoptTokenMachineID), never inferred from string shape
	// (the rejected bridge — see the NOTE above and IDENTITY_ARCHITECTURE §4).
	sessID, err := s.store.HostIdentity(sess.Host)
	if err != nil {
		return fmt.Errorf("thread authority: resolve session host %q: %w", sess.Host, err)
	}
	mismatch := func(recordHost string) (bool, error) {
		if recordHost == sess.Host {
			return false, nil
		}
		rid, herr := s.store.HostIdentity(recordHost)
		if herr != nil {
			return true, fmt.Errorf("thread authority: resolve record host %q: %w", recordHost, herr)
		}
		return rid != sessID, nil
	}
	// authorizedHost checks the caller may touch id and returns the host string
	// the store fence must carry: "" when the caller should stamp its OWN
	// identity (a new thread, or a blank legacy row that is adoptable), or the
	// existing binding's host when that host resolves to the caller's machine via
	// an adopted alias (ADR-067). It preserves the host AUTHORIZED BY THIS LOOKUP
	// and never re-reads — so if a competing host adopts the row between here and
	// the store write, the caller's stamped identity no longer matches and the
	// store's own host fence (threads.go) makes it lose, exactly as before.
	authorizedHost := func(id string) (string, error) {
		b, err := s.store.ThreadBinding(id)
		if errors.Is(err, ErrThreadUnknown) {
			return "", nil
		}
		if err != nil {
			return "", fmt.Errorf("thread authority: lookup %s: %w", id, err)
		}
		if b.Host == "" {
			return "", nil
		}
		bad, merr := mismatch(b.Host)
		if merr != nil {
			return "", merr
		}
		if bad {
			return "", fmt.Errorf("%w: thread %s is on %s, session %s@%s (method %s)", ErrThreadAuthority, id, b.Host, sess.Agent, sess.Host, name)
		}
		return b.Host, nil
	}
	stamp := func(r *ThreadRecord) error {
		if r.Host != "" {
			bad, merr := mismatch(r.Host)
			if merr != nil {
				return merr
			}
			if bad {
				return fmt.Errorf("%w: record %s names host %s, session is on %s (method %s)", ErrThreadAuthority, r.ThreadID, r.Host, sess.Host, name)
			}
		}
		keep, err := authorizedHost(r.ThreadID)
		if err != nil {
			return err
		}
		if keep != "" {
			r.Host = keep // preserve the aliased existing string so the store fence accepts
		} else {
			r.Host = sess.Host
		}
		return nil
	}
	switch name {
	case "UpsertThreads", "ImportThreadsIfEmpty":
		recs := in[0].Interface().([]ThreadRecord)
		for i := range recs {
			if err := stamp(&recs[i]); err != nil {
				return err
			}
		}
		in[0] = reflect.ValueOf(recs)
	case "UpsertThreadCAS", "ResumeThreadCAS":
		r := in[0].Interface().(ThreadRecord)
		if name == "UpsertThreadCAS" {
			// Owner-ra orphan-host quarantine: the single cross-host exception (orphanquarantine.go).
			ok, oerr := s.orphanQuarantineWrite(sess, r)
			if oerr != nil {
				return oerr
			}
			if ok {
				return nil // r.Host already equals the row's host, so the store fence accepts it
			}
		}
		if err := stamp(&r); err != nil {
			return err
		}
		in[0] = reflect.ValueOf(r)
	case "DeleteThreadCAS":
		keep, err := authorizedHost(in[0].Interface().(string))
		if err != nil {
			return err
		}
		host := sess.Host
		if keep != "" {
			host = keep // aliased prune targets the row's own (authorized) host string
		}
		in[3] = reflect.ValueOf(host)
		return nil
	}
	return nil
}

// ErrUnregistered is the Rule of Ra refusal: the session is not bound to an
// active registered thread of its own agent on its own host.
var ErrUnregistered = errors.New("routerstore: no audience — this session is not bound to an active registered thread of its own agent on its own host; run `sirsi thread register --agent <id>` and start the process with SIRSI_THREAD_ID=<thread id>")

// ruleOfRa returns nil when the session may mutate, or the refusal.
func (s *server) ruleOfRa(sess Session, method string) error {
	if ruleOfRaExempt[method] {
		return nil
	}
	if sess.ThreadID == "" {
		return fmt.Errorf("%w (session %s of %s@%s carries no thread id; method %s)", ErrUnregistered, sess.ID[:8], sess.Agent, sess.Host, method)
	}
	b, err := s.store.ThreadBinding(sess.ThreadID)
	if errors.Is(err, ErrThreadUnknown) {
		return fmt.Errorf("%w (thread %s is not registered; method %s)", ErrUnregistered, sess.ThreadID, method)
	}
	if err != nil {
		return fmt.Errorf("rule of ra: thread lookup: %w", err)
	}
	if b.Agent != sess.Agent || (b.Host != "" && b.Host != sess.Host) {
		return fmt.Errorf("%w (thread %s belongs to %s@%s, session is %s@%s; method %s)", ErrUnregistered, sess.ThreadID, b.Agent, b.Host, sess.Agent, sess.Host, method)
	}
	// A registered thread may mutate in any LIVE working state — active, idle,
	// or blocked. Canon: "idle ≠ dead" (a drained inbox is a resting session,
	// not an absent one); refusing an idle thread would turn every quiet moment
	// into a lost audience. The heartbeat-freshness check below is the real
	// liveness gate. Only the resting and terminal states are refused: suspended
	// (ADR-025 — resume first), closed, reaped, stale-heartbeat.
	switch b.Status {
	case "active", "idle", "blocked":
	default:
		return fmt.Errorf("%w (thread %s is %s, not a live working state; method %s)", ErrUnregistered, sess.ThreadID, b.Status, method)
	}
	stale := s.opts.RuleOfRaStale
	if stale <= 0 {
		stale = ruleOfRaDefaultStale
	}
	seen, perr := time.Parse(time.RFC3339Nano, b.LastSeenAt)
	if perr != nil {
		seen, perr = time.Parse(time.RFC3339, b.LastSeenAt)
	}
	if perr != nil || s.opts.now().Sub(seen) > stale {
		return fmt.Errorf("%w (thread %s last heartbeat %s, window %s; method %s)", ErrUnregistered, sess.ThreadID, b.LastSeenAt, stale, method)
	}
	return nil
}

type server struct {
	store Store
	sv    reflect.Value
	opts  ServerOptions

	nonceMu sync.Mutex
	nonces  map[string]time.Time // "session|nonce" → expiry

	pins lanePinObserver // report-only lane-to-Mac pin verdicts (lanepinobserve.go)
}

// Handler serves store over HTTP at /v1/call/{Method}.
func Handler(store Store, opts ServerOptions) (http.Handler, error) {
	h, _, err := newHandler(store, opts)
	return h, err
}

// newHandler is Handler plus the server, so tests can read the lane-pin counters.
func newHandler(store Store, opts ServerOptions) (http.Handler, *server, error) {
	if strings.TrimSpace(opts.Token) == "" {
		return nil, nil, errors.New("routerstore: serve: a bearer token is required (ADR-062 §3); refusing to serve an unauthenticated ledger")
	}
	if opts.MaxWait <= 0 {
		opts.MaxWait = 60 * time.Second
	}
	if opts.CallTimeout <= 0 {
		opts.CallTimeout = 5 * time.Second
	}
	if opts.now == nil {
		opts.now = func() time.Time { return time.Now().UTC() }
	}
	// The gate mode is validated here, once: "" means the documented default
	// (log); anything but off|log|enforce is a refusal, never a silent open
	// (SSA 2026-09-10, PR #724 P2).
	switch opts.RuleOfRa = strings.ToLower(strings.TrimSpace(opts.RuleOfRa)); opts.RuleOfRa {
	case "":
		opts.RuleOfRa = "log"
	case "off", "log", "enforce":
	default:
		return nil, nil, fmt.Errorf("routerstore: serve: SIRSI_ROUTER_RULE_OF_RA=%q is not off|log|enforce; refusing to serve with an unknown gate mode", opts.RuleOfRa)
	}
	s := &server{store: store, sv: reflect.ValueOf(store), opts: opts, nonces: map[string]time.Time{}}
	mux := http.NewServeMux()
	// /v1/healthz, not /healthz: the *.run.app front end answers /healthz itself with an HTML 404 and never
	// forwards it (observed on the first deploy, 2026-09-07). Every other path reaches the container.
	mux.HandleFunc("/v1/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))
	})
	mux.HandleFunc("/v1/call/", gzipped(s.call))
	return mux, s, nil
}

func (s *server) call(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "", "POST only")
		return
	}
	// 1. host — the bootstrap token (ServerOptions.Token) or a minted per-host
	// token (rs-11). The resolved host constrains what a session may claim.
	// A store failure here (database down) is 503, never 401: a node must
	// retry, not conclude its credentials died (rs-13 outage finding — every
	// call during a 30 s Postgres outage came back "invalid bearer token").
	tokenHost, tokenScope, ok, tokenID, tokenMachineID, lookupErr := s.hostForBearer(r)
	tokenScope, observer, editor := splitCapabilities(tokenScope)
	if lookupErr != nil {
		writeErr(w, http.StatusServiceUnavailable, "", "ledger unavailable: "+lookupErr.Error())
		return
	}
	if !ok {
		writeErr(w, http.StatusUnauthorized, "", "missing or invalid bearer token")
		return
	}
	if s.opts.TestDelay > 0 {
		time.Sleep(s.opts.TestDelay)
	}
	name := strings.TrimPrefix(r.URL.Path, "/v1/call/")
	m, ok := storeType.MethodByName(name)
	if !ok || notServed[name] {
		writeErr(w, http.StatusNotFound, "", "no such store method: "+name)
		return
	}
	// Owner sign-off and cancel are the owner's, never a lane's: only the IAP board's @ledger-editor token may
	// call them, and an unscoped host or bootstrap token is refused too (it would let a lane sign off itself).
	if ownerTerminals[name] && !editor {
		writeErr(w, http.StatusForbidden, "ErrLaneScope", ErrLaneScope.Error()+": "+name+" is owner-only, served to the @ledger-editor board token alone")
		return
	}
	bodyLimit := int64(64 << 20)
	if name == "RelocateTaskEvidence" {
		// Bound raw wire bytes too: encoding/json strips leading whitespace
		// before invoking a nested UnmarshalJSON method's own size check.
		bodyLimit = TaskEvidenceManifestLimit
	}
	if name == "ResumeTaskClaim" {
		bodyLimit = TaskResumeRequestLimit
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, bodyLimit))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "", "read body: "+err.Error())
		return
	}

	// 2–5. session, freshness, signature, runtime — everything but MintSession.
	var sess Session
	isMint := name == "MintSession" || name == "MintSessionForThread"
	if !isMint {
		var code int
		sess, code, err = s.authenticate(r, name, body)
		if err != nil {
			writeErr(w, code, "", err.Error())
			return
		}
		// A per-host bearer is a second, independent binding on every
		// session-bearing request.  Checking it only while minting would let a
		// session secret stolen from host A be replayed with any valid token for
		// host B.  The service bootstrap token is deliberately operator-wide.
		//
		if tokenHost != bootstrapHost {
			same, serr := s.sameIdentity(tokenHost, sess.Host)
			if serr != nil {
				writeErr(w, http.StatusServiceUnavailable, "", "identity resolve unavailable: "+serr.Error())
				return
			}
			if !same {
				writeErr(w, http.StatusForbidden, "", ErrHostMismatch.Error()+": token is for "+tokenHost)
				return
			}
		}
		// Import can create messages under arbitrary sender and recipient names.
		// Only the operator-wide bootstrap credential has migration authority;
		// ordinary host tokens must use the guarded send path.
		if (name == "Backfill" || name == "ImportReceiptPage" || name == "ImportAuthorityID") && (tokenHost != bootstrapHost || tokenID != "") {
			entry := AudienceEntry{TS: s.opts.now().UTC().Format(time.RFC3339Nano), Method: name, SessionID: sess.ID, Agent: sess.Agent, Host: sess.Host, ThreadID: sess.ThreadID, Verdict: "refused", Reason: "remote import requires operator authority"}
			if aerr := s.store.RecordAudience(entry); aerr != nil {
				writeErr(w, http.StatusServiceUnavailable, "", "audience log unavailable: "+aerr.Error())
				return
			}
			writeErr(w, http.StatusForbidden, "ErrLaneScope", ErrLaneScope.Error()+": remote import requires operator authority")
			return
		}
		// 6. the Rule of Ra — every thread registers or receives no audience.
		if mode := s.opts.RuleOfRa; mode != "off" && !ruleOfRaExempt[name] {
			rerr := s.ruleOfRa(sess, name)
			entry := AudienceEntry{TS: s.opts.now().UTC().Format(time.RFC3339Nano), Method: name, SessionID: sess.ID, Agent: sess.Agent, Host: sess.Host, ThreadID: sess.ThreadID, Verdict: "allowed"}
			if rerr != nil {
				entry.Verdict, entry.Reason = "would_refuse", rerr.Error()
				if mode == "enforce" {
					entry.Verdict = "refused"
				}
			}
			// The row is written BEFORE the mutation and its failure refuses the
			// call: a mutation the audit cannot see must not happen (SSA
			// 2026-09-10, PR #726 P1). 503, not 401 — the ledger is unhealthy.
			if aerr := s.store.RecordAudience(entry); aerr != nil {
				s.logf("rule-of-ra: audience log write failed, refusing %s: %v", name, aerr)
				writeErr(w, http.StatusServiceUnavailable, "", "audience log unavailable: "+aerr.Error())
				return
			}
			if rerr != nil {
				if mode == "enforce" {
					writeErr(w, http.StatusUnauthorized, "ErrUnregistered", rerr.Error())
					return
				}
				s.logf("rule-of-ra: WOULD REFUSE %s from %s@%s (session %s thread %q): %v", name, sess.Agent, sess.Host, sess.ID[:8], sess.ThreadID, rerr)
			}
		}
	}

	var req wireRequest
	if len(bytes.TrimSpace(body)) > 0 {
		if err := json.Unmarshal(body, &req); err != nil {
			writeErr(w, http.StatusBadRequest, "", "bad JSON: "+err.Error())
			return
		}
	}
	// A per-host token may only mint sessions for its own host: a node cannot
	// claim to be another machine. The bootstrap token is unconstrained.
	//
	// A shape-based "legacy token may claim a machine id" waiver was drafted
	// and rejected here too: it would turn any hostname-bound token into a
	// credential that mints a session for ANY machine id the caller chooses,
	// not just its own host's — a real widening of what that token authorizes.
	// The SANCTIONED path is instead ADR-067's AdoptTokenMachineID: the token
	// binds its own machine id once, by an authenticated act, and only then does
	// a claim of that id resolve (via sameIdentity) to this token's host. A
	// claim that has NOT been adopted still fails exactly as before.
	if isMint && tokenHost != bootstrapHost && len(req.Args) > 0 {
		var claimed string
		if json.Unmarshal(req.Args[0], &claimed) == nil {
			same, serr := s.sameIdentity(claimed, tokenHost)
			if serr != nil {
				writeErr(w, http.StatusServiceUnavailable, "", "identity resolve unavailable: "+serr.Error())
				return
			}
			if !same {
				writeErr(w, http.StatusForbidden, "", ErrHostMismatch.Error()+": token is for "+tokenHost)
				return
			}
		}
	}

	mt := m.Type
	in := make([]reflect.Value, 0, mt.NumIn())
	ai := 0
	timeout := s.opts.CallTimeout
	if name == "Wait" {
		timeout = s.opts.MaxWait
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	if name == "DesktopSleep" {
		var actorErr error
		ctx, actorErr = s.desktopSleepContext(ctx, r, sess, tokenHost)
		if actorErr != nil {
			writeErr(w, http.StatusForbidden, "", actorErr.Error())
			return
		}
	}
	if name == "ReconcileMailboxNotice" {
		var actorErr error
		ctx, actorErr = s.mailboxReconcileContext(ctx, sess, tokenHost)
		if actorErr != nil {
			writeErr(w, http.StatusForbidden, "", actorErr.Error())
			return
		}
	}
	if name == "LaneClaimBarrier" {
		if sess.Agent != "sirsi-software-admin" || sess.ThreadID == "" || s.ruleOfRa(sess, name) != nil {
			writeErr(w, http.StatusForbidden, "", "lane barrier: registered SSA required")
			return
		}
		ctx = context.WithValue(ctx, laneClaimBarrierActorKey{}, laneClaimBarrierActor{sess.Agent, sess.Host, sess.ThreadID})
	}
	if name == "ObserveSessionThread" {
		if isMint || tokenHost == bootstrapHost || tokenID == "" {
			writeErr(w, http.StatusForbidden, "", "verified own thread requires a host-token session")
			return
		}
		ctx = context.WithValue(ctx, sessionThreadActorKey{}, sessionThreadActor{Session: sess, TokenID: tokenID, FreshFor: s.opts.RuleOfRaStale})
	}
	if name == "RelocateTaskEvidence" || name == "ResumeTaskClaim" {
		// Required even when the general audience gate is log/off. Owner comes
		// only from this authenticated session, never an operator override.
		if err := s.ruleOfRa(sess, name); err != nil {
			writeErr(w, http.StatusForbidden, "", err.Error())
			return
		}
		ctx = context.WithValue(ctx, taskEvidenceActorKey{}, taskEvidenceActor{
			Agent: sess.Agent, Host: sess.Host, SessionID: sess.ID,
			ThreadID: sess.ThreadID, Runtime: sess.RuntimeHash, FreshFor: s.opts.RuleOfRaStale,
		})
	}
	var importBatchID, importAuthorityID string
	for i := 0; i < mt.NumIn(); i++ {
		pt := mt.In(i)
		if pt == ctxType {
			in = append(in, reflect.ValueOf(ctx))
			continue
		}
		if ai >= len(req.Args) {
			writeErr(w, http.StatusBadRequest, "", fmt.Sprintf("%s: expected %d args, got %d", name, mt.NumIn(), len(req.Args)))
			return
		}
		pv := reflect.New(pt)
		var decodeErr error
		if name == "Backfill" && pt == reflect.TypeOf([]Item{}) {
			var envelope []json.RawMessage
			var marker string
			if json.Unmarshal(req.Args[ai], &envelope) == nil && len(envelope) == 4 && json.Unmarshal(envelope[0], &marker) == nil {
				if marker != "guarded-import.v3" {
					decodeErr = fmt.Errorf("unknown guarded import protocol %q", marker)
				} else if err := json.Unmarshal(envelope[1], &importBatchID); err != nil {
					decodeErr = fmt.Errorf("invalid import batch ID: %w", err)
				} else if err := json.Unmarshal(envelope[2], &importAuthorityID); err != nil {
					decodeErr = fmt.Errorf("invalid import authority: %w", err)
				} else {
					decodeErr = json.Unmarshal(envelope[3], pv.Interface())
				}
			} else {
				decodeErr = fmt.Errorf("remote import requires guarded-import.v3 and a retained batch and authority ID")
			}
		} else if name == "UpsertThreadCAS" && pt == reflect.TypeOf(ThreadRecord{}) {
			decodeErr = decodeThreadCASArgument(req.Args[ai], pv.Interface().(*ThreadRecord))
		} else {
			decodeErr = json.Unmarshal(req.Args[ai], pv.Interface())
		}
		if err := decodeErr; err != nil {
			writeErr(w, http.StatusBadRequest, "", fmt.Sprintf("%s: arg %d: %v", name, ai, err))
			return
		}
		in = append(in, pv.Elem())
		ai++
	}
	// Generic state access must not bypass the operator-only receipt API.
	if name == "GetState" && len(in) == 1 && strings.HasPrefix(in[0].String(), importReceiptPrefix) && (tokenHost != bootstrapHost || tokenID != "") {
		writeErr(w, http.StatusForbidden, "ErrLaneScope", ErrLaneScope.Error()+": import receipt access requires operator authority")
		return
	}
	// 6a. lane scope (schema v25): a token confined to listed agents may only call the lane API, as those
	// agents. Checked on EVERY call including mint, before any ownership or thread rule, and deny-by-default.
	if tokenScope != nil {
		if lerr := s.laneScope(tokenScope, observer, editor, sess, name, in); lerr != nil {
			// A refusal is evidence of an attempt to step outside a lane (a cloud sandbox probing, or a compromised
			// session): record who tried what, best-effort, so the owner can see it in `router audience`.
			s.logf("lane-scope: REFUSED %s from %s@%s (token host %s): %v", name, sess.Agent, sess.Host, tokenHost, lerr)
			_ = s.store.RecordAudience(AudienceEntry{TS: s.opts.now().UTC().Format(time.RFC3339Nano), Method: name, SessionID: sess.ID,
				Agent: sess.Agent, Host: tokenHost, ThreadID: sess.ThreadID, Verdict: "refused", Reason: lerr.Error()})
			writeErr(w, http.StatusForbidden, "ErrLaneScope", lerr.Error())
			return
		}
	}
	// 7. thread lifecycle authority — a session may only register, rewrite,
	// resume or delete threads on ITS OWN host, so an unregistered caller cannot
	// replace the binding the gate would authorize it with (SSA 2026-09-10,
	// PR #724 P1). Host is the identity the bearer token binds; agent is
	// self-asserted, and one machine's registry sync legitimately carries every
	// agent on that machine.
	if !isMint {
		if aerr := s.threadAuthority(sess, name, in); aerr != nil {
			writeErr(w, http.StatusForbidden, "ErrThreadAuthority", aerr.Error())
			return
		}
		// 7b. a headless worker answers only with its lead lane's answering role.
		if werr := s.workerAnswerHold(sess, name, in); werr != nil {
			s.logf("worker-answer: REFUSED %s from %s@%s (thread %s): %v", name, sess.Agent, sess.Host, sess.ThreadID, werr)
			writeErr(w, http.StatusForbidden, "ErrWorkerAnswers", werr.Error())
			return
		}
		// 7c. a writer too old to know answer_role cannot erase it.
		s.keepAnswerRole(name, in)
	}
	if s.opts.RequireFencedThreadWrites {
		legacy := name == "UpsertThreads" || name == "ResumeThreadCAS" || name == "ImportThreadsIfEmpty"
		if name == "UpsertThreadCAS" && len(in) == 1 {
			r := in[0].Interface().(ThreadRecord)
			legacy = !r.CreateOnly && (r.UpdateOnlyAgent == "" || r.Expected == nil)
		}
		if legacy {
			writeErr(w, http.StatusConflict, "ErrLegacyThreadWriter", ErrLegacyThreadWriter.Error())
			return
		}
	}
	var lanePin *LanePinAttestation
	var adopted *bool
	if name == "Wait" && len(in) == 3 {
		if d, ok := in[2].Interface().(time.Duration); ok && (d <= 0 || d > s.opts.MaxWait) {
			in[2] = reflect.ValueOf(s.opts.MaxWait)
		}
		// Lane-to-Mac pin: the verdict is always counted (report-only log line unchanged). It changes the
		// outcome only when ServerOptions.LanePinEnforce is on and the verdict is exactly a mismatch.
		v, refuse := s.observeLanePin(in[1].String(), tokenMachineID)
		if refuse {
			s.logf("lane-pin: REFUSED Wait for %s from %s@%s (verdict %s)", in[1].String(), sess.Agent, sess.Host, v)
			writeErr(w, http.StatusForbidden, "ErrLanePinMismatch", s.lanePinMismatchMessage(in[1].String(), tokenMachineID))
			return
		}
		// The attestation (rs-37 B PR 4): the verdict just computed from THIS bearer's adopted machine id, and
		// whether the service enforces it. Stamped on the success response below, never from the caller.
		lanePin = &LanePinAttestation{Enforced: s.opts.LanePinEnforce, Verdict: string(v)}
		a := tokenMachineID != "" // whether the caller's own token has adopted a machine id; never the id itself
		adopted = &a
	}

	// Delegation administration stays off the scoped lane API. Pod grants and
	// replay bind the machine argument to the authenticated host INSIDE the
	// transaction method's delegation check, so a lookup cannot race a move.
	if name == "MaatDelegation" && sess.Agent != "ra" && sess.Agent != "sirsi-software-admin" {
		writeErr(w, http.StatusForbidden, "ErrNotOwner", "maat: delegation administration requires existing Ra/SSA identity")
		return
	}
	if name == "MaatAuthorityReserve" || name == "MaatReconcile" {
		machine, err := s.store.HostIdentity(sess.Host)
		if err != nil || machine == "" {
			writeErr(w, http.StatusForbidden, "ErrNotOwner", "maat: authenticated host identity unavailable")
			return
		}
		in[0] = reflect.ValueOf(machine)
	}
	// The convert's close result names who did it: the authenticated session, never a client-supplied name.
	if name == "ConvertItemToTask" && sess.Agent != "" {
		in[3] = reflect.ValueOf(sess.Agent + "@" + sess.Host)
	}
	// A ledger alias drain names the authenticated session as actor, and moves rows only along an alias
	// the service's own registry declares; the caller's registry is never trusted.
	if name == "TransferAliasTasks" || name == "ReverseAliasTasks" {
		if sess.Agent == "" {
			writeErr(w, http.StatusForbidden, "ErrLaneScope", ErrLaneScope.Error()+": TransferAliasTasks needs an authenticated agent session")
			return
		}
		aliases, aerr := RetiredAliases(s.opts.RecipientRegistry)
		if aerr == nil && aliases[in[0].String()] != in[1].String() {
			aerr = fmt.Errorf("%w: %q is not a retired alias of %q in the service registry", ErrInvalidInput, in[0].String(), in[1].String())
		}
		if aerr != nil {
			s.writeCallErr(w, name, aerr)
			return
		}
		in[2] = reflect.ValueOf(sess.Agent + "@" + sess.Host)
	}
	// A lane withdraws only its own task, and the audit names the authenticated session.
	if name == "WithdrawTask" || name == "WithdrawTaskLease" || name == "LaneCancelTask" || name == "LaneCancelTaskLease" {
		if sess.Agent == "" || in[0].String() != sess.Agent {
			writeErr(w, http.StatusForbidden, "ErrLaneScope", ErrLaneScope.Error()+": WithdrawTask is for the task's own lane session")
			return
		}
		actor := 3
		if name == "WithdrawTaskLease" {
			actor = 4
		}
		if name == "LaneCancelTaskLease" {
			actor = 3
		}
		if name == "LaneCancelTask" {
			actor = 2
		}
		in[actor] = reflect.ValueOf(sess.Agent + "@" + sess.Host)
	}
	// The board names the signed-in account it verified through IAP; anything else is not an owner actor.
	if ownerTerminals[name] {
		if a := in[2].String(); !strings.HasPrefix(a, "board:") || !strings.Contains(a, "@") {
			writeErr(w, http.StatusForbidden, "ErrLaneScope", ErrLaneScope.Error()+": "+name+" actor must be board:<signed-in email>")
			return
		}
	}
	// Holder-only Ma'at mutation, and the reserver stamp (maatholder.go).
	if strings.HasPrefix(name, "Maat") || name == "CompareAndSwapState" {
		if gerr := s.gateMaat(sess, name, in); gerr != nil {
			s.writeCallErr(w, name, gerr)
			return
		}
	}
	// 6. ownership — before the call, against the session bound at claim time.
	if idx, ok := itemOwnership[name]; ok && idx < len(in) {
		if err := s.checkItemOwner(in[idx].String(), sess); err != nil {
			s.writeCallErr(w, name, err)
			return
		}
	}
	if idx, ok := taskOwnership[name]; ok && idx[1] < len(in) {
		if err := s.checkTaskOwner(in[idx[0]].String(), in[idx[1]].String(), sess); err != nil {
			s.writeCallErr(w, name, err)
			return
		}
	}

	// 6c. a scoped token's thread write (schema v25, round 2): the existing-owner scope check must happen
	// atomically with the write itself (threads.go UpsertThreadsScoped/UpsertThreadCASScoped/
	// ResumeThreadCASScoped), not as a lookup before this generic call — a lookup-then-call here would
	// race a legitimate concurrent write between the two (SSA PR #1079 review round 2). handled=true means
	// the scoped path already ran the call and this request is complete.
	if tokenScope != nil {
		if res, handled, serr := s.scopedThreadWrite(tokenScope, name, in); handled {
			if serr != nil {
				s.logf("lane-scope: REFUSED %s from %s@%s (token host %s): %v", name, sess.Agent, sess.Host, tokenHost, serr)
				_ = s.store.RecordAudience(AudienceEntry{TS: s.opts.now().UTC().Format(time.RFC3339Nano), Method: name, SessionID: sess.ID,
					Agent: sess.Agent, Host: tokenHost, ThreadID: sess.ThreadID, Verdict: "refused", Reason: serr.Error()})
				s.writeCallErr(w, name, serr)
				return
			}
			resp := wireResponse{Result: make([]json.RawMessage, 0, len(res))}
			for _, rv := range res {
				b, err := json.Marshal(rv)
				if err != nil {
					writeErr(w, http.StatusInternalServerError, "", "encode result: "+err.Error())
					return
				}
				resp.Result = append(resp.Result, b)
			}
			if sess.ID != "" {
				_ = s.store.TouchSession(sess.ID)
			}
			writeJSON(w, http.StatusOK, resp)
			return
		}
	}

	// Authoritative inbox admission also covers old clients which lack the
	// local guard. No send/quota/breaker/item mutation occurs on refusal.
	if name == "SendGuarded" || name == "Send" {
		var to string
		if name == "SendGuarded" {
			to = in[0].Interface().(SendReq).To
		} else {
			to = in[1].String()
		}
		if err := ValidateRecipientDelivery(s.opts.RecipientRegistry, to); err != nil {
			writeErr(w, http.StatusConflict, "ErrRecipientDelivery", err.Error())
			return
		}
	}
	var outs []reflect.Value
	if name == "Backfill" {
		backend, ok := s.store.(interface {
			serviceImportWithReceipt(context.Context, string, string, []Item, AudienceEntry) (BackfillReport, error)
		})
		if !ok {
			writeErr(w, http.StatusServiceUnavailable, "", "safe service import unavailable")
			return
		}
		report, err := backend.serviceImportWithReceipt(ctx, importBatchID, importAuthorityID, in[0].Interface().([]Item), AudienceEntry{SessionID: sess.ID, Agent: sess.Agent, Host: sess.Host, ThreadID: sess.ThreadID})
		outs = []reflect.Value{reflect.ValueOf(report), reflect.ValueOf(&err).Elem()}
	} else if isMint && tokenID != "" {
		// Record the issuing token on the session. tokenID is the bearer this request authenticated with, never a
		// wire argument, and a mint is the only way a session row is created (a session cannot mint a session), so
		// no later path can rewrite or blank it. The bootstrap token (tokenID "") falls through to the plain mint.
		backend, ok := s.store.(interface {
			mintSessionForToken(tokenID, host, agent, runtimeHash, threadID string) (Session, error)
		})
		if !ok {
			writeErr(w, http.StatusServiceUnavailable, "", "token-attributed session mint unavailable")
			return
		}
		thread := ""
		if name == "MintSessionForThread" {
			thread = in[3].String()
		}
		minted, err := backend.mintSessionForToken(tokenID, in[0].String(), in[1].String(), in[2].String(), thread)
		outs = []reflect.Value{reflect.ValueOf(minted), reflect.ValueOf(&err).Elem()}
	} else if sess.ID != "" && (name == "ClaimNext" || name == "ClaimItem") {
		// Never acknowledge a newly authenticated lease before durable owner
		// binding commits. No caller-supplied owner or new wire method exists.
		backend, ok := s.store.(interface {
			claimItemSession(string, string, string, time.Duration) (*Lease, error)
		})
		if !ok {
			writeErr(w, http.StatusServiceUnavailable, "", "authenticated atomic item claim unavailable")
			return
		}
		id, ttlIndex := "", 1
		if name == "ClaimItem" {
			id, ttlIndex = in[1].String(), 2
			if strings.TrimSpace(id) == "" {
				writeErr(w, http.StatusBadRequest, "", "ClaimItem requires an exact item id")
				return
			}
		}
		lease, err := backend.claimItemSession(in[0].String(), id, sess.ID, in[ttlIndex].Interface().(time.Duration))
		outs = []reflect.Value{reflect.ValueOf(lease), reflect.ValueOf(&err).Elem()}
	} else if sess.ID != "" && (name == "ClaimTask" || name == "ClaimNextTask") {
		// --thread in the body is not authenticated caller identity. Refuse
		// incoherent claims before consuming an attempt or creating a lease
		// whose threadless owner cannot survive an ordinary session remint.
		threadIndex, ttlIndex, exactID := 2, 3, ""
		if name == "ClaimTask" {
			threadIndex, ttlIndex, exactID = 3, 4, strings.TrimSpace(in[1].String())
			if exactID == "" {
				writeErr(w, http.StatusBadRequest, "", "routerstore: exact task claim requires task id")
				return
			}
		}
		if reason := taskClaimBindingRefusal(sess, in[0].String(), in[threadIndex].String()); reason != "" {
			if exactID != "" {
				s.recordTaskLeaseEvent(exactID, in[0].String(), "bind", sess, "refused", "empty or mismatched authenticated caller thread/agent; task unchanged")
			}
			// The message must contain ErrNotOwner's text so the client keeps the whole reason (remote.go wireSentinel).
			writeErr(w, http.StatusForbidden, "ErrNotOwner", ErrNotOwner.Error()+": task claim refused, "+reason)
			return
		}
		backend, ok := s.store.(interface {
			claimTaskSession(string, string, string, string, string, time.Duration) (*TaskLease, error)
		})
		if !ok {
			writeErr(w, http.StatusServiceUnavailable, "", "authenticated atomic task claim unavailable")
			return
		}
		workerIndex := threadIndex - 1
		lease, err := backend.claimTaskSession(in[0].String(), exactID, in[workerIndex].String(), sess.ThreadID, sess.ID, in[ttlIndex].Interface().(time.Duration))
		outs = []reflect.Value{reflect.ValueOf(lease), reflect.ValueOf(&err).Elem()}
		verdict, reason := "allowed", ""
		if err != nil {
			verdict, reason = "error", err.Error()
		}
		if lease != nil {
			s.recordTaskLeaseEvent(lease.TaskID, lease.Agent, "bind", sess, verdict, reason)
		}
	} else if keep, rec := s.keepAttendedSession(name, in); keep {
		s.logf("thread: kept attended session %s of %s registered; a pre-#1364 client tried to expire it on a quiet lease", rec.ThreadID, rec.Agent)
		var err error
		outs = []reflect.Value{reflect.ValueOf(true), reflect.ValueOf(&err).Elem()}
	} else {
		outs = s.sv.MethodByName(name).Call(in)
	}

	var callErr error
	results := outs
	if mt.NumOut() > 0 && mt.Out(mt.NumOut()-1) == errType {
		if e, _ := outs[len(outs)-1].Interface().(error); e != nil {
			callErr = e
		}
		results = outs[:len(outs)-1]
	}
	if callErr != nil {
		s.writeCallErr(w, name, callErr)
		return
	}
	if name == "AudienceSince" && len(results) == 1 {
		if rep, ok := results[0].Interface().(AudienceReport); ok {
			rep.Mode = s.opts.RuleOfRa // the store cannot know the gate mode; the server does
			results[0] = reflect.ValueOf(rep)
		}
	}
	// Bind authorization to this exact returned record, never a second lookup.
	if tokenScope != nil && name == "GetThreadRecord" {
		record, ok := results[0].Interface().(ThreadRecord)
		if !ok || !tokenScope[record.Agent] {
			writeErr(w, http.StatusForbidden, "ErrLaneScope", "routerstore: lane scope: thread payload is outside listed agents")
			return
		}
	}
	// A scoped token's ListThreads is filtered to its own agents: the lane API lists ListThreads as
	// readable (liveness is needed to see where a send will land), but the unfiltered row carries each
	// thread's full continuation payload (ResumePrompt, OwnedOpenItems, …), not just liveness (SSA PR
	// #1079 review, P1).
	// A read-only observer (the hosted board) needs every lane's thread for lane verdicts, so it gets every
	// row — projected to the observer contract (observerThreadView), never the continuation payload. Its own
	// agent's rows stay whole: its register/heartbeat CAS compares against the stored payload.
	if tokenScope != nil && (name == "ListThreads" || name == "ListNonTerminalThreads" || name == "ListThreadsSince") && len(results) == 1 {
		if recs, ok := results[0].Interface().([]ThreadRecord); ok {
			kept := make([]ThreadRecord, 0, len(recs))
			for _, r := range recs {
				switch {
				case tokenScope[r.Agent]:
					kept = append(kept, r)
				case observer:
					kept = append(kept, observerThreadView(r))
				}
			}
			results[0] = reflect.ValueOf(kept)
		}
	}

	// Authenticated item binding already committed atomically with its lease.
	// Authenticated task binding also committed with its lease above. Never
	// rebind it after commit, where it could race a reclaimed replacement.
	if sess.ID != "" {
		_ = s.store.TouchSession(sess.ID)
	}

	resp := wireResponse{Result: make([]json.RawMessage, 0, len(results)), LanePin: lanePin, MachineIDAdopted: adopted}
	for _, rv := range results {
		b, err := json.Marshal(rv.Interface())
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "", "encode result: "+err.Error())
			return
		}
		resp.Result = append(resp.Result, b)
	}
	writeJSON(w, http.StatusOK, resp)
}

// authenticate runs steps 2–5. Returns the session on success.
func (s *server) authenticate(r *http.Request, method string, body []byte) (Session, int, error) {
	sid := strings.TrimSpace(r.Header.Get("X-Sirsi-Session"))
	nonce := strings.TrimSpace(r.Header.Get("X-Sirsi-Nonce"))
	sig := strings.TrimSpace(r.Header.Get("X-Sirsi-Signature"))
	runtime := strings.TrimSpace(r.Header.Get("X-Sirsi-Runtime"))
	if sid == "" || nonce == "" || sig == "" || runtime == "" {
		return Session{}, http.StatusUnauthorized, errors.New("session headers required: X-Sirsi-Session, X-Sirsi-Nonce, X-Sirsi-Signature, X-Sirsi-Runtime (MintSession first)")
	}
	// 2. session — unknown/revoked is 401; a store failure is 503 (retry).
	sess, err := s.store.GetSession(sid)
	if err != nil {
		if errors.Is(err, ErrSessionUnknown) || errors.Is(err, ErrSessionRevoked) {
			return Session{}, http.StatusUnauthorized, err
		}
		return Session{}, http.StatusServiceUnavailable, fmt.Errorf("ledger unavailable: %w", err)
	}
	// 3. freshness
	if err := s.checkNonce(sid, nonce); err != nil {
		return Session{}, http.StatusUnauthorized, err
	}
	// 4. signature
	if !hmac.Equal([]byte(sig), []byte(Sign(sess.Secret, method, nonce, body))) {
		return Session{}, http.StatusUnauthorized, errors.New("bad request signature")
	}
	// 5. runtime — bound at mint; a mismatch invalidates the session.
	if subtle.ConstantTimeCompare([]byte(runtime), []byte(sess.RuntimeHash)) != 1 {
		_ = s.store.RevokeSession(sid)
		return Session{}, http.StatusForbidden, errors.New("runtime hash does not match the session's bound runtime; session revoked")
	}
	return sess, 0, nil
}

// checkNonce enforces the ±60 s window and single use per session.
func (s *server) checkNonce(sid, nonce string) error {
	ms, _, ok := strings.Cut(nonce, ".")
	if !ok {
		return errors.New("nonce must be unixms.random")
	}
	t, err := strconv.ParseInt(ms, 10, 64)
	if err != nil {
		return errors.New("nonce timestamp invalid")
	}
	now := s.opts.now()
	issued := time.UnixMilli(t)
	if d := now.Sub(issued); d > nonceWindow || d < -nonceWindow {
		return fmt.Errorf("nonce outside the %s window", nonceWindow)
	}
	key := sid + "|" + nonce
	s.nonceMu.Lock()
	defer s.nonceMu.Unlock()
	// Evict expired entries opportunistically; the map is bounded by rate×window.
	for k, exp := range s.nonces {
		if now.After(exp) {
			delete(s.nonces, k)
		}
	}
	if _, seen := s.nonces[key]; seen {
		return errors.New("nonce replayed")
	}
	s.nonces[key] = now.Add(nonceWindow)
	return nil
}

// taskClaimBindingRefusal returns why an authenticated task claim is refused, or "" when the claim's agent and
// --thread are exactly this session's bound agent and thread. The refusal is right (body --thread is never an
// identity) — this only names which of the three differing facts failed and the next step.
func taskClaimBindingRefusal(sess Session, agent, thread string) string {
	switch {
	case strings.TrimSpace(sess.ThreadID) == "":
		return fmt.Sprintf("this session (agent %q) is bound to no thread, so --thread cannot be honored; the process had no SIRSI_THREAD_ID and no registered session marker when it minted. Register or resume the thread (or export SIRSI_AGENT_ID and SIRSI_THREAD_ID) and claim again with the same --thread", sess.Agent)
	case agent != sess.Agent:
		return fmt.Sprintf("claim names agent %q but this session is agent %q; claim as the session's own agent id (check SIRSI_AGENT_ID)", agent, sess.Agent)
	case thread != sess.ThreadID:
		return fmt.Sprintf("--thread %q is not this session's bound thread %q; pass --thread %s (or run from the session that owns %q)", thread, sess.ThreadID, sess.ThreadID, thread)
	}
	return ""
}

func (s *server) checkItemOwner(id string, caller Session) error {
	owner, err := s.store.ItemSession(id)
	if err != nil {
		return err
	}
	if owner == "" || owner == caller.ID {
		return nil
	}
	if s.sameWorkerAcrossRemint(owner, caller) {
		return nil
	}
	return ErrNotOwner
}

// sameWorkerAcrossRemint answers whether the session recorded as owner and
// caller are the SAME logical worker whose session id changed — the exact
// shape of the session-cache-remint bug (router item 20261001-144907): the
// on-disk session cache is keyed on (agent, runtime_hash, thread_id) and is
// dropped + re-minted whenever any of those change (e.g. a binary rebuild
// between claim and complete), issuing a brand new session id for a worker
// that never actually changed identity.
//
// Equivalence requires ALL of: a NONEMPTY thread identity on both sides (an
// empty thread_id never matches — collapsing unregistered sessions into a
// shared owner would let unrelated callers steal each other's leases), the
// same agent, and — critically — the same HOST, resolved through
// HostIdentity (ADR-067 §3.3) so a hostname/machine-id alias doesn't defeat
// the check. A nonempty thread_id is NOT proof of an active registered
// thread — the Rule of Ra gate that would catch an unregistered thread
// defaults to "log", not "enforce" — so this is an audience/scope gate
// (same agent, same thread string, same host), not a registration check.
// Host equivalence is NOT optional: MintSessionForThread accepts a
// caller-supplied agent/thread with no registration check of its own, so
// agent+thread alone can be reproduced by a second, unrelated,
// correctly-authenticated session on a DIFFERENT host — exactly the
// cross-host lease theft codex-pantheon's adversarial review proved against
// the agent+thread-only version of this check (router item 20261001-154515,
// PR947 CHANGES REQUIRED): a second host mints its own session claiming the
// owner's agent/thread strings, then completes the owner's lease with a
// copied token. Same-host processes that share host credentials and a
// copied agent/thread/token remain within that host's trust boundary; this
// check does not claim per-process authentication, only cross-host denial.
// A resolution failure (owner session gone/revoked, or HostIdentity itself
// erroring) fails closed: no equivalence, same as before this fallback
// existed.
func (s *server) sameWorkerAcrossRemint(ownerSessionID string, caller Session) bool {
	if caller.ThreadID == "" || caller.Host == "" {
		return false
	}
	ownerSess, err := s.store.GetSession(ownerSessionID)
	if err != nil {
		return false
	}
	if ownerSess.ThreadID == "" || ownerSess.ThreadID != caller.ThreadID || ownerSess.Agent != caller.Agent || ownerSess.Host == "" {
		return false
	}
	ownerHost, err := s.store.HostIdentity(ownerSess.Host)
	if err != nil {
		return false
	}
	callerHost, err := s.store.HostIdentity(caller.Host)
	if err != nil {
		return false
	}
	return ownerHost != "" && ownerHost == callerHost
}

func (s *server) checkTaskOwner(agent, taskID string, caller Session) error {
	owner, err := s.store.TaskSession(agent, taskID)
	if err != nil {
		s.recordTaskLeaseEvent(taskID, agent, "claim_check", caller, "error", err.Error())
		return err
	}
	if owner == "" || owner == caller.ID {
		s.recordTaskLeaseEvent(taskID, agent, "claim_check", caller, "allowed", "")
		return nil
	}
	if s.sameWorkerAcrossRemint(owner, caller) {
		s.recordTaskLeaseEvent(taskID, agent, "claim_check", caller, "allowed", "same worker across session remint")
		return nil
	}
	s.recordTaskLeaseEvent(taskID, agent, "claim_check", caller, "refused", "owned by a different session")
	return ErrNotOwner
}

// recordTaskLeaseEvent is best-effort: a logging failure must never turn a
// claim/bind decision that already happened into a request failure (unlike
// the audience gate, which the mutation depends on). It is also skipped on
// an empty caller session (the pre-authenticate paths, e.g. MintSession,
// never carry a task-ownership decision to log).
func (s *server) recordTaskLeaseEvent(taskID, agent, op string, caller Session, verdict, reason string) {
	if caller.ID == "" {
		return
	}
	entry := TaskLeaseLogEntry{
		TS: s.opts.now().UTC().Format(time.RFC3339Nano), TaskID: taskID, Agent: agent, Op: op,
		SessionID: caller.ID, ThreadID: caller.ThreadID, Host: caller.Host, Verdict: verdict, Reason: reason,
	}
	if err := s.store.RecordTaskLeaseEvent(entry); err != nil {
		s.logf("task-lease-log: record %s for %s/%s failed: %v", op, agent, taskID, err)
	}
}

func (s *server) writeCallErr(w http.ResponseWriter, method string, err error) {
	if method == "YieldTaskLease" && errors.Is(err, ErrTaskYieldRefused) {
		writeErr(w, http.StatusConflict, "ErrTaskYieldRefused", err.Error())
		return
	}
	if method == "ResumeTaskClaim" && errors.Is(err, ErrTaskResumeInput) {
		writeErr(w, http.StatusBadRequest, "ErrTaskResumeInput", err.Error())
		return
	}
	if method == "ResumeTaskClaim" && errors.Is(err, ErrTaskResumeRefused) {
		writeErr(w, http.StatusConflict, "ErrTaskResumeRefused", err.Error())
		return
	}
	if errors.Is(err, schedule.ErrReservationRefused) {
		writeErr(w, http.StatusConflict, "ErrReservationRefused", err.Error())
		return
	}
	if errors.Is(err, schedule.ErrInvalidReservation) {
		// Unnamed on the wire, text unchanged: a client older than this
		// answer prints the same "HTTP <code>: <message>" line it did for 500.
		writeErr(w, http.StatusBadRequest, "", method+": "+err.Error())
		return
	}
	if errors.Is(err, ErrLaneScope) {
		writeErr(w, http.StatusForbidden, "ErrLaneScope", err.Error())
		return
	}
	if errors.Is(err, ErrRetirementIndexMissing) {
		writeErr(w, http.StatusConflict, "ErrRetirementIndexMissing", err.Error())
		return
	}
	if errors.Is(err, ErrInvalidInput) {
		writeErr(w, http.StatusBadRequest, "ErrInvalidInput", err.Error())
		return
	}
	if sn := sentinelName(err); sn != "" {
		we := &wireError{Name: sn, Message: err.Error()}
		var wf *schedule.WaiterFirstError
		if errors.As(err, &wf) {
			we.Detail, _ = json.Marshal(wf)
		}
		writeJSON(w, http.StatusOK, wireResponse{Error: we})
		return
	}
	if dbConnectFailed(err) {
		// The call never reached the database, so nothing was committed and a
		// retry is safe even for a mutation. The detail stays in the log: pgx's
		// message carries the connection target.
		s.logf("db unreachable on %s: %v", method, err)
		writeErr(w, http.StatusServiceUnavailable, "", "ledger unavailable: database unreachable (retry)")
		return
	}
	s.logf("call %s failed (500): %s", method, scrubDBTarget(err.Error()))
	writeErr(w, http.StatusInternalServerError, "", method+": "+err.Error())
}

// dbTargetRe matches what a driver error can carry of its target or secret: a
// postgres URL (userinfo, host, db), libpq key=value host/password/user, and
// the socket addresses a broken connection reports ("write tcp a:p->b:p").
var dbTargetRe = regexp.MustCompile(`(?i)postgres(?:ql)?://\S+|\b(?:host|hostaddr|password|user|dbname)=\S+|\b(?:tcp|udp) \S+|\b\d{1,3}(?:\.\d{1,3}){3}(?::\d+)?`)

func scrubDBTarget(msg string) string { return dbTargetRe.ReplaceAllString(msg, "[redacted]") }

// dbConnectFailed reports a failure to ESTABLISH a database connection (pgx
// wraps every such failure as "failed to connect to ..."), as opposed to a
// query that ran and failed or ran out of its own deadline.
func dbConnectFailed(err error) bool {
	return err != nil && strings.Contains(err.Error(), "failed to connect to ")
}

// Sign is the request signature both sides compute:
// hex(HMAC-SHA256(secret, method \n nonce \n body)).
func Sign(secret, method, nonce string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(method))
	mac.Write([]byte{'\n'})
	mac.Write([]byte(nonce))
	mac.Write([]byte{'\n'})
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

// bootstrapHost is the host name recorded for the ServerOptions.Token path.
const bootstrapHost = "*"

// sameIdentity reports whether two identity strings resolve to the same machine
// (ADR-067 §3.3): equal strings always do; different strings do ONLY when a
// live, adopted host token ties both to one machine id. The bool is the verdict;
// a non-nil error is a STORE failure (map to 503), never an auth verdict.
func (s *server) sameIdentity(a, b string) (bool, error) {
	if a == b {
		return true, nil
	}
	ida, err := s.store.HostIdentity(a)
	if err != nil {
		return false, err
	}
	idb, err := s.store.HostIdentity(b)
	if err != nil {
		return false, err
	}
	return ida == idb, nil
}

// hostForBearer resolves the bearer to a host: the bootstrap token → "*",
// a minted per-host token → its host, anything else → not authorized. The
// third result is a STORE failure (not an auth verdict) and maps to 503.
//
// The fifth result is the authenticated token's id ("" for the bootstrap token): the only source of
// sessions.token_id, so a client can never choose it. The sixth is that token's adopted machine id
// (host_tokens.machine_id, "" until adopted and for the bootstrap token): the only input the lane-pin
// verdict takes from the caller, read by the same lookup as the rest of the record.
func (s *server) hostForBearer(r *http.Request) (string, map[string]bool, bool, string, string, error) {
	h := r.Header.Get("Authorization")
	const p = "Bearer "
	if !strings.HasPrefix(h, p) {
		return "", nil, false, "", "", nil
	}
	got := strings.TrimSpace(strings.TrimPrefix(h, p))
	if subtle.ConstantTimeCompare([]byte(got), []byte(s.opts.Token)) == 1 {
		return bootstrapHost, nil, true, "", "", nil
	}
	t, err := s.store.LookupHostToken(got)
	switch {
	case err == nil:
		// scope is nil for an unscoped host token (every pre-v25 token): the lane API is not applied to it.
		return t.Host, scopeSet(t.Agents), true, t.ID, t.MachineID, nil
	case errors.Is(err, ErrTokenUnknown), errors.Is(err, ErrTokenRevoked):
		return "", nil, false, "", "", nil
	default:
		return "", nil, false, "", "", err
	}
}

// gzipped compresses responses for clients that ask (Go's transport asks and decodes transparently, so every
// existing client and relay benefits with no client change). 2026-10-18: an old-build Horus supervisor's
// ListSince returned 18.8 MB of JSON every 1-2 min and took 5-25 s against the relay's 25 s client timeout.
func gzipped(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			h(w, r)
			return
		}
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Add("Vary", "Accept-Encoding")
		zw, _ := gzip.NewWriterLevel(w, gzip.BestSpeed)
		defer func() { _ = zw.Close() }()
		h(gzipWriter{ResponseWriter: w, w: zw}, r)
	}
}

type gzipWriter struct {
	http.ResponseWriter
	w *gzip.Writer
}

func (g gzipWriter) Write(b []byte) (int, error) { return g.w.Write(b) }

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *server) logf(format string, args ...any) {
	if s.opts.Log != nil {
		s.opts.Log(format, args...)
		return
	}
	fmt.Fprintf(os.Stderr, format+"\n", args...)
}

func writeErr(w http.ResponseWriter, code int, name, msg string) {
	writeJSON(w, code, wireResponse{Error: &wireError{Name: name, Message: msg}})
}
