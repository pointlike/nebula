package fleet

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	"nebula/internal/extension"
	"nebula/internal/scheduler"
	"nebula/internal/simulation"
)

// InspectExtension models losing a bundle, not its hosts. Replay all demand:
// even pipelines that never call this handler can share queues or capacity.
func InspectExtension(ctx context.Context, expected []extension.Descriptor, agents []Agent, req ExtensionRequest, history *simulation.Workload) (ExtensionImpact, error) {
	if err := ctx.Err(); err != nil {
		return ExtensionImpact{}, err
	}
	if req.Handler == "" {
		return ExtensionImpact{}, errors.New("expected an extension handler")
	}
	bundle := newExtensionIndex(expected, req.Handler)
	available := make(map[string]bool, len(agents))
	for i := range agents {
		if err := ctx.Err(); err != nil {
			return ExtensionImpact{}, err
		}
		a := &agents[i]
		if _, seen := available[a.ID]; seen || a.ID == "" {
			return ExtensionImpact{}, fmt.Errorf("empty or duplicate inventory ID %q", a.ID)
		}
		available[a.ID] = bundle.add(a)
	}
	info := bundle.handlers[req.Handler]
	if info == nil {
		return ExtensionImpact{}, fmt.Errorf("unknown extension handler %q", req.Handler)
	}
	info.sortProviders()
	impact := ExtensionImpact{
		ExtensionInfo: *info, Since: req.Since,
		Removed: []string{}, Pipelines: []string{}, Stalled: []string{},
	}
	removed, err := impact.selectProviders(available, req.Agents)
	if err != nil {
		return ExtensionImpact{}, err
	}
	if history != nil && len(history.Runs) != 0 {
		impact.Pipelines, err = pipelineUsers(ctx, history.Runs, func(step *simulation.Step) bool {
			return bundle.handlers[cmp.Or(step.Handler, step.Name)] != nil
		})
		if err != nil {
			return ExtensionImpact{}, err
		}
		if len(impact.Pipelines) == 0 {
			impact.Warnings = append(impact.Warnings, "No uses observed in this window; other runs may still depend on these handlers.")
		}
	}
	r, warnings, err := prepareReplay(ctx, agents, history, 1)
	impact.Warnings = append(impact.Warnings, warnings...)
	if err != nil {
		return ExtensionImpact{}, err
	}
	if r == nil {
		return impact, ctx.Err()
	}
	impact.Baseline = new(r.baseline)
	if len(removed) > 0 {
		impact.Warnings = append(impact.Warnings, "Replay starts empty and removes every handler in the bundle on the selected providers for the entire window.")
	}
	impact.Projected, impact.Stalled, err = r.projectRemoval(ctx, removed, func(a *scheduler.Agent) {
		a.Handlers = slices.DeleteFunc(slices.Clone(a.Handlers), func(name string) bool { return bundle.handlers[name] != nil })
	})
	if err != nil {
		return ExtensionImpact{}, fmt.Errorf("extension projection: %w", err)
	}
	if impact.Baseline.Unfinished > 0 || impact.Projected.Unfinished > 0 {
		impact.Warnings = append(impact.Warnings, "Duration percentiles exclude unfinished runs.")
	}
	return impact, ctx.Err()
}

// An agent may have only a subset of the bundle enabled. Losing any of
// those handlers is a change, even if the requested one is disabled there.
func (impact *ExtensionImpact) selectProviders(available map[string]bool, ids []string) (map[string]bool, error) {
	selected, err := selectedIDs(ids)
	if err != nil {
		return nil, err
	}

	if impact.Expected == nil {
		impact.Warnings = append(impact.Warnings, "This handler is ungranted. Historical usage covers only the requested name; no bundle can be inferred.")
	}
	removed := make(map[string]bool)
	mismatch, remaining := false, false
	for _, p := range impact.Providers {
		mismatch = mismatch || p.State == "mismatch"
		if len(ids) != 0 && !selected[p.Agent] {
			remaining = remaining || available[p.Agent]
			continue
		}
		if available[p.Agent] {
			removed[p.Agent] = true
			impact.Removed = append(impact.Removed, p.Agent)
		} else if selected[p.Agent] {
			impact.Warnings = append(impact.Warnings, fmt.Sprintf("Agent %q is %s; no handlers removed there.", p.Agent, p.State))
		}
		delete(selected, p.Agent)
	}
	for _, id := range ids {
		if selected[id] {
			return nil, fmt.Errorf("agent %q does not advertise extension handler %q", id, impact.Handler)
		}
	}
	if mismatch {
		impact.Warnings = append(impact.Warnings, "Bundle mismatch: check the name, version, protocol, digest and handler list against the coordinator grant.")
	}
	if len(removed) == 0 {
		impact.Warnings = append(impact.Warnings, "No available providers in the selection; no handlers removed.")
	} else if !remaining {
		impact.Warnings = append(impact.Warnings, "Removal leaves no available provider of this bundle.")
	}
	return removed, nil
}
