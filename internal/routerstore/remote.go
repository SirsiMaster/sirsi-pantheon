package routerstore

// ADR-062 §2/§3 (rs-09, rs-10): the HTTP client is itself a Store, and it
// signs every request with a service-minted session key.
//
// Wire contract (serve.go is the other half):
//   POST {base}/v1/call/{Method}
//   Authorization:     Bearer <host token>
//   X-Sirsi-Session:   <session id>              (all methods but MintSession)
//   X-Sirsi-Nonce:     <unixms>.<random hex>     single use, ±60 s
//   X-Sirsi-Runtime:   <sha256 of this executable>
//   X-Sirsi-Signature: hex(HMAC-SHA256(secret, method \n nonce \n body))
//   body:   {"args":[...]}            positional, JSON-encoded Go values
//   200:    {"result":[...]}          every non-error return, in order
//   200:    {"error":{"name":"ErrNoWork","message":"..."}}  sentinel by NAME
//   4xx/5xx: {"error":{"message":"..."}}                  non-sentinel
//
// The session (id + secret) is minted once per (host, agent, runtime) and
// cached at ~/.sirsi/sessions/<agent>.<runtime>.json (0600). A runtime change (new
// binary) yields a different hash, so the cached session is dropped and a new
// one minted — the service revokes the old one on first mismatch anyway.

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/maat/schedule"
	"github.com/SirsiMaster/sirsi-pantheon/internal/machineid"
)

// sentinelErrors is the closed set that crosses the wire by name.
// TestSentinelsRoundTrip pins the list.
var sentinelErrors = map[string]error{
	"ErrTaskResumeInput":        ErrTaskResumeInput,
	"ErrInvalidInput":           ErrInvalidInput,
	"ErrLegacyThreadWriter":     ErrLegacyThreadWriter,
	"ErrRetirementIndexMissing": ErrRetirementIndexMissing,
	"ErrTaskYieldRefused":       ErrTaskYieldRefused,
	"ErrTaskResumeRefused":      ErrTaskResumeRefused,
	"ErrNotComplete":            ErrNotComplete,
	"ErrBreakerOpen":            ErrBreakerOpen,
	"ErrOverQuota":              ErrOverQuota,
	"ErrRecipientSaturated":     ErrRecipientSaturated,
	"ErrIdentifierTaken":        ErrIdentifierTaken,
	"ErrLanePaused":             ErrLanePaused,
	"ErrNoWork":                 ErrNoWork,
	"ErrNoClaimableTask":        ErrNoClaimableTask,
	"ErrLeaseInvalid":           ErrLeaseInvalid,
	"ErrTerminal":               ErrTerminal,
	"ErrLeaseHeld":              ErrLeaseHeld,
	"ErrBudgetExceeded":         ErrBudgetExceeded,
	"ErrReasonRequired":         ErrReasonRequired,
	"ErrIncompleteEvidence":     ErrIncompleteEvidence,
	"ErrNotFound":               ErrNotFound,
	"ErrAlreadyClosed":          ErrAlreadyClosed,
	"ErrConcurrentTaskUpdate":   ErrConcurrentTaskUpdate,
	"ErrTaskExists":             ErrTaskExists,
	"ErrSessionUnknown":         ErrSessionUnknown,
	"ErrSessionRevoked":         ErrSessionRevoked,
	"ErrNotOwner":               ErrNotOwner,
	"ErrTokenUnknown":           ErrTokenUnknown,
	"ErrTokenRevoked":           ErrTokenRevoked,
	"ErrHostMismatch":           ErrHostMismatch,
	"ErrServiceUnavailable":     ErrServiceUnavailable,
	"ErrUnregistered":           ErrUnregistered,
	"ErrThreadUnknown":          ErrThreadUnknown,
	"ErrThreadAuthority":        ErrThreadAuthority,
	"ErrWorkerAnswers":          ErrWorkerAnswers,
	"ErrLanePinMismatch":        ErrLanePinMismatch,
	"ErrReceiptInvalid":         ErrReceiptInvalid,
	"ErrReceiptUnverifiable":    ErrReceiptUnverifiable,
	"ErrWaiterFirst":            schedule.ErrWaiterFirst,
	"ErrReservationRefused":     schedule.ErrReservationRefused,
	"ErrNotQueued":              schedule.ErrNotQueued,
}

// ErrServiceUnavailable is a transient service/database failure (HTTP 503):
// the caller should back off and retry; nothing about its credentials changed.
var ErrServiceUnavailable = errors.New("routerstore: router service unavailable (retry)")

// ErrRemoteOutcomeUnknown means a request may have taken effect and must be
// reconciled before it is retried.
var ErrRemoteOutcomeUnknown = errors.New("routerstore: OUTCOME UNKNOWN")

// hideMutationRedirect prevents net/http from parsing or following a Location
// before the caller has classified the first response's outcome.
type hideMutationRedirect struct{ next http.RoundTripper }

func (t hideMutationRedirect) RoundTrip(req *http.Request) (*http.Response, error) {
	response, err := t.next.RoundTrip(req)
	if response != nil && response.StatusCode >= 300 && response.StatusCode < 400 {
		copy := *response
		copy.Header = response.Header.Clone()
		copy.Header.Del("Location")
		return &copy, err
	}
	return response, err
}

// Preserve cancellation for legacy transports that rely on CancelRequest.
func (t hideMutationRedirect) CancelRequest(req *http.Request) {
	if c, ok := t.next.(interface{ CancelRequest(*http.Request) }); ok {
		c.CancelRequest(req)
	}
}

func sentinelName(err error) string {
	for name, s := range sentinelErrors {
		if errors.Is(err, s) {
			return name
		}
	}
	return ""
}

// wireSentinel is a sentinel the service returned, carrying its full message.
type wireSentinel struct {
	sentinel error
	msg      string
}

func (e *wireSentinel) Error() string { return e.msg }
func (e *wireSentinel) Unwrap() error { return e.sentinel }

type wireError struct {
	Name    string `json:"name,omitempty"`
	Message string `json:"message"`
	// Detail carries the structured payload of a typed refusal (today only
	// *schedule.WaiterFirstError) so the client can rebuild it. Additive: old
	// peers ignore it and still see the sentinel by Name.
	Detail json.RawMessage `json:"detail,omitempty"`
}

type wireRequest struct {
	Args []json.RawMessage `json:"args"`
}

