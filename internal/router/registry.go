// Package router — registry.go
//
// Agent registry for the multi-agent work queue (Router v3).
// Agents are registered in .agents/idea-router/agents.json.
// Ra owns the router; Thoth preserves continuity; Ma'at validates governance.
package router

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
)

// AgentConfig defines a registered agent that can receive work.
type AgentConfig struct {
	// Optional versioned inbox admission; distinct from informer addressing.
	DeliveryContract *routerstore.RecipientDeliveryContract `json:"delivery_contract,omitempty"`
	// ID is the unique agent identifier (e.g., "claude-pantheon", "codex-pantheon")
	ID string `json:"id"`

	// Type is the agent platform (e.g., "claude", "codex", "gemini", "qwen")
	Type string `json:"type"`

	// Command is the launch command as an array (never shell strings).
	// The work prompt is appended as the final argument by the executor.
	Command []string `json:"command"`

	// Cwd is the working directory for the agent.
	Cwd string `json:"cwd"`

	// Repo is the declared repository boundary. Cwd remains the process launch
	// directory; new registrations write both explicitly (ADR-054).
	Repo string `json:"repo,omitempty"`

	// Env is optional environment variable overrides.
	Env map[string]string `json:"env,omitempty"`

	// Workstream is the default workstream this agent handles.
	Workstream string `json:"workstream,omitempty"`

	// Wake describes how Horus should wake this agent when work is pending.
	// Missing wake metadata defaults to cli-spawn for existing agents.
	Wake WakeConfig `json:"wake,omitempty"`

	// Consumer declares the invocation that actually DRAINS this agent's inbox.
	// Distinct from Command on purpose: Command is a launch command whose work
	// prompt is appended by an executor, so spawning it bare consumes nothing.
	// Absent = this lane has no consumer, and every surface must say so rather
	// than infer one from the shape of Command (see consumer.go).
	Consumer ConsumerConfig `json:"consumer,omitempty"`

	// Delivery declares where the router-owned informer (ADR-065) pushes work
	// for this lane — a spool directory, an HTTP endpoint, or the existing
	// session-message adapter. Additive and optional: a row that omits it
	// round-trips unchanged, same as any other absent typed field. A pointer
	// (not a plain struct) because encoding/json's omitempty never treats a
	// zero-value struct as empty — a plain DeliveryConfig would marshal every
	// row as "delivery":{} even when no lane ever set it. The informer still
	// chooses its delivery STRATEGY from Type/Wake.SessionMode (ADR-065
	// Decision 3a) — Delivery only supplies the address a chosen strategy
	// pushes to; it is not itself the strategy selector.
	Delivery *DeliveryConfig `json:"delivery,omitempty"`

	// Attended declares an owner-designated ATTENDED lane (owner 2026-10-16: "secondary consumers
	// should NEVER override the attended lane"). A headless consumer never dispatches for it, whatever
	// the session heartbeat says: an idle-but-registered attended session still owns the inbox.
	Attended bool `json:"attended,omitempty"`

	// WorkerAnswers is the lead lane's standing grant letting this lane's HEADLESS worker answer router items
	// (owner 2026-10-18: "headless workers are subordinate to lead lanes; only lead lanes answer or respond to
	// router messages unless explicitly given an answering role from the lead lane"). Without it the router
	// service refuses a worker's close/complete. Seeded 2026-10-18 for lanes with no lead session; the lead
	// lane revokes it by removing the field.
	WorkerAnswers bool `json:"worker_answers,omitempty"`

	// LifecycleServices is the explicit cooperative maintenance grant. It never
	// permits arbitrary launchd labels, elevation, or another lane's runtime.
	LifecycleServices []string `json:"lifecycle_services,omitempty"`

	// RetireServices lists the exact launchd labels this agent owns and may
	// retire itself (`sirsi maat repair retire-service`). No patterns.
	RetireServices []string `json:"retire_services,omitempty"`

	// extra preserves JSON fields not known to this version of AgentConfig so a
	// LoadRegistry→SaveRegistry round-trip never silently erases metadata the
	// struct does not model. "consumer" was the original motivating example and
	// is now typed above — exactly the additive evolution this was built for:
	// the extra copy is simply dropped on load once a real field claims the key.
	extra map[string]json.RawMessage
}

// UnmarshalJSON decodes known fields into the struct and captures everything
// else in extra so it is re-emitted on save.
func (cfg *AgentConfig) UnmarshalJSON(b []byte) error {
	var all map[string]json.RawMessage
	if err := json.Unmarshal(b, &all); err != nil {
		return err
	}
	// type plain breaks the UnmarshalJSON recursion.
	type plain AgentConfig
	var p plain
	if err := json.Unmarshal(b, &p); err != nil {
		return err
	}
	*cfg = AgentConfig(p)

	// Marshal the typed struct to discover its canonical key set, then
	// keep anything left over as extra. This avoids a hard-coded whitelist
	// that would need updating every time a new field is added to the struct.
	knownJSON, err := json.Marshal(p)
	if err != nil {
		return err
	}
	var known map[string]json.RawMessage
	if err := json.Unmarshal(knownJSON, &known); err != nil {
		return err
	}
	for k := range known {
		delete(all, k)
	}
	if len(all) > 0 {
		cfg.extra = all
	}
	return nil
}

