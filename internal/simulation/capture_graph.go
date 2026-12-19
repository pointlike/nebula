package simulation

import (
	"cmp"

	"nebula/internal/engine"
	"nebula/internal/scheduler"
)

// Invocation IDs are assigned on demand, not on completion. For example,
// publish(verify()) can precede every step inside verify in the journal.
// Record settlement order separately, so a late race loser never becomes a
// prerequisite of an already returned pipeline.
type captureNode struct {
	ref, entry int
	order      int
	at         int64
}

func (c *capture) settlements(t *engine.Trace, events []engine.Event) []captureNode {
	nodes := make([]captureNode, len(t.Nodes)+1)
	order := 0
	for i := range events {
		e := &events[i]
		settle := func(id engine.ID) {
			order++
			nodes[id].order, nodes[id].at = order, e.At
		}
		switch e.Kind {
		case engine.Signaled:
			settle(e.Signal.Invocation)
		case engine.Fired:
			if len(e.Attempts) == 0 {
				settle(e.Timers[0].Invocation)
			}
		case engine.Ready, engine.Completed, engine.ChildCompleted, engine.Finished, engine.Canceled:
			for _, r := range e.Results {
				if r.Attempt > 0 && (r.Timing == nil || r.Timing.StartedAt <= 0 || r.Timing.EndedAt < r.Timing.StartedAt) {
					// A reconciled receipt can lack a worker clock. Estimate from
					// authorization to delivery, never from queue to retry deadline.
					// Only the inspection trace is ours; don't mutate event data.
					n := &t.Nodes[r.Invocation-1]
					timing, auth := &n.Timing, n.AuthorizedAt
					if len(n.History) > 0 {
						h := &n.History[r.Attempt-1]
						timing, auth = &h.Timing, h.AuthorizedAt
					}
					*timing = &engine.Timing{StartedAt: min(e.At, cmp.Or(auth, e.At)), EndedAt: e.At}
					c.warn("Some attempts lack worker timings; duration estimated from authorization and delivery when available, otherwise zero.")
				}
				if r.RetryAt == 0 {
					settle(r.Invocation)
				}
			}
		}
		switch e.Kind {
		case engine.Ready, engine.Dispatched, engine.Advanced, engine.Finished, engine.Canceled:
			for _, s := range e.Settled {
				settle(s.ID)
			}
		}
	}
	return nodes
}

type captureTime struct{ ready, end int64 }

