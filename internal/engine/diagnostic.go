package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// A diagnostic runs ordinary commands with their original resolved inputs.
// Its root has no continuation into the original pipeline.
func diagnosticAdvance(plan *RerunPlan, events []Event) (Advance, error) {
	if plan == nil || !plan.Only || plan.Mode != "selected" || len(plan.Steps) == 0 {
		return nil, errors.New("missing diagnostic selection")
	}
	positions := make(map[ID]int, len(plan.Steps))
	for i, id := range plan.Steps {
		positions[id] = i
	}
	invocations := make([]Invocation, len(plan.Steps))
	attempts := make([]Attempt, len(plan.Steps))
	for i := range events {
		e := &events[i]
		for _, v := range e.Invocations {
			if pos, ok := positions[v.ID]; ok {
				invocations[pos] = v
			}
		}
		for _, a := range e.StepCommands() {
			if pos, ok := positions[a.Invocation]; ok && a.Number == 1 {
				attempts[pos] = *a
			}
		}
	}
	return newDiagnostic(plan.Steps, invocations, attempts)
}

// After the first dispatch, the diagnostic owns every input needed to replay
// or resume it, even if the original run has been retired.
func replayDiagnostic(req Rerun, past []Event) (Advance, error) {
	if !req.Only || req.Mode != "selected" || len(req.Steps) == 0 || len(past) < 2 || past[0].Kind != Started || !req.Equal(past[0].Rerun) {
		return nil, ErrDiverged
	}
	e := &past[1]
	if e.Kind != Ready && e.Kind != Dispatched || len(e.Invocations) != len(req.Steps)+1 || len(e.Attempts) != len(req.Steps) ||
		!sameInvocation(e.Invocations[0], diagnosticRoot()) || len(e.Reused) != 0 || e.waitCount() != 0 {
		return nil, ErrDiverged
	}
	for i, v := range e.Invocations[1:] {
		if v.ID != ID(i+2) || v.Parent != 1 || len(v.Data)+len(v.Control) != 0 {
			return nil, ErrDiverged
		}
	}
	return newDiagnostic(req.Steps, e.Invocations[1:], e.Attempts)
}

func diagnosticRoot() Invocation {
	return Invocation{ID: 1, Kind: "pipeline", Name: "diagnostic"}
}

func validDiagnosticInput(a *Attempt) bool {
	return a != nil && a.Number == 1 && json.Valid(a.Input) && digest(a.Input) == a.InputHash
}

func newDiagnostic(steps []ID, invocations []Invocation, attempts []Attempt) (Advance, error) {
	var start Turn
	start.Invocations = make([]Invocation, 1, len(steps)+1)
	start.Invocations[0] = diagnosticRoot()
	start.Commands = make([]Command, len(steps))
	for i, source := range steps {
		v, a := invocations[i], &attempts[i]
		if source <= 0 || i > 0 && steps[i-1] >= source || v.Kind != "step" || v.Name == "" || strings.HasPrefix(v.target(), "workspace.") {
			return nil, fmt.Errorf("invalid diagnostic step %d", source)
		}
		if a.Invocation != v.ID || !validDiagnosticInput(a) {
			return nil, fmt.Errorf("step %d: missing or invalid recorded input", source)
		}
		id := ID(i + 2)
		start.Invocations = append(start.Invocations, Invocation{ID: id, Kind: "step", Name: v.Name, Handler: v.Handler, Parent: 1})
		cmd := Command{ID: id, Input: a.Input, Retry: a.Retry, Recovery: a.Recovery, Options: a.Options}
		if a.Options != nil && a.Options.Environment != nil {
			opt := a.Options.Clone()
			opt.Environment.Pin = nil // Resolve afresh, or restore this diagnostic's own pin on replay.
			cmd.Options = &opt
		}
		start.Commands[i] = cmd
	}

	// Deliveries can be partial and out of order. Let the scheduler settle
	// retries and collect every selected outcome before settling the root.
	outputs := make([]json.RawMessage, len(steps))
	remaining := len(steps)
	var failures []error
	return func(results []Result) (Turn, error) {
		if results == nil {
			return start, nil
		}
		for _, r := range results {
			i := int(r.Invocation) - 2
			if r.Error != "" {
				failures = append(failures, fmt.Errorf("diagnostic step %d failed", steps[i]))
			} else {
				outputs[i] = r.Output
			}
			remaining--
		}
		if remaining != 0 {
			return Turn{}, nil
		}
		var end Turn
		err := errors.Join(failures...)
		if err == nil {
			end.Output, err = json.Marshal(outputs)
		}
		status := "passed"
		if err != nil {
			status = "failed"
		}
		end.Settled = []Settlement{{ID: 1, Status: status}}
		return end, err
	}, nil
}