// MarshalJSON emits the typed fields followed by any extras captured on load.
func (cfg AgentConfig) MarshalJSON() ([]byte, error) {
	type plain AgentConfig
	knownJSON, err := json.Marshal(plain(cfg))
	if err != nil {
		return nil, err
	}
	if len(cfg.extra) == 0 {
		return knownJSON, nil
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(knownJSON, &m); err != nil {
		return nil, err
	}
	for k, v := range cfg.extra {
		if _, ok := m[k]; !ok { // never let an extra shadow a typed field
			m[k] = v
		}
	}
	return json.Marshal(m)

}

// WakeConfig defines the pluggable wake adapter for a registered agent.
type WakeConfig struct {
	Mechanism string `json:"mechanism,omitempty"`
	// SessionMode describes delivery capability, not model vendor. `headless`
	// permits process wake; `interactive` requires an existing-session adapter
	// and must never be blind-spawned.
	SessionMode string            `json:"session_mode,omitempty"`
	Endpoint    string            `json:"endpoint,omitempty"`
	Auth        string            `json:"auth,omitempty"`
	MCPServer   string            `json:"mcp_server,omitempty"`
	HealthCheck []string          `json:"health_check,omitempty"`
	AuthCheck   []string          `json:"auth_check,omitempty"`
	Hooks       map[string]string `json:"hooks,omitempty"`
	// LaunchAgentLabel stores whatever value is present in agents.json for
	// round-trip fidelity. LoadRegistry does NOT auto-fill this field.
	// The operational label is always derived at call time via
	// WakeLaunchAgentLabel(cfg.ID) — never read back from this stored value.
	// A missing or stale stored label is caught by registrydrift.go.
	LaunchAgentLabel string `json:"launch_agent_label,omitempty"`
}

// DeliveryConfig declares the address the informer pushes to for a lane.
// Target names which address field is live: "spool-dir" | "endpoint" |
// "session-message" (ADR-065 Decision 3). "session-message" needs no address
// here — it reuses the lane's existing interactive session, so only Target is
// set.
type DeliveryConfig struct {
	Target   string `json:"target,omitempty"`
	SpoolDir string `json:"spool_dir,omitempty"`
	Endpoint string `json:"endpoint,omitempty"`

	// Informer opts this lane into the experimental node-side informer
	// (`sirsi router informer`, ADR-065, rs-37 part B). Default false: a lane
	// that omits it is never served by the informer.
	Informer bool `json:"informer,omitempty"`
}

// Registry holds all registered agent configurations.
type Registry struct {
	Agents map[string]AgentConfig `json:"agents"`
}

// LoadRegistry reads agents.json from the router directory.
func LoadRegistry(routerRoot string) (*Registry, error) {
	path, _ := registrySource(routerRoot)
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return &Registry{Agents: make(map[string]AgentConfig)}, nil
		}
		return nil, fmt.Errorf("read agents.json: %w", err)
	}

	var reg Registry
	if err := json.Unmarshal(data, &reg); err != nil {
		return nil, fmt.Errorf("parse agents.json: %w", err)
	}
	if reg.Agents == nil {
		reg.Agents = make(map[string]AgentConfig)
	}

	// Inject IDs from map keys — this is the ONLY post-unmarshal mutation
	// LoadRegistry performs. No other fields (including WakeConfig.LaunchAgentLabel)
	// are auto-filled. The operational launchd label is derived at call time via
	// WakeLaunchAgentLabel(cfg.ID); see wake.go.
	for id, cfg := range reg.Agents {
		cfg.ID = id
		reg.Agents[id] = cfg
	}

	return &reg, nil
}

