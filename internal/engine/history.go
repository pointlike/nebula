package engine

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
)

var (
	ErrConflict      = errors.New("run history changed")
	ErrDiverged      = errors.New("replay diverged")
	ErrIndeterminate = errors.New("dispatched work has no recorded outcome; refusing to repeat it")
)

// History is append-only. Append must atomically check the expected event
// count, so competing processes cannot both acquire the same dispatch.
type History interface {
	Load(ctx context.Context, id string) ([]Event, error)
	Append(ctx context.Context, id string, version int, event Event) error
}

// IDs start at 1 in first-demand order. Dependency IDs always point backwards.
type ID int

type Invocation struct {
	ID      ID     `json:"id"`
	Kind    string `json:"kind"`
	Name    string `json:"name"`
	Handler string `json:"handler,omitempty"`
	Parent  ID     `json:"parent,omitempty"`
	Data    []ID   `json:"data,omitempty"`
	Control []ID   `json:"control,omitempty"`
}

// Named operations may share a handler, for example two build variants.
func (v Invocation) target() string { return cmp.Or(v.Handler, v.Name) }

// An attempt identifies physical work, distinct from its logical invocation.
// The local engine makes one attempt and never retries ambiguous effects.
type Attempt struct {
	Invocation ID     `json:"invocation"`
	Number     int    `json:"number"`
	InputHash  string `json:"inputHash"`
}

type Settlement struct {
	ID     ID     `json:"id"`
	Status string `json:"status"`
}

// Changes describes orchestration work since the last turn. Executor outcomes
// are separate: they must be committed before the next continuation runs.
type Changes struct {
	Invocations []Invocation `json:"invocations,omitempty"`
	Settled     []Settlement `json:"settled,omitempty"`
}

type Event struct {
	Kind       string `json:"kind"`
	Definition string `json:"definition,omitempty"`
	Changes
	Attempts   []Attempt `json:"attempts,omitempty"`
	Results    []Result  `json:"results,omitempty"`
	OutputHash string    `json:"outputHash,omitempty"`
	Failure    string    `json:"failure,omitempty"`
}

const (
	Started    = "started"
	Dispatched = "dispatched"
	Completed  = "completed"
	Finished   = "finished"
)

// A replay consumes the existing prefix without writing it again. Only the
// first new decision can extend history.
type journal struct {
	store   History
	id      string
	past    []Event
	version int
	trace   Trace
}

func (r Run) open(ctx context.Context) (*journal, error) {
	j := &journal{store: r.History, id: r.ID}
	if r.History == nil && (r.Resume || r.ID != "") {
		return nil, errors.New("a named run requires history")
	}
	if r.History != nil && (r.ID == "" || r.Definition == "") {
		return nil, errors.New("history requires a run ID and definition fingerprint")
	}
	if r.Resume {
		events, err := r.History.Load(ctx, r.ID)
		if err != nil {
			return nil, err
		}
		if len(events) == 0 {
			return nil, fmt.Errorf("run %q not found", r.ID)
		}
		j.past = events
	}
	return j, j.commit(ctx, Event{Kind: Started, Definition: r.Definition})
}

func (j *journal) replaying() bool { return j.version < len(j.past) }

func (j *journal) commit(ctx context.Context, event Event) error {
	if j.replaying() {
		want := j.past[j.version]
		if want.Kind != event.Kind || want.Definition != event.Definition ||
			want.OutputHash != event.OutputHash || want.Failure != event.Failure ||
			!slices.Equal(want.Attempts, event.Attempts) || !slices.Equal(want.Settled, event.Settled) ||
			!slices.EqualFunc(want.Invocations, event.Invocations, sameInvocation) {
			return fmt.Errorf("%w at event %d (%s)", ErrDiverged, j.version+1, want.Kind)
		}
	}
	if err := j.trace.apply(event); err != nil {
		return err
	}
	if j.store != nil && !j.replaying() {
		if err := j.store.Append(ctx, j.id, j.version, event); err != nil {
			return fmt.Errorf("record %s for run %q: %w", event.Kind, j.id, err)
		}
	}
	j.version++
	return nil
}

func sameInvocation(a, b Invocation) bool {
	return a.ID == b.ID && a.Kind == b.Kind && a.Name == b.Name && a.Handler == b.Handler && a.Parent == b.Parent &&
		slices.Equal(a.Data, b.Data) && slices.Equal(a.Control, b.Control)
}

func (j *journal) results() ([]Result, error) {
	if j.version == len(j.past) {
		return nil, ErrIndeterminate
	}
	event := j.past[j.version]
	if event.Kind != Completed {
		return nil, fmt.Errorf("expected completed event at %d", j.version+1)
	}
	if err := j.trace.apply(event); err != nil {
		return nil, err
	}
	j.version++
	return event.Results, nil
}

func (j *journal) finish(ctx context.Context, turn Turn, failure error) (json.RawMessage, error) {
	event := Event{Kind: Finished, Changes: turn.Changes}
	if failure != nil {
		event.Failure = cmp.Or(failure.Error(), "pipeline failed")
	} else if j.store != nil {
		event.OutputHash = digest(turn.Output)
	}
	if err := j.commit(ctx, event); err != nil {
		return nil, err
	}
	if j.replaying() {
		return nil, fmt.Errorf("%w: trailing events", ErrDiverged)
	}
	if failure != nil {
		return nil, failure
	}
	return turn.Output, nil
}
