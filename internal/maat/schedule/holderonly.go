package schedule

// Holder-only mutation: only the agent that holds a reservation (or the agent
// whose authenticated session created it) may heartbeat, extend, release or
// claim it. The service enforces this; these helpers are the shared policy.

import (
	"encoding/json"
	"errors"
	"strings"
)

// HeldBy reports whether agent is the row's holder or the agent that reserved it.
func (r Reservation) HeldBy(agent string) bool {
	return agent != "" && (agent == r.Holder || agent == r.ReservedBy)
}

// HolderOnlyActions are the MaatMutate actions only a holder may take. "invalidate"
// is deliberately absent: conflict-check records contamination on a hold from a
// lane that is by definition not the holder.
var HolderOnlyActions = map[string]bool{"heartbeat": true, "extend": true, "release": true, "claim": true}

// OverridePrefix marks a MaatMutate action sent as an operator override; the
// value then carries {"reason","value"}. The service decides who may.
const OverridePrefix = "override:"

// Override sends one holder-only mutation as an operator override. A reason is
// required here and again at the service, which also checks the caller's authority.
func (l *Ledger) Override(reason, action, id, value string) (*Reservation, error) {
	atomic, ok := l.store.(AtomicScheduler)
	if !ok {
		return nil, errors.New("maat: --override needs the router service")
	}
	if strings.TrimSpace(reason) == "" {
		return nil, errors.New("maat: --override requires --reason")
	}
	payload, err := json.Marshal(struct {
		Reason string `json:"reason"`
		Value  string `json:"value"`
	}{reason, value})
	if err != nil {
		return nil, err
	}
	return atomic.MaatMutate(OverridePrefix+action, id, string(payload))
}

// ForeignMutations returns the ids of live rows that newRaw changes or drops
// although agent neither holds nor reserved them: the legacy whole-document
// write path judged by the same rule. Two changes stay open because the ledger
// makes them itself: a lapsed lease turning expired, and a contamination mark.
func (l *Ledger) ForeignMutations(oldRaw, newRaw, agent string) ([]string, error) {
	var oldDoc, newDoc struct {
		Reservations []Reservation `json:"reservations"`
	}
	if strings.TrimSpace(oldRaw) != "" {
		if err := json.Unmarshal([]byte(oldRaw), &oldDoc); err != nil {
			return nil, err
		}
	}
	if err := json.Unmarshal([]byte(newRaw), &newDoc); err != nil {
		return nil, err
	}
	next := map[string]Reservation{}
	for _, r := range newDoc.Reservations {
		next[r.ID] = r
	}
	now := l.now()
	var ids []string
	for _, b := range oldDoc.Reservations {
		if isTerminal(b.Status) || b.HeldBy(agent) {
			continue
		}
		a, ok := next[b.ID]
		if ok && sameJSON(a, b) {
			continue
		}
		if ok {
			rest := a
			rest.Status, rest.EndedAt, rest.InvalidatedBy = b.Status, b.EndedAt, b.InvalidatedBy
			if sameJSON(rest, b) {
				lapsed := b.Status == StatusActive && a.Status == StatusExpired && b.leaseExpired(now)
				marked := a.InvalidatedBy != b.InvalidatedBy && (a.Status == b.Status || a.Status == StatusInvalidated)
				if lapsed || marked {
					continue
				}
			}
		}
		ids = append(ids, b.ID)
	}
	return ids, nil
}

func sameJSON(a, b Reservation) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}
