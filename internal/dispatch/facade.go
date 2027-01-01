// Package dispatch is the ONE send/read facade over the router — Router v2
// Phase 3 (PRD ROUTER_V2_DURABLE_DISPATCH; ADR-035 axiom 1: one executable
// dispatch authority).
//
// Before this package, the two item-emitting surfaces had drifted into two
// implementations: the CLI (`sirsi router send`) wrote items/*.md via
// internal/work, while the MCP handler (router_submit) wrote to the
// proposals//reviews//decisions/ directories + state.json inboxes — the
// pre-ADR-024 model that was retired ("ONE inbox: items/ only"). Both now
// call THIS facade:
//
//   - Writes commit to the routerstore FIRST — idempotency key, per-sender
//     quotas, and circuit breakers run BEFORE anything is dispatched (§2b
//     axioms 4–7). No store row, no dispatch. Over-quota updates a throttle
//     singleton and refuses; it never appends.
//   - The items/<id>.md audit view is then dual-written byte-identically to
//     the file router's own format (§2b axiom 8). A failed audit write
//     degrades loudly but does not undo the dispatch.
//   - Reads are dual-source ONLY until the cutover (routercfg.StoreWake): with
//     the cutover live the store is the sole authority and the file leg is
//     dropped entirely, because `close` writes the store alone and a frozen
//     items/<id>.md would otherwise resurrect closed work forever.
//
// Register/heartbeat stay with the mature thread registry (internal/router);
// folding them in is Phase-4 scope, deliberately not duplicated here (Rule 0).
package dispatch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/routercfg"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
	"github.com/SirsiMaster/sirsi-pantheon/internal/work"
)

// Facade is the single dispatch entry point shared by the CLI verbs and the
// MCP router_* handlers.
type Facade struct {
	store routerstore.Store
	root  string // <repo>/.agents/idea-router
	// schemaGap is non-zero when the store is newer than this binary and the
	// facade fell back to the read-only subset. Surfaces MUST render its banner
	// rather than presenting a partial view as complete.
	schemaGap routerstore.SchemaGap
}

// Store exposes the shared durable store to sibling read models. Facade.Close
// remains the owner of the handle; callers must not close it directly.
func (f *Facade) Store() routerstore.Store { return f.store }

// Open resolves the repo's router root and the canonical durable router
// service (outside any git tree, PRD /goal #2).
// SIRSI_ROUTER_DB overrides the store path — REQUIRED for tests and sandboxes
// so a test send can never write a row into the live store (the "test
// binaries reaching the user" storm class, PR #151).
func Open(repoRoot string) (*Facade, error) {
	// Path resolution and parent-dir creation live in routerstore.Resolve
	// (ADR-062 §1): one resolver for every verb, so no consumer can drift.
	store, err := routerstore.Resolve()
	if err != nil {
		// FAIL CLOSED. An earlier version fell back to a read-only handle here so
		// surfaces could keep rendering through a schema gap. That was wrong at
		// this layer: this facade is the WRITE path, and a read-only store made
		// close/send "succeed" in the file mirror while silently failing in the
		// store — a split brain, which is strictly worse than the blackout it was
		// meant to prevent. Read-only belongs to READ surfaces only, which call
		// routerstore.OpenReadOnly directly and render the gap banner.
		return nil, err
	}
	return New(filepath.Join(repoRoot, ".agents", "idea-router"), store), nil
}

// SchemaGap reports whether this facade is reading a store newer than the
// binary, and how to say so. Zero value means fully compatible.
func (f *Facade) SchemaGap() routerstore.SchemaGap { return f.schemaGap }

// OpenRoot is Open for callers that already hold the router root
// (<repo>/.agents/idea-router) rather than the repo root. Same store
// resolution; it just skips the join. Keeps callers from reconstructing the
// repo root with filepath.Dir(filepath.Dir(...)), which is wrong for any root
// that is not literally two levels below a repo (every t.TempDir(), for one).
func OpenRoot(routerRoot string) (*Facade, error) {
	f, err := Open(routerRoot) // resolves the store; root is overwritten below
	if err != nil {
		return nil, err
	}
	f.root = routerRoot
	return f, nil
}

// New builds a facade over an explicit root and store (test injection).
func New(root string, store routerstore.Store) *Facade {
	return &Facade{store: store, root: root}
}

// Close releases the store handle.
func (f *Facade) Close() error { return f.store.Close() }

// AddTask validates both the owning identity and the normalized responsible
// party before the store can mutate. "self" is syntax, never an identity.
func (f *Facade) AddTask(t routerstore.Task) error {
	if err := f.ValidateAgent("task owner", t.Agent); err != nil {
		return err
	}
	if strings.TrimSpace(t.ResponsibleParty) == "" || t.ResponsibleParty == "self" {
		t.ResponsibleParty = t.Agent
	}
	if err := f.ValidateAgent("responsible party", t.ResponsibleParty); err != nil {
		return err
	}
	return f.store.AddTask(t)
}

