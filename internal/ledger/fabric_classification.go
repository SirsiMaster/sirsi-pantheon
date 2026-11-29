package ledger

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
)

const fabricClassificationWorkers = 8

type fabricLaneClassifier func(context.Context, string, bool, time.Duration) (routerstore.LaneOperationalState, error)

type fabricLaneBatchClassifier func(context.Context, []routerstore.LaneClassifyReq, time.Duration) ([]routerstore.LaneOperationalState, error)

// classifyFabricAgentsBatched asks the service for every lane in ONE call and
// falls back to the per-lane path when the service predates ClassifyLanes.
// Any other batch error is returned as-is (no silent degrade to N calls).
func classifyFabricAgentsBatched(ctx context.Context, agents []Agent, unavailable map[string]bool, batch fabricLaneBatchClassifier, classify fabricLaneClassifier) (map[string]routerstore.LaneOperationalState, error) {
	if batch == nil || len(agents) == 0 {
		return classifyFabricAgents(ctx, agents, unavailable, classify)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	reqs := make([]routerstore.LaneClassifyReq, len(agents))
	for i, agent := range agents {
		blocked, declared := unavailable[agent.AgentID]
		reqs[i] = routerstore.LaneClassifyReq{Agent: agent.AgentID, WakeRoutable: declared && !blocked}
	}
	states, err := batch(ctx, reqs, 5*time.Minute)
	if routerstore.IsUnsupportedMethod(err) {
		return classifyFabricAgents(ctx, agents, unavailable, classify)
	}
	if err != nil {
		return nil, fmt.Errorf("fabric runtime unavailable: %w", err)
	}
	if len(states) != len(agents) {
		return nil, fmt.Errorf("fabric runtime unavailable: classifier returned %d results for %d lanes", len(states), len(agents))
	}
	out := make(map[string]routerstore.LaneOperationalState, len(agents))
	for i, agent := range agents {
		if states[i].Agent != agent.AgentID {
			return nil, fmt.Errorf("fabric runtime unavailable: classifier result missing agent %s", agent.AgentID)
		}
		out[agent.AgentID] = states[i]
	}
	return out, nil
}

type fabricLaneClassification struct {
	state routerstore.LaneOperationalState
	err   error
}

// classifyFabricAgents runs only the existing passive lane reads concurrently.
// Results and errors are consumed in input order, and no partial map escapes.
func classifyFabricAgents(ctx context.Context, agents []Agent, unavailable map[string]bool, classify fabricLaneClassifier) (map[string]routerstore.LaneOperationalState, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(agents) == 0 {
		return map[string]routerstore.LaneOperationalState{}, nil
	}
	workers := min(fabricClassificationWorkers, len(agents))
	jobs := make(chan int)
	results := make([]fabricLaneClassification, len(agents))
	var wg sync.WaitGroup
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			for index := range jobs {
				if ctx.Err() != nil {
					continue
				}
				agent := agents[index]
				blocked, declared := unavailable[agent.AgentID]
				results[index].state, results[index].err = classify(ctx, agent.AgentID, declared && !blocked, 5*time.Minute)
			}
		}()
	}
	for index := range agents {
		if ctx.Err() != nil {
			break
		}
		select {
		case jobs <- index:
		case <-ctx.Done():
		}
		if ctx.Err() != nil {
			break
		}
	}
	close(jobs)
	wg.Wait()
	if err := ctx.Err(); err != nil {
		for _, result := range results {
			if result.err != nil {
				return nil, errors.Join(err, fmt.Errorf("fabric runtime unavailable: %w", result.err))
			}
		}
		return nil, err
	}
	out := make(map[string]routerstore.LaneOperationalState, len(agents))
	for index, agent := range agents {
		result := results[index]
		if result.err != nil {
			return nil, fmt.Errorf("fabric runtime unavailable: %w", result.err)
		}
		if result.state.Agent != agent.AgentID {
			return nil, fmt.Errorf("fabric runtime unavailable: classifier result missing agent %s", agent.AgentID)
		}
		out[agent.AgentID] = result.state
	}
	return out, nil
}
