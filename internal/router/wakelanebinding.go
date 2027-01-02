package router

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/dispatch"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
	"github.com/SirsiMaster/sirsi-pantheon/internal/work"
)

// wakeLaneBinding carries the persisted identity into the controller. A nil
// store is reserved for the existing single-lane adapter. An injected store
// must already be authenticated as this lane and is owned by its launcher.
type wakeLaneBinding struct {
	root          string
	thread        Thread
	store         routerstore.Store
	childStoreEnv []string
}

func (b wakeLaneBinding) OpenItems() ([]work.Item, error) {
	if b.store == nil {
		return OpenItems(b.root, b.thread.AgentID)
	}
	return dispatch.New(b.root, b.store).Inbox(b.thread.AgentID)
}

func (b wakeLaneBinding) taskLoad(legacy func(string, string) (TaskLoad, error)) (TaskLoad, error) {
	if b.store == nil {
		return legacy(b.root, b.thread.AgentID)
	}
	return taskLoadFromStore(b.store, b.thread.AgentID)
}

func (b wakeLaneBinding) lastRenewal(since time.Time) (time.Time, error) {
	if b.store == nil {
		return laneLeaseRenewal(b.root, b.thread.AgentID, since)
	}
	return leaseRenewalFromStore(b.store, b.thread.AgentID, since)
}

func (b wakeLaneBinding) attendedLive() bool {
	if b.store == nil {
		return getAttendedLiveFn()(b.root, b.thread.AgentID)
	}
	reg, err := loadThreadRegistryStoreContextWithImport(context.Background(), b.root, b.store, false)
	return err == nil && attendedThreadLive(reg, b.thread.AgentID)
}

func (b wakeLaneBinding) loadOne(_ string, id string) (*ThreadRegistry, error) {
	reg, err := loadThreadRegistryOneStore(b.store, id)
	if err != nil {
		return nil, err
	}
	record, ok := reg.baseline[id]
	if !ok {
		return reg, nil
	}
	var payload Thread
	if err := json.Unmarshal(record.Payload, &payload); err != nil {
		return nil, err
	}
	// Match the existing single-row loader for older payloads that omit the
	// ID. An explicit conflicting ID is still rejected below, as are envelope,
	// agent and native-runtime mismatches.
	if payload.ThreadID == "" {
		payload.ThreadID = record.ThreadID
	}
	if id == "" || b.thread.AgentID == "" || id != b.thread.ThreadID || record.ThreadID != id || record.Agent != b.thread.AgentID || payload.ThreadID != id || payload.AgentID != b.thread.AgentID {
		return nil, fmt.Errorf("injected wake thread identity mismatch for %q", id)
	}
	// An injected binding must name the registered native generation. A bare
	// PID or absent start signature is ambiguous and cannot authorize writes.
	if b.thread.PID <= 0 || b.thread.StartTime == "" || payload.PID != b.thread.PID || payload.StartTime != b.thread.StartTime {
		return nil, fmt.Errorf("injected wake thread runtime mismatch or incomplete identity for %q: %w", id, ErrHeartbeatThreadUnavailable)
	}
	if b.thread.MachineID != "" && payload.MachineID != b.thread.MachineID {
		return nil, fmt.Errorf("injected wake thread machine identity mismatch for %q: %w", id, ErrHeartbeatThreadUnavailable)
	}
	return reg, nil
}

func (b wakeLaneBinding) save(_ string, reg *ThreadRegistry) error {
	record, ok := reg.baseline[b.thread.ThreadID]
	if !ok || record.Agent != b.thread.AgentID || len(reg.Threads) != 1 || reg.Threads[b.thread.ThreadID] == nil {
		return fmt.Errorf("injected wake thread baseline mismatch")
	}
	selfHost, err := routerstore.ThreadOwnerHost()
	if err != nil {
		return err
	}
	if !ownsRecordHost(record.Host, selfHost) {
		return fmt.Errorf("injected wake thread belongs to another host")
	}
	return saveThreadRegistryStore(reg, ownedWakeStore{Store: b.store, agent: b.thread.AgentID, baseline: record})
}

func (b wakeLaneBinding) heartbeat(update HeartbeatUpdate) (*Thread, error) {
	if b.store == nil {
		return Heartbeat(b.root, b.thread.ThreadID, update)
	}
	return heartbeatWithRegistry(b.root, b.thread.ThreadID, update, b.loadOne, b.save)
}

func (b wakeLaneBinding) closeThread() (*Thread, error) {
	if b.store == nil {
		return CloseThread(b.root, b.thread.ThreadID)
	}
	var result *Thread
	err := retryOnLostFenceErr(func() error {
		var err error
		result, err = closeThreadWithRegistry(b.root, b.thread.ThreadID, b.loadOne, b.save)
		return err
	})
	return result, err
}

