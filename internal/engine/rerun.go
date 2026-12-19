package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"slices"
)

// Rerun identifies an immutable execution in the same attempt family. Source
// is the exact attempt chosen by the operator, not necessarily the latest.
type Rerun struct {
	Source string `json:"source"`
	Root   string `json:"root"`
	Mode   string `json:"mode"`
	Steps  []ID   `json:"steps,omitempty"`
	Only   bool   `json:"only,omitempty"`
}

func (r *Rerun) Equal(other *Rerun) bool {
	return r == other || r != nil && other != nil && r.Source == other.Source &&
		r.Root == other.Root && r.Mode == other.Mode && r.Only == other.Only && slices.Equal(r.Steps, other.Steps)
}

// A plan is an explanation of the original graph, not a second scheduler.
// The new VM can still take a different branch or demand a new invocation.
type RerunPlan struct {
	Rerun
	Decisions []RerunDecision `json:"decisions"`
}

type RerunDecision struct {
	ID     ID     `json:"id"`
	Name   string `json:"name"`
	Action string `json:"action"`
	Reason string `json:"reason"`
}

// StepCommands reconstructs declaration order across physical and inherited
// requests. The latter have inputs but never appear in the attempt queue.
func (e *Event) StepCommands() iter.Seq2[int, *Attempt] {
	return func(yield func(int, *Attempt) bool) {
		i, j := 0, 0
		for i < len(e.Attempts) || j < len(e.Reused) {
			pos := i + j
			var a *Attempt
			if j < len(e.Reused) && (e.Reused[j].Position == pos || i == len(e.Attempts)) {
				a = &e.Reused[j].Attempt
				j++
			} else {
				a = &e.Attempts[i]
				i++
			}
			if !yield(pos, a) {
				return
			}
		}
	}
}

type rerunState struct {
	steps []recordedStep // dense invocation IDs, including enclosing pipelines
}

type recordedStep struct {
	invocation *Invocation
	attempt    *Attempt
	output     json.RawMessage
	order      int
	reuse      bool
}

// RerunReader adds access to private first-command inputs for diagnostics.
type RerunReader interface {
	Load(context.Context, string) ([]Event, error)
	LoadRerun(context.Context, string) ([]Event, error)
}

func (r *Run) prepareRerun(ctx context.Context, req *Rerun, past []Event, next Advance) (Advance, error) {
	if req.Source == "" || req.Source == r.ID || r.ChildDepth != 0 || r.History == nil {
		return nil, errors.New("invalid rerun source")
	}
	source := r.Source
	if source == nil {
		source, _ = r.History.(RerunReader)
	}
	load := r.History.Load
	if source != nil {
		load = source.Load
		if req.Only {
			load = source.LoadRerun
		}
	}
	if req.Only && len(past) > 1 {
		// Preflight can fail before the first command is recorded. Reproduce
		// that decision without entering the original orchestration.
		if e := &past[1]; e.Kind == Finished && e.Failure != "" {
			return func([]Result) (Turn, error) {
				return Turn{Changes: e.Changes}, errors.New(e.Failure)
			}, nil
		}
		own, err := load(ctx, r.ID)
		if err != nil {
			return nil, err
		}
		return replayDiagnostic(*req, own)
	}
	// A completed execution owns all of its deliveries and artifact roots.
	// Replaying it must never need the original run to still be retained.
	if len(past) != 0 && (req.Mode == "all" || past[len(past)-1].Kind == Finished) {
		return next, nil
	}
	events, err := load(ctx, req.Source)
	if err != nil {
		return nil, err
	}
	if len(events) == 0 || events[0].Definition != r.Definition {
		return nil, fmt.Errorf("%w: source definition, inputs or host profile changed", ErrDiverged)
	}
	plan, err := PlanRerun(ctx, *req, events, r.Verify)
	if err != nil {
		return nil, err
	}
	if !req.Equal(&plan.Rerun) {
		return nil, fmt.Errorf("%w: rerun selection changed", ErrDiverged)
	}
	if req.Only {
		return diagnosticAdvance(plan, events)
	}
	if slices.ContainsFunc(plan.Decisions, func(d RerunDecision) bool { return d.Action == "reuse" }) {
		r.rerun = indexReusable(plan, events, past)
	}
	return next, nil
}

func indexReusable(plan *RerunPlan, events, past []Event) *rerunState {
	count := 0
	for i := range events {
		count += len(events[i].Invocations)
	}
	s := &rerunState{steps: make([]recordedStep, count+1)}
	for _, d := range plan.Decisions {
		if d.Action == "reuse" {
			s.steps[d.ID].reuse = true
		}
	}
	order := 0
	for i := range events {
		e := &events[i]
		for k, v := range e.Invocations {
			s.steps[v.ID].invocation = &e.Invocations[k]
		}
		for _, a := range e.StepCommands() {
			if step := &s.steps[a.Invocation]; step.reuse && a.Number == 1 {
				step.attempt = a
			}
		}
		for _, result := range e.Results {
			if step := &s.steps[result.Invocation]; step.reuse && result.Error == "" {
				step.output, step.order = result.Output, order
				order++
			}
		}
	}
	// A wake must not re-enable substitution after a previous turn took a
	// different branch or ran a nominally reusable command with new inputs.
	for i := range past {
		if !s.matches(past[i].Invocations) {
			return nil
		}
		for _, a := range past[i].Attempts {
			if s.eligible(a.Invocation) {
				return nil
			}
		}
	}
	return s
}

func (s *rerunState) matches(declared []Invocation) bool {
	for _, v := range declared {
		if v.ID <= 0 || int(v.ID) < len(s.steps) && !sameInvocation(*s.steps[v.ID].invocation, v) {
			return false
		}
	}
	return true
}

func (s *rerunState) eligible(id ID) bool {
	return id > 0 && int(id) < len(s.steps) && s.steps[id].reuse
}

// Never substitute a result by name or by position alone. Jitter seeds are
// derived from the new run ID, not part of the authored execution contract.
func (s *execution) inherit(ctx context.Context, turn *Turn, e *Event) error {
	source := s.run.rerun
	if !source.matches(turn.Invocations) {
		s.run.rerun = nil
		return nil
	}
	for _, cmd := range turn.Commands {
		if invocation(s.trace.Nodes, turn.Invocations, cmd.ID).isWait() {
			continue
		}
		a := s.attempt(cmd, 1)
		if s.run.rerun != nil && source.eligible(cmd.ID) {
			step := &source.steps[cmd.ID]
			if step.attempt == nil || len(step.output) == 0 {
				return fmt.Errorf("invocation %d: missing source checkpoint", cmd.ID)
			}
			prior := *step.attempt
			prior.JitterSeed = a.JitterSeed
			if sameAttempt(prior, a) {
				e.Reused = append(e.Reused, Reuse{Attempt: a, ReusedFrom: cmd.ID, Position: len(e.Attempts) + len(e.Reused)})
				e.Results = append(e.Results, Result{Invocation: cmd.ID, Output: step.output})
				continue
			}
			s.run.rerun = nil
		}
		e.Attempts = append(e.Attempts, a)
	}
	// Resolve inherited promises in source completion order, independently
	// of command positions. Each resolution can trigger JS continuations.
	slices.SortFunc(e.Results, func(a, b Result) int {
		return source.steps[a.Invocation].order - source.steps[b.Invocation].order
	})
	return ctx.Err()
}
