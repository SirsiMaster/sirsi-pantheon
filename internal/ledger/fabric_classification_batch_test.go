package ledger

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
)

func batchFixture() ([]Agent, map[string]bool, fabricLaneClassifier, *atomic.Int32) {
	var single atomic.Int32
	classify := func(_ context.Context, id string, wake bool, _ time.Duration) (routerstore.LaneOperationalState, error) {
		single.Add(1)
		return routerstore.LaneOperationalState{Agent: id, Classification: routerstore.LaneComplete, WakeRoutable: wake}, nil
	}
	return []Agent{{AgentID: "a"}, {AgentID: "b"}, {AgentID: "c"}}, map[string]bool{"a": false, "b": true}, classify, &single
}

func TestClassifyFabricAgentsBatchedUsesOneCall(t *testing.T) {
	agents, unavailable, classify, single := batchFixture()
	var batches atomic.Int32
	batch := func(_ context.Context, reqs []routerstore.LaneClassifyReq, _ time.Duration) ([]routerstore.LaneOperationalState, error) {
		batches.Add(1)
		out := make([]routerstore.LaneOperationalState, len(reqs))
		for i, r := range reqs {
			out[i] = routerstore.LaneOperationalState{Agent: r.Agent, Classification: routerstore.LaneComplete, WakeRoutable: r.WakeRoutable}
		}
		return out, nil
	}
	got, err := classifyFabricAgentsBatched(context.Background(), agents, unavailable, batch, classify)
	if err != nil || len(got) != 3 || batches.Load() != 1 || single.Load() != 0 {
		t.Fatalf("err=%v states=%d batches=%d singles=%d", err, len(got), batches.Load(), single.Load())
	}
	if !got["a"].WakeRoutable || got["b"].WakeRoutable || got["c"].WakeRoutable {
		t.Fatalf("wake flags not derived like the per-lane path: %+v", got)
	}
}

func TestClassifyFabricAgentsBatchedFallsBackOnOlderService(t *testing.T) {
	agents, unavailable, classify, single := batchFixture()
	batch := func(context.Context, []routerstore.LaneClassifyReq, time.Duration) ([]routerstore.LaneOperationalState, error) {
		return nil, errors.New("routerstore: remote ClassifyLanes: HTTP 404: no such store method: ClassifyLanes")
	}
	got, err := classifyFabricAgentsBatched(context.Background(), agents, unavailable, batch, classify)
	if err != nil || len(got) != 3 || single.Load() != 3 {
		t.Fatalf("fallback err=%v states=%d singles=%d", err, len(got), single.Load())
	}
}

func TestClassifyFabricAgentsBatchedRefusesOtherErrorsAndShortAnswers(t *testing.T) {
	agents, unavailable, classify, single := batchFixture()
	boom := func(context.Context, []routerstore.LaneClassifyReq, time.Duration) ([]routerstore.LaneOperationalState, error) {
		return nil, errors.New("HTTP 500: db down")
	}
	if _, err := classifyFabricAgentsBatched(context.Background(), agents, unavailable, boom, classify); err == nil || single.Load() != 0 {
		t.Fatalf("a real batch failure must not degrade silently: err=%v singles=%d", err, single.Load())
	}
	short := func(_ context.Context, reqs []routerstore.LaneClassifyReq, _ time.Duration) ([]routerstore.LaneOperationalState, error) {
		return []routerstore.LaneOperationalState{{Agent: reqs[0].Agent}}, nil
	}
	if _, err := classifyFabricAgentsBatched(context.Background(), agents, unavailable, short, classify); err == nil {
		t.Fatal("a short batch answer must fail")
	}
}