func (b wakeLaneBinding) setAnswerRole(granted bool) error {
	return b.setThreadFields(func(t *Thread) { t.AnswerRole = granted })
}

func (b wakeLaneBinding) setConsumerCapable(capable bool) error {
	return b.setThreadFields(func(t *Thread) { t.ConsumerCapable = capable })
}

func (b wakeLaneBinding) setThreadFields(set func(*Thread)) error {
	if b.store == nil {
		return setThreadFields(b.root, b.thread.ThreadID, set)
	}
	return setThreadFieldsWithRegistry(b.root, b.thread.ThreadID, set, b.loadOne, b.save)
}

func (b wakeLaneBinding) readLedger(since time.Time) (*laneLedger, error) {
	if b.store == nil {
		return readLaneLedger(b.root, b.thread.AgentID, since)
	}
	return readLaneLedgerFromStore(b.store, b.thread.AgentID, since)
}

func (b wakeLaneBinding) convertItem(root, agent, item string) error {
	if b.store == nil {
		return getAckedConvertFn()(root, agent, item)
	}
	_, err := dispatch.New(b.root, b.store).ConvertItemToTask(b.thread.AgentID, item, b.thread.AgentID, "")
	return err
}

func (b wakeLaneBinding) startEvents(ctx context.Context, interval time.Duration, enabled bool) (*wakeEvents, func()) {
	if b.store == nil || !enabled {
		return startLoopWakeEvents(ctx, b.root, b.thread.AgentID, interval, enabled)
	}
	pumpCtx, cancel := context.WithCancel(ctx)
	events := startWakeEvents(pumpCtx, b.thread.AgentID, b.store.Wait, interval, realSleep)
	return events, func() { cancel(); <-events.done }
}

// An injected controller's child receives only the launcher's lane-scoped
// router credentials. A binding without child authority can observe the lane.
func (b wakeLaneBinding) loadConsumer() (*ResolvedConsumer, bool, error) {
	consumer, answerRole, err := loadWakeConsumer(b.root, b.thread.AgentID, b.thread.ThreadID)
	if err != nil || b.store == nil {
		return consumer, answerRole, err
	}
	if len(b.childStoreEnv) == 0 && !consumer.Resident {
		return nil, answerRole, fmt.Errorf("lane has no scoped consumer store configuration")
	}
	env := consumer.Env[:0]
	for _, entry := range consumer.Env {
		if !strings.HasPrefix(entry, "SIRSI_ROUTER_") && !strings.HasPrefix(entry, "SIRSI_RELAY_TRUST_GROUP=") {
			env = append(env, entry)
		}
	}
	consumer.scopedStore = true
	consumer.Env = append(env, b.childStoreEnv...)
	consumer.Env = setEnv(consumer.Env, "SIRSI_AGENT_ID", b.thread.AgentID)
	consumer.Env = setEnv(consumer.Env, EnvConsumerAgent, b.thread.AgentID)
	consumer.Env = setEnv(consumer.Env, EnvConsumerRoot, b.root)
	consumer.Env = setEnv(consumer.Env, "SIRSI_THREAD_ID", b.thread.ThreadID)
	return consumer, answerRole, nil
}

// ownedWakeStore narrows only injected waker writes. The restriction travels to
// the store and refuses old servers instead of becoming a client-side check.
type ownedWakeStore struct {
	routerstore.Store
	agent    string
	baseline routerstore.ThreadRecord
}

func (s ownedWakeStore) UpsertThreadCAS(r routerstore.ThreadRecord) (bool, error) {
	if r.Agent != s.agent {
		return false, fmt.Errorf("injected wake thread owner changed")
	}
	merged, err := mergeThreadPayload(s.baseline, r.Payload)
	if err != nil {
		return false, err
	}
	r.Payload = merged
	r.UpdateOnlyAgent = s.agent
	r.Expected = routerstore.SnapshotThread(s.baseline)
	return s.Store.UpsertThreadCAS(r)
}

// mergeLegacyThreadPayload refuses aliases of known keys: Go's decoder accepts
// case-folded names, but a map rewrite can change their ordering and meaning.
func mergeLegacyThreadPayload(original, payload []byte) ([]byte, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(original, &fields); err != nil {
		return nil, err
	}
	typ := reflect.TypeOf(Thread{})
	for key := range fields {
		for i := 0; i < typ.NumField(); i++ {
			field := typ.Field(i)
			if field.PkgPath != "" {
				continue
			}
			name := strings.Split(field.Tag.Get("json"), ",")[0]
			if name != "" && name != "-" && key != name && strings.EqualFold(key, name) {
				return nil, fmt.Errorf("legacy thread key %q aliases %q; refusing rewrite", key, name)
			}
		}
	}
	return mergeThreadPayload(routerstore.ThreadRecord{Payload: original}, payload)
}

