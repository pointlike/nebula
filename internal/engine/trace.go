package engine

import (
	"errors"
	"fmt"
	"slices"
)

// Trace is the same projection used during execution and offline inspection.
// It retains the graph and statuses, not the step payloads.
type Trace struct {
	Status string `json:"status"`
	Nodes  []Node `json:"invocations"`
	Error  string `json:"error,omitempty"`

	pending []Attempt
}

type Node struct {
	Invocation
	Status   string     `json:"status"`
	Attempts int        `json:"attempts,omitempty"`
	Error    string     `json:"error,omitempty"`
	Cache    *CacheInfo `json:"cache,omitempty"`
}

func Inspect(events []Event) (Trace, error) {
	var t Trace
	for i, event := range events {
		if err := t.apply(event); err != nil {
			return Trace{}, fmt.Errorf("event %d: %w", i+1, err)
		}
	}
	if t.Status == "" {
		return Trace{}, errors.New("empty run history")
	}
	return t, nil
}

func (t *Trace) apply(e Event) error {
	if t.Status == "" && e.Kind == Started {
		t.Status = "running"
		return nil
	}
	if t.Status != "running" {
		return fmt.Errorf("unexpected %s event", e.Kind)
	}
	if len(t.pending) > 0 {
		if e.Kind != Completed || len(e.Results) != len(t.pending) {
			return errors.New("missing or mismatched attempt results")
		}
		return t.complete(e.Results)
	}
	if err := t.update(e.Changes); err != nil {
		return err
	}
	switch e.Kind {
	case Dispatched:
		return t.dispatch(e.Attempts)
	case Finished:
		t.Status = "passed"
		if e.Failure != "" {
			t.Status, t.Error = "failed", e.Failure
			for i := range t.Nodes {
				if t.Nodes[i].Status == "pending" {
					t.Nodes[i].Status = "blocked"
				}
			}
		}
		return nil
	default:
		return fmt.Errorf("unexpected %s event", e.Kind)
	}
}

func (t *Trace) update(changes Changes) error {
	t.Nodes = slices.Grow(t.Nodes, len(changes.Invocations))
	for _, v := range changes.Invocations {
		if v.ID != ID(len(t.Nodes)+1) || v.Name == "" || v.Parent < 0 || v.Parent >= v.ID {
			return fmt.Errorf("invalid invocation %d", v.ID)
		}
		if v.Kind != "step" && v.Kind != "pipeline" && v.Kind != "join" {
			return fmt.Errorf("unknown invocation kind %q", v.Kind)
		}
		if v.Parent != 0 && t.Nodes[v.Parent-1].Kind != "pipeline" {
			return fmt.Errorf("invocation %d has a non-pipeline parent", v.ID)
		}
		for _, deps := range [][]ID{v.Data, v.Control} {
			for _, dep := range deps {
				if dep <= 0 || dep >= v.ID {
					return fmt.Errorf("invalid dependency %d for invocation %d", dep, v.ID)
				}
			}
		}
		t.Nodes = append(t.Nodes, Node{Invocation: v, Status: "pending"})
	}
	for _, s := range changes.Settled {
		if s.ID <= 0 || int(s.ID) > len(t.Nodes) || t.Nodes[s.ID-1].Status != "pending" {
			return fmt.Errorf("unexpected settlement for invocation %d", s.ID)
		}
		if s.Status != "passed" && s.Status != "failed" && s.Status != "blocked" {
			return fmt.Errorf("invalid status for invocation %d", s.ID)
		}
		if s.Status == "passed" && t.Nodes[s.ID-1].Kind == "step" {
			return fmt.Errorf("step %d cannot succeed without an attempt", s.ID)
		}
		t.Nodes[s.ID-1].Status = s.Status
	}
	return nil
}

func (t *Trace) dispatch(attempts []Attempt) error {
	if len(attempts) == 0 {
		return errors.New("empty dispatch")
	}
	for _, a := range attempts {
		if a.Invocation <= 0 || int(a.Invocation) > len(t.Nodes) {
			return fmt.Errorf("unknown invocation %d", a.Invocation)
		}
		n := &t.Nodes[a.Invocation-1]
		if n.Kind != "step" || n.Status != "pending" || a.Number != n.Attempts+1 {
			return fmt.Errorf("unexpected attempt for invocation %d", n.ID)
		}
		for _, dep := range n.Data {
			if t.Nodes[dep-1].Status != "passed" {
				return fmt.Errorf("invocation %d needs result %d", n.ID, dep)
			}
		}
		for _, dep := range n.Control {
			if status := t.Nodes[dep-1].Status; status == "pending" || status == "dispatched" {
				return fmt.Errorf("invocation %d awaits control dependency %d", n.ID, dep)
			}
		}
		n.Status, n.Attempts = "dispatched", a.Number
	}
	t.pending = attempts
	return nil
}

func (t *Trace) complete(results []Result) error {
	for i, result := range results {
		node := &t.Nodes[t.pending[i].Invocation-1]
		node.Cache = result.Cache
		switch {
		case result.Error != "" && len(result.Output) == 0:
			node.Status, node.Error = "failed", result.Error
		case result.Error == "" && len(result.Output) != 0:
			node.Status = "passed"
		default:
			return fmt.Errorf("step %q: invalid recorded result", node.Name)
		}
	}
	t.pending = nil
	return nil
}
