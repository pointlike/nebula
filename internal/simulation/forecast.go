package simulation

import (
	"fmt"
	"slices"
)

// Rising queue floors in successive quarters separate persistent growth
// from a single end-of-window spike. This is evidence over the measured
// horizon only, not a steady-state guarantee.
func growingQueue(series []Point, duration int64) bool {
	if len(series) < 8 || duration < 4 {
		return false
	}
	var floor, count [4]int
	for _, p := range series {
		i := min(3, int(4*p.AtUs/duration))
		if count[i] == 0 || p.Queued < floor[i] {
			floor[i] = p.Queued
		}
		count[i]++
	}
	for i, n := range count {
		if n < 2 || i > 0 && floor[i] <= floor[i-1] {
			return false
		}
	}
	return true
}

// Identify improvements from the measured counterfactuals, never from
// utilization alone. A low P95 after shedding work isn't a speedup.
func findings(report Report) []string {
	c := report.Candidate
	var notes []string
	if c.GrowingQueue {
		notes = append(notes, "The minimum sampled queue rose in every quarter of the window.")
	}
	for _, kind := range []string{"step", "pool"} {
		var winner *Comparison
		best := c.Metrics
		for i := range report.Comparisons {
			test := &report.Comparisons[i]
			if test.Kind != kind || test.Arrivals != c.Arrivals || test.Failed > c.Failed || test.Indeterminate > c.Indeterminate || test.Blocked > c.Blocked {
				continue
			}
			if test.Passed > best.Passed || test.Passed == best.Passed && test.Passed > 0 && test.Completed == best.Completed && test.P95Us < best.P95Us {
				winner, best = test, test.Metrics
			}
		}
		if winner == nil {
			continue
		}
		action := fmt.Sprintf("Reducing %q duration by 20%%", winner.Target)
		if kind == "pool" {
			action = fmt.Sprintf("Adding one agent to %q", winner.Target)
			if winner.Target == "" {
				action = "Adding one unpooled agent"
			}
		}
		if best.Passed > c.Passed {
			notes = append(notes, fmt.Sprintf("%s yields %d more successful runs in this window.", action, best.Passed-c.Passed))
		} else if c.P95Us > 0 && c.Passed == c.Arrivals && c.Blocked == 0 {
			notes = append(notes, fmt.Sprintf("%s lowers projected P95 by %.1f%% with the same completion count.", action, 100*float64(c.P95Us-best.P95Us)/float64(c.P95Us)))
		}
	}
	for _, test := range report.Comparisons {
		if test.Kind == "sweep" && test.GrowingQueue {
			notes = append(notes, fmt.Sprintf("At sweep point %s the minimum sampled queue rose in every quarter.", test.Target))
			break
		}
	}
	return notes
}

// Pipelines with demand but no completions can be hidden by fleet totals.
func stalledPipelines(stats []PipelineStats) []string {
	var stalled []string
	for _, p := range stats {
		if p.Arrivals > 0 && p.Completed == 0 {
			stalled = append(stalled, p.Pipeline)
		}
	}
	slices.Sort(stalled)
	return stalled
}
