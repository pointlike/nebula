package fleet

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	"nebula/internal/extension"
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
		if err := impact.usage(ctx, bundle.handlers, history.Runs); err != nil {
			return ExtensionImpact{}, err
		}
	}
	r, warnings, err := prepareReplay(ctx, agents, history, 1)
	impact.Warnings = append(impact.Warnings, warnings...)
	if err != nil {
		return ExtensionImpact{}, err
	}
	if r != nil {
		if err := impact.project(ctx, r, bundle.handlers, removed); err != nil {
			return ExtensionImpact{}, err
		}
	}
	return impact, ctx.Err()
}

func (impact *ExtensionImpact) project(ctx context.Context, r *fleetReplay, handlers map[string]*ExtensionInfo, removed map[string]bool) error {
	impact.Baseline = new(r.baseline)
	if len(removed) == 0 {
		impact.Projected = new(r.baseline)
	} else {
		impact.Warnings = append(impact.Warnings, "Replay starts empty and removes every handler in the bundle on the selected providers for the entire window.")
		trial := *r.prepared
		trial.Agents = slices.Clone(trial.Agents)
		for i := range trial.Agents {
			a := &trial.Agents[i]
			if removed[a.ID] {
				a.Handlers = slices.DeleteFunc(slices.Clone(a.Handlers), func(name string) bool { return handlers[name] != nil })
			}
		}
		result, err := simulation.Simulate(ctx, &trial, r.opt)
		if err != nil {
			return fmt.Errorf("extension projection: %w", err)
		}
		impact.Projected = new(result.Metrics)
		for _, name := range stalled(result) {
			if _, existing := slices.BinarySearch(r.stalled, name); !existing {
				impact.Stalled = append(impact.Stalled, name)
			}
		}
	}
	if impact.Baseline.Unfinished > 0 || impact.Projected.Unfinished > 0 {
		impact.Warnings = append(impact.Warnings, "Duration percentiles exclude unfinished runs.")
	}
	return nil
}

// An agent may have only a subset of the bundle enabled. Losing any of
// those handlers is a change, even if the requested one is disabled there.
func (impact *ExtensionImpact) selectProviders(available map[string]bool, ids []string) (map[string]bool, error) {
	selected := make(map[string]bool, len(ids))
	for _, id := range ids {
		if id == "" || selected[id] {
			return nil, fmt.Errorf("empty or duplicate agent ID %q", id)
		}
		selected[id] = true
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

func (impact *ExtensionImpact) usage(ctx context.Context, bundle map[string]*ExtensionInfo, runs []simulation.Run) error {
	seen := make(map[string]bool)
	for i := range runs {
		if err := ctx.Err(); err != nil {
			return err
		}
		run := &runs[i]
		if seen[run.Pipeline] {
			continue
		}
		for j := range run.Steps {
			if j%1024 == 0 && ctx.Err() != nil {
				return ctx.Err()
			}
			step := &run.Steps[j]
			if !step.Wait && bundle[cmp.Or(step.Handler, step.Name)] != nil {
				seen[run.Pipeline] = true
				impact.Pipelines = append(impact.Pipelines, run.Pipeline)
				break
			}
		}
	}
	slices.Sort(impact.Pipelines)
	if len(impact.Pipelines) == 0 {
		impact.Warnings = append(impact.Warnings, "No uses observed in this window; other runs may still depend on these handlers.")
	}
	return nil
}
