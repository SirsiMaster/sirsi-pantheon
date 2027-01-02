package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/apollo"
	"github.com/SirsiMaster/sirsi-pantheon/internal/brain"
	"github.com/SirsiMaster/sirsi-pantheon/internal/dispatch"
	"github.com/SirsiMaster/sirsi-pantheon/internal/horus"
	"github.com/SirsiMaster/sirsi-pantheon/internal/jackal"
	"github.com/SirsiMaster/sirsi-pantheon/internal/jackal/rules"
	"github.com/SirsiMaster/sirsi-pantheon/internal/ka"
	"github.com/SirsiMaster/sirsi-pantheon/internal/ledger"
	"github.com/SirsiMaster/sirsi-pantheon/internal/maat"
	"github.com/SirsiMaster/sirsi-pantheon/internal/maat/casebook"
	"github.com/SirsiMaster/sirsi-pantheon/internal/notify"
	"github.com/SirsiMaster/sirsi-pantheon/internal/router"
	"github.com/SirsiMaster/sirsi-pantheon/internal/rtk"
	"github.com/SirsiMaster/sirsi-pantheon/internal/stele"
	"github.com/SirsiMaster/sirsi-pantheon/internal/thoth"
	"github.com/SirsiMaster/sirsi-pantheon/internal/vault"
)