// UpdateTask validates the final task state before mutation, including an
// unchanged legacy responsible party. This makes remediation explicit rather
// than silently carrying an undeclared identity into a new write.
func (f *Facade) UpdateTask(agent, taskID string, u routerstore.TaskUpdate) (routerstore.Task, error) {
	if err := f.ValidateAgent("task owner", agent); err != nil {
		return routerstore.Task{}, err
	}
	current, err := f.store.GetTask(agent, taskID)
	if err != nil {
		return routerstore.Task{}, err
	}
	responsible := current.ResponsibleParty
	if u.ResponsibleParty != "" {
		responsible = u.ResponsibleParty
	}
	if responsible == "self" {
		responsible = agent
		u.ResponsibleParty = agent
	}
	if err := f.ValidateAgent("responsible party", responsible); err != nil {
		return routerstore.Task{}, err
	}
	return f.store.UpdateTask(agent, taskID, u)
}

// SendResult reports one guarded dispatch.
type SendResult struct {
	ID        string
	To        string // the validated recipient after retired-name resolution
	Deduped   bool   // an idempotent duplicate — the existing item was returned
	AuditPath string // the items/<id>.md audit view (empty if its write failed)
	// Warning is set when the recipient is in the backlog warn band
	// (routerstore.RecipientWarnAt): the send landed, but the lane is not draining.
	Warning string
}

// SendFailure describes whether a failed send returned a known committed item.
// An empty ID may be a refusal or a transport failure with an unknown outcome.
func SendFailure(result SendResult, err error) string {
	if result.ID == "" {
		return fmt.Sprintf("send failed; outcome may be unknown: %v", err)
	}
	if result.Deduped {
		return fmt.Sprintf("send returned existing item %s; reconcile by ID and do not retry: %v", result.ID, err)
	}
	return fmt.Sprintf("send committed item %s; reconcile by ID and do not retry: %v", result.ID, err)
}

// Send is THE write path (§2b axiom 4). Guards run before dispatch:
// idempotency (a retried/rephrased duplicate returns the existing id),
// per-sender quotas (ErrOverQuota — throttle singleton updated, nothing
// appended), and circuit breakers (ErrBreakerOpen). Success means the store
// row exists; the markdown audit view is then dual-written with the same id.
func (f *Facade) Send(from, to, title, msgType, instructions string) (SendResult, error) {
	return f.SendContext(context.Background(), from, to, title, msgType, instructions)
}

func (f *Facade) SendContext(ctx context.Context, from, to, title, msgType, instructions string) (SendResult, error) {
	if err := work.EnsureRoot(f.root); err != nil {
		return SendResult{}, fmt.Errorf("dispatch: ensure root: %w", err)
	}
	if err := f.ValidateAgent("sender", from); err != nil {
		return SendResult{}, err
	}
	// A retired name delivers to its successor (ADR-072 C5): senders still
	// holding an old name must not refill a mailbox nobody watches.
	to, err := f.resolveRecipient(to)
	if err != nil {
		return SendResult{}, err
	}
	if err = f.ValidateAgent("recipient", to); err != nil {
		return SendResult{}, err
	}
	if err := routerstore.ValidateRecipientDelivery(f.registryFile(), to); err != nil {
		return SendResult{}, err
	}
	req := routerstore.SendReq{From: from, To: to, Title: title, Type: msgType, Instructions: instructions}
	var id string
	var deduped bool
	if cs, ok := f.store.(interface {
		SendGuardedContext(context.Context, routerstore.SendReq) (string, bool, error)
	}); ok {
		id, deduped, err = cs.SendGuardedContext(ctx, req)
	} else {
		if err = ctx.Err(); err != nil {
			return SendResult{}, err
		}
		id, deduped, err = f.store.SendGuarded(req)
	}
	if err != nil {
		return SendResult{}, err // refused: no store row, no dispatch (§2b axiom 8)
	}
	res := SendResult{ID: id, To: to, Deduped: deduped}
	// Advisory only: an unreadable load never fails a send that already landed.
	if load, lerr := f.store.RecipientLoad(to); lerr == nil {
		res.Warning = load.Warning(to)
	}
	// After the cutover the store row IS the record — no items/<id>.md audit view
	// is written, consumers wake via `router wait`, and Show/Close read the store.
	if routercfg.StoreWake() {
		return res, nil
	}
	itemsDir := filepath.Join(f.root, "items")
	var path string
	if exporter, ok := f.store.(interface {
		ExportItemLocalContext(context.Context, string, string) (string, error)
	}); ok {
		path, err = exporter.ExportItemLocalContext(ctx, itemsDir, id)
	} else if err = ctx.Err(); err == nil {
		path, err = f.store.ExportItem(itemsDir, id)
	}
	if err != nil {
		// The dispatch HAPPENED (store row committed); the audit view failed.
		// Loud, not fatal — the sweep flags store-only items, and ExportMarkdown
		// can regenerate every audit file from the store.
		return res, fmt.Errorf("dispatch: item %s dispatched but local audit projection failed: %w", id, err)
	}
	res.AuditPath = path
	return res, nil
}

// RegistryPath picks the agents.json this host reads for a router root. The default is
// the working tree; the router package installs the origin-pinned snapshot logic so a
// send is validated against the same registry the rest of the fabric reads (A35: a pin
// that only some readers honor is a false assurance).
var RegistryPath = func(root string) string { return filepath.Join(root, "agents.json") }

func (f *Facade) registryFile() string { return RegistryPath(f.root) }

