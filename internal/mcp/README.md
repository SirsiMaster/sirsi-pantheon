# 🔌 MCP Module — Model Context Protocol Server

**Package:** `internal/mcp`
**Protocol:** JSON-RPC 2.0 over stdio
**Spec:** [MCP 2025-03-26](https://modelcontextprotocol.io/specification/2025-03-26)
**Status:** Complete — shipping in v0.2.0-alpha

---

## Architecture

```
mcp/
├── server.go        — JSON-RPC 2.0 server, message routing, lifecycle
├── tools.go         — Tool implementations (scan, ghost, health, classify)
├── resources.go     — Resource providers (health, capabilities, brain)
└── server_test.go   — 14 tests covering all endpoints
```

### Protocol Flow

```
Client                          Server (anubis mcp)
  |                                |
  |── initialize ─────────────────>|
  |<────────── capabilities ───────|
  |── notifications/initialized ──>|
  |                                |
  |── tools/list ─────────────────>|
  |<────────── tool list ──────────|
  |                                |
  |── tools/call (scan_workspace) >|
  |<────────── scan results ───────|
  |                                |
  |── resources/read (health) ────>|
  |<────────── health JSON ────────|
```

## Tools

| Tool | Description | Parameters |
|:-----|:-----------|:-----------|
| `scan_workspace` | Scan directory for waste | `path` (optional), `category` (optional) |
| `ghost_report` | Hunt dead app remnants | `target` (optional filter) |
| `health_check` | System health summary | none |
| `classify_files` | Semantic file classification | `paths` (comma-separated, required) |
| `maat_historical_receipt` | Read a privacy-limited projection of one retained local Ma'at preflight | `receipt_sha256` (exact lowercase SHA-256, required) |

`maat_historical_receipt` opens only the existing default local failure-memory
store and refuses busy locks, missing or unverifiable custody. It does not
initialize or recover a store. The output withholds free-text scope, findings,
recovery instructions and store identity. Its digest identifies the original
retained receipt, not the redacted projection. A historical decision or an
unchanged registry is not a fresh preflight or authorization to act.
The MCP handler applies a 10-second cooperative read budget, or an earlier
connection deadline if one exists. If the budget expires, it returns no
receipt and reports a timeout; large histories may require a different local
review path. Cancellation is checked between directory batches, object chunks,
and journal records. It cannot interrupt an individual blocked filesystem
operation and is not a hard elapsed-time or memory bound. Ordinary stdio does
not yet handle MCP cancellation notifications during a running tool call.

## Resources

| URI | Description | Format |
|:----|:-----------|:-------|
| `anubis://health-status` | System health + platform info | JSON |
| `anubis://capabilities` | Modules, commands, rules | JSON |
| `anubis://brain-status` | Neural brain install status | JSON |

## IDE Configuration

### Claude Code / Claude Desktop
```json
// ~/.claude/claude_desktop_config.json
{
  "mcpServers": {
    "anubis": {
      "command": "anubis",
      "args": ["mcp"]
    }
  }
}
```

### Cursor / Windsurf
```json
// .cursor/mcp.json
{
  "mcpServers": {
    "anubis": {
      "command": "anubis",
      "args": ["mcp"]
    }
  }
}
```

## Security

- **Rule A11**: No telemetry, no data transmission
- **Rule A4**: Network scanning requires explicit opt-in
- All scanning is local — no data leaves the machine
- MCP runs over stdio — no network ports opened

## Client lifecycle

Each `sirsi mcp` invocation serves one client's stdin/stdout until EOF. Multiple
IDE sessions may run concurrently. The legacy `sirsi seshat mcp` entry point
uses the same per-client lifecycle and emits no banner on the JSON-RPC stream.
There is no machine-wide MCP transport lock. Shared router operations still
use the dispatch facade and transactional store (ADR-036); vault operations
use their SQLite store. Transport lifetime does not replace resource locking.

`TestMCPConcurrentClients` exercises all root/legacy command pairs, checks
handshake and tools listing, and proves one client survives the other's EOF.

## Router send outcomes

The router submission tools preserve a known committed or deduplicated item ID
when local audit projection fails and advise reconciliation instead of retrying.
Errors without an ID can have an unknown outcome; they are not labeled as a
definite refusal. This does not make a lost MCP response observable to a client.

`maat_known_failures` exposes the canonical embedded Ma’at known-failure
catalog and matching logic as a read-only MCP tool. Catalog mode reports the
same schema, digest and entries as the CLI catalog projection. Match mode
returns a JSON array and does not echo submitted failure text. It performs no
proposal, catalog or repair mutation.
