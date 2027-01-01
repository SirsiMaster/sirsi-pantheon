package routerstore

// Headless workers are subordinate to lead lanes (owner 2026-10-18): only a lead lane answers router items,
// unless the lead lane has given its worker the answering role (registry worker_answers, which the wake loop
// stamps on its worker thread as answer_role). Enforced here, in the service, so no consumer can route around
// it; `router respond` runs WorkerMayAnswer before it sends, so a refused answer never reaches the requester.
// Acknowledging stays open: an ack says "received", not "answered".

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
)

// ErrWorkerAnswers: a headless worker tried to answer without its lane's answering role.
var ErrWorkerAnswers = errors.New("routerstore: a headless worker may not answer router items unless its lead lane granted it the answering role (registry worker_answers)")

// answerMethods are the verbs that answer an item; the value is the position of the item id in the decoded args.
var answerMethods = map[string]int{"CloseItem": 0, "Complete": 0, "ConvertItemToTask": 0}

// horusSupervisorAgent is the agent id `sirsi horus supervise` runs as (router.SupervisorAgentID).
const horusSupervisorAgent = "horus-supervisor"

// WorkerMayAnswer reports whether the thread may answer: true for any non-worker thread (leads are judged by the
// Rule of Ra, not here) and for a worker thread whose record carries answer_role.
func WorkerMayAnswer(threads []ThreadRecord, threadID string) bool {
	for _, t := range threads {
		if t.ThreadID != threadID {
			continue
		}
		var p struct {
			Surface    string `json:"surface"`
			AnswerRole bool   `json:"answer_role"`
		}
		_ = json.Unmarshal(t.Payload, &p)
		return p.Surface != "worker" || p.AnswerRole
	}
	return true // an unregistered caller is the Rule of Ra's to refuse
}

// keepAnswerRole carries a stored answer_role onto a thread write that has no answer_role KEY at all.
// Thread writes are whole-payload rewrites of every same-host record, and a process still running a binary
// that predates the field re-encodes each record without it: on 2026-10-18 a Horus supervisor started Oct 14
// and an M5 dashboard started Oct 15 erased every worker's grant within minutes of the loops stamping it.
// Current clients always send the key (true or false), so a lead lane can still revoke; only a writer that
// cannot know the field is overridden. A lookup failure keeps the write as sent (the hold then fails closed).
func (s *server) keepAnswerRole(name string, in []reflect.Value) {
	var recs []ThreadRecord
	switch name {
	case "UpsertThreads":
		recs = in[0].Interface().([]ThreadRecord)
	case "UpsertThreadCAS", "ResumeThreadCAS":
		recs = []ThreadRecord{in[0].Interface().(ThreadRecord)}
	default:
		return
	}
	var stored map[string]json.RawMessage
	changed := false
	for i := range recs {
		var p map[string]json.RawMessage
		if json.Unmarshal(recs[i].Payload, &p) != nil {
			continue
		}
		if _, has := p["answer_role"]; has {
			continue
		}
		if stored == nil {
			stored = map[string]json.RawMessage{}
		}
		// Bounded point read per record: this ran on every thread write and listed the whole registry.
		if _, seen := stored[recs[i].ThreadID]; !seen {
			t, err := s.store.GetThreadRecord(recs[i].ThreadID)
			if errors.Is(err, ErrThreadUnknown) {
				continue
			}
			if err != nil {
				return
			}
			var q struct {
				AnswerRole json.RawMessage `json:"answer_role"`
			}
			if json.Unmarshal(t.Payload, &q) == nil && len(q.AnswerRole) > 0 {
				stored[t.ThreadID] = q.AnswerRole
			}
		}
		v, ok := stored[recs[i].ThreadID]
		if !ok {
			continue
		}
		p["answer_role"] = v
		if b, err := json.Marshal(p); err == nil {
			recs[i].Payload, changed = b, true
		}
	}
	if !changed {
		return
	}
	if name == "UpsertThreads" {
		in[0] = reflect.ValueOf(recs)
	} else {
		in[0] = reflect.ValueOf(recs[0])
	}
}

// IsHorusLaneAlert reports whether an item is one of Horus's own "lane needs you" alerts to the owner.
func IsHorusLaneAlert(from, to, title string) bool {
	return from == "horus" && to == "owner" &&
		(strings.HasPrefix(title, "Lane needs you:") || strings.HasPrefix(title, "Lanes need you:"))
}

// Titles of the notices Horus's gemma-liveness duty files with the owner.
const (
	GemmaRestoreFailTitle   = "gemma-liveness: broker restore failed — free memory"
	GemmaWeightsAbsentTitle = "gemma-liveness: model weights absent — re-download required"
)

// IsHorusGemmaNotice reports whether an item is one of Horus's own gemma-liveness notices to the owner.
func IsHorusGemmaNotice(from, to, title string) bool {
	return from == "horus" && to == "owner" && (title == GemmaRestoreFailTitle || title == GemmaWeightsAbsentTitle)
}

// horusRetiresOwnAlert allows the Horus supervisor, a headless worker, to close an alert Horus itself raised once
// the lane recovers. That retires Horus's own message; it answers nobody. Refusing it left every cleared alert open
// and each supervisor retrying it every pass (about 17,000 refused calls a day across three Macs, 2026-11-04).
func (s *server) horusRetiresOwnAlert(sess Session, name string, in []reflect.Value) bool {
	if name != "CloseItem" || sess.Agent != horusSupervisorAgent || len(in) == 0 {
		return false
	}
	id, ok := in[0].Interface().(string)
	if !ok {
		return false
	}
	it, err := s.store.Get(id)
	return err == nil && (IsHorusLaneAlert(it.From, it.To, it.Title) || IsHorusGemmaNotice(it.From, it.To, it.Title))
}

// workerAnswerHold is the service-side check. A failed thread lookup refuses (fail closed).
func (s *server) workerAnswerHold(sess Session, name string, in []reflect.Value) error {
	if _, ok := answerMethods[name]; !ok || sess.ThreadID == "" {
		return nil
	}
	if s.horusRetiresOwnAlert(sess, name, in) {
		return nil
	}
	// Point read of the caller's own row (an absent row is WorkerMayAnswer's "unregistered" true).
	var threads []ThreadRecord
	rec, err := s.store.GetThreadRecord(sess.ThreadID)
	switch {
	case err == nil:
		threads = []ThreadRecord{rec}
	case !errors.Is(err, ErrThreadUnknown):
		return fmt.Errorf("%w (thread lookup failed: %v)", ErrWorkerAnswers, err)
	}
	if !WorkerMayAnswer(threads, sess.ThreadID) {
		return fmt.Errorf("%w (worker thread %s of %s)", ErrWorkerAnswers, sess.ThreadID, sess.Agent)
	}
	return nil
}