type wireResponse struct {
	Result []json.RawMessage `json:"result,omitempty"`
	Error  *wireError        `json:"error,omitempty"`
	// LanePin is stamped by the service on a successful Wait only (ADR-065 rs-37 B PR 4). Additive: an old client
	// ignores it, and an old service omits it, which the informer reads as "no attestation".
	LanePin *LanePinAttestation `json:"lane_pin,omitempty"`
	// MachineIDAdopted is stamped with LanePin: whether the bearer token has adopted a machine id (never the id).
	// A pointer so an old service (field absent) reads as unknown, not as "not adopted".
	MachineIDAdopted *bool `json:"machine_id_adopted,omitempty"`
}

// LanePinAttestation is the service's statement about one Wait: whether lane-pin enforcement is on, and the
// verdict (a LanePinVerdict name) for the lane the caller waited on, computed from the bearer token the service
// authenticated. Nothing in it comes from the caller. Enforcement refuses only a mismatch, so only
// Enforced && Verdict == LanePinMatch proves the lane is pinned to the caller's machine.
type LanePinAttestation struct {
	Enforced bool   `json:"enforced"`
	Verdict  string `json:"verdict"`
}

// NotifyPollInterval is the Wait long-poll length ListenNotify uses. An idle Wait
// sends no bytes until it returns, and the spool relay gives up on a silent service
// after relayHeaderTimeout (20 s), so this MUST stay a few seconds under it. At 25 s
// every idle poll through a relay failed (Dec 20: "no attestation: Wait failed").
const NotifyPollInterval = 15 * time.Second

type attestSlotKey struct{}
type adoptedSlotKey struct{}

// TokenMachineIDAdopted reports whether the service says this client's host token has adopted a machine id, from
// one short served Wait on the client's own lane (no new verb). nil with a nil error = the service did not say
// (an old service); an error means the service could not be asked. Read-only.
func (rs *RemoteStore) TokenMachineIDAdopted(ctx context.Context) (*bool, error) {
	var adopted *bool
	ctx, cancel := context.WithTimeout(context.WithValue(ctx, adoptedSlotKey{}, &adopted), rs.perCall+time.Second)
	defer cancel()
	var woke bool
	if err := rs.callCtx(ctx, "Wait", []any{rs.agent, 10 * time.Millisecond}, &woke); err != nil {
		return nil, err
	}
	return adopted, nil
}

// RemoteStore is the Store implementation that speaks to `sirsi router serve`.
type RemoteStore struct {
	base    string
	token   string
	client  *http.Client
	perCall time.Duration

	host, agent, runtime string
	threadID             string // SIRSI_THREAD_ID: the registered thread this process works for (Rule of Ra)
	sessionHint          string // this process's provider session id; set only when an env thread is bound with no marker
	adoptTried           bool   // the actual-thread lookup runs at most once per client
	sessionDir           string // "" disables the on-disk cache (tests)

	mu           sync.Mutex
	mintGate     chan struct{}
	sessionEpoch uint64
	session      Session // ID + Secret once minted
	// rejected holds dropped session IDs, so a cache file that cannot be
	// removed is never adopted again.
	rejected    map[string]bool
	identityErr error
	// readSessionFile is construction-time test configuration. Nil uses os.ReadFile.
	readSessionFile func(string) ([]byte, error)
	// now is injectable for the freshness tests.
	now func() time.Time
}

var _ Store = (*RemoteStore)(nil)

// NewRemoteStore builds a client for base with a host bearer token. The agent
// id comes from SIRSI_AGENT_ID (falls back to the hostname); the runtime hash
// is this executable's SHA-256. Like OpenPath/OpenPostgres it is for Resolve()
// and tests only.
// IdentityHook, when set, supplies the (agent, threadID) for a new store whenever
// SIRSI_AGENT_ID / SIRSI_THREAD_ID are absent from the environment. The CLI
// installs one that reads this session's markers so an interactive call carries
// its registered thread (the Rule of Ra, ADR-062 20b.2). It is nil in library
// and test use (env-only), and it must NEVER call os.Setenv — process-wide
// identity leaks into spawned children (PR #730). Each field falls back
// independently: the hook fills only what the environment left empty.
var IdentityHook func() (agent, threadID string)

// SessionIDHook returns this process's provider session id ("" when it has none).
// Used only to look up, server-side, the thread this session registered when no
// writable marker could carry it (sandboxed workers). Nil in library/test use.
var SessionIDHook func() string

// EnvUseMachineIDHost opts THIS process into claiming a stable machine id
// (internal/machineid.MachineID — the hardware UUID) instead of os.Hostname()
// as its auth identity. Off by default: os.Hostname() is what every existing
// token and thread record on the fleet is bound to today, and the server has
// no safe way to bridge the two shapes automatically (a runtime "one side
// looks migrated" heuristic was drafted and rejected — internal/routerstore/serve.go's
// threadAuthority is indistinguishable, by string content alone, from a
// genuine cross-host attack; TestThreadAuthorityIsHostScoped catches exactly
// this if the bridge is reintroduced). Flipping this on a host BEFORE its
// token and existing thread records are re-minted/migrated for its machine id
// 403s that host exactly as the M1↔M5 hostname fight did on 2026-09-15 —
// this only removes the VOLATILITY (a stable id instead of a name DHCP/mDNS
// can rewrite), it does not remove the need to migrate deliberately.
const EnvUseMachineIDHost = "SIRSI_ROUTER_USE_MACHINE_ID"

// EnvCloudHost declares a scoped logical executor, never physical identity.
// The server still enforces the exact host-token binding.
const EnvCloudHost = "SIRSI_ROUTER_CLOUD_HOST"

func NewRemoteStore(base, token string) *RemoteStore {
	return newRemoteStore(base, token, nil)
}

// callerBinding is copied at construction, before any session is loaded or
// transport is built. Explicit callers never consult the ambient identity hook.
type callerBinding struct{ agent, thread string }

