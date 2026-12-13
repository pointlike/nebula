package fleet

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	"nebula/internal/release"
	"nebula/internal/simulation"
)

// BuildPlan previews one batch out of service at a time. Infeasible plans
// retain their batches and blockers; malformed requests return an error.
func BuildPlan(ctx context.Context, agents []Agent, req Request, history *simulation.Workload) (Plan, error) {
	if err := ctx.Err(); err != nil {
		return Plan{}, err
	}
	if min(req.BatchSize, req.Canary, req.MinAvailable) < 0 {
		return Plan{}, errors.New("batch size, canary and minAvailable must be nonnegative")
	}
	p := Plan{
		Kind: req.Kind, Current: release.Current(), Compatible: true,
		MinAvailable: req.MinAvailable, Batches: []Batch{},
	}
	switch req.Kind {
	case "upgrade":
		if err := p.upgradeTarget(req); err != nil {
			return Plan{}, err
		}
	case "maintenance":
		if req.Version != "" || req.Target != nil || req.Canary != 0 {
			return Plan{}, errors.New("release targets and canaries require an upgrade plan")
		}
	default:
		return Plan{}, errors.New("expected an upgrade or maintenance plan")
	}

	seen := make(map[string]bool, len(agents))
	total := make(providers)
	for i := range agents {
		a := &agents[i]
		if a.ID == "" || seen[a.ID] {
			return Plan{}, fmt.Errorf("empty or duplicate inventory ID %q", a.ID)
		}
		seen[a.ID] = true
		if accepting(a) {
			total.add(a)
		}
	}
	group, err := req.Targets(agents)
	if err != nil {
		return Plan{}, err
	}
	// The coordinator's embedded executor must be named, even when it
	// happens to match a pool or label filter.
	if req.Kind == "upgrade" && slices.Contains(req.IDs, "local") {
		p.Blockers = append(p.Blockers, "local is embedded; select only remote agents for an upgrade")
		return p, nil
	}
	if len(group) == 0 {
		p.Blockers = append(p.Blockers, "no remote agents match; check the selection or name local explicitly for maintenance")
		return p, nil
	}
	slices.SortFunc(group, func(a, b Agent) int { return cmp.Compare(a.ID, b.ID) })
	if err := p.batch(ctx, req, group, total); err != nil {
		return Plan{}, err
	}
	if len(p.Batches) != 0 {
		if err := p.project(ctx, agents, history); err != nil {
			return Plan{}, err
		}
	}
	return p, nil
}

func accepting(a *Agent) bool {
	return a.Connected && a.Healthy && !a.Draining && !a.Maintenance && !a.ManualDrain && !a.Quarantined &&
		(a.State == "" || a.State == "available")
}

func (p *Plan) batch(ctx context.Context, req Request, group []Agent, total providers) error {
	available := 0
	for i := range group {
		a := &group[i]
		if accepting(a) {
			available++
		} else if !a.Connected {
			p.Blockers = append(p.Blockers, fmt.Sprintf("agent %q is offline; reconnect it or narrow the selection", a.ID))
		}
	}

	// Already-upgraded agents remain part of the availability cohort.
	n := len(group)
	size := min(cmp.Or(req.BatchSize, 1), n)
	first := size
	if p.Kind == "upgrade" {
		group = p.upgradeCandidates(group)
		first = min(cmp.Or(req.Canary, 1), len(group))
	}
	rest := len(group) - first
	if p.MinAvailable == 0 && n > 1 {
		// Protect all peers outside the largest requested batch, and
		// never implicitly allow an entire multi-agent group to go down.
		largest := max(first, min(size, rest))
		p.MinAvailable = max(1, n-largest)
	}
	if len(group) == 0 {
		if p.Compatible {
			p.Warnings = append(p.Warnings, "All selected agents already report the target version; no upgrade needed.")
		}
		if available < p.MinAvailable {
			p.Blockers = append(p.Blockers, fmt.Sprintf("only %d selected agents available, below minAvailable %d; restore capacity", available, p.MinAvailable))
		}
		return ctx.Err()
	}

	p.Batches = make([]Batch, 0, 1+(rest+size-1)/size)
	ids := make([]string, len(group))
	for width := first; len(group) > 0; width = min(size, len(group)) {
		if err := ctx.Err(); err != nil {
			return err
		}
		batch := group[:width]
		group = group[width:]
		b := Batch{IDs: ids[:width:width], Available: available}
		ids = ids[width:]
		removed := make(providers)
		for i := range batch {
			b.IDs[i] = batch[i].ID
			if accepting(&batch[i]) {
				b.Available--
				removed.add(&batch[i])
			}
		}
		p.Batches = append(p.Batches, b)
		number := len(p.Batches)
		if b.Available < p.MinAvailable {
			p.Blockers = append(p.Blockers, fmt.Sprintf("batch %d leaves %d selected agents available, below minAvailable %d; restore capacity or reduce the batch", number, b.Available, p.MinAvailable))
		} else if b.Available == 0 {
			p.Warnings = append(p.Warnings, fmt.Sprintf("Batch %d leaves no selected agent accepting work.", number))
		}
		p.Warnings = append(p.Warnings, total.losses(removed, number)...)
	}
	return ctx.Err()
}

