package routerstore

import (
	"context"
	"strings"
	"sync"
	"time"
)

// LaneClassifyReq is one lane of a ClassifyLanes batch: the same per-call
// inputs ClassifyLane takes, minus the shared recentWithin window.
type LaneClassifyReq struct {
	Agent        string `json:"agent"`
	WakeRoutable bool   `json:"wake_routable"`
}

const classifyLanesWorkers = 8

// ClassifyLanes runs ClassifyLane for every request in one call and returns the
// results in request order. Each result is exactly what ClassifyLane returns
// for that request; the first error (in request order) fails the whole batch.
// Served so the Fabric read pays one round trip instead of one per lane.
func (s *SQLiteStore) ClassifyLanes(reqs []LaneClassifyReq, recentWithin time.Duration) ([]LaneOperationalState, error) {
	out := make([]LaneOperationalState, len(reqs))
	errs := make([]error, len(reqs))
	jobs := make(chan int)
	var wg sync.WaitGroup
	for range min(classifyLanesWorkers, len(reqs)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				out[i], errs[i] = s.ClassifyLane(reqs[i].Agent, reqs[i].WakeRoutable, recentWithin)
			}
		}()
	}
	for i := range reqs {
		jobs <- i
	}
	close(jobs)
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// ClassifyLanesContext is the bounded client call. An older service answers 404
// "no such store method"; callers detect that with IsUnsupportedMethod and fall
// back to per-lane ClassifyLaneContext.
func (rs *RemoteStore) ClassifyLanesContext(ctx context.Context, reqs []LaneClassifyReq, recentWithin time.Duration) ([]LaneOperationalState, error) {
	var out []LaneOperationalState
	err := rs.callFabricCtx(ctx, "ClassifyLanes", []any{reqs, recentWithin}, &out)
	return out, err
}

// IsUnsupportedMethod reports a service that predates the called store method.
func IsUnsupportedMethod(err error) bool {
	return err != nil && strings.Contains(err.Error(), "HTTP 404") && strings.Contains(err.Error(), "no such store method")
}