func (c *capture) graph(r *Run, t *engine.Trace, events []engine.Event, arrival int64, limit int) bool {
	nodes := c.settlements(t, events)
	// Only referenced or nested pipelines need an exit join. An ordinary
	// top-level entry finishes with the run itself.
	for i := range t.Nodes {
		n := &t.Nodes[i]
		for _, dep := range n.Data {
			nodes[dep].ref = -1
		}
		for _, dep := range n.Control {
			nodes[dep].ref = -1
		}
	}

	size := min(len(t.Nodes), limit)
	r.Steps = make([]Step, 0, size)
	times := make([]captureTime, 1, size+1)
	latest := func(after []int) int64 {
		at := arrival
		for _, ref := range after {
			at = max(at, times[ref].end)
		}
		return at
	}
	// A shared task can occur more than once in an argument list. Deduplicate
	// edges in linear time without allocating a set for every invocation.
	seen := make([]engine.ID, len(nodes))
	for i := range t.Nodes {
		n := &t.Nodes[i]
		v, parent := &nodes[n.ID], &nodes[n.Parent]
		var after []int
		add := func(ref int) {
			if ref != 0 && seen[ref] != n.ID {
				seen[ref] = n.ID
				after = append(after, ref)
			}
		}
		add(parent.entry)
		for _, dep := range n.Data {
			add(nodes[dep].ref)
		}
		for _, dep := range n.Control {
			add(nodes[dep].ref)
		}

		if n.Kind == "pipeline" {
			// Share a multi-input gate rather than copying all the inputs
			// to every invocation in a wide pipeline.
			if len(after) == 1 {
				v.entry = after[0]
			} else if len(after) > 1 {
				if len(r.Steps) >= limit {
					return false
				}
				at := latest(after)
				r.Steps = append(r.Steps, Step{Name: "join", Wait: true, After: after})
				times = append(times, captureTime{at, at})
				seen = append(seen, 0)
				v.entry = len(r.Steps)
				after = []int{v.entry}
			}
			if v.ref == 0 && n.Parent == 0 {
				continue
			}
		}
		if len(r.Steps) >= limit {
			return false
		}
		v.ref = len(r.Steps) + 1
		s := Step{Name: n.Name, Wait: true, After: after}
		span := captureTime{v.at, v.at}
		switch n.Kind {
		case "step":
			if n.CompletedAttempts > 0 {
				span = c.work(&s, n, r.Scope)
			} else if n.ReusedFrom == 0 {
				// Blocked consumers and canceled queue entries did not run.
				if n.QueuedAt != 0 {
					span = captureTime{n.QueuedAt, n.QueuedAt}
				}
				c.warn("Steps that never started are represented by lease-free markers.")
			}
		case "signal", "child", "timer":
			if n.Kind == "signal" {
				s.Name = "signal"
			}
			if n.Kind == "child" {
				c.warn("Child waits use observed elapsed time; matching child runs replay independently and do not reschedule their parents.")
			}
			if n.Timing != nil {
				span = captureTime{n.StartedAt, cmp.Or(n.EndedAt, t.EndedAt)}
				s.DurationUs = max(0, span.end-span.ready)
			}
		}
		r.Steps = append(r.Steps, s)
		times = append(times, span)
		if parent.ref > 0 && v.order > 0 && v.order < parent.order {
			join := &r.Steps[parent.ref-1]
			join.After = append(join.After, v.ref)
		}
	}
	// Subtract actual dependency completion, including any historical queue
	// time, from *ready* time. The scheduler supplies a new queue on replay.
	last := arrival
	for i := range r.Steps {
		s, span := &r.Steps[i], times[i+1]
		s.DelayUs = max(0, span.ready-latest(s.After))
		last = max(last, span.end)
	}
	r.TailUs = max(0, t.EndedAt-last)
	return true
}

func (c *capture) work(s *Step, n *engine.Node, scope *scheduler.Scope) captureTime {
	s.Wait, s.Handler = false, n.Handler
	s.Options, s.Retry, s.Recovery = c.options(n.Options), n.Retry, n.Recovery
	handler := cmp.Or(n.Handler, n.Name)
	if handler == "workspace.exec" || handler == "workspace.snapshot" {
		s.Workspace = int(n.Parent)
	}
	history := n.History
	if len(history) == 0 {
		history = []engine.AttemptDetail{{
			Agent: n.Agent, AuthorizedAt: n.AuthorizedAt, Status: n.Status,
			QueuedAt: n.QueuedAt, Timing: n.Timing, Usage: n.Usage, Failure: n.Failure,
		}}
	} else {
		// A cancellation before execution may leave a final non-attempt.
		history = history[:n.CompletedAttempts]
	}
	span := captureTime{ready: history[0].QueuedAt}
	if len(history) > 1 || history[0].Status != "passed" {
		s.Attempts = make([]Sample, len(history))
	}
	for i := range history {
		h := &history[i]
		span.end = h.EndedAt
		s.DurationUs, s.TransferUs = h.EndedAt-h.StartedAt, 0
		if h.Usage != nil {
			s.TransferUs = min(s.DurationUs, max(0, h.Usage.ArtifactUs))
			if s.TransferUs != h.Usage.ArtifactUs {
				c.warn("Recorded artifact time exceeded attempt duration and was clipped to execution time.")
			}
		}
		if c.agents != nil {
			c.observe(scope, handler, s.Options, h)
		}
		if s.Attempts != nil {
			a := &s.Attempts[i]
			a.DurationUs, a.TransferUs, a.Status = s.DurationUs, s.TransferUs, h.Status
			if a.Status == "failed" {
				if h.Failure == nil {
					a.Failure = &engine.Failure{Kind: "unknown"}
				} else if h.Failure.Kind != "handler" {
					a.Failure = h.Failure
				}
			}
			if a.Status == engine.Canceled && h.Failure != nil && h.Failure.Kind == "timeout" {
				a.Status = "timeout"
			}
			if i+1 < len(history) {
				a.BackoffUs = max(0, history[i+1].QueuedAt-h.EndedAt)
			}
		}
	}
	return span
}