func newRemoteStore(base, token string, caller *callerBinding) *RemoteStore {
	displayHost, _ := os.Hostname() // readable name; the agent-id fallback below, and the default auth claim
	host := displayHost
	var identityErr error
	if strings.TrimSpace(os.Getenv(EnvUseMachineIDHost)) != "" {
		if id := machineid.MachineID(); id != "" {
			host = id
		}
		// id == "": platform exposes no machine id (non-Mac/Linux, or the probe
		// failed) — keep the hostname claim rather than authenticate as "".
	}
	if cloudHost := strings.TrimSpace(os.Getenv(EnvCloudHost)); cloudHost != "" {
		if !validCloudExecutorHost(cloudHost) || strings.TrimSpace(os.Getenv(EnvUseMachineIDHost)) != "" {
			identityErr = errors.New("invalid or conflicting cloud executor host identity")
		} else {
			host = cloudHost
		}
	}
	agent := strings.TrimSpace(os.Getenv("SIRSI_AGENT_ID"))
	threadID := strings.TrimSpace(os.Getenv("SIRSI_THREAD_ID"))
	if caller != nil {
		agent, threadID = caller.agent, caller.thread
	}
	markerBound := false
	if caller == nil && IdentityHook != nil {
		hookAgent, hookThread := IdentityHook()
		hookAgent, hookThread = strings.TrimSpace(hookAgent), strings.TrimSpace(hookThread)
		if agent == "" {
			agent = hookAgent
		}
		// A dispatched child inherits the wake controller's SIRSI_THREAD_ID (the
		// dispatcher binding). Once the child registered its OWN session thread
		// for the same agent, that session marker is the actual executor and
		// beats the injected env thread. The marker is keyed on this process's
		// own provider session id, must name the same agent, and the service
		// still verifies the thread is registered to that agent on this host
		// when the session is minted, so this asserts nothing the server trusts.
		if threadID != "" && hookThread != "" && hookThread != threadID && hookAgent != "" && hookAgent == agent {
			threadID = hookThread
		}
		// Adopt the marker's thread only when it belongs to the agent we are
		// about to bind as. A thread is meaningful only paired with its own
		// agent, so an env-supplied foreign SIRSI_AGENT_ID must never inherit a
		// marker thread that names a different agent (SSA 2026-09-10, PR #731):
		// that would mint an incoherent (agentA, threadOfAgentB) audience. When
		// they disagree, the foreign agent stays threadless until it supplies
		// its own SIRSI_THREAD_ID.
		if threadID == "" && hookThread != "" && hookAgent != "" && hookAgent == agent {
			threadID = hookThread
		}
		markerBound = hookThread != "" && hookThread == threadID
	}
	// An env thread with no marker behind it may be an inherited dispatcher
	// binding whose real session thread no writable marker could carry; remember
	// the session id so ensureSession can look the actual thread up server-side.
	sessionHint := ""
	if caller == nil && SessionIDHook != nil && threadID != "" && !markerBound {
		sessionHint = strings.TrimSpace(SessionIDHook())
	}
	if agent == "" {
		// A dispatched consumer's lane is named by the wake loop's contract
		// (SIRSI_ROUTER_AGENT). Without this a consumer that has no SIRSI_AGENT_ID
		// and no session marker authenticated as the hostname, and every such actor
		// on the host shared one identity (claude-pantheon / codex-pantheon, 2026-10-02).
		agent = strings.TrimSpace(os.Getenv("SIRSI_ROUTER_AGENT"))
	}
	if agent == "" {
		agent = displayHost // readable ("Mac", "M1.local"), not the UUID auth claim
	}
	dir := ""
	if home, err := os.UserHomeDir(); err == nil && caller == nil {
		dir = filepath.Join(home, ".sirsi", "sessions")
	}
	client := &http.Client{}
	if d := SpoolDir(base); d != "" {
		// spool:// — the lane has no network (ADR-062 20a.1b). Requests travel
		// as files through the relay, which holds the host token; this side
		// carries none and signs exactly as over HTTP.
		client.Transport = newSpoolTransport(d, agent)
		base, token = "http://spool", ""
	} else if t := pinTransport(os.Getenv(EnvSPKIPin), base); t != nil {
		client.Transport = t // opt-in TLS public-key pinning (remote_pin.go)
	}
	return &RemoteStore{
		identityErr: identityErr,
		base:        strings.TrimRight(base, "/"),
		token:       token,
		client:      client,
		perCall:     35 * time.Second, // CLIENT-side call budget. Must exceed the 30s spool wait, or it cancels a spool round-trip before the relay answers; the old 5s also canceled a warm ~3-4s full-ledger ListAll outright (SSA 2026-09-11, confirmed by a client negative control). ListAll's own QueryContext is now server-bound too (rs-26, serve.go's per-request timeout), so this ceiling and the server's deadline both apply. A LOCAL SQLiteStore's ExportMarkdown, by contrast, has no server injecting a deadline — its context.Background() bounds nothing.
		host:        host,
		agent:       agent,
		threadID:    threadID,
		sessionHint: sessionHint,
		runtime:     RuntimeHash(),
		sessionDir:  dir,
		now:         func() time.Time { return time.Now().UTC() },
	}
}

// NewMemoryOnlyRemoteStore preserves the ordinary authenticated transport and
// actual runtime identity, but never reads, writes, prunes or deletes disk
// session caches. Operator maintenance must not persist derived credentials.
// Sessions may still be minted and retained in this client's memory.
func NewMemoryOnlyRemoteStore(base, token string) *RemoteStore {
	store := NewRemoteStore(base, token)
	store.sessionDir = ""
	return store
}

// NewMemoryOnlyRemoteStoreForCaller retains an existing service's credentials
// and one explicit registered audience in memory. It neither resolves a local
// store nor consults another caller's on-disk session cache.
func NewMemoryOnlyRemoteStoreForCaller(base, token, agent, thread, pin string) (*RemoteStore, error) {
	if strings.TrimSpace(agent) == "" || strings.TrimSpace(thread) == "" || token == "" || SpoolDir(base) != "" {
		return nil, errors.New("routerstore: existing direct authority and registered caller required")
	}
	store := newRemoteStore(base, token, &callerBinding{agent: agent, thread: thread})
	store.sessionDir = ""
	// Reuse relay transport behavior with the selected relay's pin rather than
	// substituting an ambient pin. No global environment swap.
	client := newRelayHTTPClient()
	cfg, err := pinConfig(pin, base, &tls.Config{MinVersion: tls.VersionTLS12})
	if err != nil {
		return nil, err
	}
	if cfg != nil {
		client.Transport.(*http.Transport).TLSClientConfig = cfg
	}
	store.client = client
	return store, nil
}

var (
	runtimeOnce sync.Once
	runtimeHash string
)

