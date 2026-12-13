package fleet

import (
	"context"
	"slices"

	"nebula/internal/scheduler"
	"nebula/internal/simulation"
)

// Usage comes from the complete history, even if replay exceeds its budget.
func pipelineUsers(ctx context.Context, runs []simulation.Run, uses func(*simulation.Step) bool) ([]string, error) {
	pipelines := []string{}
	seen := make(map[string]bool)
	for i := range runs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		run := &runs[i]
		if seen[run.Pipeline] {
			continue
		}
		for j := range run.Steps {
			if j%1024 == 0 && ctx.Err() != nil {
				return nil, ctx.Err()
			}
			step := &run.Steps[j]
			if !step.Wait && uses(step) {
				seen[run.Pipeline] = true
				pipelines = append(pipelines, run.Pipeline)
				break
			}
		}
	}
	slices.Sort(pipelines)
	return pipelines, nil
}

// Drop only the selected capabilities. Replay all demand, including pipelines
// that share queues or capacity, and report only stalls new to the projection.
func (r *fleetReplay) projectRemoval(ctx context.Context, removed map[string]bool, drop func(*scheduler.Agent)) (*simulation.Metrics, []string, error) {
	newlyStalled := []string{}
	if len(removed) == 0 {
		return new(r.baseline), newlyStalled, nil
	}
	trial := *r.prepared
	trial.Agents = slices.Clone(trial.Agents)
	for i := range trial.Agents {
		a := &trial.Agents[i]
		if removed[a.ID] {
			drop(a)
		}
	}
	result, err := simulation.Simulate(ctx, &trial, r.opt)
	if err != nil {
		return nil, nil, err
	}
	for _, name := range stalled(result) {
		if _, existing := slices.BinarySearch(r.stalled, name); !existing {
			newlyStalled = append(newlyStalled, name)
		}
	}
	return new(result.Metrics), newlyStalled, nil
}
