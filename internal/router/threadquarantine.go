// Package router — threadquarantine.go
//
// Reversible parking of stale thread records. The owner's rule is that threads
// and sessions are never reaped, pruned, closed or deleted by an operator sweep;
// quarantine is the non-destructive alternative: the record stays in the
// registry untouched except for status=quarantined plus a Quarantine note
// (who/when/why/prior status). Its last_seen_at is preserved, so the staleness
// evidence survives, and the owning session's next heartbeat or re-register
// releases it ("proved alive") — a live session is never cut off.
package router

import (
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/routercfg"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
)

// DefaultQuarantineStaleAfter is how long a heartbeat must be quiet before a
// thread may be quarantined; deliberately more conservative than the 5 minute
// display window of DefaultThreadStaleAfter.
const DefaultQuarantineStaleAfter = time.Hour

// ThreadQuarantine is the audit note stored on a quarantined record.
type ThreadQuarantine struct {
	At          time.Time    `json:"at"`
	By          string       `json:"by"`
	Reason      string       `json:"reason"`
	PriorStatus ThreadStatus `json:"prior_status"`
}

// Quarantine actions reported per thread.
const (
	QuarantineActionQuarantined = "quarantined"
	QuarantineActionWould       = "would-quarantine"
	QuarantineActionAlready     = "already-quarantined"
	QuarantineActionForeign     = "skipped-foreign-host"
	QuarantineActionRefused     = "refused-by-service"
)

// QuarantineChange is one row of the quarantine report.
type QuarantineChange struct {
	ThreadID    string       `json:"thread_id"`
	AgentID     string       `json:"agent_id"`
	Host        string       `json:"host"`
	Surface     string       `json:"surface"`
	IdleSeconds float64      `json:"idle_seconds"`
	PriorStatus ThreadStatus `json:"prior_status"`
	Action      string       `json:"action"`
	Orphan      bool         `json:"orphan_host,omitempty"` // cloud executor host written via the owner-ra service exception
	Detail      string       `json:"detail,omitempty"`      // why the service refused, when Action is refused-by-service
}

// reportQuarantineRelease is called only after the relevant save succeeds.
func reportQuarantineRelease(t *Thread, why string) {
	fmt.Fprintf(os.Stderr, "thread %s (%s): released from quarantine: %s\n", t.ThreadID, t.AgentID, why)
}

// Store-backed registry saves skip foreign records. Reject such a candidate
// before reporting its release; a nil save result alone does not prove a write.
func requireQuarantineWriteOwner(t *Thread) error {
	if !routercfg.StoreWake() {
		return nil
	}
	host, err := routerstore.ThreadOwnerHost()
	if err != nil {
		return fmt.Errorf("resolve thread write owner: %w", err)
	}
	if !ownsRecordHost(t.Host, host) {
		return fmt.Errorf("thread %s is owned by host %s; release on that host", t.ThreadID, t.Host)
	}
	return nil
}

// releaseQuarantineState changes only the candidate record. Callers which
// report a durable operator action must wait until the write has succeeded.
func releaseQuarantineState(t *Thread) bool {
	if t == nil || t.Status != ThreadStatusQuarantined {
		return false
	}
	prior := ThreadStatusActive
	if t.Quarantine != nil && t.Quarantine.PriorStatus != "" && !t.Quarantine.PriorStatus.IsTerminal() && !t.Quarantine.PriorStatus.IsParked() {
		prior = t.Quarantine.PriorStatus
	}
	t.Status = prior
	t.Quarantine = nil
	return true
}

// QuarantineThreads parks stale threads. With threadID set it targets exactly
// that thread and REFUSES (error) unless it is stale; with threadID empty it
// parks every currently-stale thread this host owns. A thread is stale by the
// same loop-evidence-aware predicate `thread list` shows, so a record whose
// process or watcher loop is demonstrably alive is never parked. Records owned
// by another host are reported and left alone (the service refuses cross-host
// writes). dryRun reports without writing. The pass re-derives from a fresh
// load on a lost fence, so a heartbeat landing mid-pass drops that thread out.
func QuarantineThreads(routerRoot, threadID string, staleAfter time.Duration, by, reason string, dryRun bool) ([]QuarantineChange, error) {
	return QuarantineThreadsOpts(routerRoot, threadID, staleAfter, by, reason, dryRun, false)
}