// RuntimeHash is the SHA-256 of the running executable — the "runtime"
// identity claim bound into a session at mint (ADR-062 §3). Computed once.
func RuntimeHash() string {
	runtimeOnce.Do(func() {
		runtimeHash = computeRuntimeHash() // runtimehash.go: disk-cached by binary identity
	})
	return runtimeHash
}

// ensureSession uses a cancellable mint gate. The state mutex protects cache
// state only, never a network wait. Existing caller/runtime/cache bindings apply.
func (rs *RemoteStore) ensureSession(ctx context.Context) (Session, error) {
	if err := ctx.Err(); err != nil {
		return Session{}, err
	}
	rs.mu.Lock()
	if rs.session.ID != "" {
		sess := rs.session
		rs.mu.Unlock()
		return sess, nil
	}
	if rs.mintGate == nil {
		rs.mintGate = make(chan struct{}, 1)
	}
	gate := rs.mintGate
	rs.mu.Unlock()
	select {
	case gate <- struct{}{}:
	case <-ctx.Done():
		return Session{}, ctx.Err()
	}
	defer func() { <-gate }()
	if err := ctx.Err(); err != nil {
		return Session{}, err
	}
	rs.mu.Lock()
	if rs.session.ID != "" {
		sess := rs.session
		rs.mu.Unlock()
		return sess, nil
	}
	epoch := rs.sessionEpoch
	rs.mu.Unlock()
	rs.adoptActualThread(ctx)
	readSessionFile := os.ReadFile
	if rs.readSessionFile != nil {
		readSessionFile = rs.readSessionFile
	}
	if rs.sessionDir != "" {
		for _, path := range rs.sessionPaths() {
			if b, err := readSessionFile(path); err == nil {
				var cached Session
				if json.Unmarshal(b, &cached) == nil && cached.ID != "" && cached.Secret != "" && cached.RuntimeHash == rs.runtime && cachedThreadFits(cached.ThreadID, rs.threadID) {
					rs.mu.Lock()
					if rs.sessionEpoch != epoch {
						rs.mu.Unlock()
						return Session{}, ErrSessionUnknown
					}
					if rs.rejected[cached.ID] {
						rs.mu.Unlock()
						continue
					}
					rs.session = cached
					rs.mu.Unlock()
					return cached, nil
				}
			}
		}
	}
	var minted Session
	mintMethod, mintArgs := "MintSession", []any{rs.host, rs.agent, rs.runtime}
	if rs.threadID != "" {
		mintMethod, mintArgs = "MintSessionForThread", []any{rs.host, rs.agent, rs.runtime, rs.threadID}
	}
	if err := rs.callUnsignedCtx(ctx, mintMethod, mintArgs, &minted); err != nil {
		return Session{}, fmt.Errorf("routerstore: mint session: %w", err)
	}
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return Session{}, err
	}
	if rs.sessionEpoch != epoch {
		return Session{}, ErrSessionUnknown
	}
	rs.session = minted
	if rs.sessionDir != "" {
		if err := os.MkdirAll(rs.sessionDir, 0o700); err == nil {
			b, _ := json.Marshal(minted)
			for _, path := range rs.sessionPaths() {
				_ = os.WriteFile(path, b, 0o600)
			}
			pruneSessionCache(rs.sessionDir, 7*24*time.Hour)
		}
	}
	return minted, nil
}

// adoptActualThread rebinds a client whose env thread is an inherited dispatcher
// binding to the thread THIS provider session registered, found by the registering
// session id on the service's own record, so it needs no writable marker (a codex
// sandbox cannot write one). Only a live thread of the same agent and host whose
// record names this session qualifies; the service still verifies the binding at
// mint. Any failure or no match keeps the env thread. Runs once, under mintGate.
func (rs *RemoteStore) adoptActualThread(ctx context.Context) {
	if rs.sessionHint == "" || rs.threadID == "" || rs.adoptTried {
		return
	}
	rs.adoptTried = true
	probe := &RemoteStore{base: rs.base, token: rs.token, client: rs.client, perCall: rs.perCall,
		host: rs.host, agent: rs.agent, runtime: rs.runtime, threadID: rs.threadID, now: rs.now, adoptTried: true}
	// Only active/idle/blocked rows qualify below, all non-terminal, so the live read answers exactly what
	// the whole history did (it was ~10 MB for every process that minted a session). A service that predates
	// ListNonTerminalThreads is the only reason to fall back; any other error keeps the env thread.
	recs, err := probe.ListNonTerminalThreadsContext(ctx)
	if err != nil && strings.Contains(err.Error(), "no such store method") {
		recs, err = probe.ListThreadsContext(ctx)
	}
	if err != nil {
		return
	}
	best, bestSeen := "", time.Time{}
	for _, r := range recs {
		if r.Agent != rs.agent || r.Host != rs.host {
			continue
		}
		switch r.Status {
		case "active", "idle", "blocked":
		default:
			continue
		}
		var p struct {
			SessionID string `json:"session_id"`
		}
		if json.Unmarshal(r.Payload, &p) != nil || p.SessionID != rs.sessionHint {
			continue
		}
		if r.ThreadID == rs.threadID {
			return // the env thread is already this session's own
		}
		seen, _ := time.Parse(time.RFC3339Nano, r.LastSeenAt)
		if best == "" || seen.After(bestSeen) {
			best, bestSeen = r.ThreadID, seen
		}
	}
	if best != "" {
		rs.threadID = best
	}
}

// cachedThreadFits requires exact caller binding, including the legacy empty
// binding. Missing thread identity must never borrow another conversation's
// authority from the last same-agent cache write. Resolve the real registered
// provider session instead; a cache cannot safely supply a missing identity.
func cachedThreadFits(cached, want string) bool {
	return cached == want
}

func (rs *RemoteStore) sessionPath() string {
	return filepath.Join(rs.sessionDir, strings.ReplaceAll(rs.agent, "/", "_")+"."+runtimeTag(rs.runtime)+".json")
}

// runtimeTag is the cache-key form of the runtime hash. A session is valid only for the executable that minted it, so the
// cache is keyed by runtime: two binaries acting as the same agent (older and newer wake loops that all fall back to the hostname)
// each keep their own session instead of overwriting and invalidating each other's on every call.
func runtimeTag(runtime string) string {
	if len(runtime) > 12 {
		runtime = runtime[:12]
	}
	if runtime == "" {
		return "unknown"
	}
	return strings.ReplaceAll(runtime, "/", "_")
}

