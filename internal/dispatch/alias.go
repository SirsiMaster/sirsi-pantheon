package dispatch

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
	"github.com/SirsiMaster/sirsi-pantheon/internal/work"
)

// Aliases returns agents.json's mail-redirect map: a mailbox name → the declared
// agent that owns its mail. Two sources feed it:
//   - the "aliases" key (ADR-072 C5): retired names. A missing or empty key is an
//     empty map. An alias that is itself a declared agent, or whose successor is
//     not a declared agent, is a registry defect and is refused here so no caller
//     can route through it.
//   - "mail_to" on a declared `type: service` agent: a service (Horus) stays a
//     declared identity so it can send, but it is not a place work is sent. Mail
//     addressed to it, replies to its own items included, goes to mail_to, and
//     anything already stranded in its inbox drains there (`router drain-aliases`).
//     mail_to on any other type, a self target, or a target that itself redirects,
//     is a registry defect and is refused.
func (f *Facade) Aliases() (map[string]string, error) {
	data, err := os.ReadFile(f.registryFile())
	if err != nil {
		return nil, fmt.Errorf("dispatch: read agents.json: %w", err)
	}
	var reg struct {
		Agents  map[string]json.RawMessage `json:"agents"`
		Aliases map[string]string          `json:"aliases"`
	}
	if err := json.Unmarshal(data, &reg); err != nil {
		return nil, fmt.Errorf("dispatch: parse agents.json: %w", err)
	}
	out := make(map[string]string, len(reg.Aliases))
	mailTo := map[string]string{}
	for id, raw := range reg.Agents {
		var a struct {
			Type   string `json:"type"`
			MailTo string `json:"mail_to"`
		}
		if json.Unmarshal(raw, &a) != nil || strings.TrimSpace(a.MailTo) == "" {
			continue
		}
		if strings.TrimSpace(a.Type) != "service" {
			return nil, fmt.Errorf("dispatch: agent %q sets mail_to but is type %q — only a service may redirect its mailbox", id, a.Type)
		}
		mailTo[id] = strings.TrimSpace(a.MailTo)
	}
	for id, succ := range mailTo {
		if succ == id {
			return nil, fmt.Errorf("dispatch: service %q mail_to points at itself", id)
		}
		if _, chained := mailTo[succ]; chained {
			return nil, fmt.Errorf("dispatch: service %q mail_to %q itself redirects — no chains", id, succ)
		}
		if err := f.ValidateAgent("mail_to target", succ); err != nil {
			return nil, fmt.Errorf("dispatch: service %q mail_to %q: %w", id, succ, err)
		}
		out[id] = succ
	}
	for old, succ := range reg.Aliases {
		old, succ = strings.TrimSpace(old), strings.TrimSpace(succ)
		if _, declared := reg.Agents[old]; declared {
			return nil, fmt.Errorf("dispatch: alias %q is also a declared agent — retire it from \"agents\" first", old)
		}
		if err := f.ValidateAgent("alias successor", succ); err != nil {
			return nil, fmt.Errorf("dispatch: alias %q → %q: %w", old, succ, err)
		}
		out[old] = succ
	}
	return out, nil
}

// resolveRecipient maps a retired name to its successor (one hop; successors are
// declared agents, so there is no chain). Any other name is returned unchanged.
func (f *Facade) resolveRecipient(to string) (string, error) {
	aliases, err := f.Aliases()
	if err != nil {
		return "", err
	}
	if succ, ok := aliases[strings.TrimSpace(to)]; ok {
		return succ, nil
	}
	return to, nil
}

// Reassign moves an open, unclaimed item to another declared agent, keeping its
// id and history. Two cases are allowed, and nothing else:
//   - a hand-off: actor is the item's current recipient;
//   - a drain: the current recipient is a retired alias and to is its declared
//     successor — no discretion, so any declared actor may run it.
//
// Everything else is refused: reassigning someone else's mail is not a Ra power.
func (f *Facade) Reassign(actor, id, to string) error {
	if err := f.ValidateAgent("acting agent", actor); err != nil {
		return err
	}
	if err := f.ValidateAgent("recipient", to); err != nil {
		return err
	}
	it, err := f.store.Get(id)
	if err != nil {
		return err
	}
	aliases, err := f.Aliases()
	if err != nil {
		return err
	}
	kind := ""
	switch {
	case it.To == actor:
		kind = "handed off"
	case aliases[it.To] == to:
		kind = "drained from redirected mailbox"
	default:
		return fmt.Errorf("dispatch: %s may not reassign %s (addressed to %s): only the recipient may hand off, and alias mail drains only to its declared successor", actor, id, it.To)
	}
	note := fmt.Sprintf("\n\n---\n_Router: %s %s → %s by %s at %s (ADR-072 C5; same item id, reply as usual)._\n",
		kind, it.To, to, actor, time.Now().UTC().Format(time.RFC3339))
	if err := f.store.ReassignItem(id, it.To, to, note); err != nil {
		return err
	}
	f.store.NotifyAgent(to)
	return nil
}

