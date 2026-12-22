// Package router — ackedconvert.go
//
// Acknowledged items that never became work. A lane that read an item
// (`router acknowledge`) but holds no claimable ledger task has nothing for its
// worker to claim: each wake sees "nothing claimable", scores NO PROGRESS and
// backs off to 32 minutes (2026-12-19: codex-compasspoint-contract, 26 acked
// items, idle for days). The wake loop already holds the inbox and the task
// load for this tick, so the detection costs zero extra reads; only a pass that
// actually converts opens the store. It runs under the lane's own identity on
// the lane's own items and ledger, so no close:any is needed and none is widened.
package router

import (
	"errors"
	"log"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/dispatch"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
	"github.com/SirsiMaster/sirsi-pantheon/internal/work"
)

const (
	ackedItemMinAge   = 2 * time.Hour
	ackedConvertEvery = 15 * time.Minute
	ackedConvertMax   = 3
)

var (
	ackedConvertMu sync.RWMutex
	ackedConvertFn = convertOwnItem
)

func getAckedConvertFn() func(routerRoot, agent, itemID string) error {
	ackedConvertMu.RLock()
	defer ackedConvertMu.RUnlock()
	return ackedConvertFn
}

func setAckedConvertFn(fn func(routerRoot, agent, itemID string) error) {
	ackedConvertMu.Lock()
	defer ackedConvertMu.Unlock()
	ackedConvertFn = fn
}

// convertOwnItem is the existing atomic convert (close item + add pending task, same id),
// acting as the lane itself on its own item.
func convertOwnItem(routerRoot, agent, itemID string) error {
	f, err := dispatch.OpenRoot(routerRoot)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	_, err = f.ConvertItemToTask(agent, itemID, agent, "")
	return err
}

// ackedConverter is one wake loop's state: when it may next convert, and which items
// already have a task (never retried). Both reset on a loop restart, which is safe:
// convert is idempotent and ErrTaskExists re-marks the item.
type ackedConverter struct {
	convert     func(string, string, string) error
	next        time.Time
	represented map[string]bool
}

// pass converts the oldest few acknowledged items (max ackedConvertMax, at most one pass per
// ackedConvertEvery) when the lane is not quarantined, is idle with no claimable or leased task. idle is the caller's
// "complete reads, a consumer that can claim tasks, none running". attended is evaluated only once
// there is something to convert. It returns the item ids it converted.
func (c *ackedConverter) pass(routerRoot, agent string, now time.Time, items []work.Item, tl TaskLoad, idle bool, attended func() bool) []string {
	if !idle || tl.Dispatchable > 0 || tl.Leased > 0 || now.Before(c.next) || work.IsOwnerRecipient(agent) || IsLaneQuarantined(agent) {
		return nil
	}
	var cand []work.Item
	for _, it := range items {
		if it.To != agent || it.Status != "open" || it.AckedAt == "" || it.BlockedBy != "" ||
			work.IsOwnerRecipient(it.To) || c.represented[it.ID] {
			continue
		}
		if at, err := time.Parse(time.RFC3339, it.AckedAt); err != nil || now.Sub(at) < ackedItemMinAge {
			continue
		}
		cand = append(cand, it)
	}
	if len(cand) == 0 || attended() {
		return nil
	}
	sort.SliceStable(cand, func(i, j int) bool { return cand[i].Opened < cand[j].Opened })
	if len(cand) > ackedConvertMax {
		cand = cand[:ackedConvertMax]
	}
	c.next = now.Add(ackedConvertEvery)
	convert := c.convert
	if convert == nil {
		convert = getAckedConvertFn()
	}
	var done []string
	for _, it := range cand {
		err := convert(routerRoot, agent, it.ID)
		switch {
		case err == nil:
			done = append(done, it.ID)
			log.Printf("wake-loop %s: acknowledged item %s had no task; converted to a pending task", agent, it.ID)
		case errors.Is(err, routerstore.ErrTaskExists) || strings.Contains(err.Error(), "task already exists"):
			if c.represented == nil {
				c.represented = map[string]bool{}
			}
			c.represented[it.ID] = true
			log.Printf("wake-loop %s: acknowledged item %s already has a task; not retried", agent, it.ID)
		default:
			log.Printf("wake-loop %s: convert of acknowledged item %s failed (retried next pass): %v", agent, it.ID, err)
		}
	}
	return done
}
