package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// PlanRerun explains the source graph. The executor must still match each
// reusable command against the new orchestration before delivering its result.
func PlanRerun(ctx context.Context, req Rerun, events []Event, verify func(context.Context, string, json.RawMessage) error) (*RerunPlan, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !ValidSignalText(req.Source) || IsChildID(req.Source) {
		return nil, errors.New("rerun requires a root run as its source")
	}
	if len(events) < 2 || events[0].Kind != Started || (events[len(events)-1].Kind != Finished && events[len(events)-1].Kind != Canceled) {
		return nil, errors.New("rerun requires a terminal source run")
	}
	req.Root = req.Source
	if prior := events[0].Rerun; prior != nil {
		if prior.Only {
			return nil, errors.New("cannot rerun a diagnostic run")
		}
		if !ValidSignalText(prior.Root) || IsChildID(prior.Root) {
			return nil, errors.New("invalid rerun source lineage")
		}
		req.Root = prior.Root
	}
	trace, err := Inspect(events)
	if err != nil {
		// Inspection errors may contain arbitrary recorded names or options.
		return nil, errors.New("invalid or incomplete rerun source history")
	}
	selected, err := selectRerunSteps(&req, trace.Nodes)
	if err != nil {
		return nil, err
	}
	var dirty []bool
	if req.Mode != "all" {
		if trace.Failure != nil && trace.Failure.Kind == "indeterminate" {
			return nil, ErrIndeterminate
		}
		if !req.Only {
			dirty = rerunDownstream(trace.Nodes, selected)
		}
		if err := checkRerunRecords(ctx, req, events, trace.Nodes, dirty, verify); err != nil {
			return nil, err
		}
	}

	plan := &RerunPlan{Rerun: req, Decisions: make([]RerunDecision, 0, len(trace.Nodes))}
	for i := range trace.Nodes {
		n := &trace.Nodes[i]
		if n.Kind != "step" && !n.isWait() {
			continue
		}
		d := RerunDecision{ID: n.ID, Name: n.Name, Action: "run"}
		switch {
		case req.Mode == "all":
			d.Reason = "full rerun"
		case selected[n.ID] && req.Mode == "failed":
			d.Reason = "failed step"
		case selected[n.ID]:
			d.Reason = "selected step"
		case req.Only:
			d.Action, d.Reason = "skip", "outside diagnostic selection"
		case n.isWait():
			d.Reason = "new " + n.Kind
		case scopedStep(&n.Invocation, trace.Nodes):
			d.Reason = "fresh mutable scope"
		case n.Status != "passed":
			d.Reason = "no successful result"
		case dirty[n.ID]:
			d.Reason = "upstream work will run"
		default:
			d.Action, d.Reason = "reuse", "verified successful result"
		}
		plan.Decisions = append(plan.Decisions, d)
	}
	return plan, nil
}

// Iterate the dense, validated invocation IDs to canonicalize the selection
// without sorting or changing the caller's slice.
func selectRerunSteps(req *Rerun, nodes []Node) ([]bool, error) {
	requested := req.Steps
	if req.Only && req.Mode != "selected" {
		return nil, errors.New("diagnostics require an explicit step selection")
	}
	switch req.Mode {
	case "all":
		if len(requested) != 0 {
			return nil, errors.New("a full rerun cannot select steps")
		}
		return nil, nil
	case "selected", "failed":
	default:
		return nil, errors.New("invalid rerun mode")
	}
	selected := make([]bool, len(nodes)+1)
	for _, id := range requested {
		if id <= 0 || int(id) > len(nodes) || nodes[id-1].Kind != "step" {
			return nil, fmt.Errorf("invocation %d is not a recorded step", id)
		}
		if selected[id] {
			return nil, fmt.Errorf("step %d selected more than once", id)
		}
		selected[id] = true
	}
	req.Steps = nil
	for i := range nodes {
		n := &nodes[i]
		if n.Failure != nil && n.Failure.Kind == "indeterminate" {
			return nil, fmt.Errorf("invocation %d: %w", n.ID, ErrIndeterminate)
		}
		switch n.Status {
		case "passed", "failed", "blocked", Canceled:
		default:
			return nil, fmt.Errorf("invocation %d has an incomplete outcome", n.ID)
		}
		if req.Mode == "failed" {
			selected[n.ID] = n.Kind == "step" && n.Status == "failed" && n.Attempts > 0
		}
		if !selected[n.ID] {
			continue
		}
		if n.Attempts == 0 && n.ReusedFrom == 0 {
			return nil, fmt.Errorf("step %d has no recorded command", n.ID)
		}
		if req.Only && scopedStep(&n.Invocation, nodes) {
			return nil, fmt.Errorf("cannot run scoped step %d in isolation", n.ID)
		}
		req.Steps = append(req.Steps, n.ID)
	}
	if req.Mode == "failed" {
		if len(requested) > 0 && !slices.Equal(requested, req.Steps) {
			return nil, errors.New("rerun selection does not match failed steps")
		}
		if len(req.Steps) == 0 {
			return nil, errors.New("source run has no failed steps")
		}
	} else if len(req.Steps) == 0 {
		return nil, errors.New("select at least one recorded step")
	}
	return selected, nil
}