// sessionPaths defines this caller's cache custody for reads, writes AND drops.
// Bound threads own only their per-thread path. Publishing into or deleting the
// shared per-agent legacy path let coordination sessions clobber primary lease
// owners. Do not migrate that ambiguous cache: remint the same real thread using
// the existing server's same-host/agent/thread ownership checks.
func (rs *RemoteStore) sessionPaths() []string {
	if rs.threadID == "" {
		return []string{rs.sessionPath()}
	}
	per := strings.TrimSuffix(rs.sessionPath(), ".json") + "." + strings.ReplaceAll(rs.threadID, "/", "_") + ".json"
	return []string{per}
}

// pruneSessionCache removes session cache files untouched for maxAge. A cache file is keyed by (agent, thread, runtime), so a
// binary that stopped running leaves its files behind; without this the directory grows with every upgrade. Best effort, bounded
// to the first 2000 directory entries, and it only touches *.json files that look like a cached session.
func pruneSessionCache(dir string, maxAge time.Duration) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	cut := time.Now().Add(-maxAge)
	for i, e := range entries {
		if i >= 2000 {
			return
		}
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		info, err := e.Info()
		if err != nil || info.ModTime().After(cut) {
			continue
		}
		path := filepath.Join(dir, e.Name())
		if b, err := os.ReadFile(path); err == nil && strings.Contains(string(b), `"runtime_hash"`) {
			_ = os.Remove(path)
		}
	}
}

// dropSession forgets the session so the next call mints a fresh one
// (used when the service reports it unknown or revoked).
func (rs *RemoteStore) dropSession() {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	rs.dropSessionLocked()
}

// dropSessionIfCurrent ignores a delayed rejection for a session another call
// has already replaced. Only the session used for this request may be dropped.
func (rs *RemoteStore) dropSessionIfCurrent(id string) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if id == "" {
		return
	}
	if rs.session.ID == "" {
		// A cache load or mint may be in flight. Preserve the existing epoch
		// fence without deleting a cache that another process could own.
		rs.sessionEpoch++
		return
	}
	if rs.session.ID != id {
		return
	}
	rs.dropSessionLocked()
}

func (rs *RemoteStore) dropSessionLocked() {
	if id := rs.session.ID; id != "" {
		if rs.rejected == nil {
			rs.rejected = map[string]bool{}
		}
		rs.rejected[id] = true
	}
	rs.session = Session{}
	rs.sessionEpoch++
	if rs.sessionDir != "" {
		for _, path := range rs.sessionPaths() {
			_ = os.Remove(path)
		}
	}
}

func (rs *RemoteStore) nonce() string {
	r, _ := randomHex(8)
	return strconv.FormatInt(rs.now().UnixMilli(), 10) + "." + r
}

// call performs one signed RPC. outs receive the non-error results in order.
func (rs *RemoteStore) call(method string, args []any, outs ...any) error {
	ctx, cancel := context.WithTimeout(context.Background(), rs.perCall)
	defer cancel()
	return rs.callCtx(ctx, method, args, outs...)
}

// ImportReceiptPage reads one bounded import receipt page from the service.
func (rs *RemoteStore) ImportReceiptPage(batchID string, from, limit int) (ImportReceiptPage, error) {
	var page ImportReceiptPage
	err := rs.call("ImportReceiptPage", []any{batchID, from, limit}, &page)
	return page, err
}

// ImportAuthorityID reads or initializes the remote logical ledger identity.
func (rs *RemoteStore) ImportAuthorityID() (string, error) {
	var id string
	err := rs.call("ImportAuthorityID", nil, &id)
	return id, err
}

func (rs *RemoteStore) callCtx(ctx context.Context, method string, args []any, outs ...any) error {
	if method == "Put" {
		return fmt.Errorf("routerstore: remote Put is disabled; use guarded import or message lifecycle operations")
	}
	if method == "Backfill" {
		if len(args) != 1 {
			return fmt.Errorf("%w: remote import requires a retained batch ID", ErrInvalidInput)
		}
		envelope, ok := args[0].([]any)
		if !ok || len(envelope) != 4 || envelope[0] != "guarded-import.v3" {
			return fmt.Errorf("%w: remote import requires BackfillWithBatch and a retained batch ID", ErrInvalidInput)
		}
	}
	if method == "UpsertThreadCAS" && len(args) == 1 {
		if record, ok := args[0].(ThreadRecord); ok && (record.CreateOnly || record.UpdateOnlyAgent != "" || record.Expected != nil || record.RetireWithReceipt || record.AcknowledgeReceipt || record.ResumeSuspended) {
			// An old server cannot decode this array as a ThreadRecord, so it
			// refuses before writing instead of ignoring a new restriction.
			version := "thread-insert-only.v1"
			if record.UpdateOnlyAgent != "" || record.Expected != nil || record.RetireWithReceipt || record.AcknowledgeReceipt {
				compact, err := compactOwnedThread(record)
				if err != nil {
					return err
				}
				if record.ResumeSuspended {
					version = "thread-resume-snapshot.v1"
				} else if record.AcknowledgeReceipt {
					version = "thread-retirement-ack.v1"
				} else if record.RetireWithReceipt {
					version = "thread-retirement-receipt.v1"
				} else {
					version = "thread-owned-update.v4"
				}
				args = []any{[]any{version, compact}}
			} else {
				args = []any{[]any{version, record}}
			}
		}
	}
	sess, err := rs.ensureSession(ctx)
	if err != nil {
		return err
	}
	err = rs.do(ctx, method, args, &sess, outs...)
	if errors.Is(err, ErrSessionUnknown) || errors.Is(err, ErrSessionRevoked) {
		// One re-mint, then surface the error: a revoked runtime keeps failing.
		rs.dropSessionIfCurrent(sess.ID)
		if sess2, e := rs.ensureSession(ctx); e == nil {
			return rs.do(ctx, method, args, &sess2, outs...)
		}
	}
	return err
}