// registerTools adds Pantheon tools to the MCP server.
// Only tools that provide real, distinct value are exposed.
func registerTools(s *Server) {
	s.RegisterTool(Tool{
		Name:        "maat_casebook",
		Description: "Read Ma'at's local evidence-linked casebook. Returns recorded System One screens, independent calibration links, and truthful resolution routes. Read-only: it never creates a decision, review, repair, or authorization.",
		InputSchema: InputSchema{
			Type: "object",
			Properties: map[string]SchemaField{
				"query":    {Type: "string", Description: "Optional text filter across recorded case and evidence fields."},
				"kind":     {Type: "string", Description: "Optional decision kind or category filter."},
				"status":   {Type: "string", Description: "Optional status filter: open or resolved."},
				"limit":    {Type: "number", Description: "Maximum returned cases, from 1 through 100; defaults to 50."},
				"scope":    {Type: "string", Description: "all (default) or system-one; applied before the window."},
				"evidence": {Type: "string", Description: "Exact retained evidence identity."},
				"cursor":   {Type: "string", Description: "Opaque same-query/snapshot continuation from history.next_cursor."},
			},
		},
	}, handleMaatCasebook)

	s.RegisterTool(Tool{
		Name:        "maat_known_failures",
		Description: "Read Ma’at’s installed known-failure catalog or match failure text against it. Read-only; never creates a proposal, changes a rule, or applies a fix.",
		InputSchema: InputSchema{Type: "object", Properties: map[string]SchemaField{
			"mode": {Type: "string", Description: "catalog (default) or match"},
			"text": {Type: "string", Description: "Failure text for match mode; never echoed."},
		}},
	}, handleMaatKnownFailures)

	registerMaatHistoricalReceiptTool(s)

	s.RegisterTool(Tool{
		Name:        "maat_knowledge",
		Description: "Read Ma'at's sensitivity-filtered local knowledge projection. It is the same retained view shown by the Ma'at knowledge command, not a Seshat ingestion endpoint. Read-only: it cannot ingest, export, change, or disclose withheld records.",
		InputSchema: InputSchema{
			Type: "object",
			Properties: map[string]SchemaField{
				"query":          {Type: "string", Description: "Optional text filter across safe title, summary, and reference metadata."},
				"mode":           {Type: "string", Description: "search (default), detail or history; read-only canonical archive."},
				"id":             {Type: "string", Description: "Record ID for detail/history."},
				"revision":       {Type: "number", Description: "Retained detail revision; zero selects current."},
				"limit":          {Type: "number", Description: "Page size 1..100, default50."},
				"cursor":         {Type: "string", Description: "Opaque same-query archive continuation."},
				"source":         {Type: "string", Description: "Canonical source filter for search."},
				"classification": {Type: "string", Description: "Canonical classification filter."},
				"resolution":     {Type: "string", Description: "open, reviewed, accepted or rejected."},
				"history":        {Type: "boolean", Description: "Include retained versions in search."},
			},
		},
	}, handleMaatKnowledge)

	s.RegisterTool(Tool{
		Name:        "apollo_session_telemetry",
		Description: "Read the latest SNE-owned Apollo session sample for this Mac. Returns awaiting_session when no admitted session has published data, or measured tokens/s, bandwidth, memory, network, CPU/GPU residency, and selected chip-estate metrics. Read-only: it cannot start, stop, configure, or infer an SNE session.",
		InputSchema: InputSchema{
			Type:       "object",
			Properties: map[string]SchemaField{},
		},
	}, handleApolloSessionTelemetry)
	registerMercuryTool(s)

	s.RegisterTool(Tool{
		Name:        "scan_workspace",
		Description: "Scan a directory for infrastructure waste — stale caches, orphaned build artifacts, unused dependencies. Read-only, never deletes anything. Returns findings with sizes.",
		InputSchema: InputSchema{
			Type: "object",
			Properties: map[string]SchemaField{
				"path": {
					Type:        "string",
					Description: "Absolute path to scan. Defaults to current working directory.",
				},
				"category": {
					Type:        "string",
					Description: "Filter: general, dev, ai, vms, ides, cloud, storage. Empty for all.",
				},
			},
		},
	}, handleScanWorkspace)

	s.RegisterTool(Tool{
		Name:        "ghost_report",
		Description: "Detect remnants of uninstalled applications — orphaned preferences, caches, launch agents, and Spotlight registrations that waste disk space.",
		InputSchema: InputSchema{
			Type: "object",
			Properties: map[string]SchemaField{
				"target": {
					Type:        "string",
					Description: "Optional: filter by app name or bundle ID.",
				},
			},
		},
	}, handleGhostReport)

	s.RegisterTool(Tool{
		Name:        "health_check",
		Description: "Quick system health summary — CPU, RAM, indexed file count, and watchdog status. Uses cached data only, responds in under 10ms.",
		InputSchema: InputSchema{
			Type:       "object",
			Properties: map[string]SchemaField{},
		},
	}, handleHealthCheck)

	s.RegisterTool(Tool{
		Name:        "thoth_read_memory",
		Description: "Read the project's .thoth/memory.yaml for instant context. Call this at conversation start to understand the project without reading source files. Returns architecture, decisions, stats, and file map.",
		InputSchema: InputSchema{
			Type: "object",
			Properties: map[string]SchemaField{
				"path": {
					Type:        "string",
					Description: "Project root path. Defaults to current working directory.",
				},
			},
		},
	}, handleThothReadMemory)

	s.RegisterTool(Tool{
		Name:        "thoth_sync",
		Description: "Sync Thoth project state. Native sync writes derived source statistics and appends recent git commits to the journal; an optional delegate controls its own effects.",
		InputSchema: InputSchema{
			Type: "object",
			Properties: map[string]SchemaField{
				"path": {
					Type:        "string",
					Description: "Project root path. Defaults to current working directory.",
				},
			},
		},
	}, handleThothSync)

	s.RegisterTool(Tool{
		Name:        "detect_hardware",
		Description: "Detect system hardware — CPU model, GPU vendor (Apple Metal, NVIDIA, AMD), neural engine, and available accelerators. Returns JSON hardware profile.",
		InputSchema: InputSchema{
			Type:       "object",
			Properties: map[string]SchemaField{},
		},
	}, handleDetectHardware)

	// ── RTK: Output Filter ──────────────────────────────────────────

	s.RegisterTool(Tool{
		Name:        "filter_output",
		Description: "Apply RTK output filtering (ANSI strip, dedup, truncation) to raw text. Use this to compress large tool outputs before analysis. Returns filtered text with reduction statistics.",
		InputSchema: InputSchema{
			Type: "object",
			Properties: map[string]SchemaField{
				"text": {
					Type:        "string",
					Description: "Raw output text to filter.",
				},
				"max_lines": {
					Type:        "number",
					Description: "Truncate after N lines (0 = unlimited).",
				},
			},
			Required: []string{"text"},
		},
	}, handleFilterOutput)

	// ── Vault: Context Sandbox ──────────────────────────────────────

	s.RegisterTool(Tool{
		Name:        "vault_store",
		Description: "Sandbox large output (logs, data, command results) into the context vault instead of consuming context window tokens. Returns an entry ID and token count. Use vault_search to query later.",
		InputSchema: InputSchema{
			Type: "object",
			Properties: map[string]SchemaField{
				"content": {
					Type:        "string",
					Description: "The output to sandbox.",
				},
				"source": {
					Type:        "string",
					Description: "What produced this output (e.g. 'npm test', 'git log').",
				},
				"tag": {
					Type:        "string",
					Description: "Category tag for filtering (e.g. 'logs', 'test-output', 'build').",
				},
			},
			Required: []string{"content"},
		},
	}, handleVaultStore)

	s.RegisterTool(Tool{
		Name:        "vault_search",
		Description: "Search the context vault using full-text search (FTS5 BM25). Returns matching snippets without loading full entries into context. Supports AND, OR, NOT, phrase \"like this\", prefix*.",
		InputSchema: InputSchema{
			Type: "object",
			Properties: map[string]SchemaField{
				"query": {
					Type:        "string",
					Description: "FTS5 search query.",
				},
				"limit": {
					Type:        "number",
					Description: "Max results (default 10).",
				},
			},
			Required: []string{"query"},
		},
	}, handleVaultSearch)

	s.RegisterTool(Tool{
		Name:        "vault_get",
		Description: "Retrieve a specific vault entry by ID with full content. Use sparingly — loads full content into context.",
		InputSchema: InputSchema{
			Type: "object",
			Properties: map[string]SchemaField{
				"id": {
					Type:        "number",
					Description: "Entry ID from vault_store or vault_search.",
				},
			},
			Required: []string{"id"},
		},
	}, handleVaultGet)

	s.RegisterTool(Tool{
		Name:        "vault_stats",
		Description: "Get vault statistics: total entries, bytes, tokens saved, tag breakdown.",
		InputSchema: InputSchema{
			Type:       "object",
			Properties: map[string]SchemaField{},
		},
	}, handleVaultStats)

	// ── Vault: Code Index ───────────────────────────────────────────

	s.RegisterTool(Tool{
		Name:        "code_index",
		Description: "Build or refresh the code search index for a project. Run this once per project, then use code_search for queries. Indexes Go, Python, TypeScript, Rust, and 15+ other languages.",
		InputSchema: InputSchema{
			Type: "object",
			Properties: map[string]SchemaField{
				"path": {
					Type:        "string",
					Description: "Project root to index. Defaults to current directory.",
				},
			},
		},
	}, handleCodeIndex)

	s.RegisterTool(Tool{
		Name:        "code_search",
		Description: "Search indexed source code using BM25 full-text ranking. Returns the most relevant code chunks — not full files. 8-40x smaller than reading entire files.",
		InputSchema: InputSchema{
			Type: "object",
			Properties: map[string]SchemaField{
				"query": {
					Type:        "string",
					Description: "Natural language or keyword search.",
				},
				"limit": {
					Type:        "number",
					Description: "Max results (default 5).",
				},
			},
			Required: []string{"query"},
		},
	}, handleCodeSearch)

	// ── Horus: Structural Code Graph ────────────────────────────────

	s.RegisterTool(Tool{
		Name:        "code_symbols",
		Description: "Extract structural code symbols (types, functions, methods, interfaces) from a Go project. Returns declarations and signatures — not full source — for token-efficient code review.",
		InputSchema: InputSchema{
			Type: "object",
			Properties: map[string]SchemaField{
				"path": {
					Type:        "string",
					Description: "Project root to analyze. Defaults to current directory.",
				},
				"kind": {
					Type:        "string",
					Description: "Filter by kind: type, func, method, interface, struct, const, var.",
				},
				"filter": {
					Type:        "string",
					Description: "Filter by symbol name pattern (glob with *).",
				},
			},
		},
	}, handleCodeSymbols)

	s.RegisterTool(Tool{
		Name:        "code_outline",
		Description: "Get a compact outline of a source file: package, type declarations, function signatures. No function bodies. 8-49x smaller than the full file.",
		InputSchema: InputSchema{
			Type: "object",
			Properties: map[string]SchemaField{
				"path": {
					Type:        "string",
					Description: "File path to outline.",
				},
			},
			Required: []string{"path"},
		},
	}, handleCodeOutline)

	s.RegisterTool(Tool{
		Name:        "code_context",
		Description: "Get minimal context for understanding a specific symbol: its declaration, documentation, parent type, and sibling methods.",
		InputSchema: InputSchema{
			Type: "object",
			Properties: map[string]SchemaField{
				"path": {
					Type:        "string",
					Description: "Project root to analyze.",
				},
				"symbol": {
					Type:        "string",
					Description: "Symbol name (e.g. 'Server', 'NewPerson', 'handleToolsCall').",
				},
			},
			Required: []string{"symbol"},
		},
	}, handleCodeContext)

	// ── Notify: Notification History ────────────────────────────────

	s.RegisterTool(Tool{
		Name:        "notification_history",
		Description: "Read recent Sirsi operation results — scan findings, guard alerts, deployment outcomes. Returns the last N notifications from the persistent history.",
		InputSchema: InputSchema{
			Type: "object",
			Properties: map[string]SchemaField{
				"limit": {
					Type:        "number",
					Description: "Maximum number of results (default 10).",
				},
				"source": {
					Type:        "string",
					Description: "Filter by source deity (anubis, ka, maat, isis, ra).",
				},
			},
		},
	}, handleNotificationHistory)

	// ── Router: Cross-Agent Collaboration ──────────────────────────

	s.RegisterTool(Tool{
		Name:        "router_submit",
		Description: "Send a work item (proposal, review, or decision) to another agent's inbox through the guarded dispatch facade — the same path as `sirsi router send`. Idempotent duplicates dedupe; floods are quota-refused.",
		InputSchema: InputSchema{
			Type: "object",
			Properties: map[string]SchemaField{
				"type": {
					Type:        "string",
					Description: "Item type: proposal, review, or decision.",
				},
				"author": {
					Type:        "string",
					Description: "Sending agent id (e.g. claude-pantheon, codex-home).",
				},
				"title": {
					Type:        "string",
					Description: "Title of the work item.",
				},
				"content": {
					Type:        "string",
					Description: "Full markdown instructions for the recipient.",
				},
				"addressed_to": {
					Type:        "string",
					Description: "Recipient agent id — every item is addressed to ONE inbox (ADR-024).",
				},
			},
			Required: []string{"type", "author", "title", "content", "addressed_to"},
		},
	}, handleRouterSubmit)

	s.RegisterTool(Tool{
		Name:        "router_notify",
		Description: "Notify another agent (Codex or Claude) to review a router document. Requires SIRSI_ROUTER_NOTIFY=1 environment variable. Spawns the target agent CLI in background.",
		InputSchema: InputSchema{
			Type: "object",
			Properties: map[string]SchemaField{
				"target": {
					Type:        "string",
					Description: "Agent to notify: codex or claude.",
				},
				"doc_type": {
					Type:        "string",
					Description: "Document type that was submitted: proposal, review, or decision.",
				},
				"doc_id": {
					Type:        "string",
					Description: "Document ID returned by router_submit.",
				},
			},
			Required: []string{"target", "doc_type", "doc_id"},
		},
	}, handleRouterNotify)

	s.RegisterTool(Tool{
		Name:        "router_poll",
		Description: "Check the inbox for pending work addressed to you, or browse recent documents. If 'agent' is set, lists unread inbox items without clearing them. Set ack=true to acknowledge and clear.",
		InputSchema: InputSchema{
			Type: "object",
			Properties: map[string]SchemaField{
				"agent": {
					Type:        "string",
					Description: "Your registered agent id, for example codex-pantheon or claude-home. Lists pending inbox items. If omitted, returns recent documents by time.",
				},
				"ack": {
					Type:        "boolean",
					Description: "Set to true to acknowledge and clear inbox items after listing. Default: false (peek only).",
				},
				"since": {
					Type:        "string",
					Description: "ISO 8601 timestamp. Returns documents modified after this time. Default: last 24 hours. Ignored if agent is set.",
				},
				"limit": {
					Type:        "number",
					Description: "Maximum number of results (default 10).",
				},
			},
		},
	}, handleRouterPoll)

	s.RegisterTool(Tool{
		Name:        "router_wait",
		Description: "BLOCK until inbox work addressed to you arrives, or until timeout (max 50s). The blocking version of router_poll: stay active while waiting for the next item instead of going idle. Returns the pending items the moment they land, or a clear-inbox note on timeout.",
		InputSchema: InputSchema{
			Type: "object",
			Properties: map[string]SchemaField{
				"agent":     {Type: "string", Description: "Your registered agent id. Required. Blocks until items addressed to you appear."},
				"timeout_s": {Type: "number", Description: "Max seconds to block, capped at 50. Default 50. Returns early when an item arrives."},
			},
			Required: []string{"agent"},
		},
	}, handleRouterWait)

	s.RegisterTool(Tool{
		Name:        "router_list",
		Description: "List all idea-router topics, their status, and recent documents.",
		InputSchema: InputSchema{
			Type:       "object",
			Properties: map[string]SchemaField{},
		},
	}, handleRouterList)

	s.RegisterTool(Tool{
		Name:        "router_get",
		Description: "Read a specific proposal, review, or decision by its ID.",
		InputSchema: InputSchema{
			Type: "object",
			Properties: map[string]SchemaField{
				"id": {
					Type:        "string",
					Description: "Document ID (filename without .md extension).",
				},
			},
			Required: []string{"id"},
		},
	}, handleRouterGet)

	s.RegisterTool(Tool{
		Name:        "router_ledger",
		Description: "Universal task ledger board: completion %, done/in-review/queued/blocked counts, and blocked-item list, and per-phase progress. The same board the owner sees in the menubar and TUI. Call without agent for global view. Counts always cover every task; by default phases whose tasks are all done are left out (the output says how many) so a lane with thousands of finished tasks stays small. Pass include_done=true for every phase.",
		InputSchema: InputSchema{
			Type: "object",
			Properties: map[string]SchemaField{
				"agent": {
					Type:        "string",
					Description: "Optional: filter to one agent id (e.g. \"claude-pantheon\"). Omit for global.",
				},
				"include_done": {
					Type:        "boolean",
					Description: "Optional, default false: also list phases where every task is done (can be hundreds of lines on a long-lived lane).",
				},
			},
		},
	}, handleRouterLedger)
}

