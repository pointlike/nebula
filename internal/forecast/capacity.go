package forecast

import (
	"cmp"
	"context"
	"slices"
	"time"

	"nebula/internal/engine"
	"nebula/internal/insights"
	"nebula/internal/scheduler"
)

const capacityHorizon = int64(30 * 24 * time.Hour / time.Microsecond)

// StepTime returns remaining execution time, or zero when unknown. Elapsed
// time is zero for a new grant. Dispatch overhead is not forecast.
type StepTime func(w scheduler.Assignment, elapsedUs int64) int64

// Assigned looks up a scheduler ticket by display label. A slash
// in that label must not accidentally select a different nested step.
func (p *Profile) Assigned(w scheduler.Assignment, elapsedUs int64) Estimate {
	if p == nil || p.h == nil {
		return Estimate{}
	}
	step := p.h.short[w.Step]
	if step == nil {
		return Estimate{}
	}
	place := insights.Placement{Agent: w.Agent, Pool: w.Pool,
		CPU: w.Resources.CPUMillis, Memory: w.Resources.Memory, Disk: w.Resources.Disk}
	return step.work.estimate(p.revision, elapsedUs, place)
}

type Start struct {
	Run        string `json:"run"`
	Invocation int    `json:"invocation"`
	Attempt    int    `json:"attempt"`
	StartUs    int64  `json:"startUs"`
}

type Capacity struct {
	NextSlotUs  map[string]int64 `json:"nextSlotUs,omitempty"`
	NextStartUs int64            `json:"nextStartUs,omitempty"`
	DrainUs     int64            `json:"drainUs,omitempty"`
	Starts      []Start          `json:"starts,omitempty"`
}

// NextSlots predicts the first release among current assignments, not
// availability for any particular request. A partial set can't identify it.
func NextSlots(ctx context.Context, s scheduler.Snapshot, remaining StepTime) map[string]int64 {
	if len(s.Active) > scheduler.ProjectionLimit || len(s.Agents) > scheduler.ProjectionLimit || remaining == nil {
		return nil
	}
	type slot struct {
		pending int
		first   int64
	}
	busy := make(map[string]*slot)
	for _, a := range s.Agents {
		if !a.Draining && a.Running > 0 {
			busy[a.ID] = &slot{pending: a.Running}
		}
	}
	for _, w := range s.Active {
		if ctx.Err() != nil {
			return nil
		}
		a := busy[w.Agent]
		if a == nil {
			continue
		}
		if w.State != "running" || w.Since <= 0 || w.Since > s.At {
			delete(busy, w.Agent)
			continue
		}
		us := remaining(w.Assignment(), s.At-w.Since)
		if us <= 0 || us > capacityHorizon {
			delete(busy, w.Agent)
			continue
		}
		a.pending--
		if a.first == 0 || us < a.first {
			a.first = us
		}
	}
	out := make(map[string]int64)
	for id, a := range busy {
		if a.pending == 0 {
			out[id] = a.first
		}
	}
	return out
}

func QueueStarts(ctx context.Context, p *scheduler.Projection, run string, queued int, remaining StepTime) map[engine.ID]Start {
	if run == "" || queued <= 0 {
		return nil
	}
	result := project(ctx, p, scheduler.QueueState{Waiting: queued}, run, remaining)
	if len(result.Starts) == 0 {
		return nil
	}
	starts := make(map[engine.ID]Start, len(result.Starts))
	for _, v := range result.Starts {
		starts[engine.ID(v.Invocation)] = v
	}
	return starts
}

func Backlog(ctx context.Context, p *scheduler.Projection, q scheduler.QueueState, remaining StepTime) Capacity {
	if q.Paused {
		return Capacity{}
	}
	return project(ctx, p, q, "", remaining)
}

// Advance only to evidenced releases. Unknown work stays allocated, so it
// cannot manufacture a slot or a permit. The driver applies the same gates,
// placement and fairness as normal dispatch, with no new demand.
func project(ctx context.Context, p *scheduler.Projection, q scheduler.QueueState, target string, remaining StepTime) Capacity {
	var result Capacity
	if p == nil || remaining == nil || ctx.Err() != nil {
		return result
	}
	type completion struct {
		scheduler.ProjectedLease
		end int64
	}
	var events []completion
	untimed := q.Running + q.Waiting
	schedule := func(l scheduler.ProjectedLease, start, elapsed int64) {
		if ctx.Err() != nil {
			return
		}
		us := remaining(l.Assignment, elapsed)
		if us <= 0 || us > capacityHorizon-start {
			return
		}
		events = append(events, completion{l, start + us})
		if l.Queue == q.Name {
			untimed--
			result.DrainUs = max(result.DrainUs, start+us)
		}
	}
	// Stable scope selection even when the profile budget runs out.
	slices.SortFunc(p.Active, func(a, b scheduler.ProjectedLease) int { return cmp.Compare(a.Run, b.Run) })
	for _, l := range p.Active {
		if target == "" && q.Waiting == 0 && l.Queue != q.Name {
			continue
		}
		if l.Since > 0 && l.Since <= p.At {
			schedule(l, 0, p.At-l.Since)
		}
	}
	// The entire projection is small and bounded. Batch simultaneous
	// completions before asking the driver to dispatch the next wave.
	for len(events) > 0 && ctx.Err() == nil && len(result.Starts) < q.Waiting {
		next := events[0].end
		for _, event := range events[1:] {
			next = min(next, event.end)
		}
		events = slices.DeleteFunc(events, func(event completion) bool {
			if event.end != next {
				return false
			}
			event.Release()
			return true
		})
		grants := p.Advance(p.At + next)
		for _, l := range grants {
			if l.Queue == q.Name || target != "" && l.Run == target {
				if result.NextStartUs == 0 {
					result.NextStartUs = next
				}
				result.Starts = append(result.Starts, Start{l.Run, l.Invocation, l.Attempt, next})
				if target != "" && len(result.Starts) == q.Waiting {
					break
				}
			}
			schedule(l, next, 0)
		}
	}
	if ctx.Err() != nil {
		return Capacity{}
	}
	if untimed != 0 {
		result.DrainUs = 0
	}
	return result
}
