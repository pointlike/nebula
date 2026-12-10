package engine

import (
	"errors"
	"fmt"
	"slices"
)

// Trace is the same projection used during execution and offline inspection.
// It retains the graph and statuses, not the step payloads.
type Trace struct {
	Status     string   `json:"status"`
	Nodes      []Node   `json:"invocations"`
	Error      string   `json:"error,omitempty"`
	Failure    *Failure `json:"failure,omitempty"`
	StartedAt  int64    `json:"startedAt,omitempty"`
	EndedAt    int64    `json:"endedAt,omitempty"`
	DurationUs int64    `json:"durationUs,omitempty"`

	pending int
}

type Node struct {
	Invocation
	Status   string     `json:"status"`
	Attempts int        `json:"attempts,omitempty"`
	Error    string     `json:"error,omitempty"`
	Cache    *CacheInfo `json:"cache,omitempty"`
	Failure  *Failure   `json:"failure,omitempty"`
	QueuedAt int64      `json:"queuedAt,omitempty"`
	*Timing
	QueueUs    int64 `json:"queueUs,omitempty"`
	DurationUs int64 `json:"durationUs,omitempty"`
}

func Inspect(events []Event) (Trace, error) {
	var t Trace
	for i := range events {
		if err := t.apply(EventAt(events, i)); err != nil {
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
		t.StartedAt = e.At
		return nil
	}
	if t.Status != "running" {
		return fmt.Errorf("unexpected %s event", e.Kind)
	}
	switch e.Kind {
	case Completed:
		if len(e.Results) == 0 {
			return errors.New("empty completion")
		}
		return t.complete(e.Results)
	case Dispatched:
		if err := t.update(e.Changes); err != nil {
			return err
		}
		return t.dispatch(e.Attempts, e.At)
	case Advanced:
		if t.pending == 0 || (len(e.Invocations) == 0 && len(e.Settled) == 0) {
			return errors.New("unexpected orchestration changes")
		}
		return t.update(e.Changes)
	case Finished, Canceled:
		if len(e.Results) != t.pending || (e.Kind == Finished && e.Failure == "" && t.pending != 0) {
			return errors.New("missing or mismatched attempt results")
		}
		if err := t.complete(e.Results); err != nil {
			return err
		}
		if err := t.update(e.Changes); err != nil {
			return err
		}
		t.EndedAt, t.Failure = e.At, e.Issue
		if t.StartedAt != 0 {
			t.DurationUs = max(0, e.At-t.StartedAt)
		}
		t.Status = "passed"
		if e.Kind == Canceled || e.Failure != "" {
			status := "blocked"
			t.Status, t.Error = "failed", e.Failure
			if e.Kind == Canceled {
				t.Status, status = Canceled, Canceled
			}
			for i := range t.Nodes {
				if t.Nodes[i].Status == "pending" {
					t.Nodes[i].Status = status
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

func (t *Trace) dispatch(attempts []Attempt, at int64) error {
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
		n.QueuedAt = at
	}
	t.pending += len(attempts)
	return nil
}

func (t *Trace) complete(results []Result) error {
	for _, result := range results {
		id := result.Invocation
		if id <= 0 || int(id) > len(t.Nodes) || t.Nodes[id-1].Status != "dispatched" {
			return fmt.Errorf("unexpected result for invocation %d", id)
		}
		node := &t.Nodes[id-1]
		node.Cache = result.Cache
		node.Timing, node.Failure = result.Timing, result.Failure
		if result.Timing != nil {
			node.DurationUs = max(0, node.EndedAt-node.StartedAt)
			node.QueueUs = max(0, node.StartedAt-node.QueuedAt)
		}
		switch {
		case result.Error != "" && len(result.Output) == 0:
			node.Status, node.Error = "failed", result.Error
			if result.Failure != nil && (result.Failure.Kind == "canceled" || result.Failure.Kind == "timeout") {
				node.Status = Canceled
			}
		case result.Error == "" && len(result.Output) != 0:
			node.Status = "passed"
		default:
			return fmt.Errorf("step %q: invalid recorded result", node.Name)
		}
	}
	t.pending -= len(results)
	return nil
}
