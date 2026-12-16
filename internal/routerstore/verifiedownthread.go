package routerstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// VerifiedOwnThread is a narrow observation, not a lease or authorization to
// mutate a later decision. Identity comes from the serving session and token.
type VerifiedOwnThread struct {
	ThreadID  string `json:"thread_id"`
	Agent     string `json:"agent"`
	Status    string `json:"status"`
	PID       int    `json:"pid"`
	StartTime string `json:"start_time"`
	MachineID string `json:"machine_id"`
	Binding   string `json:"binding"`
}

type verifiedOwnThreadActorKey struct{}
type verifiedOwnThreadActor struct {
	Session  Session
	TokenID  string
	FreshFor time.Duration
}

// GetVerifiedOwnThread observes only the authenticated caller's own session.
// The context actor is server-injected; direct, bootstrap and old-server calls
// cannot supply it. Transactional checks are an observation, not a fence on
// any later client-side append.
func (s *SQLiteStore) GetVerifiedOwnThread(ctx context.Context) (VerifiedOwnThread, error) {
	a, ok := ctx.Value(verifiedOwnThreadActorKey{}).(verifiedOwnThreadActor)
	if !ok || a.TokenID == "" || a.Session.ID == "" || a.Session.ThreadID == "" {
		return VerifiedOwnThread{}, errors.New("verified own thread: authenticated host-token session required")
	}
	var out VerifiedOwnThread
	err := s.withTaskEvidenceTx(ctx, func(tx taskEvidenceTx) error {
		lock := s.dialect().forShare
		var tokenHost, machine, revoked string
		if err := tx.QueryRowContext(ctx, `SELECT host,machine_id,revoked FROM host_tokens WHERE token_id=?`+lock, a.TokenID).Scan(&tokenHost, &machine, &revoked); err != nil || revoked != "" || tokenHost == "" || tokenHost == bootstrapHost {
			return errors.New("verified own thread: token unavailable or revoked")
		}
		var host, agent, runtime, thread, sessionToken, sessionRevoked string
		if err := tx.QueryRowContext(ctx, `SELECT host,agent,runtime_hash,thread_id,token_id,revoked FROM sessions WHERE session_id=?`+lock, a.Session.ID).Scan(&host, &agent, &runtime, &thread, &sessionToken, &sessionRevoked); err != nil || sessionRevoked != "" || sessionToken != a.TokenID || host != a.Session.Host || agent != a.Session.Agent || runtime != a.Session.RuntimeHash || thread != a.Session.ThreadID {
			return errors.New("verified own thread: session changed or revoked")
		}
		bound := func(value string) bool {
			return value != "" && (value == tokenHost || (machine != "" && value == machine))
		}
		if !bound(host) {
			return errors.New("verified own thread: session host is not token-bound")
		}
		var row ThreadRecord
		if err := tx.QueryRowContext(ctx, `SELECT thread_id,agent,status,last_seen_at,payload,host FROM threads WHERE thread_id=?`+lock, thread).Scan(&row.ThreadID, &row.Agent, &row.Status, &row.LastSeenAt, &row.Payload, &row.Host); err != nil {
			return fmt.Errorf("verified own thread: read registration: %w", err)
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
			return fmt.Errorf("verified own thread: malformed registration: %w", err)
		}
		if row.ThreadID != thread || row.Agent != agent || row.ThreadID != payload.ThreadID || row.Agent != payload.Agent || row.Status != payload.Status || (row.Status != "active" && row.Status != "idle") || !bound(row.Host) || (payload.Host != "" && !bound(payload.Host)) {
			return errors.New("verified own thread: registration identity or status mismatch")
		}
		fresh := a.FreshFor
		if fresh <= 0 {
			fresh = ruleOfRaDefaultStale
		}
		now := s.clock()
		seen, err := time.Parse(time.RFC3339Nano, row.LastSeenAt)
		if err != nil || seen.After(now.Add(5*time.Second)) || now.Sub(seen) > fresh {
			return errors.New("verified own thread: stale registration")
		}
		binding := "physical"
		if validCloudExecutorHost(tokenHost) {
			binding = "logical-host"
		} else if machine == "" || payload.MachineID != machine {
			return errors.New("verified own thread: no token-bound machine identity")
		}
		out = VerifiedOwnThread{ThreadID: row.ThreadID, Agent: row.Agent, Status: row.Status, PID: payload.PID, StartTime: payload.StartTime, MachineID: machine, Binding: binding}
		return nil
	})
	if err != nil {
		return VerifiedOwnThread{}, err
	}
	return out, nil
}
