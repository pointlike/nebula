package main

import (
	"context"
	"net/http"
	"regexp"
	"time"

	"nebula/internal/access"
	"nebula/internal/engine"
	"nebula/internal/forecast"
	"nebula/internal/insights"
	"nebula/internal/runs"
)

func (c *coordinator) forecastHints(ctx context.Context, id string, e runs.Execution) forecast.Hints {
	var hints forecast.Hints
	c.mu.Lock()
	if run := c.live[id]; run != nil {
		hints.Deadline = run.deadline
	}
	c.mu.Unlock()
	if e.Queued > 0 && ctx.Err() == nil {
		hints.Starts = c.queueStarts(ctx, id, e.Queued)
	}
	return hints
}

func (c *coordinator) explainForecast(ctx context.Context, u access.Principal, report *runExplanation, d *runs.Detail) {
	o := forecast.Observer{Profiles: c.forecasts, Identity: c.store.RunIdentity, Hints: c.forecastHints}
	o.Only = make(map[engine.ID]bool, len(report.Work))
	for _, w := range report.Work {
		o.Only[engine.ID(w.Invocation)] = true
	}
	p := o.Predict(ctx, report.Run, d, time.Now().UnixMicro(), func(ctx context.Context, id string) (runs.Detail, error) {
		if !c.canRunAction(ctx, u, id, "view") {
			return runs.Detail{}, runs.ErrNotFound
		}
		return c.runService().Inspect(ctx, id, false)
	})
	report.Progress = d.Nodes[0].Progress
	// Match the explanation's bounded work list even on very wide graphs.
	for i := range report.Work {
		item := &report.Work[i]
		node := &d.Nodes[item.Invocation-1]
		item.Progress = node.Progress
		if p != nil {
			if step, ok := p.Steps[node.ID]; ok {
				item.Forecast = &step
			}
		}
	}
	if p != nil && (p.RemainingUs > 0 || p.QueueUs > 0 || p.Slow || p.AtRisk) {
		p.Steps = nil
		report.Forecast = p
	}
}

var forecastRevision = regexp.MustCompile(`^[0-9a-f]{64}$`)

// Forecasts are scoped like pipeline stats. Do not expose step paths, worker
// identities or individual sample IDs on the launch surface.
func (c *coordinator) pipelineForecast(w http.ResponseWriter, r *http.Request) {
	if !permittedPipeline(w, r, "view") {
		return
	}
	id := insights.Identity{
		Project: r.PathValue("project"), Pipeline: r.PathValue("pipeline"),
		Revision: r.URL.Query().Get("revision"),
	}
	if id.Revision != "" && !forecastRevision.MatchString(id.Revision) {
		http.Error(w, "invalid revision", http.StatusBadRequest)
		return
	}
	var report struct {
		forecast.Estimate
		forecast.Review
		StartDelayUs int64 `json:"startDelayUs,omitempty"`
	}
	if c.forecasts != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 250*time.Millisecond)
		defer cancel()
		if p, err := c.forecasts.Profile(ctx, id); err == nil && p != nil {
			report.Estimate = p.Run(0)
			report.Review = p.Review()
			report.StartDelayUs = p.StartDelayUs()
		}
	}
	catalogHistoryResponse(w, r, report, nil)
}
