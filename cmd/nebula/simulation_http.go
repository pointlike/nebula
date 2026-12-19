package main

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"time"

	"nebula/internal/dashboard"
	"nebula/internal/history"
	"nebula/internal/insights"
	"nebula/internal/scheduler"
	"nebula/internal/simulation"
)

// The CLI catches up on projections under its own analytics connection.
// HTTP requests share the existing asynchronous projector instead: no GET
// should initiate an unbounded analytics rebuild on a live coordinator.
func captureWindow(ctx context.Context, db *history.Store, q insights.Query, limit int) (*simulation.Workload, error) {
	fleet, err := db.SimulationFleet(ctx, q.From, q.To)
	if err != nil {
		return nil, err
	}
	return simulation.Capture(ctx, db, q, fleet, limit)
}

// Forecasts and dashboard studies share the analytics reader and budget.
type studyWindow struct {
	db   *history.Store
	busy chan struct{}
}

// Limit the cost of interactive studies independently of the offline CLI.
// The endpoint accepts only scenario data; TypeScript runs locally.
func simulationHandler(db *history.Store, obs *observation) http.Handler {
	busy := make(chan struct{}, 1)
	if obs != nil {
		obs.studies = &studyWindow{db, busy}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var s simulation.Scenario
		switch r.Method {
		case http.MethodGet:
		case http.MethodPost:
			if r.Header.Get("X-Nebula-Action") != "schedule" {
				http.Error(w, "missing action header", http.StatusForbidden)
				return
			}
			if err := decodeBody(w, r, 1<<20, &s); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if s.Iterations > 100 || len(s.Sweep) > 24 {
				http.Error(w, "use the offline CLI for more than 100 iterations or 24 sweep points", http.StatusBadRequest)
				return
			}
			if s.Baseline != (simulation.Baseline{}) {
				http.Error(w, "use the URL window and filters to select a baseline", http.StatusBadRequest)
				return
			}
		default:
			w.Header().Set("Allow", "GET, POST")
			http.Error(w, "expected GET or POST", http.StatusMethodNotAllowed)
			return
		}
		q, ok := dashboard.Window(w, r)
		if !ok {
			return
		}
		select {
		case busy <- struct{}{}:
			defer func() { <-busy }()
		default:
			w.Header().Set("Retry-After", "1")
			http.Error(w, "another study is running; retry shortly", http.StatusTooManyRequests)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		model, err := captureWindow(ctx, db, q, 100000)
		if err != nil {
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
		var response any
		switch {
		case r.Method == http.MethodPost:
			report, err := simulation.Analyze(ctx, model, s, simulation.Options{TraceLimit: 10000, MaxAttempts: 250000, MaxItems: 250000})
			if err != nil {
				http.Error(w, err.Error(), http.StatusUnprocessableEntity)
				return
			}
			response = report
		case r.URL.Query().Get("capture") == "1":
			response = model
		default:
			response = simulationSummary(q, model)
		}
		// A study can outlive an administrator's token or a grant change.
		if obs != nil && !principal(r).Valid() {
			http.Error(w, "access denied", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(response)
	})
}

func simulationSummary(q insights.Query, w *simulation.Workload) map[string]any {
	pipelines, names := map[string]bool{}, map[string]bool{}
	count := 0
	var longest string
	var longestUs int64
	for _, r := range w.Runs {
		pipelines[r.Pipeline] = true
		count += len(r.Steps)
		for _, step := range r.Steps {
			// A wait has no command attempt to fail or speed up.
			if !step.Wait {
				names[step.Name] = true
				if step.DurationUs > longestUs {
					longest, longestUs = step.Name, step.DurationUs
				}
			}
		}
	}
	keys := func(set map[string]bool) []string {
		out := make([]string, 0, len(set))
		for k := range set {
			out = append(out, k)
		}
		slices.Sort(out)
		return out
	}
	// Include machines that were online for only part of the window.
	agents := make([]scheduler.Agent, 0, len(w.Agents))
	seen := map[string]bool{}
	add := func(fleet []scheduler.Agent) {
		for _, a := range fleet {
			if !seen[a.ID] {
				agents = append(agents, a)
				seen[a.ID] = true
			}
		}
	}
	// Target a machine that was present at the first arrival rather than
	// one that may already have left during an idle part of the window.
	var first int64
	if len(w.Runs) > 0 {
		first = w.Runs[0].AtUs
	}
	active, drained := w.Agents, w.Drained
	add(w.Agents)
	for _, c := range w.Changes {
		add(c.Agents)
		if c.AtUs <= first {
			active, drained = c.Agents, c.Drained
		}
	}
	unavailable := make(map[string]bool, len(drained))
	for _, id := range drained {
		unavailable[id] = true
	}
	var firstAgent string
	for _, a := range active {
		if !unavailable[a.ID] {
			firstAgent = a.ID
			break
		}
	}
	return map[string]any{"from": q.From, "to": q.To, "runs": len(w.Runs), "steps": count, "agents": agents,
		"firstArrivalUs": first, "firstAgent": firstAgent, "changes": len(w.Changes), "longestStep": longest,
		"pipelines": keys(pipelines), "names": keys(names), "warnings": append([]string{}, w.Warnings...), "rejected": w.Rejected}
}
