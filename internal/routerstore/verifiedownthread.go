package routerstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// SessionThreadObservation is a host-credential-bound observation, not proof
// that the requesting process owns the thread and not a later mutation fence.
// A holder may mint a session naming a sibling on the same token-bound host.
type SessionThreadObservation struct {
	ThreadID  string `json:"thread_id"`
	Agent     string `json:"agent"`
	Status    string `json:"status"`
	PID       int    `json:"pid"`
	StartTime string `json:"start_time"`
	MachineID string `json:"machine_id"`
	Binding   string `json:"binding"`
}

type sessionThreadActorKey struct{}
type sessionThreadActor struct {
	Session  Session
	TokenID  string
	FreshFor time.Duration
}

// ObserveSessionThread observes the thread named by the authenticated session.
// Session thread IDs are caller-selected; use local process checks separately.
// The context actor is server-injected; direct, bootstrap and old-server calls
// cannot supply it. Transactional checks are an observation, not a fence on
// any later client-side append.
func (s *SQLiteStore) ObserveSessionThread(ctx context.Context) (SessionThreadObservation, error) {
	a, ok := ctx.Value(sessionThreadActorKey{}).(sessionThreadActor)
	if !ok || a.TokenID == "" || a.Session.ID == "" || a.Session.ThreadID == "" {
		return SessionThreadObservation{}, errors.New("session thread observation: authenticated host-token session required")
	}
	var out SessionThreadObservation
	err := s.withTaskEvidenceTx(ctx, func(tx taskEvidenceTx) error {
		lock := s.dialect().forShare
		var tokenHost, machine, revoked string
		if err := tx.QueryRowContext(ctx, `SELECT host,machine_id,revoked FROM host_tokens WHERE token_id=?`+lock, a.TokenID).Scan(&tokenHost, &machine, &revoked); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return errors.New("session thread observation: token unavailable or revoked")
			}
			return fmt.Errorf("session thread observation: read token: %w", err)
		}
		if revoked != "" || tokenHost == "" || tokenHost == bootstrapHost {
			return errors.New("session thread observation: token unavailable or revoked")
		}
		var host, agent, runtime, thread, sessionToken, sessionRevoked string
		if err := tx.QueryRowContext(ctx, `SELECT host,agent,runtime_hash,thread_id,token_id,revoked FROM sessions WHERE session_id=?`+lock, a.Session.ID).Scan(&host, &agent, &runtime, &thread, &sessionToken, &sessionRevoked); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return errors.New("session thread observation: session changed or revoked")
			}
			return fmt.Errorf("session thread observation: read session: %w", err)
		}
		if sessionRevoked != "" || sessionToken != a.TokenID || host != a.Session.Host || agent != a.Session.Agent || runtime != a.Session.RuntimeHash || thread != a.Session.ThreadID {
			return errors.New("session thread observation: session changed or revoked")
		}
		bound := func(value string) bool {
			return value != "" && (value == tokenHost || (machine != "" && value == machine))
		}
		if !bound(host) {
			return errors.New("session thread observation: session host is not token-bound")
		}
		var row ThreadRecord
		if err := tx.QueryRowContext(ctx, `SELECT thread_id,agent,status,last_seen_at,payload,host FROM threads WHERE thread_id=?`+lock, thread).Scan(&row.ThreadID, &row.Agent, &row.Status, &row.LastSeenAt, &row.Payload, &row.Host); err != nil {
			return fmt.Errorf("session thread observation: read registration: %w", err)
		}
		var payload struct {
			ThreadID  string `json:"thread_id"`
			Agent     string `json:"agent_id"`
			Status    string `json:"status"`
			Host      string `json:"host"`
			MachineID string `json:"machine_id"`
			PID       int    `json:"pid"`
			StartTime string `json:"start_time"`
		}
		if err := json.Unmarshal(row.Payload, &payload); err != nil {
			return fmt.Errorf("session thread observation: malformed registration: %w", err)
		}
		if row.ThreadID != thread || row.Agent != agent || row.ThreadID != payload.ThreadID || row.Agent != payload.Agent || row.Status != payload.Status || (row.Status != "active" && row.Status != "idle") || !bound(row.Host) || (payload.Host != "" && !bound(payload.Host)) {
			return errors.New("session thread observation: registration identity or status mismatch")
		}
		fresh := a.FreshFor
		if fresh <= 0 {
			fresh = ruleOfRaDefaultStale
		}
		now := s.clock()
		seen, err := time.Parse(time.RFC3339Nano, row.LastSeenAt)
		if err != nil || seen.After(now.Add(5*time.Second)) || now.Sub(seen) > fresh {
			return errors.New("session thread observation: stale registration")
		}
		binding := "adopted-machine-id"
		if validCloudExecutorHost(tokenHost) {
			binding = "cloud-named-host"
		} else if machine == "" || payload.MachineID != machine {
			return errors.New("session thread observation: no token-bound machine identity")
		}
		out = SessionThreadObservation{ThreadID: row.ThreadID, Agent: row.Agent, Status: row.Status, PID: payload.PID, StartTime: payload.StartTime, MachineID: machine, Binding: binding}
		return nil
	})
	if err != nil {
		return SessionThreadObservation{}, err
	}
	return out, nil
}