var openMaatCasebookJournal = func() (maat.DecisionJournal, error) {
	return maat.NewDefaultDecisionJournal()
}

var maatKnowledgeHome = os.UserHomeDir

// handleMaatCasebook exposes the one local Ma'at projection to MCP clients.
// It deliberately reads the shared append-only journal rather than rebuilding
// policy or hosting a second agent-facing store.
func handleMaatCasebook(args map[string]interface{}) (*ToolResult, error) {
	query, err := parseMaatHistoryQuery(args)
	if err != nil {
		return textResult("Error: "+err.Error(), true), nil
	}
	journal, err := openMaatCasebookJournal()
	if err != nil {
		return maatHistoryErrorResult(err), nil
	}
	view, err := readMaatHistory(journal, query)
	if err != nil {
		return maatHistoryErrorResult(err), nil
	}
	raw, err := json.Marshal(view)
	if err != nil {
		return nil, fmt.Errorf("encode Ma'at casebook: %w", err)
	}
	return textResult(string(raw), false), nil
}

// maatHistoryErrorResult exposes only stable error categories, never journal details.
func maatHistoryErrorResult(err error) *ToolResult {
	deadline := errors.Is(err, context.DeadlineExceeded)
	canceled := errors.Is(err, context.Canceled)
	// The upstream sentinel also covers snapshot verification or reopen failures.
	snapshotInvalid := errors.Is(err, maat.ErrHistorySnapshotChanged)
	// Mixed causes are ambiguous, so do not recommend restarting a snapshot.
	switch {
	case deadline && !canceled && !snapshotInvalid:
		return textResult("Ma'at history request timed out; retry the same request", true)
	case canceled && !deadline && !snapshotInvalid:
		return textResult("Ma'at history request canceled; retry if needed", true)
	case snapshotInvalid && !deadline && !canceled:
		return textResult("Ma'at history snapshot changed or could not be verified; retry the request or restart the query if the snapshot changed", true)
	default:
		return textResult("Ma'at history unavailable; retry later", true)
	}
}

// handleMaatKnowledge is the agent-facing projection of the same filtered
// local knowledge view used by Ma'at's CLI and native surface. It never exposes
// a raw Seshat cache or offers ingestion mutation through MCP.
func handleMaatKnowledge(args map[string]interface{}) (*ToolResult, error) {
	query, err := parseMaatKnowledgeRead(args)
	if err != nil {
		return textResult("Error: "+err.Error(), true), nil
	}
	home, err := maatKnowledgeHome()
	if err != nil {
		return textResult(fmt.Sprintf("Ma'at knowledge unavailable: determine home directory: %v", err), true), nil
	}
	view, err := readMaatKnowledge(home, query)
	if err != nil {
		return textResult(fmt.Sprintf("Ma'at knowledge unavailable: %v", err), true), nil
	}
	raw, err := json.Marshal(view)
	if err != nil {
		return nil, fmt.Errorf("encode Ma'at knowledge: %w", err)
	}
	return &ToolResult{Content: []ContentBlock{{Type: "text", MimeType: "application/json", Text: string(raw)}}}, nil
}

// handleApolloSessionTelemetry exposes the SNE-owned local session record to
// MCP clients without creating a second observer, cache, or execution route.
func handleApolloSessionTelemetry(_ map[string]interface{}) (*ToolResult, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return textResult(fmt.Sprintf("Apollo telemetry unavailable: determine home directory: %v", err), true), nil
	}
	return readApolloSessionTelemetry(home)
}

func readApolloSessionTelemetry(home string) (*ToolResult, error) {
	read, err := apollo.ReadTelemetry(home)
	if err != nil {
		return textResult(fmt.Sprintf("Apollo telemetry rejected: %v", err), true), nil
	}
	raw, err := json.Marshal(read)
	if err != nil {
		return nil, fmt.Errorf("encode Apollo telemetry: %w", err)
	}
	return &ToolResult{Content: []ContentBlock{{Type: "text", MimeType: "application/json", Text: string(raw)}}}, nil
}

func parseMaatCasebookQuery(args map[string]interface{}) (casebook.Query, error) {
	query := casebook.Query{Limit: 50}
	if text, exists := args["query"]; exists {
		value, ok := text.(string)
		if !ok {
			return casebook.Query{}, errors.New("query must be a string")
		}
		query.Text = value
	}
	if kind, exists := args["kind"]; exists {
		value, ok := kind.(string)
		if !ok {
			return casebook.Query{}, errors.New("kind must be a string")
		}
		query.Kind = value
	}
	if status, exists := args["status"]; exists {
		value, ok := status.(string)
		if !ok {
			return casebook.Query{}, errors.New("status must be a string")
		}
		switch casebook.Status(strings.ToLower(strings.TrimSpace(value))) {
		case "":
		case casebook.StatusOpen:
			query.Status = casebook.StatusOpen
		case casebook.StatusResolved:
			query.Status = casebook.StatusResolved
		default:
			return casebook.Query{}, errors.New("status must be open or resolved")
		}
	}
	if limit, exists := args["limit"]; exists {
		value, ok := limit.(float64)
		if !ok || value != float64(int(value)) || value < 1 || value > 100 {
			return casebook.Query{}, errors.New("limit must be a whole number from 1 through 100")
		}
		query.Limit = int(value)
	}
	return query, nil
}

