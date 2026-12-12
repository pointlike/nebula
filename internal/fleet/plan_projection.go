package fleet

import (
	"context"
	"fmt"
	"slices"

	"nebula/internal/scheduler"
	"nebula/internal/simulation"
)

// Replay the same graphs, admissions, queue policy and pauses each time.
// Historical topology must neither supply stale capacity nor bring a batch
// back online partway through the window.
func (p *Plan) project(ctx context.Context, agents []Agent, history *simulation.Workload) error {
	if history != nil {
		p.Warnings = append(p.Warnings, history.Warnings...)
		if history.Rejected > 0 {
			p.Warnings = append(p.Warnings, fmt.Sprintf("History excludes %d rejected submissions.", history.Rejected))
		}
	}
	if history == nil || len(history.Runs) == 0 {
		p.Warnings = append(p.Warnings, "No historical runs supplied; throughput and queue impact are unmeasured.")
		return nil
	}

	w := *history
	w.Changes, w.Drained = nil, nil
	w.Agents = make([]scheduler.Agent, 0, len(agents))
	for i := range agents {
		if accepting(&agents[i]) {
			w.Agents = append(w.Agents, agents[i].Agent)
		}
	}
	// Bound both the number of scheduler instances and total replay work.
	// Skip a study as a whole rather than present a biased prefix of batches.
	limit := min(250_000, 2_000_000/(1+len(p.Batches)))
	if len(p.Batches) > 256 || !fitsStudy(&w, limit) {
		p.Warnings = append(p.Warnings, "Projections omitted: replay budget is 256 batches, 250,000 items per pass and 2,000,000 overall. Narrow the window or selection, or increase batch size.")
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	prepared, err := simulation.Prepare(&w, simulation.Scenario{})
	if err != nil {
		return fmt.Errorf("fleet projection: %w", err)
	}
	opt := simulation.Options{MaxItems: limit, MaxAttempts: limit}
	base, err := simulation.Simulate(ctx, prepared, opt)
	if err != nil {
		return fmt.Errorf("fleet baseline: %w", err)
	}
	p.Baseline = new(base.Metrics)
	p.Warnings = append(p.Warnings, "Each projection removes one batch for the entire window. Replay starts empty and does not model drain time or changes in build performance.")
	if names := stalled(base); len(names) > 0 {
		p.Warnings = append(p.Warnings, fmt.Sprintf("Pipelines with arrivals but no completions in the baseline: %q.", names))
	}

	trial := *prepared
	trial.Agents = make([]scheduler.Agent, 0, len(prepared.Agents))
	unfinished := base.Unfinished > 0
	for i := range p.Batches {
		b := &p.Batches[i]
		trial.Agents = trial.Agents[:0]
		for _, a := range prepared.Agents {
			if _, absent := slices.BinarySearch(b.IDs, a.ID); !absent {
				trial.Agents = append(trial.Agents, a)
			}
		}
		result, err := simulation.Simulate(ctx, &trial, opt)
		if err != nil {
			return fmt.Errorf("fleet batch %d: %w", i+1, err)
		}
		b.Projected, b.Stalled = new(result.Metrics), stalled(result)
		if result.Unfinished > base.Unfinished || result.Blocked > base.Blocked {
			p.Warnings = append(p.Warnings, fmt.Sprintf("Batch %d: unfinished runs %d → %d, unplaceable attempts %d → %d.", i+1, base.Unfinished, result.Unfinished, base.Blocked, result.Blocked))
		}
		unfinished = unfinished || result.Unfinished > 0
	}
	if unfinished {
		p.Warnings = append(p.Warnings, "Duration percentiles exclude unfinished runs.")
	}
	return ctx.Err()
}

func fitsStudy(w *simulation.Workload, limit int) bool {
	left := limit - len(w.Runs) - len(w.Agents) - len(w.Config.Queues)
	for i := range w.Agents {
		left -= len(w.Agents[i].Handlers) + len(w.Agents[i].Labels)
	}
	for i := range w.Runs {
		r := &w.Runs[i]
		left -= len(r.Steps)
		if r.Scope != nil {
			left -= len(r.Scope.Agents)
		}
		if left < 0 {
			return false
		}
		for j := range r.Steps {
			step := &r.Steps[j]
			left -= len(step.After) + len(step.Attempts)
		}
	}
	return left >= 0
}

// Match simulation's N-minus-one definition. A stall is window-relative;
// it need not imply the pipeline is permanently unschedulable.
func stalled(result simulation.Result) []string {
	var names []string
	for _, p := range result.Pipelines {
		if p.Arrivals > 0 && p.Completed == 0 {
			names = append(names, p.Pipeline)
		}
	}
	return names
}