func scopedStep(v *Invocation, nodes []Node) bool {
	return strings.HasPrefix(v.target(), "workspace.") || v.Parent != 0 && nodes[v.Parent-1].Handler != ""
}

// Pipeline inputs and outputs are distinct vertices. A changed input reaches
// the whole body. A changed member reaches the enclosing result and consumers,
// never unrelated siblings. A consumer can be declared before the member that
// invalidates it, so a single forward pass over invocation IDs isn't sufficient.
func rerunDownstream(nodes []Node, selected []bool) []bool {
	type edges struct {
		consumers, members []ID
		firstConsumer      [1]ID
		entered            bool
	}
	graph := make([]edges, len(nodes)+1)
	for i := range nodes {
		n := &nodes[i]
		// Dependencies point backwards. Keep the common single consumer
		// (a chain or a wide join) inline instead of allocating per edge.
		graph[n.ID].consumers = graph[n.ID].firstConsumer[:0]
		if p := n.Parent; p != 0 {
			graph[p].members = append(graph[p].members, n.ID)
		}
		for _, deps := range [][]ID{n.Data, n.Control} {
			for _, dep := range deps {
				graph[dep].consumers = append(graph[dep].consumers, n.ID)
			}
		}
	}

	dirty := make([]bool, len(graph))
	var pending []ID
	enter := func(ids []ID) {
		for _, id := range ids {
			if !graph[id].entered {
				graph[id].entered = true
				pending = append(pending, id)
			}
		}
	}
	invalidate := func(id ID) {
		for id != 0 && !dirty[id] {
			dirty[id] = true
			enter(graph[id].consumers)
			id = nodes[id-1].Parent
		}
	}
	for i := range nodes {
		n := &nodes[i]
		if selected[n.ID] || n.Status != "passed" || n.isWait() || n.Kind == "step" && scopedStep(&n.Invocation, nodes) {
			invalidate(n.ID)
		}
	}
	for i := 0; i < len(pending); i++ {
		id := pending[i]
		invalidate(id)
		enter(graph[id].members)
	}
	return dirty
}

// Only reusable results need external verification. Diagnostic inputs come
// from first attempts, not retry timers, public previews or upstream outputs.
func checkRerunRecords(ctx context.Context, req Rerun, events []Event, nodes []Node, dirty []bool, verify func(context.Context, string, json.RawMessage) error) error {
	first := make([]*Attempt, len(nodes)+1)
	for i := range events {
		e := &events[i]
		for _, a := range e.StepCommands() {
			if a.Invocation <= 0 || int(a.Invocation) > len(nodes) {
				return errors.New("invalid rerun command")
			}
			if e.Kind == Fired {
				if prior := first[a.Invocation]; prior == nil || prior.InputHash != a.InputHash {
					return fmt.Errorf("step %d: inconsistent retry input", a.Invocation)
				}
				continue
			}
			if e.Kind != Ready && e.Kind != Dispatched || first[a.Invocation] != nil || !digestPattern.MatchString(a.InputHash) {
				return fmt.Errorf("step %d: invalid source command", a.Invocation)
			}
			first[a.Invocation] = a
		}
		if req.Only {
			continue
		}
		for j := range e.Results {
			r := &e.Results[j]
			id := r.Invocation
			if dirty[id] || r.Error != "" {
				continue
			}
			c := r.Checkpoint
			if r.Failure != nil || !json.Valid(r.Output) || c != nil && (c.Size != len(r.Output) || c.Hash != digest(r.Output)) {
				return fmt.Errorf("step %d: missing or invalid output checkpoint", id)
			}
			if verify != nil {
				if err := ctx.Err(); err != nil {
					return err
				}
				if err := verify(ctx, nodes[id-1].target(), r.Output); err != nil {
					// Verifiers may include private payloads or paths in errors.
					if ctx.Err() != nil {
						return ctx.Err()
					}
					return fmt.Errorf("step %d: source output verification failed", id)
				}
			}
		}
	}
	if req.Only {
		for _, id := range req.Steps {
			if !validDiagnosticInput(first[id]) {
				return fmt.Errorf("step %d: missing or invalid recorded input", id)
			}
		}
	}
	return ctx.Err()
}