// QuarantineThreadsOpts is QuarantineThreads with the explicit orphan-host
// opt-in: stale rows on a cloud executor host (cloud-board, cloud-ra-*) that no
// Mac owns are written through the service's owner-ra exception
// (routerstore/orphanquarantine.go) instead of being skipped as foreign. The
// service, not this client, decides whether the host is truly an orphan.
func QuarantineThreadsOpts(routerRoot, threadID string, staleAfter time.Duration, by, reason string, dryRun, orphanHosts bool) ([]QuarantineChange, error) {
	if staleAfter <= 0 {
		staleAfter = DefaultQuarantineStaleAfter
	}
	selfHost, err := routerstore.ThreadOwnerHost()
	if err != nil {
		return nil, err
	}
	var changes []QuarantineChange
	var orphans []*Thread // rows to write through the service exception, parallel to orphanRow
	var orphanRow []int
	err = retryOnLostFenceErr(func() error {
		changes, orphans, orphanRow = nil, nil, nil
		// Only live rows can be parked, and "newest active" ignores terminal ones, so read the live set.
		reg, err := loadSweepRegistry(routerRoot, "")
		if err != nil {
			return err
		}
		now := time.Now().UTC()
		sorted := reg.SortedThreads()
		newest := NewestActiveByAgent(sorted)
		candidates := sorted
		if threadID != "" {
			t, ok := reg.Threads[threadID]
			if (!ok || t == nil) && reg.liveOnly {
				// A closed/reaped target is absent from the live set: read just that row so the
				// refusal below still names its terminal status (it is never saved).
				if one, oerr := loadThreadRegistryOne(routerRoot, threadID); oerr == nil {
					t, ok = one.Threads[threadID], one.Threads[threadID] != nil
				}
			}
			if !ok || t == nil {
				return fmt.Errorf("thread %q not registered", threadID)
			}
			candidates = []*Thread{t}
		}
		var dirtyIDs []string
		for _, t := range candidates {
			single := threadID != ""
			switch {
			case t.Status.IsTerminal() || t.Status == ThreadStatusSuspended:
				if single {
					return fmt.Errorf("thread %q is %s; only live-but-silent threads can be quarantined", t.ThreadID, t.Status)
				}
				continue
			case t.Status == ThreadStatusQuarantined:
				if single {
					changes = append(changes, changeRow(t, now, QuarantineActionAlready, t.Quarantine.priorOr(t.Status)))
				}
				continue
			case !EffectiveStaleForNewest(t, now, staleAfter, newest[t.AgentID] == t.ThreadID):
				if single {
					return fmt.Errorf("refusing to quarantine %q: heartbeat is fresh or its process is alive (idle %s, window %s)", t.ThreadID, now.Sub(t.LastSeenAt).Round(time.Second), staleAfter)
				}
				continue
			case !ownsRecordHost(t.Host, selfHost) && !(orphanHosts && routerstore.IsCloudExecutorHost(t.Host)):
				if single {
					return fmt.Errorf("thread %q is owned by host %q; quarantine it from that host", t.ThreadID, t.Host)
				}
				changes = append(changes, changeRow(t, now, QuarantineActionForeign, t.Status))
				continue
			}
			row := changeRow(t, now, QuarantineActionWould, t.Status)
			row.Orphan = !ownsRecordHost(t.Host, selfHost)
			if !dryRun {
				row.Action = QuarantineActionQuarantined
				t.Quarantine = &ThreadQuarantine{At: now, By: by, Reason: reason, PriorStatus: t.Status}
				t.Status = ThreadStatusQuarantined
				dirtyIDs = append(dirtyIDs, t.ThreadID)
				if row.Orphan {
					orphans, orphanRow = append(orphans, t), append(orphanRow, len(changes))
				}
			}
			changes = append(changes, row)
		}
		if len(dirtyIDs) == 0 {
			return nil
		}
		return saveSweptRows(routerRoot, reg, dirtyIDs)
	})
	if err != nil {
		return nil, err
	}
	// Orphan rows are written one by one so a service refusal of one is reported
	// on its row instead of aborting the rest (the registry save skips foreign hosts).
	for i, t := range orphans {
		if werr := saveOrphanThread(t); werr != nil {
			changes[orphanRow[i]].Action = QuarantineActionRefused
			changes[orphanRow[i]].Detail = werr.Error()
		}
	}
	return changes, nil
}

// saveOrphanThread writes one cloud-host record through UpsertThreadCAS. In the
// legacy file mode there is no host authority, and SaveThreadRegistry already
// wrote it, so this is a no-op there.
func saveOrphanThread(t *Thread) error {
	if !routercfg.StoreWake() {
		return nil
	}
	return saveOrphanThreadStore(t)
}

func saveOrphanThreadStore(t *Thread) error {
	recs, err := threadRecords(&ThreadRegistry{Threads: map[string]*Thread{t.ThreadID: t}})
	if err != nil {
		return err
	}
	store, err := openThreadStore()
	if err != nil {
		return err
	}
	defer store.Close()
	applied, err := store.UpsertThreadCAS(recs[0])
	if err != nil {
		return err
	}
	if !applied {
		return fmt.Errorf("thread %q write %w", t.ThreadID, ErrLostLifecycleFence)
	}
	return nil
}

