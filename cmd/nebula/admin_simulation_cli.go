package main

import (
	"context"
	"fmt"
	"io"
	"text/tabwriter"

	"nebula/internal/admin"
	"nebula/internal/scheduler"
	"nebula/internal/simulation"
)

type adminReplay struct {
	Since     string              `json:"since"`
	Scope     string              `json:"scope"`
	Baseline  *simulation.Metrics `json:"baseline,omitempty"`
	Candidate *simulation.Metrics `json:"candidate,omitempty"`
	Warnings  []string            `json:"warnings,omitempty"`
}

func (c adminCLI) replay(ctx context.Context, since string, cfg admin.Config) (*adminReplay, error) {
	src := simulationSource{server: c.server}
	work, err := src.load(ctx, simulation.Baseline{History: since})
	if err != nil {
		return nil, err
	}
	result := &adminReplay{
		Since: since, Warnings: work.Warnings,
		Scope: "Replays recorded arrivals and fleet changes with the plan's queue weights, queue concurrency limits, maxReady and critical preemption only. Admission, defaults, archiving, removals and pool changes are not modeled.",
	}
	if work.Rejected > 0 {
		result.Warnings = append(result.Warnings, fmt.Sprintf("History excludes %d rejected runs.", work.Rejected))
	}
	if len(work.Runs) == 0 {
		result.Warnings = append(result.Warnings, "No runs in the selected history window; no projection available.")
		return result, nil
	}

	scenario := simulation.Scenario{Queues: make(map[string]scheduler.Queue)}
	for id, q := range cfg.Queues {
		scenario.Queues[id] = scheduler.Queue{Weight: q.Weight, MaxConcurrentRuns: q.MaxConcurrentRuns}
	}
	var ready int
	if cfg.Settings != nil {
		scenario.Preempt, ready = cfg.Settings.PreemptForCritical, cfg.Settings.MaxReady
	}
	if len(scenario.Queues) == 0 && scenario.Preempt == nil && ready == 0 {
		result.Warnings = append(result.Warnings, "The plan contains no scheduling overrides to simulate.")
		return result, nil
	}
	baseline, err := simulation.Prepare(work, simulation.Scenario{})
	if err != nil {
		return nil, err
	}
	before, err := simulation.Simulate(ctx, baseline, simulation.Options{})
	if err != nil {
		return nil, err
	}
	candidate, err := simulation.Prepare(work, scenario)
	if err != nil {
		return nil, err
	}
	// Prepare applies queue and preemption overrides across the timeline.
	// maxReady is a scheduler setting on each snapshot, not a scenario field.
	if ready > 0 {
		candidate.Config.MaxReady = ready
		for i := range candidate.Changes {
			candidate.Changes[i].Config.MaxReady = ready
		}
	}
	after, err := simulation.Simulate(ctx, candidate, simulation.Options{})
	if err != nil {
		return nil, err
	}
	result.Baseline, result.Candidate = &before.Metrics, &after.Metrics
	result.Warnings = append(result.Warnings, before.Warnings...)
	result.Warnings = append(result.Warnings, after.Warnings...)
	if before.Unfinished+after.Unfinished > 0 {
		result.Warnings = append(result.Warnings, "Duration percentiles exclude unfinished runs.")
	}
	return result, nil
}

func (r *adminReplay) print(out io.Writer) error {
	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintf(w, "Simulation (%s) · %s\n", r.Since, r.Scope)
	if r.Baseline != nil {
		fmt.Fprintln(w, "Replay\tRuns\tCompleted\tFailed\tRuns/h\tP95\tPeak queue\tUnfinished")
		row := func(label string, m *simulation.Metrics) {
			fmt.Fprintf(w, "%s\t%d\t%d\t%d\t%s\n", label, m.Arrivals, m.Completed, m.Failed, fleetMetrics(m))
		}
		row("Baseline", r.Baseline)
		row("Candidate", r.Candidate)
	}
	for _, msg := range r.Warnings {
		fmt.Fprintln(w, "Note:", msg)
	}
	return w.Flush()
}