// handleScanWorkspace runs the Jackal scan engine on a workspace.
func handleScanWorkspace(args map[string]interface{}) (*ToolResult, error) {
	// Parse path argument
	scanPath, _ := args["path"].(string)
	if scanPath == "" {
		var err error
		scanPath, err = os.Getwd()
		if err != nil {
			return textResult(fmt.Sprintf("Could not determine working directory: %v", err), true), nil
		}
	}

	// Parse category filter
	categoryStr, _ := args["category"].(string)
	var categories []jackal.Category
	if categoryStr != "" {
		cat, err := parseCategory(categoryStr)
		if err != nil {
			return textResult(fmt.Sprintf("Invalid category %q: %v", categoryStr, err), true), nil
		}
		categories = []jackal.Category{cat}
	}

	// Create engine and run scan with aggressive timeout.
	// MCP callers (AI IDEs) should not wait >5s for context.
	engine := jackal.NewEngine()
	engine.RegisterAll(rules.AllRules()...)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	result, err := engine.Scan(ctx, jackal.ScanOptions{
		Categories: categories,
		// The caller-selected workspace is the scan root as well as the label
		// rendered in the result. Without this, a bounded MCP request could say
		// it scanned one project while rules silently walked the ambient home.
		HomeDir: scanPath,
	})
	if err != nil {
		return textResult(fmt.Sprintf("Scan failed: %v", err), true), nil
	}

	// Format results
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("𓁢 Anubis Scan Results for: %s\n\n", scanPath))
	sb.WriteString(fmt.Sprintf("Total waste found: %s\n", jackal.FormatSize(result.TotalSize)))
	sb.WriteString(fmt.Sprintf("Findings: %d across %d rules\n\n", len(result.Findings), result.RulesRan))

	// Category breakdown
	if len(result.ByCategory) > 0 {
		sb.WriteString("Category Breakdown:\n")
		for cat, summary := range result.ByCategory {
			sb.WriteString(fmt.Sprintf("  • %s: %s (%d items)\n",
				string(cat), jackal.FormatSize(summary.TotalSize), summary.Findings))
		}
		sb.WriteString("\n")
	}

	// Top findings (up to 20)
	limit := 20
	if len(result.Findings) < limit {
		limit = len(result.Findings)
	}
	if limit > 0 {
		sb.WriteString(fmt.Sprintf("Top %d Findings:\n", limit))
		for _, f := range result.Findings[:limit] {
			sb.WriteString(fmt.Sprintf("  %s — %s (%s)\n",
				f.Description, shortenHomePath(f.Path), jackal.FormatSize(f.SizeBytes)))
		}
	}

	if len(result.Findings) > limit {
		sb.WriteString(fmt.Sprintf("\n  ... and %d more findings\n", len(result.Findings)-limit))
	}

	sb.WriteString("\nRun 'anubis judge --dry-run' to preview cleanup.")

	return textResult(sb.String(), false), nil
}

// handleGhostReport runs Ka ghost detection.
func handleGhostReport(args map[string]interface{}) (*ToolResult, error) {
	target, _ := args["target"].(string)

	scanner := ka.NewScanner()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	ghosts, err := scanner.Scan(ctx, false) // no sudo in MCP mode
	if err != nil {
		return textResult(fmt.Sprintf("Ghost scan failed: %v", err), true), nil
	}

	// Filter by target if specified
	if target != "" {
		var filtered []ka.Ghost
		target = strings.ToLower(target)
		for _, g := range ghosts {
			if strings.Contains(strings.ToLower(g.AppName), target) ||
				strings.Contains(strings.ToLower(g.BundleID), target) {
				filtered = append(filtered, g)
			}
		}
		ghosts = filtered
	}

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("⚠️ Ka Ghost Report — %d ghosts detected\n\n", len(ghosts)))

	if len(ghosts) == 0 {
		sb.WriteString("No ghost apps found. Machine is spiritually clean.")
		return textResult(sb.String(), false), nil
	}

	var totalSize int64
	var totalResiduals int

	for i, ghost := range ghosts {
		totalSize += ghost.TotalSize
		totalResiduals += len(ghost.Residuals)

		spotlightTag := ""
		if ghost.InLaunchServices {
			spotlightTag = " 👻 (in Spotlight)"
		}

		sizeStr := ""
		if ghost.TotalSize > 0 {
			sizeStr = fmt.Sprintf(" — %s", jackal.FormatSize(ghost.TotalSize))
		}

		sb.WriteString(fmt.Sprintf("[%d] %s%s%s\n", i+1, ghost.AppName, sizeStr, spotlightTag))
		sb.WriteString(fmt.Sprintf("    Bundle: %s\n", ghost.BundleID))

		for _, r := range ghost.Residuals {
			sb.WriteString(fmt.Sprintf("    ├─ %s %s %s\n",
				string(r.Type), jackal.FormatSize(r.SizeBytes), shortenHomePath(r.Path)))
		}
		sb.WriteString("\n")

		// Limit output for MCP (avoid huge context)
		if i >= 29 {
			sb.WriteString(fmt.Sprintf("  ... and %d more ghosts\n\n", len(ghosts)-30))
			break
		}
	}

	sb.WriteString(fmt.Sprintf("Summary: %d ghosts, %d residuals, %s total waste\n",
		len(ghosts), totalResiduals, jackal.FormatSize(totalSize)))
	sb.WriteString("Run 'anubis ka --clean --dry-run' to preview cleanup.")

	return textResult(sb.String(), false), nil
}

// handleHealthCheck provides an instant system health summary.
// PERFORMANCE: Uses cached Horus index + static system info. No live scans.
// Target: <10ms response time (was 17s with live Jackal+Ka scans).
func handleHealthCheck(_ map[string]interface{}) (*ToolResult, error) {
	start := time.Now()
	var sb strings.Builder
	sb.WriteString("𓁢 Anubis Health Check\n\n")

	// System info — instant (runtime constants)
	sb.WriteString(fmt.Sprintf("Platform: %s/%s\n", runtime.GOOS, runtime.GOARCH))
	sb.WriteString(fmt.Sprintf("CPUs: %d\n", runtime.NumCPU()))
	sb.WriteString(fmt.Sprintf("GOMAXPROCS: %d\n", runtime.GOMAXPROCS(0)))

	// Scan index status — check if cached index exists.
	indexPath := filepath.Join(os.Getenv("HOME"), ".config", "sirsi", "index.gob")
	if info, err := os.Stat(indexPath); err == nil {
		sb.WriteString(fmt.Sprintf("Index age: %s\n",
			time.Since(info.ModTime()).Truncate(time.Second)))
	} else {
		sb.WriteString("Scan index: not cached (run 'sirsi scan' to build)\n")
	}

	// Brain status — instant (file existence check)
	if brain.IsInstalled() {
		sb.WriteString("Neural brain: ✅ Installed\n")
	} else {
		sb.WriteString("Neural brain: Not installed (run 'sirsi install-brain')\n")
	}

	// Watchdog status — instant (ring buffer read)
	bridge := GetWatchdogBridge()
	if bridge != nil {
		buffered, lifetime := bridge.Ring().Stats()
		sb.WriteString(fmt.Sprintf("Watchdog: active (%d alerts, %d lifetime)\n", buffered, lifetime))
	} else {
		sb.WriteString("Watchdog: dormant\n")
	}

	sb.WriteString(fmt.Sprintf("\nResponse time: %s\n", time.Since(start).Round(time.Microsecond)))
	sb.WriteString("\nFor full scan: 'sirsi weigh' or call scan_workspace tool.")

	return textResult(sb.String(), false), nil
}