func (q *ThreadQuarantine) priorOr(s ThreadStatus) ThreadStatus {
	if q != nil && q.PriorStatus != "" {
		return q.PriorStatus
	}
	return s
}

func changeRow(t *Thread, now time.Time, action string, prior ThreadStatus) QuarantineChange {
	return QuarantineChange{ThreadID: t.ThreadID, AgentID: t.AgentID, Host: t.Host, Surface: t.Surface,
		IdleSeconds: now.Sub(t.LastSeenAt).Seconds(), PriorStatus: prior, Action: action}
}

// UnquarantineThread restores a quarantined thread to its prior status without
// touching last_seen_at (a manual release is not proof of life; the record
// simply reads stale again until its session heartbeats).
func UnquarantineThread(routerRoot, threadID string) (*Thread, error) {
	if threadID == "" {
		return nil, fmt.Errorf("thread_id is required")
	}
	if routercfg.StoreWake() {
		store, err := openThreadStore()
		if err != nil {
			return nil, err
		}
		defer store.Close()
		return unquarantineWithStore(routerRoot, threadID, store)
	}
	return unquarantineWithRegistry(routerRoot, threadID, false, loadThreadRegistryOne, func(root string, reg *ThreadRegistry) error {
		return getSaveThreadRegistryFn()(root, reg)
	}, nil)
}

func unquarantineWithStore(routerRoot, threadID string, store routerstore.Store) (*Thread, error) {
	load := func(_ string, id string) (*ThreadRegistry, error) { return loadThreadRegistryOneStore(store, id) }
	save := func(_ string, reg *ThreadRegistry) error {
		if !routercfg.StoreWake() {
			return errors.New("thread registry mode changed before required release write")
		}
		return saveThreadRegistryStore(reg, store)
	}
	orphan := func(t *Thread, reg *ThreadRegistry) error {
		if !routercfg.StoreWake() {
			return errors.New("thread registry mode changed before required orphan release write")
		}
		prior, exists := reg.baseline[t.ThreadID]
		if !exists || prior.Status != string(ThreadStatusQuarantined) {
			return fmt.Errorf("thread %q has no observed quarantined row", t.ThreadID)
		}
		recs, err := threadRecords(&ThreadRegistry{Threads: map[string]*Thread{t.ThreadID: t}})
		if err != nil {
			return err
		}
		recs[0].ReleaseExpected = &routerstore.ThreadReleaseExpected{Agent: prior.Agent, Status: prior.Status, LastSeenAt: prior.LastSeenAt, Host: prior.Host, Payload: append([]byte(nil), prior.Payload...)}
		applied, err := store.UpsertThreadCAS(recs[0])
		if err != nil {
			return err
		}
		if !applied {
			return fmt.Errorf("thread %q write %w", t.ThreadID, ErrLostLifecycleFence)
		}
		return nil
	}
	return unquarantineWithRegistry(routerRoot, threadID, true, load, save, orphan)
}

func unquarantineWithRegistry(routerRoot, threadID string, storeMode bool, load func(string, string) (*ThreadRegistry, error), save func(string, *ThreadRegistry) error, orphan func(*Thread, *ThreadRegistry) error) (*Thread, error) {
	var out *Thread
	err := retryOnLostFenceErr(func() error {
		reg, err := load(routerRoot, threadID)
		if err != nil {
			return err
		}
		t, ok := reg.Threads[threadID]
		if !ok {
			return fmt.Errorf("thread %q not registered", threadID)
		}
		if t.Status != ThreadStatusQuarantined {
			return fmt.Errorf("thread %q is %s, not quarantined", threadID, t.Status)
		}
		// SaveThreadRegistry silently skips another host's record; reject it
		// before mutating the candidate instead of reporting an unsaved release.
		foreignCloud := false
		if storeMode {
			selfHost, herr := routerstore.ThreadOwnerHost()
			if herr != nil {
				return herr
			}
			if !ownsRecordHost(t.Host, selfHost) {
				if !routerstore.IsCloudExecutorHost(t.Host) {
					return fmt.Errorf("thread %s is owned by host %s; run unquarantine on that host", threadID, t.Host)
				}
				foreignCloud = true
			}
		}
		releaseQuarantineState(t)
		out = t
		if foreignCloud {
			if orphan == nil {
				return errors.New("required orphan release store unavailable")
			}
			return orphan(t, reg)
		}
		reg.requiredWrite = t.ThreadID
		return save(routerRoot, reg)
	})
	if err != nil {
		return nil, err
	}
	reportQuarantineRelease(out, "released by operator")
	return out, nil
}
