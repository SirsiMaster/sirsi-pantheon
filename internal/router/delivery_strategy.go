package router

import (
	"fmt"
	"strings"
)

// Delivery strategies, per ADR-065 Decision 3a's table. These name HOW the
// informer reaches a lane, not WHERE (that is AgentConfig.Delivery).
const (
	StrategyFilesystemPush = "filesystem-push" // codex: no DNS, filesystem-only reach
	StrategySessionMessage = "session-message" // claude, interactive: existing session only, never blind-spawned
	StrategyCLISpawn       = "cli-spawn"       // claude, headless: process wake permitted
	StrategyResidentNotify = "resident-notify" // gemma/qwen: resident process, never a second spawn
)

// strategyAllowedTarget names the one AgentConfig.Delivery.Target a strategy
// may be paired with. Strategies absent here accept no explicit Target: they
// reach the lane by mechanism, not address.
var strategyAllowedTarget = map[string]string{
	StrategyFilesystemPush: "spool-dir",
}

// DeliveryStrategyFor returns the ADR-065 Decision 3a delivery strategy for
// cfg, derived from its Type and Wake.SessionMode (via isInteractiveSpawn, so
// the legacy-default fallback is not duplicated). Pure: no I/O.
//
// An explicit cfg.Delivery.Target must narrow, never widen, the type-mandated
// strategy ("a codex lane cannot opt into HTTP"); anything else is refused.
func DeliveryStrategyFor(cfg AgentConfig) (string, error) {
	var mandated string
	switch strings.TrimSpace(cfg.Type) {
	case "codex":
		mandated = StrategyFilesystemPush
	case "claude":
		if isInteractiveSpawn(cfg) {
			mandated = StrategySessionMessage
		} else {
			mandated = StrategyCLISpawn
		}
	case "gemma", "qwen":
		mandated = StrategyResidentNotify
	default:
		return "", fmt.Errorf("router: no ADR-065 delivery strategy for agent %q (type %q) — add a row to the Decision 3a table before registering this type", cfg.ID, cfg.Type)
	}

	if cfg.Delivery == nil || strings.TrimSpace(cfg.Delivery.Target) == "" {
		return mandated, nil
	}
	target := strings.TrimSpace(cfg.Delivery.Target)
	if allowed, ok := strategyAllowedTarget[mandated]; !ok || target != allowed {
		return "", fmt.Errorf("router: agent %q (type %q) declared delivery target %q, which widens its mandated strategy %q — a lane may narrow but never widen its type's strategy (ADR-065 Decision 3a)", cfg.ID, cfg.Type, target, mandated)
	}
	return mandated, nil
}