// SaveRegistry writes agents.json losslessly: unknown JSON keys present in the
// existing file (e.g. "consumer") are preserved on every write because
// AgentConfig.MarshalJSON re-emits them via the extra field. Known fields
// reflect the current Go state — a field cleared to its zero value is absent
// from output (not restored from disk). Top-level JSON keys the schema has not
// modeled survive because we seed from the existing file before overwriting.
func SaveRegistry(routerRoot string, reg *Registry) error {
	if _, pinned := registrySource(routerRoot); pinned {
		return ErrRegistryPinned
	}
	path := filepath.Join(routerRoot, "agents.json")

	// Preserve any top-level JSON keys the schema hasn't modeled by seeding
	// from the existing file. D2: a non-empty but unparseable file is an error —
	// silently dropping it would erase the very unknown keys we aim to keep.
	var fileRaw map[string]json.RawMessage
	if existing, err := os.ReadFile(path); err == nil {
		if len(existing) > 0 {
			if err := json.Unmarshal(existing, &fileRaw); err != nil {
				return fmt.Errorf("parse existing agents.json: %w", err)
			}
		}
	}
	if fileRaw == nil {
		fileRaw = make(map[string]json.RawMessage)
	}

	// AgentConfig.MarshalJSON is already lossless: typed fields reflect the
	// current Go state (cleared omitempty = absent), extra unknown fields are
	// re-emitted. No deepMerge against the old disk bytes is needed or wanted —
	// deepMerge would restore stale cleared values from disk (D1).
	agents := make(map[string]json.RawMessage, len(reg.Agents))
	for id, cfg := range reg.Agents {
		cfgBytes, err := json.Marshal(cfg)
		if err != nil {
			return fmt.Errorf("marshal agent %q: %w", id, err)
		}
		agents[id] = json.RawMessage(cfgBytes)
	}

	agentsBytes, err := json.MarshalIndent(agents, "  ", "  ")
	if err != nil {
		return fmt.Errorf("marshal agents map: %w", err)
	}
	fileRaw["agents"] = json.RawMessage(agentsBytes)

	data, err := json.MarshalIndent(fileRaw, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal agents.json: %w", err)
	}
	data = append(data, '\n')

	mode := os.FileMode(0o644)
	if info, statErr := os.Stat(path); statErr == nil {
		mode = info.Mode().Perm()
	}
	tmp, err := os.CreateTemp(routerRoot, ".agents.json-*")
	if err != nil {
		return fmt.Errorf("create temporary agents.json: %w", err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)

	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("write temporary agents.json: %w", err)
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return fmt.Errorf("chmod temporary agents.json: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temporary agents.json: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("replace agents.json: %w", err)
	}
	return nil
}

// Lookup returns the agent config for the given ID, or an error if not registered.
func (r *Registry) Lookup(agentID string) (*AgentConfig, error) {
	cfg, ok := r.Agents[agentID]
	if !ok {
		return nil, fmt.Errorf("agent %q not registered — add to .agents/idea-router/agents.json", agentID)
	}
	return &cfg, nil
}

// Validate checks that an agent config has the minimum required fields.
func (cfg *AgentConfig) Validate() error {
	if cfg.ID == "" {
		return fmt.Errorf("agent ID is required")
	}
	if cfg.Type == "" {
		return fmt.Errorf("agent %q: type is required", cfg.ID)
	}
	if cfg.Wake.SessionMode != "" && cfg.Wake.SessionMode != "headless" && cfg.Wake.SessionMode != "interactive" {
		return fmt.Errorf("agent %q: wake.session_mode must be headless or interactive", cfg.ID)
	}
	switch cfg.WakeMechanism() {
	case "", "cli-spawn", WakeLaunchAgent:
		// launchagent is a cli-spawn wrapped in a resident launchd pull-loop
		// (`sirsi router wake-install`): it ultimately spawns the agent's command,
		// so it carries the same requirements. It is a first-class mechanism —
		// NOT the catch-all "unsupported" default, which was the true source of
		// the board's false "unsupported wake mechanism launchagent" label.
		if len(cfg.Command) == 0 {
			return fmt.Errorf("agent %q: command array is required for %s (no shell strings)", cfg.ID, cfg.WakeMechanism())
		}
		if cfg.Cwd == "" {
			return fmt.Errorf("agent %q: cwd is required for %s", cfg.ID, cfg.WakeMechanism())
		}
	case "api-call":
		if cfg.Wake.Endpoint == "" {
			return fmt.Errorf("agent %q: wake.endpoint is required for api-call", cfg.ID)
		}
	case "mcp-notification":
		if cfg.Wake.MCPServer == "" {
			return fmt.Errorf("agent %q: wake.mcp_server is required for mcp-notification", cfg.ID)
		}
	case WakeNone, WakeSessionMessage, WakeRoutine, WakeOwnerSurface:
		// explicit opt-out: agent cannot be auto-woken, operator must start it manually
	default:
		return fmt.Errorf("agent %q: unsupported wake mechanism %q", cfg.ID, cfg.Wake.Mechanism)
	}
	return nil
}

// WakeMechanism returns the configured wake mechanism, defaulting legacy agents
// with commands to cli-spawn.
func (cfg AgentConfig) WakeMechanism() string {
	if cfg.Wake.Mechanism != "" {
		return cfg.Wake.Mechanism
	}
	if len(cfg.Command) > 0 {
		return "cli-spawn"
	}
	return ""
}

// ValidateAll checks every registered agent.
func (r *Registry) ValidateAll() []error {
	var errs []error
	for _, cfg := range r.Agents {
		if err := cfg.Validate(); err != nil {
			errs = append(errs, err)
		}
	}
	return errs
}

// IsRegistered returns true if the agent ID exists in the registry.
func (r *Registry) IsRegistered(agentID string) bool {
	_, ok := r.Agents[agentID]
	return ok
}