// ValidateAgent enforces ADR-054 declared identity at the shared facade
// boundary. Eligibility is registry declaration, never live-thread state.
func (f *Facade) ValidateAgent(party, id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return fmt.Errorf("dispatch: %s is required", party)
	}
	registryPath := f.registryFile()
	if id == "user" {
		return fmt.Errorf("dispatch: invalid %s %q: user is a legacy alias; use declared identity %q for new writes", party, id, "owner")
	}
	data, err := os.ReadFile(registryPath)
	if err != nil {
		return fmt.Errorf("dispatch: validate %s: read agents.json: %w", party, err)
	}
	var reg struct {
		Agents map[string]struct {
			ID           string   `json:"id"`
			Type         string   `json:"type"`
			Repo         string   `json:"repo"`
			Cwd          string   `json:"cwd"`
			Workstream   string   `json:"workstream"`
			Capabilities []string `json:"capabilities"`
			Wake         struct {
				Mechanism string `json:"mechanism"`
			} `json:"wake"`
		} `json:"agents"`
	}
	if err := json.Unmarshal(data, &reg); err != nil {
		return fmt.Errorf("dispatch: validate %s: parse agents.json: %w", party, err)
	}
	cfg, ok := reg.Agents[id]
	if !ok {
		return undeclaredAgentError(party, id, registryPath)
	}
	// Existing registry rows call the repo root `cwd`; accept that established
	// spelling while new registrations migrate to the explicit `repo` field.
	if strings.TrimSpace(cfg.ID) == "" || strings.TrimSpace(cfg.Type) == "" ||
		(strings.TrimSpace(cfg.Repo) == "" && strings.TrimSpace(cfg.Cwd) == "") ||
		strings.TrimSpace(cfg.Workstream) == "" || strings.TrimSpace(cfg.Wake.Mechanism) == "" {
		return undeclaredAgentError(party, id, registryPath)
	}
	switch strings.TrimSpace(cfg.Wake.Mechanism) {
	case "launchagent", "session-message", "routine", "cli-spawn", "none", "owner-surface":
	default:
		return fmt.Errorf("dispatch: invalid %s %q in %s: wake.mechanism %q is outside the ADR-054 wake matrix (launchagent, session-message, routine, cli-spawn, none, owner-surface)", party, id, registryPath, cfg.Wake.Mechanism)
	}
	return nil
}

func (f *Facade) agentHasCapability(id, wanted string) (bool, error) {
	data, err := os.ReadFile(f.registryFile())
	if err != nil {
		return false, err
	}
	var reg struct {
		Agents map[string]struct {
			Capabilities []string `json:"capabilities"`
		} `json:"agents"`
	}
	if err := json.Unmarshal(data, &reg); err != nil {
		return false, err
	}
	for _, capability := range reg.Agents[id].Capabilities {
		if capability == wanted {
			return true, nil
		}
	}
	return false, nil
}

func undeclaredAgentError(party, id, registryPath string) error {
	return fmt.Errorf("dispatch: invalid %s %q: identity is not fully declared in %s; required fields: id, type, repo (legacy cwd accepted), workstream, wake.mechanism", party, id, registryPath)
}

// Inbox lists open items addressed to agent. Post-cutover it is the store's
// open rows, full stop. Pre-cutover it is the Phase-4 dual-read window: the
// canonical files (which legacy writers still produce) merged with the store's
// open rows, union by id, so a store row whose audit file failed to write is
// never invisible (§2b axiom 8: a stale or missing file cannot change
// lifecycle).
func (f *Facade) Inbox(agent string) ([]work.Item, error) {
	if strings.TrimSpace(agent) != "" {
		if err := f.ValidateAgent("acting agent", agent); err != nil {
			return nil, err
		}
	}
	// Post-cutover the store is the SOLE authority and the file leg is a frozen
	// legacy copy: `close` writes the store only, so an items/<id>.md left at
	// `status: open` outlives its own closure and resurrects as a phantom on
	// every read — forever, fleet-wide, waking agents onto work finished weeks
	// ago. Reading store-only is what makes the cutover actually a cutover.
	if routercfg.StoreWake() {
		rows, err := f.store.Inbox(agent)
		if err != nil {
			return nil, fmt.Errorf("store inbox unavailable (store is the cutover authority): %w", err)
		}
		items := make([]work.Item, 0, len(rows))
		for _, r := range rows {
			items = append(items, itemFromRow(r))
		}
		sortItemsByID(items)
		return items, nil
	}
	items, err := work.ListInbox(f.root, agent)
	if err != nil {
		return nil, err
	}
	rows, err := f.store.Inbox(agent)
	if err != nil {
		// Pre-cutover only (the cutover path returned above): the store is merely
		// additive here, so a broken store must not strand the canonical file
		// inbox — degrade to files rather than fail the surface.
		return items, nil //nolint:nilerr // pre-cutover: files stay readable
	}
	seen := make(map[string]bool, len(items))
	for _, it := range items {
		seen[it.ID] = true
	}
	for _, r := range rows {
		if seen[r.ID] {
			continue
		}
		// seen holds only file-OPEN items, so a row missing from it is either
		// store-only (include) or a stale open mirror of a file closed file-only
		// by a pre-facade binary (skip — the file is canon; a phantom-open row
		// must not resurface a closed item to pull/wait forever).
		if it, getErr := work.Get(f.root, r.ID); getErr == nil && it.Status != "open" {
			continue
		}
		items = append(items, itemFromRow(r))
	}
	sortItemsByID(items)
	return items, nil
}

