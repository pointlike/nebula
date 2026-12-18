package runs

import (
	"cmp"
	"slices"
	"time"

	"nebula/internal/engine"
)

// WallTime partitions elapsed time with work outstanding. Execution wins
// over concurrent queueing. Gaps (including sleeps and backoff) count toward
// the run's elapsed time, but neither of these two measurements.
type WallTime struct {
	QueueUs     int64 `json:"queueUs"`
	ExecutionUs int64 `json:"executionUs"`
	TimingAt    int64 `json:"timingAt,omitempty"`
}

// Measure before windowing the graph. Retry history includes the latest
// completed attempt, and may be followed by a newer, in-flight attempt.
func (d *Detail) Measure(now time.Time) WallTime {
	var result WallTime
	end := d.EndedAt
	if d.Status == "running" {
		end = now.UnixMicro()
		if d.Queued+d.Executing > 0 {
			result.TimingAt = end
		}
	}
	outstanding := make([]engine.Timing, 0, len(d.Nodes))
	executing := make([]engine.Timing, 0, len(d.Nodes))
	add := func(queued int64, timing *engine.Timing) {
		stop := end
		if timing != nil && timing.StartedAt > 0 {
			stop = cmp.Or(timing.EndedAt, end)
			if stop > timing.StartedAt {
				executing = append(executing, engine.Timing{StartedAt: timing.StartedAt, EndedAt: stop})
			}
			queued = min(cmp.Or(queued, timing.StartedAt), timing.StartedAt)
		}
		if queued > 0 && stop > queued {
			outstanding = append(outstanding, engine.Timing{StartedAt: queued, EndedAt: stop})
		}
	}
	for i := range d.Nodes {
		n := &d.Nodes[i]
		if n.Kind != "step" {
			continue
		}
		for j := range n.History {
			h := &n.History[j]
			// A lost attempt has no measured outcome. Don't charge its
			// entire recovery gap as queue time.
			if h.Timing != nil || h.Status == engine.Canceled {
				add(h.QueuedAt, h.Timing)
			}
		}
		if count := len(n.History); count != 0 && n.History[count-1].Number == n.Attempts {
			continue
		}
		// Never infer a worker start from authorization or a sibling's
		// progress. A missing measurement on a completed step is a gap.
		if n.Timing != nil || n.Status == engine.Ready || n.Status == engine.Dispatched ||
			n.Status == engine.Canceled || n.Status == "blocked" {
			add(n.QueuedAt, n.Timing)
		}
	}
	result.ExecutionUs = covered(executing)
	result.QueueUs = max(0, covered(outstanding)-result.ExecutionUs)
	return result
}

// Merge overlapping intervals, including nested parallel attempts.
func covered(intervals []engine.Timing) int64 {
	slices.SortFunc(intervals, func(a, b engine.Timing) int { return cmp.Compare(a.StartedAt, b.StartedAt) })
	var total, end int64
	for _, span := range intervals {
		if span.EndedAt > end {
			total += span.EndedAt - max(end, span.StartedAt)
			end = span.EndedAt
		}
	}
	return total
}
