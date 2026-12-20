package routerstore

// Holder-only reservation mutation, enforced where the session is authenticated.
// The Ma'at store methods carry no caller, so serve.go runs this gate before the
// call: a heartbeat, extend, release or claim by id is refused unless the session's
// agent holds the row or reserved it. The row's holder and reserver never change,
// so reading them just before the write cannot race it.

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"strings"

	"github.com/SirsiMaster/sirsi-pantheon/internal/maat/schedule"
)

// maatOverrideCapability is the existing registry capability that already lets an
// operator act on another lane's router items; no new grant is created for this.
const maatOverrideCapability = "close:any"

func (s *server) gateMaat(sess Session, name string, in []reflect.Value) error {
	switch name {
	case "MaatReserve":
		r := in[0].Interface().(schedule.Reservation)
		r.ReservedBy = sess.Agent
		in[0] = reflect.ValueOf(r)
	case "MaatReserveMulti":
		rows := append([]schedule.Reservation(nil), in[0].Interface().([]schedule.Reservation)...)
		for i := range rows {
			rows[i].ReservedBy = sess.Agent
		}
		in[0] = reflect.ValueOf(rows)
	case "MaatMutate":
		return s.gateMaatMutate(sess, in)
	case "CompareAndSwapState":
		if in[0].String() != maatReservationsKey || !in[2].Bool() {
			return nil
		}
		ids, err := schedule.NewLedger(nil).WithClock(s.opts.now).ForeignMutations(in[1].String(), in[3].String(), sess.Agent)
		if err != nil {
			return fmt.Errorf("%w: maat: reservation document: %v", ErrInvalidInput, err)
		}
		if len(ids) > 0 {
			return fmt.Errorf("%w: maat: %s is not the holder of %s", ErrNotOwner, sess.Agent, strings.Join(ids, ", "))
		}
	}
	return nil
}

func (s *server) gateMaatMutate(sess Session, in []reflect.Value) error {
	action, id := in[0].String(), in[1].String()
	if inner, ok := strings.CutPrefix(action, schedule.OverridePrefix); ok {
		return s.maatOverride(sess, inner, id, in)
	}
	if !schedule.HolderOnlyActions[action] {
		return nil
	}
	rows, err := s.store.MaatRead("reservation", id)
	if err != nil || len(rows) != 1 {
		return nil // unknown or unreadable id: the call itself reports it
	}
	if rows[0].HeldBy(sess.Agent) {
		return nil
	}
	return fmt.Errorf("%w: maat: reservation %s is held by %q; %s is not the holder (an operator with %s may use --override --reason)",
		ErrNotOwner, id, rows[0].Holder, sess.Agent, maatOverrideCapability)
}

// maatOverride lets an operator with the existing close:any authority act on
// another lane's reservation, with a reason on the record. The audience row is
// written before the mutation and its failure refuses the call.
func (s *server) maatOverride(sess Session, action, id string, in []reflect.Value) error {
	var ov struct {
		Reason string `json:"reason"`
		Value  string `json:"value"`
	}
	if !schedule.HolderOnlyActions[action] || json.Unmarshal([]byte(in[2].String()), &ov) != nil {
		return fmt.Errorf("%w: maat: override applies to heartbeat, extend, release or claim with a JSON reason", ErrInvalidInput)
	}
	reason := strings.TrimSpace(ov.Reason)
	if reason == "" {
		return fmt.Errorf("%w: maat: override requires a reason", ErrInvalidInput)
	}
	if err := s.ruleOfRa(sess, "MaatMutate"); err != nil || !s.agentHasCapability(sess.Agent, maatOverrideCapability) {
		return fmt.Errorf("%w: maat: override needs a registered %s session with the %s capability", ErrNotOwner, sess.Agent, maatOverrideCapability)
	}
	entry := AudienceEntry{TS: s.opts.now().UTC().Format("2006-01-02T15:04:05.000000000Z07:00"), Method: "MaatMutateOverride", SessionID: sess.ID,
		Agent: sess.Agent, Host: sess.Host, ThreadID: sess.ThreadID, Verdict: "allowed", Reason: fmt.Sprintf("override %s %s: %s", action, id, reason)}
	if err := s.store.RecordAudience(entry); err != nil {
		return fmt.Errorf("maat: override audit log unavailable, refusing: %w", err)
	}
	in[0], in[2] = reflect.ValueOf(action), reflect.ValueOf(ov.Value)
	return nil
}

// agentHasCapability reads the service-owned registry (agents.json).
func (s *server) agentHasCapability(agent, wanted string) bool {
	data, err := os.ReadFile(s.opts.RecipientRegistry)
	if err != nil {
		return false
	}
	var reg struct {
		Agents map[string]struct {
			Capabilities []string `json:"capabilities"`
		} `json:"agents"`
	}
	if json.Unmarshal(data, &reg) != nil {
		return false
	}
	for _, c := range reg.Agents[agent].Capabilities {
		if c == wanted {
			return true
		}
	}
	return false
}
