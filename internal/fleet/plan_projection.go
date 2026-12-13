package fleet

import (
	"context"
	"fmt"
	"slices"

	"nebula/internal/scheduler"
	"nebula/internal/simulation"
)

type fleetReplay struct {
	prepared *simulation.Workload
	opt      simulation.Options
	baseline simulation.Metrics
	stalled  []string
}

// Replay the same graphs, admissions, queue policy and pauses each time.
// Historical topology must neither supply stale capacity nor restore lost
// agents or capabilities partway through the window.
func prepareReplay(ctx context.Context, agents []Agent, history *simulation.Workload, trials int) (*fleetReplay, []string, error) {
	var warnings []string
	if history != nil {
		warnings = append(warnings, history.Warnings...)
		if history.Rejected > 0 {
			warnings = append(warnings, fmt.Sprintf("History excludes %d rejected submissions.", history.Rejected))
		}
	}
	if history == nil || len(history.Runs) == 0 {
		warnings = append(warnings, "No historical runs supplied; throughput and queue impact are unmeasured.")
		return nil, warnings, ctx.Err()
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
	limit := min(250_000, 2_000_000/(1+trials))
	if trials > 256 || !fitsStudy(&w, limit) {
		warnings = append(warnings, "Projections omitted: replay budget is 256 comparisons, 250,000 items per pass and 2,000,000 overall. Narrow the window or selection.")
		return nil, warnings, ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	prepared, err := simulation.Prepare(&w, simulation.Scenario{})
	if err != nil {
		return nil, nil, fmt.Errorf("fleet projection: %w", err)
	}
	opt := simulation.Options{MaxItems: limit, MaxAttempts: limit}
	base, err := simulation.Simulate(ctx, prepared, opt)
	if err != nil {
		return nil, nil, fmt.Errorf("fleet baseline: %w", err)
	}
	r := &fleetReplay{prepared: prepared, opt: opt, baseline: base.Metrics, stalled: stalled(base)}
	if len(r.stalled) > 0 {
		warnings = append(warnings, fmt.Sprintf("Pipelines with arrivals but no completions in the baseline: %q.", r.stalled))
	}
	return r, warnings, nil
}

func (p *Plan) project(ctx context.Context, agents []Agent, history *simulation.Workload) error {
	r, warnings, err := prepareReplay(ctx, agents, history, len(p.Batches))
	p.Warnings = append(p.Warnings, warnings...)
	if err != nil || r == nil {
		return err
	}
	p.Baseline = new(r.baseline)
	p.Warnings = append(p.Warnings, "Each projection removes one batch for the entire window. Replay starts empty and does not model drain time or changes in build performance.")
	trial := *r.prepared
	trial.Agents = make([]scheduler.Agent, 0, len(r.prepared.Agents))
	unfinished := r.baseline.Unfinished > 0
	for i := range p.Batches {
		b := &p.Batches[i]
		trial.Agents = trial.Agents[:0]
		for _, a := range r.prepared.Agents {
			if _, absent := slices.BinarySearch(b.IDs, a.ID); !absent {
				trial.Agents = append(trial.Agents, a)
			}
		}
		result, err := simulation.Simulate(ctx, &trial, r.opt)
		if err != nil {
			return fmt.Errorf("fleet batch %d: %w", i+1, err)
		}
		b.Projected, b.Stalled = new(result.Metrics), stalled(result)
		if result.Unfinished > r.baseline.Unfinished || result.Blocked > r.baseline.Blocked {
			p.Warnings = append(p.Warnings, fmt.Sprintf("Batch %d: unfinished runs %d → %d, unplaceable attempts %d → %d.", i+1, r.baseline.Unfinished, result.Unfinished, r.baseline.Blocked, result.Blocked))
		}
		unfinished = unfinished || result.Unfinished > 0
	}
	if unfinished {
		p.Warnings = append(p.Warnings, "Duration percentiles exclude unfinished runs.")
	}
	return ctx.Err()
}

func fitsStudy(w *simulation.Workload, limit int) bool {
	left := limit - len(w.Runs) - len(w.Agents) - len(w.Config.Queues) - len(w.Paused)
	for i := range w.Agents {
		a := &w.Agents[i]
		left -= len(a.Handlers) + len(a.Labels) + len(a.Bindings)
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
			attempts := len(step.Attempts)
			if step.Retry != nil {
				attempts = max(attempts, step.Retry.Attempts-1)
			}
			left -= len(step.After) + attempts
			if step.Options != nil {
				left -= len(step.Options.Requires.Labels) + len(step.Options.Bindings)
			}
			if left < 0 {
				return false
			}
		}
	}
	return left >= 0
}

// Preserve the simulator's pipeline name order for comparison with the
// baseline. A stall is window-relative, not necessarily permanent.
func stalled(result simulation.Result) []string {
	var names []string
	for _, p := range result.Pipelines {
		if p.Arrivals > 0 && p.Completed == 0 {
			names = append(names, p.Pipeline)
		}
	}
	return names
}