// BackfillWithBatch imports against a caller-retained batch ID. The caller must
// preserve the ID before calling, including across a process or network failure.
func (rs *RemoteStore) BackfillWithBatch(batchID, authorityID string, items []Item) (BackfillReport, error) {
	var report BackfillReport
	if err := ValidateImportBatchID(batchID); err != nil {
		return report, err
	}
	if err := ValidateImportBatchID(authorityID); err != nil {
		return report, err
	}
	err := rs.call("Backfill", []any{[]any{"guarded-import.v3", batchID, authorityID, items}}, &report)
	if err != nil {
		return report, fmt.Errorf("routerstore: import batch %s: %w", batchID, err)
	}
	if report.BatchID != batchID {
		return report, fmt.Errorf("routerstore: import batch %s: response identity mismatch", batchID)
	}
	return report, nil
}

// callUnsigned is MintSession's path: host token only, no caller ctx (used
// directly by the context-free MintSessionForThread interface method — the
// Store interface predates ctx-taking methods). It gets its own perCall
// budget, same as call().
func (rs *RemoteStore) callUnsigned(method string, args []any, outs ...any) error {
	ctx, cancel := context.WithTimeout(context.Background(), rs.perCall)
	defer cancel()
	return rs.callUnsignedCtx(ctx, method, args, outs...)
}

// callUnsignedCtx is callUnsigned's ctx-aware twin, used by ensureSession so a
// session mint triggered by a ctx-taking call (ListAll) actually races the
// caller's deadline instead of an independent one (SSA review, PR #746: a
// pre-canceled ListAll still ran MintSession to completion on its own timeout
// because ensureSession/callUnsigned built context.Background() internally).
// rs.perCall is still applied as a ceiling, same reasoning as ListAll.
func (rs *RemoteStore) callUnsignedCtx(ctx context.Context, method string, args []any, outs ...any) error {
	ctx, cancel := context.WithTimeout(ctx, rs.perCall)
	defer cancel()
	return rs.do(ctx, method, args, nil, outs...)
}

func (rs *RemoteStore) do(ctx context.Context, method string, args []any, sess *Session, outs ...any) error {
	if rs.identityErr != nil {
		return rs.identityErr
	}
	req := wireRequest{Args: make([]json.RawMessage, 0, len(args))}
	for _, a := range args {
		b, err := json.Marshal(a)
		if err != nil {
			return fmt.Errorf("routerstore: remote %s: encode arg: %w", method, err)
		}
		req.Args = append(req.Args, b)
	}
	body, _ := json.Marshal(req)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, rs.base+"/v1/call/"+method, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("routerstore: remote %s: %w", method, err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+rs.token)
	if sess != nil {
		n := rs.nonce()
		httpReq.Header.Set("X-Sirsi-Session", sess.ID)
		httpReq.Header.Set("X-Sirsi-Nonce", n)
		httpReq.Header.Set("X-Sirsi-Runtime", rs.runtime)
		httpReq.Header.Set("X-Sirsi-Signature", Sign(sess.Secret, method, n, body))
	}
	client := rs.client
	if !isPureRead(method) {
		// A redirect can replay a POST after its first destination has acted.
		// Use a copy so concurrent calls and pure-read redirect behavior are unchanged.
		copy := *rs.client
		next := copy.Transport
		if next == nil {
			next = http.DefaultTransport
		}
		copy.Transport = hideMutationRedirect{next: next}
		copy.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		client = &copy
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		return fmt.Errorf("routerstore: remote %s: %w", method, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if !isPureRead(method) && resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return fmt.Errorf("%w: remote %s returned HTTP %d; check its state before retrying", ErrRemoteOutcomeUnknown, method, resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return fmt.Errorf("routerstore: remote %s: read: %w", method, err)
	}
	var wr wireResponse
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &wr); err != nil {
			return fmt.Errorf("routerstore: remote %s: HTTP %d, non-JSON body: %.200s", method, resp.StatusCode, raw)
		}
	}
	if wr.Error != nil {
		if s, ok := sentinelErrors[wr.Error.Name]; ok {
			if s == schedule.ErrWaiterFirst && len(wr.Error.Detail) > 0 {
				var wf schedule.WaiterFirstError
				if json.Unmarshal(wr.Error.Detail, &wf) == nil {
					return &wf
				}
			}
			// Keep the service's reason: a bare sentinel ("completion receipt
			// invalid") hid whether the receipt was unmerged, unreadable or already used.
			// A reservation refusal carries its historical text verbatim (it does
			// not embed the sentinel text), so its reason is always kept.
			if msg := wr.Error.Message; msg != s.Error() && (strings.Contains(msg, s.Error()) || (s == schedule.ErrReservationRefused && msg != "")) {
				return &wireSentinel{s, msg}
			}
			return s
		}
		if resp.StatusCode == http.StatusServiceUnavailable {
			return fmt.Errorf("%w: %s", ErrServiceUnavailable, wr.Error.Message)
		}
		if method == "SendGuarded" && resp.StatusCode == http.StatusAccepted && wr.Error.Name == "queued" {
			if rs.holdCopy(args, wr.Error.Message) {
				return fmt.Errorf("routerstore: remote %s: HTTP %d: %s%s", method, resp.StatusCode, wr.Error.Message, heldCopyNote())
			}
		}
		// Session errors arrive as 401 text; classify them so callCtx can re-mint.
		msg := wr.Error.Message
		switch {
		case strings.Contains(msg, ErrSessionUnknown.Error()):
			return ErrSessionUnknown
		case strings.Contains(msg, ErrSessionRevoked.Error()):
			return ErrSessionRevoked
		}
		return fmt.Errorf("routerstore: remote %s: HTTP %d: %s", method, resp.StatusCode, msg)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("routerstore: remote %s: HTTP %d", method, resp.StatusCode)
	}
	if slot, ok := ctx.Value(attestSlotKey{}).(**LanePinAttestation); ok {
		*slot = wr.LanePin
	}
	if slot, ok := ctx.Value(adoptedSlotKey{}).(**bool); ok {
		*slot = wr.MachineIDAdopted
	}
	if len(wr.Result) != len(outs) {
		return fmt.Errorf("routerstore: remote %s: expected %d results, got %d", method, len(outs), len(wr.Result))
	}
	for i, out := range outs {
		if err := json.Unmarshal(wr.Result[i], out); err != nil {
			return fmt.Errorf("routerstore: remote %s: decode result %d: %w", method, i, err)
		}
	}
	return nil
}

// ── methods that cannot be generated ───────────────────────────────────────