// ListActive is ListAll for summaries that only need open work: the non-terminal
// items (plus the terminal items they name in blocked_by) and the closed total.
// Post-cutover it reads just those rows from the store; before the cutover it is
// ListAll filtered, so behavior is unchanged there. The full ledger is 13k+ rows
// and 6-20 s per call on the service, which under concurrency became the 30 s
// spool timeouts every lane reported.
func (f *Facade) ListActive() ([]work.Item, int, error) {
	return f.ListActiveContext(context.Background())
}

func (f *Facade) ListActiveContext(ctx context.Context) (items []work.Item, closed int, err error) {
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	if routercfg.StoreWake() {
		rows, rerr := f.store.ListActive(ctx)
		if rerr != nil {
			return nil, 0, fmt.Errorf("store list unavailable (store is the cutover authority): %w", rerr)
		}
		n, cerr := f.store.CountClosed(ctx)
		if cerr != nil {
			return nil, 0, fmt.Errorf("store count unavailable (store is the cutover authority): %w", cerr)
		}
		items = make([]work.Item, 0, len(rows))
		for _, r := range rows {
			items = append(items, itemFromRow(r))
		}
		sortItemsByID(items)
		return items, n, nil
	}
	all, lerr := f.ListAll()
	if lerr != nil {
		return nil, 0, lerr
	}
	for _, it := range all {
		if it.Status == "closed" {
			closed++
			continue
		}
		items = append(items, it)
	}
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	return items, closed, nil
}

// ListRecent is ListAll bounded to open work plus items closed since `since`: what
// pace and turnaround surfaces need. Post-cutover it reads only those rows from the
// store; before the cutover it filters ListAll, so behavior is unchanged there.
func (f *Facade) ListRecent(since time.Time) ([]work.Item, error) {
	if routercfg.StoreWake() {
		// Headers only: the board reads who/what/when, never bodies (~19 MB per 8-day call
		// with them). A service older than ListSinceHeaders 404s it; fall back so client and
		// service can roll out in either order.
		at := since.UTC().Format(time.RFC3339)
		rows, err := f.store.ListSinceHeaders(context.Background(), at)
		if err != nil && strings.Contains(err.Error(), "no such store method") {
			rows, err = f.store.ListSince(context.Background(), at)
		}
		if err != nil {
			return nil, fmt.Errorf("store list unavailable (store is the cutover authority): %w", err)
		}
		items := make([]work.Item, 0, len(rows))
		for _, r := range rows {
			items = append(items, itemFromRow(r))
		}
		sortItemsByID(items)
		return items, nil
	}
	return f.ListAll()
}

// ListAll returns every item (open AND closed) as the dual-read union of the
// file router and the store, deduped by id. This is the read path for whole-
// fabric summaries (`router status`, the menubar router signal) so they report
// accurately after the cutover, when open items exist only as store rows.
func (f *Facade) ListAll() ([]work.Item, error) {
	// Same authority rule as Inbox: post-cutover the store row IS the record, so
	// unioning the frozen files inflates every whole-fabric count (open AND
	// closed) with items the store already resolved.
	if routercfg.StoreWake() {
		rows, err := routerstore.ListAllPaged(context.Background(), f.store, routerstore.ListPageMax)
		if err != nil {
			return nil, fmt.Errorf("store list unavailable (store is the cutover authority): %w", err)
		}
		items := make([]work.Item, 0, len(rows))
		for _, r := range rows {
			items = append(items, itemFromRow(r))
		}
		sortItemsByID(items)
		return items, nil
	}
	items, err := work.ListAll(f.root)
	if err != nil {
		return nil, err
	}
	rows, err := f.store.ListAll(context.Background())
	if err != nil {
		// Pre-cutover only (the cutover path returned above): the store is merely
		// additive here, so a broken store must not blind the caller — degrade to
		// the canonical files rather than fail the surface.
		return items, nil //nolint:nilerr // pre-cutover: files stay readable
	}
	seen := make(map[string]bool, len(items))
	for _, it := range items {
		seen[it.ID] = true
	}
	for _, r := range rows {
		if seen[r.ID] {
			continue
		}
		items = append(items, itemFromRow(r))
	}
	sortItemsByID(items)
	return items, nil
}

// SetWake records a wake-pass annotation on an item, routing to whichever
// store holds it: the canonical file when one exists (legacy items), else the
// store row (the post-cutover authority, where a store-only item has no file to
// annotate). This lets WakePass annotate — and therefore stay idempotent about —
// items regardless of the cutover state.
func (f *Facade) SetWake(id string, ann work.WakeAnnotation) error {
	// Post-cutover the annotation belongs on the store row. Writing it to the file
	// instead is worse than a stale read: it makes the wake pass an AMPLIFIER of
	// the phantom class, recording wake state onto items closed months ago
	// (claude-home item 20260724-232706 — two claude-ask-eliot rows closed since
	// June were being annotated on every conduit run).
	if routercfg.StoreWake() {
		return f.store.SetWake(id, ann.Status, ann.AttemptedAt, ann.Adapter, ann.Error)
	}
	if _, err := os.Stat(filepath.Join(f.root, "items", id+".md")); err == nil {
		return work.SetWake(f.root, id, ann)
	}
	return f.store.SetWake(id, ann.Status, ann.AttemptedAt, ann.Adapter, ann.Error)
}