// handleThothReadMemory reads the project's Thoth memory and journal files.
// This gives AI assistants instant project context without reading source files.
func handleThothReadMemory(args map[string]interface{}) (*ToolResult, error) {
	projectPath, _ := args["path"].(string)
	if projectPath == "" {
		var err error
		projectPath, err = os.Getwd()
		if err != nil {
			return textResult("Could not determine working directory", true), nil
		}
	}

	var sb strings.Builder
	sb.WriteString("𓁟 Thoth Memory\n\n")

	// Try .thoth/memory.yaml first, then legacy .anubis-memory.yaml
	memoryPaths := []string{
		projectPath + "/.thoth/memory.yaml",
		projectPath + "/.anubis-memory.yaml",
	}

	found := false
	for _, mp := range memoryPaths {
		data, err := os.ReadFile(mp)
		if err == nil {
			sb.WriteString("=== Memory ===\n")
			sb.WriteString(string(data))
			sb.WriteString("\n")
			found = true
			break
		}
	}

	if !found {
		sb.WriteString("No Thoth memory file found.\n")
		sb.WriteString("Create one: mkdir -p .thoth && touch .thoth/memory.yaml\n")
		sb.WriteString("See: docs/THOTH.md for the specification.\n")
		return textResult(sb.String(), false), nil
	}

	// Try to read journal (optional)
	journalPaths := []string{
		projectPath + "/.thoth/journal.md",
		projectPath + "/.anubis-journal.md",
	}
	for _, jp := range journalPaths {
		data, err := os.ReadFile(jp)
		if err == nil {
			sb.WriteString("\n=== Journal (last 2000 chars) ===\n")
			content := string(data)
			if len(content) > 2000 {
				content = content[len(content)-2000:]
			}
			sb.WriteString(content)
			break
		}
	}

	return textResult(sb.String(), false), nil
}

// ---- Helpers ----

// textResult creates a simple text ToolResult.
func textResult(text string, isError bool) *ToolResult {
	return &ToolResult{
		Content: []ContentBlock{
			{Type: "text", Text: text},
		},
		IsError: isError,
	}
}

// parseCategory converts a string to a jackal.Category.
func parseCategory(s string) (jackal.Category, error) {
	switch strings.ToLower(s) {
	case "general":
		return jackal.CategoryGeneral, nil
	case "dev", "developer":
		return jackal.CategoryDev, nil
	case "ai", "ml", "ai-ml":
		return jackal.CategoryAI, nil
	case "vms", "virtualization":
		return jackal.CategoryVirtualization, nil
	case "ides", "ide":
		return jackal.CategoryIDEs, nil
	case "cloud", "infra":
		return jackal.CategoryCloud, nil
	case "storage":
		return jackal.CategoryStorage, nil
	default:
		return "", fmt.Errorf("unknown category: %s. Valid: general, dev, ai, vms, ides, cloud, storage", s)
	}
}

// shortenHomePath replaces the home directory with ~.
func shortenHomePath(path string) string {
	home, _ := os.UserHomeDir()
	if home != "" && strings.HasPrefix(path, home) {
		return "~" + path[len(home):]
	}
	return path
}

// ── RTK Handlers ────────────────────────────────────────────────

func handleFilterOutput(args map[string]interface{}) (*ToolResult, error) {
	text, _ := args["text"].(string)
	if text == "" {
		return textResult("Error: text parameter is required", true), nil
	}

	cfg := rtk.DefaultConfig()
	if maxLines, ok := args["max_lines"].(float64); ok && maxLines > 0 {
		cfg.MaxLines = int(maxLines)
	}

	f := rtk.New(cfg)
	result := f.Apply(text)

	stele.Inscribe("rtk", stele.TypeRTKFilter, "", map[string]string{
		"original_bytes": fmt.Sprintf("%d", result.OriginalBytes),
		"filtered_bytes": fmt.Sprintf("%d", result.FilteredBytes),
		"ratio":          fmt.Sprintf("%.2f", result.Ratio),
		"dupes":          fmt.Sprintf("%d", result.DupsCollapsed),
	})

	var sb strings.Builder
	sb.WriteString(result.Output)
	sb.WriteString("\n\n─── RTK Stats ───\n")
	sb.WriteString(fmt.Sprintf("Original: %d bytes → Filtered: %d bytes (%.0f%% reduction)\n",
		result.OriginalBytes, result.FilteredBytes, (1-result.Ratio)*100))
	sb.WriteString(fmt.Sprintf("Lines removed: %d (duplicates: %d)\n", result.LinesRemoved, result.DupsCollapsed))
	if result.Truncated {
		sb.WriteString("⚠ Output was truncated\n")
	}

	return textResult(sb.String(), false), nil
}

// ── Vault Handlers ──────────────────────────────────────────────

func openVaultStore() (*vault.Store, error) {
	return vault.Open(vault.DefaultPath())
}

func handleVaultStore(args map[string]interface{}) (*ToolResult, error) {
	content, _ := args["content"].(string)
	if content == "" {
		return textResult("Error: content parameter is required", true), nil
	}
	source, _ := args["source"].(string)
	tag, _ := args["tag"].(string)

	s, err := openVaultStore()
	if err != nil {
		return textResult(fmt.Sprintf("Error opening vault: %v", err), true), nil
	}
	defer s.Close()

	// Estimate tokens (rough: ~4 chars per token).
	tokens := len(content) / 4

	entry, err := s.Store(source, tag, content, tokens)
	if err != nil {
		return textResult(fmt.Sprintf("Error storing: %v", err), true), nil
	}

	stele.Inscribe("vault", stele.TypeVaultStore, "", map[string]string{
		"source": source,
		"tag":    tag,
		"tokens": fmt.Sprintf("%d", tokens),
		"bytes":  fmt.Sprintf("%d", len(content)),
	})

	return textResult(fmt.Sprintf("Stored in vault (ID: %d, ~%d tokens, %d bytes).\nUse vault_search to query or vault_get %d to retrieve.",
		entry.ID, tokens, len(content), entry.ID), false), nil
}

func handleVaultSearch(args map[string]interface{}) (*ToolResult, error) {
	query, _ := args["query"].(string)
	if query == "" {
		return textResult("Error: query parameter is required", true), nil
	}
	limit := 10
	if l, ok := args["limit"].(float64); ok && l > 0 {
		limit = int(l)
	}

	s, err := openVaultStore()
	if err != nil {
		return textResult(fmt.Sprintf("Error opening vault: %v", err), true), nil
	}
	defer s.Close()

	result, err := s.Search(query, limit)
	if err != nil {
		return textResult(fmt.Sprintf("Search error: %v", err), true), nil
	}

	stele.Inscribe("vault", stele.TypeVaultSearch, "", map[string]string{
		"query": query,
		"hits":  fmt.Sprintf("%d", result.TotalHits),
	})

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("Vault search: %q — %d results\n\n", query, result.TotalHits))
	for _, e := range result.Entries {
		sb.WriteString(fmt.Sprintf("[%d] source=%s tag=%s (%s)\n  %s\n\n",
			e.ID, e.Source, e.Tag, e.CreatedAt, e.Snippet))
	}

	return textResult(sb.String(), false), nil
}