// ListAll takes a context, so it is hand-written rather than generated (the
// stub generator only emits context-free methods). rs.perCall is always
// applied as a ceiling so the client-side per-call budget the generated
// call() gave this method is preserved (WithTimeout takes the earlier of the
// two deadlines). The server injects its own deadline on the read regardless
// (serve.go), which is the true server-side bound (rs-26).
//
// The caller's ctx is honored through session mint and the HTTP round trip
// (callCtx → ensureSession → callUnsignedCtx, all ctx-aware) — but NOT
// through ensureSession's rs.mu.Lock() acquisition itself, which is a plain
// sync.Mutex and not cancellable. A caller queued behind a concurrent mint
// under contention cannot be preempted by its own ctx expiring while waiting
// for that lock (SSA review, PR #748). This is narrower than "unconditionally
// honored" and is a known, undeferred residual — lock contention, not the
// RPC-races-an-independent-timeout gap this fix actually closes.
func (rs *RemoteStore) ListActive(ctx context.Context) ([]Item, error) {
	ctx, cancel := context.WithTimeout(ctx, rs.perCall)
	defer cancel()
	var out []Item
	err := rs.callCtx(ctx, "ListActive", nil, &out)
	return out, err
}

func (rs *RemoteStore) ListSince(ctx context.Context, since string) ([]Item, error) {
	ctx, cancel := context.WithTimeout(ctx, rs.perCall)
	defer cancel()
	var out []Item
	err := rs.callCtx(ctx, "ListSince", []any{since}, &out)
	return out, err
}

func (rs *RemoteStore) ListSinceHeaders(ctx context.Context, since string) ([]Item, error) {
	ctx, cancel := context.WithTimeout(ctx, rs.perCall)
	defer cancel()
	var out []Item
	err := rs.callCtx(ctx, "ListSinceHeaders", []any{since}, &out)
	return out, err
}

func (rs *RemoteStore) ListPage(ctx context.Context, afterID string, limit int) ([]Item, error) {
	ctx, cancel := context.WithTimeout(ctx, rs.perCall)
	defer cancel()
	var out []Item
	err := rs.callCtx(ctx, "ListPage", []any{afterID, limit}, &out)
	return out, err
}

func (rs *RemoteStore) CountClosed(ctx context.Context) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, rs.perCall)
	defer cancel()
	var out int
	err := rs.callCtx(ctx, "CountClosed", nil, &out)
	return out, err
}

func (rs *RemoteStore) ListAll(ctx context.Context) ([]Item, error) {
	ctx, cancel := context.WithTimeout(ctx, rs.perCall)
	defer cancel()
	var out []Item
	err := rs.callCtx(ctx, "ListAll", nil, &out)
	return out, err
}

// Wait is a long poll: the server blocks up to timeout on the store's own
// Wait and answers true when work landed.
func (rs *RemoteStore) Wait(ctx context.Context, agent string, timeout time.Duration) (bool, error) {
	woke, _, err := rs.WaitAttested(ctx, agent, timeout)
	return woke, err
}

// WaitAttested is Wait plus the service's lane-pin attestation for agent. The attestation is nil when the service
// did not stamp one (an old service) and on any error, including ErrLanePinMismatch.
func (rs *RemoteStore) WaitAttested(ctx context.Context, agent string, timeout time.Duration) (bool, *LanePinAttestation, error) {
	if timeout <= 0 {
		timeout = time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout+10*time.Second)
	defer cancel()
	var att *LanePinAttestation
	ctx = context.WithValue(ctx, attestSlotKey{}, &att)
	var woke bool
	err := rs.callCtx(ctx, "Wait", []any{agent, timeout}, &woke)
	if err != nil {
		att = nil
	}
	return woke, att, err
}

// ListenNotify has no cross-process FIFO over HTTP; it is a goroutine that
// long-polls Wait and pulses the channel, backing off when the service is
// unreachable. Closing ctx stops it.
func (rs *RemoteStore) ListenNotify(ctx context.Context, agent string) (<-chan struct{}, error) {
	return rs.ListenNotifyAttested(ctx, agent, nil)
}

// ListenNotifyAttested is ListenNotify that also reports every Wait's outcome to onWait (which may be nil). The
// first poll is short so a caller waiting on its first attestation is not held for a full long-poll.
func (rs *RemoteStore) ListenNotifyAttested(ctx context.Context, agent string, onWait func(*LanePinAttestation, error)) (<-chan struct{}, error) {
	return listenNotifyLoop(ctx, agent, onWait, rs.WaitAttested)
}

// Backoff between back-to-back woke Waits (vars only so a test can shrink them).
var (
	notifyWokeBackoffBase = 2 * time.Second
	notifyWokeBackoffCap  = 20 * time.Second
)

type waitAttestedFn func(ctx context.Context, agent string, timeout time.Duration) (bool, *LanePinAttestation, error)

// listenNotifyLoop is ListenNotifyAttested over an injectable Wait.
//
// Consecutive "woke" answers are paced 2s, 4s, 8s, 16s, then 20s (the cap). Two
// consequences, both deliberate:
//   - A NEW item arriving on an already non-empty inbox is seen up to 20s later
//     (the pulse for the first item was already delivered; the lane is working it).
//   - laneAuth stays fresh: its attestation window is informerAttestFresh = 2*15s+30s
//     = 60s, and attestations arrive once per Wait. After a capped pause the next Wait
//     can find an EMPTY inbox and long-poll a full NotifyPollInterval before it returns,
//     so the worst gap between attestations is cap + 15s + one round trip = 35s + RTT
//     (RTT budgeted at 10s = 45s), leaving 15s of slack. (A 30s cap would be 55s + RTT:
//     a slow call would hold dispatch.) TestNotifyBackoffCapFitsAttestWindow and
//     TestInformerAttestWindowCoversNotifyBackoff pin this.
func listenNotifyLoop(ctx context.Context, agent string, onWait func(*LanePinAttestation, error), wait waitAttestedFn) (<-chan struct{}, error) {
	ch := make(chan struct{}, 1)
	go func() {
		defer close(ch)
		poll := NotifyPollInterval
		if onWait != nil {
			poll = time.Second
		}
		wokes := 0
		for {
			if ctx.Err() != nil {
				return
			}
			woke, att, err := wait(ctx, agent, poll)
			poll = NotifyPollInterval
			if onWait != nil && ctx.Err() == nil {
				onWait(att, err)
			}
			if err != nil {
				wokes = 0
				select {
				case <-ctx.Done():
					return
				case <-time.After(2 * time.Second):
				}
				continue
			}
			if !woke {
				wokes = 0
				continue
			}
			select {
			case ch <- struct{}{}:
			default:
			}
			// Wait answers "woke" at once for as long as the inbox is non-empty, so
			// pace the next one: base, 2x, 4x... capped. A not-woke answer or an
			// error resets it; ctx cancel interrupts the wait.
			d := notifyWokeBackoffBase << min(wokes, 20)
			if d > notifyWokeBackoffCap || d <= 0 {
				d = notifyWokeBackoffCap
			}
			wokes++
			t := time.NewTimer(d)
			select {
			case <-ctx.Done():
				t.Stop()
				return
			case <-t.C:
			}
		}
	}()
	return ch, nil
}