// SetBlockedBy replaces one item's dependency edge on the authoritative store,
// with the legacy file kept in sync during the pre-cutover dual-write window.
func (f *Facade) SetBlockedBy(id, blockedBy string) error {
	if routercfg.StoreWake() {
		return f.store.SetBlockedBy(id, blockedBy)
	}
	if err := work.SetBlockedBy(f.root, id, blockedBy); err == nil {
		_ = f.store.SetBlockedBy(id, blockedBy)
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("dispatch: set blocked_by on canonical item %s: %w", id, err)
	}
	return f.store.SetBlockedBy(id, blockedBy)
}

// itemFromRow adapts a store row into the file router's work.Item shape — the
// one conversion every read path shares, so a new column can never be wired
// into some reads and forgotten in others.
func itemFromRow(r routerstore.Item) work.Item {
	return work.Item{
		ID: r.ID, From: r.From, To: r.To, Title: r.Title, Type: r.Type,
		Status: r.Status, Opened: r.Opened, Closed: r.Closed,
		Instructions: r.Instructions, Result: r.Result,
		WakeStatus: r.WakeStatus, WakeAttemptedAt: r.WakeAttemptedAt,
		WakeAdapter: r.WakeAdapter, WakeError: r.WakeError, BlockedBy: r.BlockedBy,
		AckedAt: r.AckedAt,
	}
}

// sortItemsByID keeps the merged inbox in the file router's oldest-first
// order (ids sort chronologically by construction).
func sortItemsByID(items []work.Item) {
	sort.Slice(items, func(i, j int) bool { return items[i].ID < items[j].ID })
}

// Show returns one item's full markdown. Post-cutover it renders the store row —
// the file, if one survives from before the cutover, is frozen at whatever
// status it held when closes stopped touching it, so displaying it would show a
// closed item as open. Pre-cutover it prefers the canonical file (a
// hand-annotated audit view is authoritative for display) and falls back to the
// store row when no file exists (§2b axiom 8: a missing file never hides work).
func (f *Facade) Show(id string) (string, error) {
	if routercfg.StoreWake() {
		return f.renderFromStore(id)
	}
	data, err := os.ReadFile(filepath.Join(f.root, "items", id+".md"))
	if err == nil {
		return string(data), nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("dispatch: read item: %w", err)
	}
	return f.renderFromStore(id)
}

// renderFromStore renders one item from the durable store — the post-cutover
// display path, and the pre-cutover fallback when no audit file exists.
func (f *Facade) renderFromStore(id string) (string, error) {
	rendered, err := f.store.Render(id)
	if err != nil {
		if errors.Is(err, routerstore.ErrNotFound) {
			return "", fmt.Errorf("dispatch: item %s not found (no file, no store row)", id)
		}
		return "", fmt.Errorf("dispatch: render item from store: %w", err)
	}
	return rendered, nil
}

// Get returns one item's parsed form, canonical file first (same authority
// order as Show), store row otherwise — so callers can read from:/title:
// metadata for store-only items, which post-cutover is every new item.
func (f *Facade) Get(id string) (work.Item, error) {
	if routercfg.StoreWake() {
		return f.getFromStore(id)
	}
	it, err := work.Get(f.root, id)
	if err == nil {
		return it, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return work.Item{}, fmt.Errorf("dispatch: read item: %w", err)
	}
	return f.getFromStore(id)
}

// getFromStore reads one item's parsed form from the durable store.
func (f *Facade) getFromStore(id string) (work.Item, error) {
	r, err := f.store.Get(id)
	if err != nil {
		if errors.Is(err, routerstore.ErrNotFound) {
			return work.Item{}, fmt.Errorf("dispatch: item %s not found (no file, no store row)", id)
		}
		return work.Item{}, fmt.Errorf("dispatch: get item from store: %w", err)
	}
	return itemFromRow(r), nil
}

// CloseItem closes the item in both worlds. It closes the canonical file when
// one exists, and closes the store row. Post-cutover there is no file, so the
// close lands in the store alone; pre-facade items may have a file but no store
// row. The only true error is an id that exists in NEITHER place (or a real
// store failure) — an already-closed row is idempotent success.
func (f *Facade) CloseItem(actor, id, result string) error {
	if err := f.ValidateAgent("acting agent", actor); err != nil {
		return err
	}
	item, err := f.Get(id)
	if err != nil {
		return err
	}
	onBehalf, err := f.CheckCloseAuthority(actor, item)
	if err != nil {
		return err
	}
	if onBehalf {
		result = fmt.Sprintf("Closed by declared actor %s on behalf of recipient %s.\n\n%s", actor, item.To, result)
	}
	return f.closeRaw(id, result)
}