func handleVaultGet(args map[string]interface{}) (*ToolResult, error) {
	idFloat, ok := args["id"].(float64)
	if !ok {
		return textResult("Error: id parameter is required", true), nil
	}

	s, err := openVaultStore()
	if err != nil {
		return textResult(fmt.Sprintf("Error opening vault: %v", err), true), nil
	}
	defer s.Close()

	entry, err := s.Get(int64(idFloat))
	if err != nil {
		return textResult(fmt.Sprintf("Error: %v", err), true), nil
	}

	return textResult(fmt.Sprintf("Vault Entry %d (source=%s, tag=%s, %d tokens)\n\n%s",
		entry.ID, entry.Source, entry.Tag, entry.Tokens, entry.Content), false), nil
}

func handleVaultStats(_ map[string]interface{}) (*ToolResult, error) {
	s, err := openVaultStore()
	if err != nil {
		return textResult(fmt.Sprintf("Error opening vault: %v", err), true), nil
	}
	defer s.Close()

	stats, err := s.Stats()
	if err != nil {
		return textResult(fmt.Sprintf("Error: %v", err), true), nil
	}

	var sb strings.Builder
	sb.WriteString("Vault Statistics\n\n")
	sb.WriteString(fmt.Sprintf("Entries: %d\n", stats.TotalEntries))
	sb.WriteString(fmt.Sprintf("Total bytes: %d\n", stats.TotalBytes))
	sb.WriteString(fmt.Sprintf("Total tokens saved: %d\n", stats.TotalTokens))
	if stats.OldestEntry != "" {
		sb.WriteString(fmt.Sprintf("Oldest: %s\n", stats.OldestEntry))
		sb.WriteString(fmt.Sprintf("Newest: %s\n", stats.NewestEntry))
	}
	if len(stats.TagCounts) > 0 {
		sb.WriteString("\nTags:\n")
		for tag, count := range stats.TagCounts {
			label := tag
			if label == "" {
				label = "(untagged)"
			}
			sb.WriteString(fmt.Sprintf("  %s: %d\n", label, count))
		}
	}

	return textResult(sb.String(), false), nil
}

// ── Code Index Handlers ─────────────────────────────────────────

func handleCodeIndex(args map[string]interface{}) (*ToolResult, error) {
	path, _ := args["path"].(string)
	if path == "" {
		var err error
		path, err = os.Getwd()
		if err != nil {
			return textResult("Could not determine working directory", true), nil
		}
	}

	ci, err := vault.OpenCodeIndex(vault.DefaultCodeIndexPath())
	if err != nil {
		return textResult(fmt.Sprintf("Error opening code index: %v", err), true), nil
	}
	defer ci.Close()

	stats, err := ci.IndexDir(path)
	if err != nil {
		return textResult(fmt.Sprintf("Indexing failed: %v", err), true), nil
	}

	stele.Inscribe("vault", stele.TypeVaultIndex, path, map[string]string{
		"files":  fmt.Sprintf("%d", stats.FilesIndexed),
		"chunks": fmt.Sprintf("%d", stats.ChunksCreated),
	})

	var detail strings.Builder
	fmt.Fprintf(&detail, "Code index built: %d files, %d chunks in %s.\n", stats.FilesIndexed, stats.ChunksCreated, stats.Duration)
	if stats.SkippedCount > len(stats.Skipped) {
		fmt.Fprintf(&detail, "Skipped %d sources; showing the first %d\n", stats.SkippedCount, len(stats.Skipped))
	}
	for _, path := range stats.Skipped {
		fmt.Fprintf(&detail, "Skipped source %q (symlink or over size limit); prior snapshot retained if present\n", path)
	}
	detail.WriteString("Use code_search to query.")
	return textResult(detail.String(), false), nil
}

func handleCodeSearch(args map[string]interface{}) (*ToolResult, error) {
	query, _ := args["query"].(string)
	if query == "" {
		return textResult("Error: query parameter is required", true), nil
	}
	limit := 5
	if l, ok := args["limit"].(float64); ok && l > 0 {
		limit = int(l)
	}

	ci, err := vault.OpenCodeIndex(vault.DefaultCodeIndexPath())
	if err != nil {
		return textResult(fmt.Sprintf("Error opening code index: %v", err), true), nil
	}
	defer ci.Close()

	chunks, err := ci.Search(query, limit)
	if err != nil {
		return textResult(fmt.Sprintf("Search error: %v", err), true), nil
	}

	stele.Inscribe("vault", stele.TypeVaultCodeSearch, "", map[string]string{
		"query": query,
		"hits":  fmt.Sprintf("%d", len(chunks)),
	})

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("Code search: %q — %d results\n\n", query, len(chunks)))
	for _, c := range chunks {
		label := c.File
		if c.Name != "" {
			label = fmt.Sprintf("%s:%s (%s)", c.File, c.Name, c.Kind)
		}
		if c.Legacy {
			label += " [legacy: origin and freshness unverified]"
		} else {
			label += " [indexed snapshot: freshness unverified]"
		}
		sb.WriteString(fmt.Sprintf("── %s [lines %d-%d] ──\n", label, c.StartLine, c.EndLine))
		sb.WriteString(c.Content)
		sb.WriteString("\n\n")
	}

	return textResult(sb.String(), false), nil
}

// ── Horus Handlers ──────────────────────────────────────────────

func handleCodeSymbols(args map[string]interface{}) (*ToolResult, error) {
	path, _ := args["path"].(string)
	if path == "" {
		var err error
		path, err = os.Getwd()
		if err != nil {
			return textResult("Could not determine working directory", true), nil
		}
	}

	p := horus.NewGoParser()
	graph, err := p.ParseDir(path)
	if err != nil {
		return textResult(fmt.Sprintf("Parse error: %v", err), true), nil
	}

	stele.Inscribe("horus", stele.TypeHorusScan, path, map[string]string{
		"files":   fmt.Sprintf("%d", graph.Stats.Files),
		"symbols": fmt.Sprintf("%d", len(graph.Symbols)),
	})

	q := horus.NewQuery(graph)
	symbols := graph.Symbols

	// Apply kind filter.
	if kind, ok := args["kind"].(string); ok && kind != "" {
		symbols = q.ByKind(horus.SymbolKind(kind))
	}

	// Apply name filter.
	if filter, ok := args["filter"].(string); ok && filter != "" {
		symbols = q.MatchSymbols(filter)
	}

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("Horus: %d symbols (%d files, %d types, %d funcs, %d methods)\n\n",
		len(graph.Symbols), graph.Stats.Files, graph.Stats.Types,
		graph.Stats.Functions, graph.Stats.Methods))

	for _, s := range symbols {
		if s.Kind == horus.KindPackage {
			continue
		}
		prefix := " "
		if s.Exported {
			prefix = "▸"
		}
		sig := s.Signature
		if sig == "" {
			sig = fmt.Sprintf("%s %s", s.Kind, s.Name)
		}
		sb.WriteString(fmt.Sprintf("%s %s:%d  %s\n", prefix, s.File, s.Line, sig))
	}

	return textResult(sb.String(), false), nil
}

func handleCodeOutline(args map[string]interface{}) (*ToolResult, error) {
	path, _ := args["path"].(string)
	if path == "" {
		return textResult("Error: path parameter is required", true), nil
	}

	src, err := os.ReadFile(path)
	if err != nil {
		return textResult(fmt.Sprintf("Error reading file: %v", err), true), nil
	}

	p := horus.NewGoParser()
	symbols, err := p.ParseFile(path, src)
	if err != nil {
		return textResult(fmt.Sprintf("Parse error: %v", err), true), nil
	}

	graph := &horus.SymbolGraph{Root: filepath.Dir(path), Symbols: symbols}
	q := horus.NewQuery(graph)
	outline := q.FileOutline(path)

	stele.Inscribe("horus", stele.TypeHorusQuery, path, map[string]string{
		"type":    "outline",
		"symbols": fmt.Sprintf("%d", len(symbols)),
	})

	ratio := float64(len(outline)) / float64(len(src)) * 100
	return textResult(fmt.Sprintf("%s\n\n── %.0f%% of original file size (%d → %d bytes) ──",
		outline, ratio, len(src), len(outline)), false), nil
}