// DrainResult is one alias item's outcome in DrainAliases.
type DrainResult struct {
	ID, From, To string
	Err          error
}

// DrainAliases moves every open item addressed to a retired alias to its
// declared successor. dryRun reports what would move without moving it. A
// claimed item (leased by someone) is reported with its error and skipped.
func (f *Facade) DrainAliases(actor string, dryRun bool) ([]DrainResult, error) {
	if err := f.ValidateAgent("acting agent", actor); err != nil {
		return nil, err
	}
	aliases, err := f.Aliases()
	if err != nil {
		return nil, err
	}
	var out []DrainResult
	for old, succ := range aliases {
		items, lerr := f.store.Inbox(old)
		if lerr != nil {
			return out, fmt.Errorf("dispatch: list %s: %w", old, lerr)
		}
		for _, it := range items {
			r := DrainResult{ID: it.ID, From: old, To: succ}
			if !dryRun {
				r.Err = f.Reassign(actor, it.ID, succ)
			}
			out = append(out, r)
		}
	}
	return out, nil
}

// DrainAliasTasks is the ledger counterpart of DrainAliases: every task row of
// a retired alias ("aliases" in agents.json; service mail_to is not included)
// moves to its declared successor. Live-leased rows are skipped and reported.
// Over the wire the service re-checks the alias against its own registry and
// stamps the authenticated session as actor.
//
// alias names the one retired name to drain. A real run (or any reverse) must
// name it: each alias is its own owner decision. Only a forward dry run may
// leave it empty to list every alias. reverse moves that alias's transferred
// rows back, driven by their audit rows.
func (f *Facade) DrainAliasTasks(actor, alias, reason string, dryRun, reverse bool) ([]routerstore.TaskTransferReport, error) {
	if err := f.ValidateAgent("acting agent", actor); err != nil {
		return nil, err
	}
	alias = strings.TrimSpace(alias)
	if alias == "" && (!dryRun || reverse) {
		return nil, fmt.Errorf("dispatch: task drain-aliases moves rows only for a named alias: pass --alias <retired name> (a forward --dry-run may list all)")
	}
	aliases, err := routerstore.RetiredAliases(f.registryFile())
	if err != nil {
		return nil, err
	}
	olds := []string{alias}
	if alias == "" {
		olds = olds[:0]
		for old := range aliases {
			olds = append(olds, old)
		}
		sort.Strings(olds)
	} else if _, ok := aliases[alias]; !ok {
		return nil, fmt.Errorf("dispatch: %q is not a retired alias in agents.json", alias)
	}
	var out []routerstore.TaskTransferReport
	for _, old := range olds {
		if err := f.ValidateAgent("alias successor", aliases[old]); err != nil {
			return out, err
		}
		move := f.store.TransferAliasTasks
		if reverse {
			move = f.store.ReverseAliasTasks
		}
		rep, err := move(old, aliases[old], actor+"@local", reason, dryRun)
		out = append(out, rep)
		if err != nil {
			return out, err
		}
		if rep.Moved > 0 {
			f.store.NotifyAgent(rep.To)
		}
	}
	return out, nil
}

// Reopen returns a closed item to open, preserving its close result. It is the
// undo for CloseItem and carries the same authority: the item's recipient, or an
// actor holding close:any. An item addressed to the owner can be reopened only by
// the owner (an agent must not put work back on the owner's board). A reason is
// required so every reopen is explained in the item's own body.
func (f *Facade) Reopen(actor, id, reason string) error {
	if err := f.ValidateAgent("acting agent", actor); err != nil {
		return err
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return fmt.Errorf("dispatch: reopen %s: a reason is required", id)
	}
	it, err := f.store.Get(id)
	if err != nil {
		return err
	}
	if it.Status != "closed" {
		return fmt.Errorf("dispatch: reopen %s: item is %q, not closed", id, it.Status)
	}
	if work.IsOwnerRecipient(it.To) {
		if !work.IsOwnerRecipient(actor) {
			return fmt.Errorf("dispatch: item %s is addressed to the owner (%q); only the owner can reopen it", id, it.To)
		}
	} else if it.To != actor {
		allowed, cerr := f.agentHasCapability(actor, "close:any")
		if cerr != nil {
			return fmt.Errorf("dispatch: verify delegated-reopen authority: %w", cerr)
		}
		if !allowed {
			return fmt.Errorf("dispatch: %s cannot reopen item %s addressed to %q without capability close:any", actor, id, it.To)
		}
	}
	note := fmt.Sprintf("\n\n---\n_Router: reopened by %s at %s. Reason: %s. The previous close result follows._\n\n",
		actor, time.Now().UTC().Format(time.RFC3339), reason)
	if err := f.store.ReopenItem(id, note); err != nil {
		return err
	}
	f.store.NotifyAgent(it.To)
	return nil
}