// CheckCloseAuthority reports whether actor may close item, and whether it
// would do so on the recipient's behalf (close:any). Callers that act before
// closing (router respond sends first) call it up front so a refused close
// never follows a delivered side effect.
func (f *Facade) CheckCloseAuthority(actor string, item work.Item) (onBehalf bool, err error) {
	// An item addressed to the owner is a decision request only the owner can
	// answer — closing it (directly, or via a "transfer" that closes-then-sends)
	// removes the decision from the owner's board without answering it. Refuse
	// at this single choke point so every caller (close, respond, a future
	// transfer) inherits the guard (Rule A35 — scope the check to the claim).
	if work.IsOwnerRecipient(item.To) {
		return false, fmt.Errorf("dispatch: item %s is addressed to the owner (%q) and cannot be closed by an agent", item.ID, item.To)
	}
	if item.To == actor {
		return false, nil
	}
	allowed, capabilityErr := f.agentHasCapability(actor, "close:any")
	if capabilityErr != nil {
		return false, fmt.Errorf("dispatch: verify delegated-close authority: %w", capabilityErr)
	}
	if !allowed {
		return false, fmt.Errorf("dispatch: acting agent %q cannot close item %s addressed to %q without capability close:any", actor, item.ID, item.To)
	}
	return true, nil
}

// ConvertItemToTask closes an open item and turns it into a task on agent's ledger in one store
// transaction (routerstore.ConvertItemToTask). Same authority as CloseItem: an owner-addressed item is
// refused, and converting another lane's item needs close:any. Store first, then the best-effort file
// mirror, like completeRaw, so a refused convert never leaves a file marked closed.
func (f *Facade) ConvertItemToTask(actor, id, agent, taskID string) (routerstore.Task, error) {
	if err := f.ValidateAgent("acting agent", actor); err != nil {
		return routerstore.Task{}, err
	}
	if err := f.ValidateAgent("ledger agent", agent); err != nil {
		return routerstore.Task{}, err
	}
	item, err := f.Get(id)
	if err != nil {
		return routerstore.Task{}, err
	}
	if work.IsOwnerRecipient(item.To) {
		return routerstore.Task{}, fmt.Errorf("dispatch: item %s is addressed to the owner (%q) and cannot be converted by an agent", id, item.To)
	}
	if item.To != actor {
		allowed, capabilityErr := f.agentHasCapability(actor, "close:any")
		if capabilityErr != nil {
			return routerstore.Task{}, fmt.Errorf("dispatch: verify delegated-close authority: %w", capabilityErr)
		}
		if !allowed {
			return routerstore.Task{}, fmt.Errorf("dispatch: acting agent %q cannot convert item %s addressed to %q without capability close:any", actor, id, item.To)
		}
	}
	t, err := f.store.ConvertItemToTask(id, agent, taskID, actor)
	if err != nil {
		return routerstore.Task{}, fmt.Errorf("dispatch: item %s convert failed: %w", id, err)
	}
	if _, statErr := os.Stat(filepath.Join(f.root, "items", id+".md")); statErr == nil {
		if err := work.Close(f.root, id, "converted to task "+t.Agent+"/"+t.TaskID); err != nil && !errors.Is(err, work.ErrAlreadyClosed) {
			return t, fmt.Errorf("dispatch: item %s converted in the store but file mirror failed: %w", id, err)
		}
	}
	return t, nil
}

// CompleteItem finishes a CLAIMED item (status claimed/working) under its
// live lease token, in both worlds. Unlike CloseItem (which guards on
// status='open' and is for items closed without ever being claimed),
// CompleteItem is the counterpart for the claim→work→finish lifecycle: it
// carries the same owner-recipient and delegated-close authorization as
// CloseItem, then performs the mutation as ONE atomic token-fenced UPDATE
// (routerstore.Store.Complete's leaseFence: lease_token, lease_expires,
// status IN ('claimed','working')) rather than a separate verify-then-close
// pair, which is a TOCTOU window — a reclaim can land between the two calls
// (router item 20261001-131036, codex-pantheon CHANGES REQUIRED PR944).
func (f *Facade) CompleteItem(actor, id, token, result string) error {
	if err := f.ValidateAgent("acting agent", actor); err != nil {
		return err
	}
	item, err := f.Get(id)
	if err != nil {
		return err
	}
	if work.IsOwnerRecipient(item.To) {
		return fmt.Errorf("dispatch: item %s is addressed to the owner (%q) and cannot be completed by an agent", id, item.To)
	}
	if item.To != actor {
		allowed, capabilityErr := f.agentHasCapability(actor, "close:any")
		if capabilityErr != nil {
			return fmt.Errorf("dispatch: verify delegated-close authority: %w", capabilityErr)
		}
		if !allowed {
			return fmt.Errorf("dispatch: acting agent %q cannot complete item %s addressed to %q without capability close:any", actor, id, item.To)
		}
		result = fmt.Sprintf("Closed by declared actor %s on behalf of recipient %s.\n\n%s", actor, item.To, result)
	}
	return f.completeRaw(id, token, result)
}

// completeRaw is CompleteItem's mechanics twin to closeRaw, but ORDERED THE
// OTHER WAY DELIBERATELY: the token-fenced store mutation runs FIRST, and the
// best-effort file mirror only runs once it succeeds. closeRaw mirrors the
// file before its store call, which is exactly how codex-pantheon's PR944
// review caught a split file/store outcome (a store refusal left a file
// already marked closed); fencing here must not reproduce that for a stale
// or reclaimed token.
func (f *Facade) completeRaw(id, token, result string) error {
	if err := f.store.Complete(id, token, result); err != nil {
		return fmt.Errorf("dispatch: item %s complete failed: %w", id, err)
	}
	if _, statErr := os.Stat(filepath.Join(f.root, "items", id+".md")); statErr == nil {
		if err := work.Close(f.root, id, result); err != nil && !errors.Is(err, work.ErrAlreadyClosed) {
			return fmt.Errorf("dispatch: item %s completed in the store but file mirror failed: %w", id, err)
		}
	}
	return nil
}