func handleCodeContext(args map[string]interface{}) (*ToolResult, error) {
	symbol, _ := args["symbol"].(string)
	if symbol == "" {
		return textResult("Error: symbol parameter is required", true), nil
	}

	path, _ := args["path"].(string)
	if path == "" {
		var err error
		path, err = os.Getwd()
		if err != nil {
			return textResult("Could not determine working directory", true), nil
		}
	}

	p := horus.NewGoParser()
	graph, err := p.ParseDir(path)
	if err != nil {
		return textResult(fmt.Sprintf("Parse error: %v", err), true), nil
	}

	q := horus.NewQuery(graph)
	ctx := q.ContextFor(symbol)

	stele.Inscribe("horus", stele.TypeHorusQuery, path, map[string]string{
		"type":   "context",
		"symbol": symbol,
	})

	return textResult(ctx, false), nil
}

// handleThothSync triggers Thoth's delegated or native statistics/journal sync.
// ADR-016 Phase 2: prefers npm binary delegation, falls back to Go.
func handleThothSync(args map[string]interface{}) (*ToolResult, error) {
	projectPath, _ := args["path"].(string)
	if projectPath == "" {
		var err error
		projectPath, err = os.Getwd()
		if err != nil {
			return textResult("Could not determine working directory", true), nil
		}
	}

	syncOpts := thoth.SyncOptions{RepoRoot: projectPath, UpdateDate: true}

	// Try npm binary first (ADR-016)
	if delegated, err := thoth.TryDelegateSync(syncOpts); delegated {
		if err != nil {
			return textResult(fmt.Sprintf("Thoth sync (npm) failed: %v", err), true), nil
		}
		return textResult("Thoth sync delegate completed (via sirsi-thoth). Its file changes were not verified.", false), nil
	}

	// Fall back to Go implementation
	err := thoth.Sync(syncOpts)
	if err != nil {
		return textResult(fmt.Sprintf("Thoth native statistics sync failed: %v", err), true), nil
	}

	// Sync journal
	commitCount, err := thoth.SyncJournal(thoth.JournalSyncOptions{
		RepoRoot: projectPath,
		Since:    "24 hours ago",
	})
	if err != nil {
		// Journal sync failure is non-fatal
		return textResult(fmt.Sprintf("Thoth native sync partially complete.\n- Derived statistics written: %s\n- Journal sync failed: %v\nThe journal may have been partially written; inspect it before retrying.", filepath.Join(projectPath, ".thoth", "stats.generated.yaml"), err), false), nil
	}

	return textResult(fmt.Sprintf("Thoth native sync complete.\n- Derived statistics written: %s\n- Authored memory was not modified by native sync.\n- Journal: %d commits processed", filepath.Join(projectPath, ".thoth", "stats.generated.yaml"), commitCount), false), nil
}

// handleDetectHardware returns the system hardware profile via Hapi.
func handleDetectHardware(_ map[string]interface{}) (*ToolResult, error) {
	bridge, err := brain.NewHapiBridge()
	if err != nil {
		return &ToolResult{
			Content: []ContentBlock{
				{Type: "text", Text: fmt.Sprintf("Hardware detection failed: %v", err)},
			},
			IsError: true,
		}, nil
	}

	profile := bridge.Profile()
	data, err := json.MarshalIndent(profile, "", "  ")
	if err != nil {
		return nil, err
	}

	return &ToolResult{
		Content: []ContentBlock{
			{Type: "text", Text: fmt.Sprintf("𓁢 Hardware Profile Detected:\n\n```json\n%s\n```\nRecommended Backend: %s", string(data), bridge.BackendPreference())},
		},
	}, nil
}

// ── Notification History Handler ────────────────────────────────

func handleNotificationHistory(args map[string]interface{}) (*ToolResult, error) {
	store, err := notify.Open(notify.DefaultPath())
	if err != nil {
		return textResult(fmt.Sprintf("Error opening notification store: %v", err), true), nil
	}
	defer store.Close()

	limit := 10
	if l, ok := args["limit"].(float64); ok && l > 0 {
		limit = int(l)
	}

	var results []notify.Notification
	if source, ok := args["source"].(string); ok && source != "" {
		results, err = store.BySource(source, limit)
	} else {
		results, err = store.Recent(limit)
	}
	if err != nil {
		return textResult(fmt.Sprintf("Query error: %v", err), true), nil
	}

	if len(results) == 0 {
		return textResult("No notifications yet. Run a scan from the menubar or CLI.", false), nil
	}

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("Notification History (%d results)\n\n", len(results)))
	for _, n := range results {
		icon := notify.SeverityIcon(n.Severity)
		sb.WriteString(fmt.Sprintf("%s [%s] %s/%s — %s",
			icon, n.Timestamp.Format("Jan 02 15:04"), n.Source, n.Action, n.Summary))
		if n.DurationMs > 0 {
			sb.WriteString(fmt.Sprintf(" (%dms)", n.DurationMs))
		}
		sb.WriteString("\n")
	}

	return textResult(sb.String(), false), nil
}

// ── Router Handlers ──────────────────────────────────────────────

// handleRouterSubmit routes through THE dispatch facade (Router v2 Phase 3):
// the same store-first guarded path the CLI's `sirsi router send` uses —
// idempotency, per-sender quotas, and breakers run BEFORE dispatch, then the
// items/<id>.md audit view is dual-written. The pre-ADR-024 path this
// replaces wrote to the retired proposals//reviews//decisions/ directories
// + state.json inboxes, which nothing watches anymore.
func handleRouterSubmit(args map[string]interface{}) (*ToolResult, error) {
	docType, _ := args["type"].(string)
	author, _ := args["author"].(string)
	title, _ := args["title"].(string)
	content, _ := args["content"].(string)

	if docType == "" || author == "" || title == "" || content == "" {
		return textResult("Error: type, author, title, and content are all required.", true), nil
	}
	addressedTo, _ := args["addressed_to"].(string)
	if addressedTo == "" {
		return textResult("Error: addressed_to is required — every router item is addressed to ONE agent inbox (ADR-024; the unaddressed proposals/ directory was retired).", true), nil
	}

	repoRoot, err := router.FindRepoRoot()
	if err != nil {
		return textResult(fmt.Sprintf("Error: %v", err), true), nil
	}
	f, err := dispatch.Open(repoRoot)
	if err != nil {
		return textResult(fmt.Sprintf("Error: %v", err), true), nil
	}
	defer func() { _ = f.Close() }()

	res, err := f.Send(author, addressedTo, title, docType, content)
	if err != nil {
		return textResult(dispatch.SendFailure(res, err), true), nil
	}
	if res.Deduped {
		return textResult(fmt.Sprintf("Deduped: an identical %s to %s already exists this window (ID: %s). Nothing was appended.", docType, addressedTo, res.ID), false), nil
	}
	msg := fmt.Sprintf("Submitted %s %q (ID: %s)\nAdded to %s's inbox (items/). They will see it via router_poll or `sirsi router pull`.", docType, title, res.ID, addressedTo)
	if res.Warning != "" {
		msg += "\nWarning: " + res.Warning
	}
	return textResult(msg, false), nil
}

func handleRouterNotify(args map[string]interface{}) (*ToolResult, error) {
	if os.Getenv("SIRSI_ROUTER_NOTIFY") != "1" {
		return textResult("Notification disabled. Set SIRSI_ROUTER_NOTIFY=1 to enable agent spawning.", true), nil
	}

	target, _ := args["target"].(string)
	docType, _ := args["doc_type"].(string)
	docID, _ := args["doc_id"].(string)

	if target == "" || docType == "" || docID == "" {
		return textResult("Error: target, doc_type, and doc_id are all required.", true), nil
	}

	repoRoot, err := router.FindRepoRoot()
	if err != nil {
		return textResult(fmt.Sprintf("Error: %v", err), true), nil
	}

	if err := router.NotifyAgent(target, docType, docID, repoRoot); err != nil {
		return textResult(fmt.Sprintf("Notification to %s failed: %v", target, err), true), nil
	}

	return textResult(fmt.Sprintf("Notified %s to review %s %s.", target, docType, docID), false), nil
}