func (p *Plan) upgradeTarget(req Request) error {
	target := p.Current
	if req.Target != nil {
		target = *req.Target
		if req.Version != "" && req.Version != target.Version {
			return errors.New("requested version differs from target manifest")
		}
	} else if req.Version != "" {
		target.Version = req.Version
	}
	if err := target.Validate(); err != nil {
		return fmt.Errorf("upgrade target: %w", err)
	}
	if req.Target == nil && target.Version != p.Current.Version {
		// Validate the build label above, but never borrow the running
		// binary's protocol or format claims for an unknown release.
		p.Target = &release.Manifest{Version: target.Version}
		p.Compatible = false
		p.Blockers = append(p.Blockers, fmt.Sprintf("unverified version %q; supply the target release manifest", target.Version))
		return nil
	}
	p.Target = &target
	if protocol, err := release.Negotiate(p.Current, target); err != nil {
		p.Compatible = false
		p.Blockers = append(p.Blockers, fmt.Sprintf("select a release compatible with the coordinator: %v", err))
	} else if protocol == 5 {
		p.Warnings = append(p.Warnings, "The target negotiates v5: verify health separately and ensure it reports a build version on reconnect.")
	}
	if target.Storage != p.Current.Storage || target.History != p.Current.History {
		p.Compatible = false
		p.Blockers = append(p.Blockers, fmt.Sprintf("storage/history formats differ (%d/%d → %d/%d); verify migration and restore separately before upgrading", p.Current.Storage, p.Current.History, target.Storage, target.History))
	}
	return nil
}

func (p *Plan) upgradeCandidates(group []Agent) []Agent {
	// Check the existing connection against this coordinator. The new
	// binary negotiates independently; it need not speak the old protocol.
	knownSource, legacy := true, false
	out := group[:0]
	for i := range group {
		a := &group[i]
		if a.Protocol < p.Current.MinProtocol || a.Protocol > p.Current.MaxProtocol {
			p.Compatible = false
			p.Blockers = append(p.Blockers, fmt.Sprintf("agent %q protocol %d cannot be verified; reconnect on v%d–v%d", a.ID, a.Protocol, p.Current.MinProtocol, p.Current.MaxProtocol))
		}
		if a.Connected && a.Matches(*p.Target) {
			continue
		}
		if a.Connected && !accepting(a) {
			p.Blockers = append(p.Blockers, fmt.Sprintf("agent %q is not accepting work; restore health and clear holds before upgrading", a.ID))
		}
		legacy = legacy || a.Protocol == 5
		knownSource = knownSource && a.Connected && a.Matches(p.Current)
		out = append(out, *a)
	}
	if legacy {
		p.Warnings = append(p.Warnings, "Legacy protocol v5 does not establish build identity or full health; verify the replacement after reconnect.")
	}
	// Rollback is a manifest compatibility check back to a known source,
	// not evidence of binary availability or a tested database restore.
	p.Rollback = len(out) != 0 && p.Compatible && knownSource && !legacy
	if p.Rollback {
		p.Warnings = append(p.Warnings, "Rollback checks only protocol and format compatibility; retain the previous binary and verified backups.")
	} else if len(out) != 0 {
		p.Warnings = append(p.Warnings, "Rollback is unverified; check the original releases and restore procedure before upgrading.")
	}
	return out
}

type capability struct{ kind, name string }
type providers map[capability]int

// Count across the entire accepting fleet. Comparing against the counts
// in each disjoint batch avoids scanning every agent for every removal.
func (c providers) add(a *Agent) {
	for _, handler := range a.Handlers {
		c[capability{"handler", handler}]++
	}
	for _, label := range a.Labels {
		c[capability{"label", label}]++
	}
	for _, b := range a.Bindings {
		c[capability{"binding", b.Name}]++
	}
	if a.Pool != "" {
		c[capability{"pool", a.Pool}]++
	}
}

func (total providers) losses(removed providers, number int) []string {
	var warnings []string
	wildcard := capability{"handler", "*"}
	for feature, count := range removed {
		if count != total[feature] || feature.kind == "handler" && total[wildcard] > removed[wildcard] {
			continue
		}
		warnings = append(warnings, fmt.Sprintf("Batch %d removes the last available provider of %s %q.", number, feature.kind, feature.name))
	}
	slices.Sort(warnings)
	return warnings
}