// AckItem records the recipient's first acknowledgement that an item's body
// was read — A2A property 6, the one gap in
// docs/router-service/A2A_CONTRACT_ASSESSMENT.md — exactly as scoped by
// sirsi-hardware-admin 20260913-071315: it never closes the item and never
// changes completion semantics (CloseItem/Complete still own those).
//
// Recipient-only, deliberately narrower than CloseItem: there is no
// close:any delegation here, because an acknowledgement asserts "I read
// this" and nobody can read on another agent's behalf — a supervisor acking
// for a lane would be the false-green ADR-061 forbids. Idempotent: the store
// keeps the first timestamp and a repeat is a no-op success.
func (f *Facade) AckItem(actor, id string) error {
	if err := f.ValidateAgent("acting agent", actor); err != nil {
		return err
	}
	item, err := f.Get(id)
	if err != nil {
		return err
	}
	if item.To != actor {
		return fmt.Errorf("dispatch: acting agent %q cannot acknowledge item %s addressed to %q — acknowledgement is recipient-only", actor, id, item.To)
	}
	if ackErr := f.store.AckItem(id); ackErr != nil {
		return ackErr
	}
	// Mirror the store's (authoritative, first-wins) stamp into the audit file
	// when one exists — pre-cutover Get/Show read the file first, so an ack
	// recorded only in the store would be invisible exactly where it is read
	// (the wake_* fields follow the same two-world rule). Post-cutover there
	// is no file: ErrNotExist is "nothing to mirror", not a failure — the
	// store row is the record and the ack already succeeded.
	row, readErr := f.store.Get(id)
	if readErr != nil {
		return fmt.Errorf("dispatch: read back acknowledgement for %s: %w", id, readErr)
	}
	if mirrorErr := work.SetAckedAt(f.root, id, row.AckedAt); mirrorErr != nil && !errors.Is(mirrorErr, os.ErrNotExist) {
		return fmt.Errorf("dispatch: mirror acknowledgement into audit file for %s: %w", id, mirrorErr)
	}
	return nil
}

// DismissOwnerItem is the sole exemption to the owner-recipient guard in
// CloseItem: the owner retiring their OWN card. It exists because the guard,
// left unconditional, makes an owner-addressed item permanently uncloseable —
// the owner alias is deliberately absent from agents.json (owner.go: "the
// owner queue has no executable watcher"), so ValidateAgent would reject it
// as an actor before CloseItem's guard is even reached. Scoped narrowly: the
// actor AND the item's recipient must both resolve to an owner alias, so this
// can never be repurposed into a general-purpose close:any bypass.
func (f *Facade) DismissOwnerItem(actor, id, result string) error {
	if !work.IsOwnerRecipient(actor) {
		return fmt.Errorf("dispatch: dismiss requires an owner alias as actor, got %q", actor)
	}
	item, err := f.Get(id)
	if err != nil {
		return err
	}
	if !work.IsOwnerRecipient(item.To) {
		return fmt.Errorf("dispatch: item %s is addressed to %q, not the owner — use close instead", id, item.To)
	}
	return f.closeRaw(id, result)
}

// RefuseLeased refuses an unfenced close of a claimed item. The store refuses it
// too, but only after the file mirror is written or a reply is sent, so the
// check runs first.
func (f *Facade) RefuseLeased(id string) error {
	row, err := f.store.Get(id)
	if errors.Is(err, routerstore.ErrNotFound) {
		return nil // file-only item: nothing can hold a lease on it
	}
	if err != nil {
		return fmt.Errorf("dispatch: cannot check the lease on %s: %w", id, err)
	}
	if row.Status == routerstore.StatusClaimed || row.Status == routerstore.StatusWorking {
		return fmt.Errorf("%w: item %s is leased: pass --lease <token> from 'router claim' (claim it again if yours expired)", routerstore.ErrInvalidInput, id)
	}
	return nil
}

// closeRaw is the actual close mechanics shared by CloseItem and
// DismissOwnerItem: close the file when one exists, close the store row, and
// treat an already-closed row as idempotent success. All authorization
// happens in the caller; the only check here is RefuseLeased.
func (f *Facade) closeRaw(id, result string) error {
	if err := f.RefuseLeased(id); err != nil {
		return err
	}
	fileExists := false
	if _, statErr := os.Stat(filepath.Join(f.root, "items", id+".md")); statErr == nil {
		fileExists = true
	}
	if fileExists {
		if err := work.Close(f.root, id, result); err != nil {
			// An already-closed file may still have a stale open store row (a
			// file-only close by a pre-facade binary). Fall through so the store
			// mirror below heals the phantom instead of it being un-closable.
			if !errors.Is(err, work.ErrAlreadyClosed) {
				return err
			}
		}
	}
	switch storeErr := f.store.CloseItem(id, result); {
	case storeErr == nil, errors.Is(storeErr, routerstore.ErrAlreadyClosed):
		return nil
	case errors.Is(storeErr, routerstore.ErrNotFound):
		// No store row is fine only if we actually closed a file; otherwise the
		// id exists nowhere.
		if fileExists {
			return nil
		}
		return fmt.Errorf("dispatch: item %s not found (no file, no store row)", id)
	default:
		return fmt.Errorf("dispatch: item %s closed but store mirror failed: %w", id, storeErr)
	}
}