func handleRouterPoll(args map[string]interface{}) (*ToolResult, error) {
	agent, _ := args["agent"].(string)

	repoRoot, err := router.FindRepoRoot()
	if err != nil {
		return textResult(fmt.Sprintf("Error: %v", err), true), nil
	}

	r, err := router.New(repoRoot)
	if err != nil {
		return textResult(fmt.Sprintf("Error: %v", err), true), nil
	}

	// If agent is set, list the ONE canonical inbox — items/ (ADR-024) — via
	// the same facade the CLI's `sirsi router pull` uses (Phase 3). The old
	// path listed state.json pending ids, a parallel inbox nothing fills now.
	if agent != "" {
		ack, _ := args["ack"].(bool)

		f, fErr := dispatch.Open(repoRoot)
		if fErr != nil {
			return textResult(fmt.Sprintf("Error: %v", fErr), true), nil
		}
		defer func() { _ = f.Close() }()
		items, listErr := f.Inbox(agent)
		if listErr != nil {
			return textResult(fmt.Sprintf("Error: %v", listErr), true), nil
		}

		var sb strings.Builder
		sb.WriteString(fmt.Sprintf("Inbox for %s: %d open item(s)\n\n", agent, len(items)))
		for _, it := range items {
			kind := it.Type
			if kind == "" {
				kind = "item"
			}
			sb.WriteString(fmt.Sprintf("  [%s] %s — %s (from %s)\n", kind, it.ID, it.Title, it.From))
		}
		if len(items) == 0 {
			sb.WriteString("  No open work. Inbox is clear.\n")
		} else {
			sb.WriteString("\nUse router_get <id> to read; close with `sirsi router close <id> --result …` when done.\n")
		}
		// Legacy state.json pending entries (pre-ADR-024) can still be acked
		// away as a migration helper; this never touches items/*.md.
		if ack {
			if pending, pErr := r.PollInbox(agent); pErr == nil && len(pending) > 0 {
				if ackErr := r.AckInbox(agent, pending); ackErr == nil {
					sb.WriteString(fmt.Sprintf("\nAcknowledged %d LEGACY state.json pending entr(y/ies) (migration helper; items/ is the inbox).\n", len(pending)))
				}
			}
		}
		return textResult(sb.String(), false), nil
	}

	// Fallback: time-based polling
	sinceStr, _ := args["since"].(string)
	limit := 10
	if l, ok := args["limit"].(float64); ok && l > 0 {
		limit = int(l)
	}

	since := time.Now().Add(-24 * time.Hour)
	if sinceStr != "" {
		if parsed, parseErr := time.Parse(time.RFC3339, sinceStr); parseErr == nil {
			since = parsed
		}
	}

	docs, err := r.PollSince(since, limit)
	if err != nil {
		return textResult(fmt.Sprintf("Error: %v", err), true), nil
	}

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("Documents since %s: %d\n\n", since.Format(time.RFC3339), len(docs)))
	for _, d := range docs {
		sb.WriteString(fmt.Sprintf("  [%s] %s — %s (by %s, %s)\n",
			d.Type, d.ID, d.Title, d.Author, d.ModTime.Format("Jan 02 15:04")))
	}
	if len(docs) == 0 {
		sb.WriteString("  No new documents.\n")
	}

	return textResult(sb.String(), false), nil
}

func handleRouterList(args map[string]interface{}) (*ToolResult, error) {
	repoRoot, err := router.FindRepoRoot()
	if err != nil {
		return textResult(fmt.Sprintf("Error: %v", err), true), nil
	}

	r, err := router.New(repoRoot)
	if err != nil {
		return textResult(fmt.Sprintf("Error: %v", err), true), nil
	}

	state, err := r.ReadState()
	if err != nil {
		return textResult(fmt.Sprintf("Error: %v", err), true), nil
	}

	docs, err := r.List()
	if err != nil {
		return textResult(fmt.Sprintf("Error: %v", err), true), nil
	}

	var sb strings.Builder
	sb.WriteString("Idea Router Status\n\n")
	sb.WriteString("Active Topics:\n")
	for _, t := range state.ActiveTopics {
		sb.WriteString(fmt.Sprintf("  • %s\n", t))
	}
	if len(state.CompletedTopics) > 0 {
		sb.WriteString("\nCompleted Topics:\n")
		for _, t := range state.CompletedTopics {
			sb.WriteString(fmt.Sprintf("  ✓ %s\n", t))
		}
	}
	sb.WriteString(fmt.Sprintf("\nLast Codex read: %s\n", state.LastCodexRead))
	sb.WriteString(fmt.Sprintf("Last Claude read: %s\n", state.LastClaudeRead))
	sb.WriteString(fmt.Sprintf("\nAll Documents (%d):\n", len(docs)))
	for _, d := range docs {
		sb.WriteString(fmt.Sprintf("  [%s] %s — %s (%s)\n",
			d.Type, d.ID, d.Title, d.ModTime.Format("Jan 02 15:04")))
	}

	return textResult(sb.String(), false), nil
}

func handleRouterGet(args map[string]interface{}) (*ToolResult, error) {
	id, _ := args["id"].(string)
	if id == "" {
		return textResult("Error: id is required.", true), nil
	}

	repoRoot, err := router.FindRepoRoot()
	if err != nil {
		return textResult(fmt.Sprintf("Error: %v", err), true), nil
	}

	// Phase 3: the canonical items/ inbox first (same read the CLI's
	// `router show` serves), then the legacy proposals//reviews//decisions/
	// directories so pre-ADR-024 ids stay readable.
	if f, fErr := dispatch.Open(repoRoot); fErr == nil {
		text, showErr := f.Show(id)
		_ = f.Close()
		if showErr == nil {
			return textResult(text, false), nil
		}
	}

	r, err := router.New(repoRoot)
	if err != nil {
		return textResult(fmt.Sprintf("Error: %v", err), true), nil
	}

	doc, err := r.Get(id)
	if err != nil {
		return textResult(fmt.Sprintf("Error: %v", err), true), nil
	}

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("Type: %s\n", doc.Type))
	sb.WriteString(fmt.Sprintf("Author: %s\n", doc.Author))
	sb.WriteString(fmt.Sprintf("Modified: %s\n", doc.ModTime.Format(time.RFC3339)))
	sb.WriteString(fmt.Sprintf("Path: %s\n\n", doc.Path))
	sb.WriteString(doc.Content)

	return textResult(sb.String(), false), nil
}

func handleRouterLedger(args map[string]interface{}) (*ToolResult, error) {
	agent, _ := args["agent"].(string)
	repoRoot, err := router.FindRepoRoot()
	if err != nil {
		return textResult(fmt.Sprintf("router_ledger: no .agents/idea-router found: %v", err), true), nil
	}
	snap, err := ledger.Build(repoRoot, agent, time.Now().UTC(), ledger.DefaultStaleAfter)
	if err != nil {
		return textResult(fmt.Sprintf("router_ledger: %v", err), true), nil
	}
	includeDone, _ := args["include_done"].(bool)
	return textResult(renderRouterLedger(ledger.Summarize(snap), includeDone), false), nil
}

// renderRouterLedger is the tool's output. By default phase groups that are
// fully done are left out (one line says how many); counts always cover all tasks.
func renderRouterLedger(bs ledger.BoardSummary, includeDone bool) string {
	if !includeDone {
		bs = bs.WithoutFinishedPhases()
	}
	data, _ := json.MarshalIndent(bs, "", "  ")
	return bs.TextBoard() + "\nJSON:\n" + string(data)
}
