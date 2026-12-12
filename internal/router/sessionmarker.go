// Package router — sessionmarker.go
//
// Session→agent markers (thread-liveness guarantee, claude-home 20260621-015502,
// piece 1). The PRD-keepalive Stop hook must resolve which agent a Claude session
// belongs to so it can read .agents/prd/<agent>.json and block idle while work is
// open. It resolves via $SIRSI_AGENT_ID, then this marker, then a cwd match. CCD
// sessions run with cwd=$HOME, so the cwd match can't distinguish them — the
// marker is what lets the hook fire for those sessions.
//
// `sirsi thread register` writes ~/.claude/run/agent-by-session/<session_id> =
// <agent_id>; `sirsi thread close` removes it. The session id comes from
// the provider's session environment. The legacy marker location remains shared
// so registration, attribution and close all use the same records.
package router

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// SessionIDEnv is the environment variable Claude Code sets to the current
// session's id. The marker is keyed on its value.
const SessionIDEnv = "CLAUDE_CODE_SESSION_ID"

// sessionMarkerDirOverride lets tests redirect the marker dir away from the real
// ~/.claude/run/agent-by-session. Empty in production.
var sessionMarkerDirOverride string

func sessionMarkerDir() string {
	if sessionMarkerDirOverride != "" {
		return sessionMarkerDirOverride
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".claude", "run", "agent-by-session")
}

// sessionThreadMarkerDir holds session→thread markers, the Rule-of-Ra twin of
// the session→agent markers: it lets an interactive `sirsi` call carry the
// registered thread of its own session without SIRSI_THREAD_ID in the
// environment (ADR-062 20b.2). Redirected by the same test override.
func sessionThreadMarkerDir() string {
	if sessionMarkerDirOverride != "" {
		return filepath.Join(sessionMarkerDirOverride, "thread-by-session")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".claude", "run", "thread-by-session")
}

// fallbackMarkerDir mirrors a marker under ~/.sirsi/run, a root every sandboxed
// worker (codex writable_roots=[~/.sirsi]) can write, while ~/.claude/run is
// outside it and fails EPERM. Without a mirror the dispatched child's actual
// registration is never recorded and its claims stay bound to the injected
// dispatcher thread. sub is "agent-by-session" or "thread-by-session".
func fallbackMarkerDir(sub string) string {
	if sessionMarkerDirOverride != "" {
		// sibling, not child: existing tests count the files inside the override
		return filepath.Join(sessionMarkerDirOverride+"-sirsi-run", sub)
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".sirsi", "run", sub)
}

// writeSessionMarkerAll writes to every marker dir (so a stale primary can never shadow a
// newer fallback) and fails only when none could be written.
func writeSessionMarkerAll(dirs []string, sessionID, value string) error {
	var firstErr error
	ok := false
	for _, dir := range dirs {
		err := os.MkdirAll(dir, 0o755)
		if err == nil {
			err = os.WriteFile(filepath.Join(dir, sessionID), []byte(value+"\n"), 0o644)
		}
		if err == nil {
			ok = true
		} else if firstErr == nil {
			firstErr = err
		}
	}
	if ok {
		return nil
	}
	return firstErr
}