// Wait blocks until an open item is addressed to agent or the timeout
// passes, then returns the dual-read inbox (store rows ∪ file items). Items
// sent through the facade wake the waiter event-driven in well under 250ms
// (PRD /goal #1 — the store signals its in-process waiters and the notify
// FIFO); items written by a legacy file-only writer are caught by a bounded 5s
// re-check, which still beats the retired 1s poll loop it replaces at a fifth
// of the wakeups. Returns (nil, nil) on a clean timeout.
//
// The work-check is the union (f.Inbox), NOT the file inbox alone: a store-only
// send — the steady state after the ADR-036 file-write cutover — must wake the
// waiter even when no items/<id>.md exists. Using Inbox here is what lets a
// `/loop` watcher move off the items/ directory-watch onto the store event
// wake without stranding at cutover.
// waitRedeliverAfter bounds the edge-trigger's other direction: a consumer that
// crashed after delivery (cursor written, items never closed) gets the same
// inbox REDELIVERED once the cursor is this old, so edge semantics can never
// strand work forever. One hour keeps redelivery rare without hiding a wedge.
const waitRedeliverAfter = time.Hour

// Wait blocks until the agent's inbox CHANGES, and delivers each inbox state
// exactly once.
//
// It used to be LEVEL-triggered: any non-empty inbox returned instantly. The
// documented /loop arming instruction — injected into every session — calls
// wait in a shell loop, so ONE stuck-open item (owner-gated, tracked, or simply
// unclosed) turned the loop into a full-speed spin: wait returned the same
// unchanged inbox thousands of times. Reported independently twice (router
// items 20260729-225311 and 20260731-182937), and it is the recorded
// fork-storm class (a `router wait` in `while true` while items are open).
//
// Edge semantics via a durable per-agent cursor (a hash of the sorted open item
// ids, stored under the router root):
//   - inbox differs from the cursor → deliver it and advance the cursor;
//     a first-ever wait (no cursor) always delivers, so a consumer arriving to
//     existing work still sees it — the anti-stranding property that made
//     level-triggering tempting in the first place;
//   - inbox unchanged → park on the store FIFO until it changes or the timeout
//     lapses (returning empty), so a stuck item costs ONE wake per timeout
//     period instead of a spin;
//   - cursor older than waitRedeliverAfter → redeliver, so a consumer that
//     died after delivery cannot strand the inbox on its stale cursor.
func (f *Facade) Wait(ctx context.Context, agent string, timeout time.Duration) ([]work.Item, error) {
	deadline := time.Now().Add(timeout)
	for {
		items, err := f.Inbox(agent)
		if err != nil {
			return nil, err
		}
		if len(items) > 0 && f.waitCursorDiffers(agent, items) {
			f.writeWaitCursor(agent, items)
			return items, nil
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return nil, nil
		}
		slice := 5 * time.Second
		if remaining < slice {
			slice = remaining
		}
		if _, err := f.store.Wait(ctx, agent, slice); err != nil {
			return nil, err
		}
	}
}

// WaitInbox parks on the store until an item is open for agent or timeout
// lapses. Unlike Wait it neither reads nor writes the per-agent edge cursor, so
// an OBSERVER (the wake loop) can use it without stealing the delivery a lane's
// own `router wait` consumer is owed. It is LEVEL-triggered: while any item is
// open it returns true at once, so callers must not call it in a loop while
// work is already open.
func (f *Facade) WaitInbox(ctx context.Context, agent string, timeout time.Duration) (bool, error) {
	return f.store.Wait(ctx, agent, timeout)
}

func (f *Facade) waitCursorPath(agent string) string {
	return filepath.Join(f.root, ".wait-cursor-"+sanitizeAgentFile(agent))
}

// sanitizeAgentFile keeps the cursor filename safe for any agent id.
func sanitizeAgentFile(agent string) string {
	var b strings.Builder
	for _, r := range agent {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteRune('-')
		}
	}
	return b.String()
}

func inboxHash(items []work.Item) string {
	ids := make([]string, 0, len(items))
	for _, it := range items {
		ids = append(ids, it.ID)
	}
	sort.Strings(ids)
	sum := sha256.Sum256([]byte(strings.Join(ids, "\n")))
	return hex.EncodeToString(sum[:])
}

// waitCursorDiffers reports whether this inbox state is NEW relative to the last
// delivery. Missing/unreadable cursor and stale cursor both answer true — every
// failure mode falls toward delivery, never toward stranding.
func (f *Facade) waitCursorDiffers(agent string, items []work.Item) bool {
	st, err := os.Stat(f.waitCursorPath(agent))
	if err != nil {
		return true
	}
	if time.Since(st.ModTime()) > waitRedeliverAfter {
		return true
	}
	prev, err := os.ReadFile(f.waitCursorPath(agent))
	if err != nil {
		return true
	}
	return strings.TrimSpace(string(prev)) != inboxHash(items)
}

func (f *Facade) writeWaitCursor(agent string, items []work.Item) {
	// Best-effort: a failed cursor write degrades to level-triggered delivery
	// (the old behavior), never to stranding.
	_ = os.WriteFile(f.waitCursorPath(agent), []byte(inboxHash(items)+"\n"), 0o644)
}