// mergeThreadPayload preserves fields this binary cannot interpret while
// applying known changes; replacing an unknown nested value fails closed.
func mergeThreadPayload(baseline routerstore.ThreadRecord, payload []byte) ([]byte, error) {
	// Preserve fields introduced by another writer that this binary does not
	// understand. Apply only the changes represented by our Thread mutation.
	var original, before, after map[string]json.RawMessage
	var thread Thread
	if err := validateLegacyJSON(baseline.Payload); err != nil {
		return nil, fmt.Errorf("invalid observed thread payload: %w", err)
	}
	if err := json.Unmarshal(baseline.Payload, &original); err != nil {
		return nil, err
	}
	// encoding/json matches field names case-insensitively. Normalize a single
	// recognized alias before merging so a clear cannot leave the old value
	// behind; refuse ambiguous aliases instead of guessing their order.
	typ := reflect.TypeOf(Thread{})
	for i := 0; i < typ.NumField(); i++ {
		name := strings.Split(typ.Field(i).Tag.Get("json"), ",")[0]
		if name == "" || name == "-" {
			continue
		}
		var matched string
		for key := range original {
			if strings.EqualFold(key, name) {
				if matched != "" {
					return nil, fmt.Errorf("ambiguous aliases for thread field %q", name)
				}
				matched = key
			}
		}
		if matched != "" && matched != name {
			original[name] = original[matched]
			delete(original, matched)
		}
	}
	if err := json.Unmarshal(baseline.Payload, &thread); err != nil {
		return nil, err
	}
	canonical, err := json.Marshal(&thread)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(canonical, &before); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(payload, &after); err != nil {
		return nil, err
	}
	if original == nil || before == nil || after == nil {
		return nil, fmt.Errorf("thread payload must be a JSON object")
	}
	for key, old := range before {
		value, exists := after[key]
		if !exists || !bytes.Equal(old, value) {
			// Replacing a known field must not silently discard unknown nested
			// data from a newer writer. Refuse unless the old nested value is
			// fully represented by this binary's canonical Thread encoding.
			if raw, present := original[key]; present {
				trimmed := bytes.TrimSpace(raw)
				// Scalar fields have no hidden nested values. In particular,
				// legacy timestamps can have a different JSON spelling for
				// the same decoded time without carrying unknown fields.
				if len(trimmed) > 0 && (trimmed[0] == '{' || trimmed[0] == '[') {
					equal, err := representedJSONValue(raw, old)
					if err != nil {
						return nil, err
					}
					if !equal {
						return nil, fmt.Errorf("thread field %q contains unrecognized data; refusing replacement", key)
					}
				}
			}
			if !exists {
				delete(original, key)
			} else {
				original[key] = value
			}
		}
	}
	for key, value := range after {
		if _, exists := before[key]; !exists {
			original[key] = value
		}
	}
	return json.Marshal(original)
}

func representedJSONValue(a, b []byte) (bool, error) {
	var left, right any
	decode := func(raw []byte, out *any) error {
		d := json.NewDecoder(bytes.NewReader(raw))
		d.UseNumber()
		return d.Decode(out)
	}
	if err := decode(a, &left); err != nil {
		return false, err
	}
	if err := decode(b, &right); err != nil {
		return false, err
	}
	// Known types may encode default-valued fields that were absent in an
	// older object. Only the fields actually present in the observation need
	// to be represented; extra observed fields still cause a refusal. Arrays
	// keep exact length and order. Iterate to avoid recursive depth limits.
	type pair struct{ observed, known any }
	pending := []pair{{left, right}}
	for len(pending) > 0 {
		item := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		switch observed := item.observed.(type) {
		case map[string]any:
			known, ok := item.known.(map[string]any)
			if !ok {
				return false, nil
			}
			for key, value := range observed {
				other, exists := known[key]
				if !exists {
					return false, nil
				}
				pending = append(pending, pair{value, other})
			}
		case []any:
			known, ok := item.known.([]any)
			if !ok || len(observed) != len(known) {
				return false, nil
			}
			for i := range observed {
				pending = append(pending, pair{observed[i], known[i]})
			}
		default:
			if !reflect.DeepEqual(item.observed, item.known) {
				return false, nil
			}
		}
	}
	return true, nil
}
