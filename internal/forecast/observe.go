package forecast

import (
	"context"
	"time"

	"nebula/internal/engine"
	"nebula/internal/insights"
	"nebula/internal/runs"
)

// Observer joins an already inspected graph with optional, read-only evidence.
// The zero value still supports timers and developer-reported measurements.
type Observer struct {
	Profiles      *Service
	Identity      func(context.Context, string) (insights.Identity, error)
	Hints         func(context.Context, string, runs.Execution) Hints
	Offset, Limit int
	Only          map[engine.ID]bool
}

func (o Observer) profile(ctx context.Context, id string, d *runs.Detail) *Profile {
	if o.Profiles == nil || o.Identity == nil || len(d.Nodes) == 0 {
		return nil
	}
	scope, err := o.Identity(ctx, id)
	if err != nil {
		return nil
	}
	root := d.Nodes[0].Name
	if scope.Pipeline == "" {
		scope.Pipeline = root
	}
	var p *Profile
	if engine.IsChildID(id) {
		p, _ = o.Profiles.Child(ctx, scope, root)
	} else {
		p, _ = o.Profiles.Profile(ctx, scope)
	}
	if p == nil || p.h == nil {
		return nil
	}
	return p
}

// Predict never makes inspection depend on analytics availability. Child reads
// must be authorized just like the parent. Bound both depth and fan-out; an
// unresolved child is an unknown wait, not zero work.
func (o Observer) Predict(ctx context.Context, id string, d *runs.Detail, now int64, child func(context.Context, string) (runs.Detail, error)) *Prediction {
	if d.Status != "running" && d.Status != engine.Waiting {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	p := o.profile(ctx, id, d)
	var hints Hints
	if o.Hints != nil && d.Status == "running" {
		hints = o.Hints(ctx, id, d.Execution)
	}
	if child != nil {
		const maxChildren = 4
		reads := 0
		for i := range d.Nodes {
			n := &d.Nodes[i]
			if n.Kind != "child" || n.Status != engine.Waiting || n.ChildID != engine.ChildID(id, n.ID) {
				continue
			}
			if reads == maxChildren || ctx.Err() != nil {
				break
			}
			reads++
			c, err := child(ctx, n.ChildID)
			if err != nil {
				continue
			}
			summary := o
			summary.Only = map[engine.ID]bool{} // don't materialize child steps
			if v := summary.Predict(ctx, n.ChildID, &c, now, nil); v != nil && v.RemainingUs > 0 {
				if hints.Children == nil {
					hints.Children = make(map[string]int64)
				}
				hints.Children[n.ChildID] = v.RemainingUs
			}
		}
	}
	hints.Offset, hints.Limit, hints.Only = o.Offset, o.Limit, o.Only
	// Standalone inspection infers "capacity" from an unanswered dispatch.
	// A short command can finish between two heartbeats. Keep the pipeline
	// baseline or rate, without inventing a start for the individual ticket.
	if o.Hints == nil && d.Reason == "capacity" && len(d.Nodes) > 0 {
		local := *d
		local.Reason = ""
		d = &local
		hints.Starts = map[engine.ID]Start{}
	}
	return Live(p, d, now, hints)
}
