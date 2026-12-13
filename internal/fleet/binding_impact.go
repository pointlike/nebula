package fleet

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"nebula/internal/binding"
	"nebula/internal/scheduler"
	"nebula/internal/simulation"
)

type BindingRequest struct {
	Name   string   `json:"name"`
	Agents []string `json:"agents,omitempty"`
	Since  string   `json:"since,omitempty"`
}

type BindingImpact struct {
	Name      string              `json:"name"`
	Since     string              `json:"since"`
	Removed   []string            `json:"removed"`
	Pipelines []string            `json:"pipelines"`
	Stalled   []string            `json:"stalled"`
	Baseline  *simulation.Metrics `json:"baseline,omitempty"`
	Projected *simulation.Metrics `json:"projected,omitempty"`
	Warnings  []string            `json:"warnings,omitempty"`
}

// BindingAgents lists accepting agents with the exact coordinator grant.
func BindingAgents(c binding.Capability, agents []Agent) []string {
	ids := []string{}
	for i := range agents {
		a := &agents[i]
		if accepting(a) {
			if got, ok := binding.Find(a.Bindings, c.Name); ok && got == c {
				ids = append(ids, a.ID)
			}
		}
	}
	slices.Sort(ids)
	return ids
}

// InspectBinding models loss of one logical resource or directly requested
// secret. Neither the provider nor any other binding on the host is removed.
func InspectBinding(ctx context.Context, expected []binding.Capability, agents []Agent, req BindingRequest, history *simulation.Workload) (BindingImpact, error) {
	if err := ctx.Err(); err != nil {
		return BindingImpact{}, err
	}
	if !binding.ValidName(req.Name) {
		return BindingImpact{}, errors.New("expected a binding name")
	}
	c, ok := binding.Find(expected, req.Name)
	if !ok {
		return BindingImpact{}, fmt.Errorf("unknown binding %q", req.Name)
	}
	selected, err := selectedIDs(req.Agents)
	if err != nil {
		return BindingImpact{}, err
	}
	impact := BindingImpact{Name: req.Name, Since: req.Since, Removed: []string{}, Pipelines: []string{}, Stalled: []string{}}
	drop := func(a *scheduler.Agent) {
		a.Bindings = slices.DeleteFunc(slices.Clone(a.Bindings), func(b binding.Capability) bool { return b.Name == req.Name })
	}
	seen := make(map[string]bool, len(agents))
	removed := make(map[string]bool)
	mismatch, remaining := false, false
	for i := range agents {
		if err := ctx.Err(); err != nil {
			return BindingImpact{}, err
		}
		a := &agents[i]
		if a.ID == "" || seen[a.ID] {
			return BindingImpact{}, fmt.Errorf("empty or duplicate inventory ID %q", a.ID)
		}
		seen[a.ID] = true
		got, ok := binding.Find(a.Bindings, req.Name)
		if !ok {
			continue
		}
		if got != c {
			// Replay checks logical name and type. Never let a stale grant
			// with a different digest contribute even to baseline capacity.
			if !mismatch {
				agents = slices.Clone(agents)
				mismatch = true
			}
			drop(&agents[i].Agent)
		}
		available := got == c && accepting(a)
		if len(req.Agents) != 0 && !selected[a.ID] {
			remaining = remaining || available
			continue
		}
		if available {
			removed[a.ID] = true
			impact.Removed = append(impact.Removed, a.ID)
		} else if selected[a.ID] {
			impact.Warnings = append(impact.Warnings, fmt.Sprintf("Agent %q is unavailable for this binding; nothing removed there.", a.ID))
		}
		delete(selected, a.ID)
	}
	for _, id := range req.Agents {
		if selected[id] {
			return BindingImpact{}, fmt.Errorf("agent %q does not advertise binding %q", id, req.Name)
		}
	}
	slices.Sort(impact.Removed)
	slices.Sort(impact.Warnings)
	if mismatch {
		impact.Warnings = append(impact.Warnings, "Binding mismatch: agents with a different type or digest cannot provide this binding.")
	}
	if len(removed) == 0 {
		impact.Warnings = append(impact.Warnings, "No available providers in the selection; no binding removed.")
	} else if !remaining {
		impact.Warnings = append(impact.Warnings, "Removal leaves no available provider of this binding.")
	}
	if history != nil && len(history.Runs) != 0 {
		impact.Pipelines, err = pipelineUsers(ctx, history.Runs, func(step *simulation.Step) bool {
			return step.Options != nil && slices.ContainsFunc(step.Options.Bindings, func(b binding.Request) bool { return b.Name == req.Name })
		})
		if err != nil {
			return BindingImpact{}, err
		}
		if len(impact.Pipelines) == 0 {
			impact.Warnings = append(impact.Warnings, "No uses observed in this window; other runs may still depend on this binding.")
		}
	}
	r, warnings, err := prepareReplay(ctx, agents, history, 1)
	if err != nil {
		return BindingImpact{}, err
	}
	impact.Warnings = append(impact.Warnings, warnings...)
	if r == nil {
		return impact, ctx.Err()
	}
	impact.Baseline = new(r.baseline)
	if len(removed) > 0 {
		impact.Warnings = append(impact.Warnings, "Replay starts empty and removes this binding on the selected agents for the entire window.")
	}
	impact.Projected, impact.Stalled, err = r.projectRemoval(ctx, removed, drop)
	if err != nil {
		return BindingImpact{}, fmt.Errorf("binding projection: %w", err)
	}
	if impact.Baseline.Unfinished > 0 || impact.Projected.Unfinished > 0 {
		impact.Warnings = append(impact.Warnings, "Duration percentiles exclude unfinished runs.")
	}
	return impact, ctx.Err()
}
