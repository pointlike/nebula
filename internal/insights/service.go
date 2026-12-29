// Package insights derives execution statistics from the engine's public
// trace. Only terminal runs contribute to historical statistics.
package insights

import (
	"context"
	"errors"
	"time"

	"nebula/internal/engine"
	"nebula/internal/runs"
)

type Store interface {
	InspectEvents(context.Context, string, bool) ([]engine.Event, error)
	Activity(context.Context, string) (runs.Activity, error)
	LaunchFailure(context.Context, string) (runs.Detail, error)
	RunIdentity(context.Context, string) (Identity, error)
	PreviousSuccess(context.Context, string) (string, error)
	ScanStats(context.Context, Query, func(Projection)) error
}

type Service struct{ Store Store }

type Query struct {
	From, To          int64 // startedAt in [From, To), Unix microseconds
	Project, Pipeline string
	// Match the empty standalone project before applying a sample limit.
	ExactProject  bool
	RecoveredOnly bool
	// Scan hints for run-only summaries. Zero requests all matching projections.
	StepsFrom int64
	Limit     int
}

var ErrInvalidRange = errors.New("expected 0 <= from < to")

func (q *Query) validate() error {
	if q.To == 0 {
		q.To = time.Now().UnixMicro()
	}
	if q.From < 0 || q.To <= q.From {
		return ErrInvalidRange
	}
	return nil
}

func (s Service) Overview(ctx context.Context, q Query) (Overview, error) {
	if err := q.validate(); err != nil {
		return Overview{}, err
	}
	rollup := newRollup(q)
	if err := s.Store.ScanStats(ctx, q, rollup.add); err != nil {
		return Overview{}, err
	}
	return rollup.overview(), nil
}

type execution struct {
	summary Analysis
	nodes   []engine.Node
	events  []engine.Event
}

// Reading a specific run needs neither private checkpoints nor previews.
func (s Service) read(ctx context.Context, id string) (execution, error) {
	events, err := s.Store.InspectEvents(ctx, id, false)
	if err != nil {
		return execution{}, err
	}
	var trace engine.Trace
	if len(events) == 0 {
		d, err := s.Store.LaunchFailure(ctx, id)
		if err != nil {
			return execution{}, err
		}
		trace = d.Trace
	} else if trace, err = engine.Inspect(events); err != nil {
		return execution{}, err
	}
	identity, err := s.Store.RunIdentity(ctx, id)
	if err != nil {
		return execution{}, err
	}
	if identity.Pipeline == "" && len(trace.Nodes) != 0 {
		identity.Pipeline = trace.Nodes[0].Name
	}
	return execution{summarize(id, identity, trace), trace.Nodes, events}, nil
}

// Project is for the background indexer. A run in progress has no final
// statistics. Index critical-path counts, but leave application records
// and the full path for on-demand analysis.
func (s Service) Project(ctx context.Context, id string) (Projection, error) {
	x, err := s.read(ctx, id)
	if err != nil {
		return Projection{}, err
	}
	if len(x.events) != 0 && x.events[0].Rerun != nil && x.events[0].Rerun.Only {
		return Projection{}, nil // a diagnostic doesn't measure pipeline success or duration
	}
	p := x.project()
	if p.Status == "passed" {
		p.SingleTurn = true
		for i := range x.events {
			if x.events[i].Kind == engine.Waiting {
				p.SingleTurn = false
				break
			}
		}
	}
	return p, nil
}

func (s Service) Analyze(ctx context.Context, id string) (Analysis, error) {
	return s.analyze(ctx, id, true)
}

func (s Service) analyze(ctx context.Context, id string, observations bool) (Analysis, error) {
	x, err := s.read(ctx, id)
	if err != nil {
		return Analysis{}, err
	}
	if x.summary.Status == "running" {
		live, err := s.Store.Activity(ctx, id)
		if err != nil {
			return Analysis{}, err
		}
		if live.Interrupted(x.summary.StartedAt) {
			x.summary.Status = "interrupted"
			for i := range x.summary.Steps {
				if step := &x.summary.Steps[i]; step.Status == engine.Dispatched {
					step.Status = "unknown"
				}
			}
		}
	}
	if observations {
		x.summary.Observations = []Observation{}
	}
	x.summary.criticalPath(x.nodes, x.events, observations)
	return x.summary, nil
}

func (s Service) Compare(ctx context.Context, first, second string) (Comparison, error) {
	baseline, err := s.analyze(ctx, first, false)
	if err != nil {
		return Comparison{}, err
	}
	candidate, err := s.analyze(ctx, second, false)
	if err != nil {
		return Comparison{}, err
	}
	return compare(baseline, candidate), nil
}