// NotifyAgent asks the service to wake in-process waiters for agent.
func (rs *RemoteStore) NotifyAgent(agent string) { _ = rs.call("NotifyAgent", []any{agent}) }

// NotifyPath names a local FIFO; a remote store has none.
func (rs *RemoteStore) NotifyPath(string) string { return "" }

// Close releases idle connections; the service owns the database handle.
func (rs *RemoteStore) Close() error {
	rs.client.CloseIdleConnections()
	return nil
}

// MintSessionForThread over the wire (host token only, like MintSession).
func (rs *RemoteStore) MintSessionForThread(host, agent, runtimeHash, threadID string) (Session, error) {
	var out Session
	err := rs.callUnsigned("MintSessionForThread", []any{host, agent, runtimeHash, threadID}, &out)
	return out, err
}

// ThreadBinding over the wire.
func (rs *RemoteStore) ThreadBinding(threadID string) (ThreadBinding, error) {
	var out ThreadBinding
	err := rs.call("ThreadBinding", []any{threadID}, &out)
	return out, err
}

func (rs *RemoteStore) ObserveSessionThread(ctx context.Context) (SessionThreadObservation, error) {
	var out SessionThreadObservation
	err := rs.callCtx(ctx, "ObserveSessionThread", nil, &out)
	return out, err
}

// GetThreadRecord over the wire: the bounded own-thread read.
func (rs *RemoteStore) GetThreadRecord(threadID string) (ThreadRecord, error) {
	var out ThreadRecord
	err := rs.call("GetThreadRecord", []any{threadID}, &out)
	return out, err
}

func (rs *RemoteStore) GetThreadRecordContext(ctx context.Context, threadID string) (ThreadRecord, error) {
	var out ThreadRecord
	err := rs.callCtx(ctx, "GetThreadRecord", []any{threadID}, &out)
	return out, err
}

// RecordAudience is server-side only; a lane never writes the audit log itself.
func (rs *RemoteStore) RecordAudience(AudienceEntry) error {
	return errors.New("routerstore: RecordAudience is not served over the wire")
}

// AudienceSince over the wire (read-only, exempt from the gate).
func (rs *RemoteStore) AudienceSince(since string) (AudienceReport, error) {
	var out AudienceReport
	err := rs.call("AudienceSince", []any{since}, &out)
	return out, err
}

// RecordTaskLeaseEvent is server-side only; a lane never writes the
// task-lease audit log itself.
func (rs *RemoteStore) RecordTaskLeaseEvent(TaskLeaseLogEntry) error {
	return errors.New("routerstore: RecordTaskLeaseEvent is not served over the wire")
}

// TaskLeaseEventsSince over the wire (read-only, exempt from the gate).
func (rs *RemoteStore) TaskLeaseEventsSince(agent, taskID, since string) ([]TaskLeaseLogEntry, error) {
	var out []TaskLeaseLogEntry
	err := rs.call("TaskLeaseEventsSince", []any{agent, taskID, since}, &out)
	return out, err
}

// Context-taking siblings for bounded producer calls; wire methods/auth stay unchanged.
func (rs *RemoteStore) GetContext(ctx context.Context, id string) (Item, error) {
	var out Item
	e := rs.callCtx(ctx, "Get", []any{id}, &out)
	return out, e
}
func (rs *RemoteStore) InboxContext(ctx context.Context, agent string) ([]Item, error) {
	var out []Item
	e := rs.callCtx(ctx, "Inbox", []any{agent}, &out)
	return out, e
}
func (rs *RemoteStore) ListThreadsContext(ctx context.Context) ([]ThreadRecord, error) {
	var out []ThreadRecord
	e := rs.callCtx(ctx, "ListThreads", nil, &out)
	return out, e
}
func (rs *RemoteStore) ListNonTerminalThreadsContext(ctx context.Context) ([]ThreadRecord, error) {
	var out []ThreadRecord
	e := rs.callCtx(ctx, "ListNonTerminalThreads", nil, &out)
	return out, e
}
func (rs *RemoteStore) SendGuardedContext(ctx context.Context, req SendReq) (string, bool, error) {
	var id string
	var deduped bool
	e := rs.callCtx(ctx, "SendGuarded", []any{req}, &id, &deduped)
	return id, deduped, e
}

// callFabricCtx caps only the new Fabric reads, including session acquisition.
// Generic callCtx preserves caller-owned budgets such as Wait's long poll.
func (rs *RemoteStore) callFabricCtx(ctx context.Context, method string, args []any, outs ...any) error {
	ctx, cancel := context.WithTimeout(ctx, rs.perCall)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return err
	}
	return rs.callCtx(ctx, method, args, outs...)
}

// Contextual siblings preserve wire method, positional arguments and auth.
// They cancel client HTTP/spool waiting, not already-dispatched remote SQL/work.
func (rs *RemoteStore) ListTasksContext(ctx context.Context, agent string) ([]Task, error) {
	var out []Task
	err := rs.callFabricCtx(ctx, "ListTasks", []any{agent}, &out)
	return out, err
}
func (rs *RemoteStore) OperationalAgentsContext(ctx context.Context) ([]string, error) {
	var out []string
	err := rs.callFabricCtx(ctx, "OperationalAgents", nil, &out)
	return out, err
}
func (rs *RemoteStore) ClassifyLaneContext(ctx context.Context, agent string, wakeRoutable bool, recentWithin time.Duration) (LaneOperationalState, error) {
	var out LaneOperationalState
	err := rs.callFabricCtx(ctx, "ClassifyLane", []any{agent, wakeRoutable, recentWithin}, &out)
	return out, err
}