func removeSessionMarkerAll(dirs []string, sessionID string) error {
	var firstErr error
	for _, dir := range dirs {
		if err := os.Remove(filepath.Join(dir, sessionID)); err != nil && !os.IsNotExist(err) && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func readSessionMarkerAny(dirs []string, sessionID string) string {
	// Newest wins: a write that failed in one dir leaves it stale, not fresher.
	var best string
	var bestTime time.Time
	for _, dir := range dirs {
		p := filepath.Join(dir, sessionID)
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		v := strings.TrimSpace(string(data))
		if v == "" {
			continue
		}
		if st, err := os.Stat(p); err == nil && (best == "" || st.ModTime().After(bestTime)) {
			best, bestTime = v, st.ModTime()
		}
	}
	return best
}

func agentMarkerDirs() []string {
	return []string{sessionMarkerDir(), fallbackMarkerDir("agent-by-session")}
}

func threadMarkerDirs() []string {
	return []string{sessionThreadMarkerDir(), fallbackMarkerDir("thread-by-session")}
}

// sessionIDUnsafe matches anything that is NOT a safe session-id character. A
// session id is a UUID, but sanitizing guards against a crafted value escaping
// the marker dir via path separators.
var sessionIDUnsafe = regexp.MustCompile(`[^a-zA-Z0-9._-]+`)

func sanitizeSessionID(s string) string {
	return sessionIDUnsafe.ReplaceAllString(strings.TrimSpace(s), "_")
}

// CurrentSessionID returns the provider's current marker key, never an agent
// name or PID. For Codex, that is the current thread when available; the shared
// root session id is only a legacy fallback.
func CurrentSessionID() string {
	session, _ := CheckedCurrentSessionID()
	return session
}

// CheckedCurrentSessionID is the registration variant. Claude retains priority.
// Codex exposes a shared root CODEX_SESSION_ID and a current-execution
// CODEX_THREAD_ID; marker lookup and registration use the thread when present,
// falling back to the root session id only for older contexts without a thread.
// The provider ID selects a marker key; it does not establish registration or
// authorize an operation. See openai/codex@8801b9a8:
// codex-rs/core/src/exec_env.rs and unified_exec/process_manager.rs.
func CheckedCurrentSessionID() (string, error) {
	if sid := strings.TrimSpace(os.Getenv(SessionIDEnv)); sid != "" {
		return sid, nil
	}
	thread := strings.TrimSpace(os.Getenv("CODEX_THREAD_ID"))
	if thread != "" {
		return thread, nil
	}
	return strings.TrimSpace(os.Getenv("CODEX_SESSION_ID")), nil
}

// WriteSessionAgentMarker records that sessionID resolves to agentID. No-op when
// either is empty (e.g. a non-Claude / non-interactive context) so callers can
// invoke it unconditionally on register.
func WriteSessionAgentMarker(sessionID, agentID string) error {
	sessionID = sanitizeSessionID(sessionID)
	agentID = strings.TrimSpace(agentID)
	if sessionID == "" || agentID == "" {
		return nil
	}
	return writeSessionMarkerAll(agentMarkerDirs(), sessionID, agentID)
}

// RemoveSessionAgentMarker deletes the marker for sessionID. No-op when sessionID
// is empty or the marker is already gone (close is idempotent).
func RemoveSessionAgentMarker(sessionID string) error {
	sessionID = sanitizeSessionID(sessionID)
	if sessionID == "" {
		return nil
	}
	return removeSessionMarkerAll(agentMarkerDirs(), sessionID)
}

// ReadSessionAgentMarker returns the agent id recorded for sessionID, or "" if no
// marker exists. (Used by the supervisor + exposed for the Stop hook's parity.)
func ReadSessionAgentMarker(sessionID string) string {
	sessionID = sanitizeSessionID(sessionID)
	if sessionID == "" {
		return ""
	}
	return readSessionMarkerAny(agentMarkerDirs(), sessionID)
}

// WriteSessionThreadMarker records that sessionID works for threadID. No-op when
// either is empty. Mirrors WriteSessionAgentMarker.
func WriteSessionThreadMarker(sessionID, threadID string) error {
	sessionID = sanitizeSessionID(sessionID)
	threadID = strings.TrimSpace(threadID)
	if sessionID == "" || threadID == "" {
		return nil
	}
	return writeSessionMarkerAll(threadMarkerDirs(), sessionID, threadID)
}

// RemoveSessionThreadMarker deletes the thread marker for sessionID (idempotent).
func RemoveSessionThreadMarker(sessionID string) error {
	sessionID = sanitizeSessionID(sessionID)
	if sessionID == "" {
		return nil
	}
	return removeSessionMarkerAll(threadMarkerDirs(), sessionID)
}

// ReadSessionThreadMarker returns the thread id recorded for sessionID, or "".
func ReadSessionThreadMarker(sessionID string) string {
	sessionID = sanitizeSessionID(sessionID)
	if sessionID == "" {
		return ""
	}
	return readSessionMarkerAny(threadMarkerDirs(), sessionID)
}
