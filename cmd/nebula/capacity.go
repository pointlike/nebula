package main

import (
	"context"
	"slices"
	"strings"
	"time"

	"nebula/internal/engine"
	"nebula/internal/forecast"
	"nebula/internal/insights"
	"nebula/internal/runs"
	"nebula/internal/scheduler"
)

const (
	capacityBudget = 40 * time.Millisecond
	capacityScopes = 6
)

// Only catalog roots have an unambiguous history key here. Any active run
// can supply a live measurement, including children and direct submissions.
func (c *coordinator) capacityTimes(ctx context.Context, target string) forecast.StepTime {
	if ctx.Err() != nil || !c.mu.TryLock() {
		return nil
	}
	if len(c.live) > scheduler.ProjectionLimit || target != "" && (c.live[target] == nil || c.live[target].Status == "superseded") {
		c.mu.Unlock()
		return nil
	}
	type source struct {
		id       insights.Identity
		progress *runs.LiveProgress
	}
	sources := make(map[string]source, len(c.live))
	for id, run := range c.live {
		if run.Status == "superseded" {
			continue
		}
		src := source{progress: run.progress}
		project, pipeline, _ := strings.Cut(run.who.Scope, "/")
		if project != "" && pipeline != "" && !engine.IsChildID(id) {
			src.id = insights.Identity{Project: project, Pipeline: pipeline, Revision: run.who.Revision}
		}
		sources[id] = src
	}
	c.mu.Unlock()
	if len(sources) == 0 {
		return nil
	}
	// Load once per distinct scope, including failures. A wide turn never
	// becomes a history query per step. No coordinator or scheduler lock here.
	profiles := make(map[insights.Identity]*forecast.Profile)
	now := time.Now().UnixMicro()
	return func(w scheduler.Assignment, elapsed int64) int64 {
		src, ok := sources[w.Run]
		if !ok || ctx.Err() != nil {
			return 0
		}
		if elapsed > 0 && src.progress != nil {
			sample, start := src.progress.Attempt(engine.ID(w.Invocation), w.Attempt)
			if us := forecast.ReportedRemaining(&sample, start, now); us > 0 {
				return us
			}
		}
		id := src.id
		if id.Pipeline == "" || w.Step == "" || c.forecasts == nil {
			return 0
		}
		p, seen := profiles[id]
		if !seen && len(profiles) < capacityScopes {
			if profile, err := c.forecasts.Profile(ctx, id); err == nil {
				p = profile
			}
			profiles[id] = p
		}
		return p.Assigned(w, elapsed).RemainingUs
	}
}

func (c *coordinator) queueStarts(ctx context.Context, id string, queued int) map[engine.ID]forecast.Start {
	if c.scheduler == nil || id == "" || ctx.Err() != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, capacityBudget)
	defer cancel()
	p := c.scheduler.ProjectRun(id)
	if p == nil {
		return nil
	}
	return forecast.QueueStarts(ctx, p, id, queued, c.capacityTimes(ctx, id))
}

// Only the admin dashboard calls this. Inventory doesn't need a projection
// and queue details must never derive a drain time from just the visible page.
func (c *coordinator) clusterView(ctx context.Context, view string, page scheduler.QueuePage) (scheduler.Snapshot, *forecast.Capacity) {
	s, projection := c.scheduler.InspectProjected(page, view == "queues" && ctx.Err() == nil)
	if len(s.Active) == 0 || view == "queues" && projection == nil {
		return s, nil
	}
	ctx, cancel := context.WithTimeout(ctx, capacityBudget)
	defer cancel()
	remaining := c.capacityTimes(ctx, "")
	if remaining == nil {
		return s, nil
	}
	var result forecast.Capacity
	if view == "agents" {
		result.NextSlotUs = forecast.NextSlots(ctx, s, remaining)
	} else {
		for _, q := range s.Queues {
			if q.Name == page.Queue {
				result = forecast.Backlog(ctx, projection, q, remaining)
				break
			}
		}
	}
	if ctx.Err() != nil || len(result.NextSlotUs) == 0 && result.NextStartUs == 0 && result.DrainUs == 0 {
		return s, nil
	}
	// Compute across the entire backlog, but respect the same page and
	// off-page selection as the rest of the response.
	if len(result.Starts) > 0 && len(s.Waiting) < s.Total {
		type key struct {
			run                 string
			invocation, attempt int
		}
		visible := make(map[key]bool, len(s.Waiting)+1)
		for _, w := range s.Waiting {
			visible[key{w.Run, w.Invocation, w.Attempt}] = true
		}
		if w := s.Selected; w != nil {
			visible[key{w.Run, w.Invocation, w.Attempt}] = true
		}
		result.Starts = slices.DeleteFunc(result.Starts, func(h forecast.Start) bool {
			return !visible[key{h.Run, h.Invocation, h.Attempt}]
		})
	}
	return s, &result
}
