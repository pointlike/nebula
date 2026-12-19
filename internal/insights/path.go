package insights

import (
	"slices"

	"nebula/internal/engine"
)

type path struct {
	work int64
	tail engine.ID
}

func (p path) longer(other path) path {
	if other.work > p.work || (other.work == p.work && other.tail < p.tail) {
		return other
	}
	return p
}

// criticalPath finds the longest execution-weighted dependency chain. Joins,
// waits and pipeline boundaries carry dependencies but no worker time. Neither
// queue contention nor retry backoff creates a dependency between siblings.
//
// IDs follow first demand, not completion: publish(verify()) can be declared
// before any work inside verify. Process actual settlements, keeping separate
// entry and exit paths for a pipeline. Children inherit its prerequisites;
// consumers inherit its longest settled branch. A late race loser cannot change
// a pipeline that has already settled.
func (a *Analysis) criticalPath(nodes []engine.Node, events []engine.Event, observations bool) {
	type vertex struct {
		weight                int64
		previous              engine.ID
		entry, children, exit path
		entered, settled      bool
	}
	graph := make([]vertex, len(nodes)+1)
	for _, step := range a.Steps {
		graph[step.ID].weight = step.ExecutionUs
	}
	var entry func(engine.ID) path
	entry = func(id engine.ID) path {
		v := &graph[id]
		if id == 0 || v.entered {
			return v.entry
		}
		n := &nodes[id-1]
		p := entry(n.Parent)
		for _, dep := range n.Data {
			p = p.longer(graph[dep].exit)
		}
		for _, dep := range n.Control {
			p = p.longer(graph[dep].exit)
		}
		v.entry, v.entered = p, true
		return p
	}
	var best path
	settle := func(id engine.ID) {
		v := &graph[id]
		p := entry(id).longer(v.children)
		if v.weight > 0 {
			v.previous = p.tail
			p = path{work: p.work + v.weight, tail: id}
		}
		v.exit, v.settled = p, true
		parent := &graph[nodes[id-1].Parent]
		parent.children = parent.children.longer(p)
		best = best.longer(p)
	}
	for i := range events {
		e := &events[i]
		if observations {
			for _, record := range e.Observations {
				a.Observations = append(a.Observations, Observation{e.At, record})
			}
		}
		// Only consume fields that engine.Inspect applied and validated.
		switch e.Kind {
		case engine.Signaled:
			settle(e.Signal.Invocation)
		case engine.Fired:
			if len(e.Attempts) == 0 {
				settle(e.Timers[0].Invocation)
			}
		case engine.Ready, engine.Completed, engine.ChildCompleted, engine.Finished, engine.Canceled:
			for _, result := range e.Results {
				if result.RetryAt == 0 {
					settle(result.Invocation)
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
	// Attempts whose backoff was canceled still consumed worker time.
	for _, s := range a.Steps {
		if !graph[s.ID].settled && s.ExecutionUs > 0 {
			settle(s.ID)
		}
	}
	a.CriticalPath = []engine.ID{}
	for id := best.tail; id != 0; id = graph[id].previous {
		a.CriticalPath = append(a.CriticalPath, id)
	}
	slices.Reverse(a.CriticalPath)
}
