package routerstore

import (
	"encoding/json"
	"fmt"
	"reflect"
	"time"
)

// Orphan-host quarantine (owner directive 2026-11-28: "Keep track of the stale
// threads and quarantine them").
//
// threadAuthority refuses every cross-host thread write, so no Mac can park the
// records of dead Cloud Run instances (host "cloud-board", "cloud-ra-<stamp>").
// This is the ONE narrow exception, and it is exactly:
//
//	the session's agent is "ra" (the router owner), the call is UpsertThreadCAS,
//	and the target row
//	  (a) is on an ORPHAN host: a cloud executor host (cloud-<slug>, the shape
//	      ThreadOwnerHost mints) that no live host token has adopted a machine id
//	      for, i.e. not an admitted Mac;
//	  (b) is a live-state row (active/idle/blocked) whose last_seen_at is at least
//	      orphanStaleAfter old, being moved to "quarantined"; OR is a quarantined
//	      row being returned to its recorded prior status;
//	  (c) changes NOTHING else: same agent, host, last_seen_at, and a payload that
//	      differs only in status and the quarantine note.
//
// Everything else stays refused exactly as before. A thread on an admitted Mac
// stays editable only from that Mac. The transition is reversible and a live
// owner's next heartbeat (newer last_seen_at) overwrites it.
const orphanStaleAfter = time.Hour

// IsCloudExecutorHost reports whether host has the cloud executor shape. It is a
// client-side hint only; the service decides authority.
func IsCloudExecutorHost(host string) bool { return validCloudExecutorHost(host) }

func liveThreadState(s string) bool { return s == "active" || s == "idle" || s == "blocked" }

// orphanQuarantineWrite returns (true, nil) when r is an allowed orphan-host
// quarantine/unquarantine by sess. (false, nil) means the exception does not
// apply (the normal host check then decides); an error is a refusal of a write
// that targeted an orphan host but is not the allowed transition.
func (s *server) orphanQuarantineWrite(sess Session, r ThreadRecord) (bool, error) {
	if sess.Agent != "ra" || r.Host == "" || r.Host == sess.Host || !validCloudExecutorHost(r.Host) {
		return false, nil
	}
	if id, err := s.store.HostIdentity(r.Host); err != nil || id != r.Host {
		return false, nil // an adopted (admitted) machine: not an orphan
	}
	refuse := func(why string) (bool, error) {
		return false, fmt.Errorf("%w: orphan-host quarantine of %s refused: %s", ErrThreadAuthority, r.ThreadID, why)
	}
	cur, err := s.store.GetThreadRecord(r.ThreadID)
	if err != nil {
		return refuse("thread not found")
	}
	if cur.Host != r.Host || cur.Agent != r.Agent || cur.LastSeenAt != r.LastSeenAt || r.CreateOnly {
		return refuse("host, agent or last_seen_at differs from the stored row")
	}
	var curP, newP map[string]any
	if json.Unmarshal(cur.Payload, &curP) != nil || json.Unmarshal(r.Payload, &newP) != nil {
		return refuse("payload is not a JSON object")
	}
	newQ, _ := newP["quarantine"].(map[string]any)
	curQ, _ := curP["quarantine"].(map[string]any)
	if st, _ := newP["status"].(string); st != r.Status {
		return refuse("payload status disagrees with record status")
	}
	switch {
	case r.Status == "quarantined" && liveThreadState(cur.Status):
		seen, perr := time.Parse(time.RFC3339Nano, cur.LastSeenAt)
		if perr != nil || s.opts.now().Sub(seen) < orphanStaleAfter {
			return refuse("heartbeat is not older than the stale window")
		}
		if prior, _ := newQ["prior_status"].(string); newQ == nil || prior != cur.Status {
			return refuse("quarantine note must record the prior status")
		}
		for k := range newQ {
			if k != "at" && k != "by" && k != "reason" && k != "prior_status" {
				return refuse("unexpected field in quarantine note")
			}
		}
	case cur.Status == "quarantined" && liveThreadState(r.Status):
		if r.ReleaseExpected == nil {
			return refuse("orphan release requires an observed-row fence; update the client")
		}
		want, _ := curQ["prior_status"].(string)
		if !liveThreadState(want) {
			want = "active"
		}
		if r.Status != want || newQ != nil {
			return refuse("release must restore the recorded prior status and drop the note")
		}
	default:
		return refuse("only live->quarantined and quarantined->prior transitions are allowed")
	}
	delete(curP, "status")
	delete(curP, "quarantine")
	delete(newP, "status")
	delete(newP, "quarantine")
	if !reflect.DeepEqual(curP, newP) {
		return refuse("payload changes fields other than status and quarantine")
	}
	return true, nil
}
