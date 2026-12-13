package simulation

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"

	"nebula/internal/scheduler"
)

func initialFleet(w *Workload) FleetChange {
	return FleetChange{Agents: w.Agents, Drained: w.Drained, Paused: w.Paused, Config: w.Config}
}

func fleetItems(c FleetChange) int {
	n := 1 + len(c.Agents) + len(c.Config.Queues) + len(c.Drained) + len(c.Paused)
	for _, a := range c.Agents {
		n += len(a.Labels) + len(a.Handlers) + len(a.Bindings)
	}
	return n
}

// Overrides apply to each snapshot, including snapshots recorded after the
// start. When repeating a window, restore its opening state at the boundary.
func prepareFleet(ctx context.Context, w *Workload, period int64, s Scenario, extraPool *string, budget int) (int, error) {
	removed := make(map[string]bool, len(s.Remove))
	for _, id := range s.Remove {
		removed[id] = true
	}
	left := budget
	transform := func(c FleetChange) (FleetChange, error) {
		if s.Preempt != nil {
			c.Config.PreemptForCritical = *s.Preempt
		}
		if len(s.Queues) > 0 {
			queues := make(map[string]scheduler.Queue, len(c.Config.Queues)+len(s.Queues))
			maps.Copy(queues, c.Config.Queues)
			maps.Copy(queues, s.Queues)
			c.Config.Queues = queues
		}
		if len(removed)+len(s.Add)+len(s.Fleet) != 0 || extraPool != nil {
			var err error
			c.Agents, err = resize(c.Agents, s, removed, extraPool)
			if err != nil {
				return c, err
			}
			if len(c.Drained) != 0 {
				live := make(map[string]bool, len(c.Agents))
				for _, a := range c.Agents {
					live[a.ID] = true
				}
				c.Drained = slices.DeleteFunc(slices.Clone(c.Drained), func(id string) bool { return !live[id] })
			}
			if err := validateFleet(c.Agents, c.Config); err != nil {
				return c, err
			}
		}
		left -= fleetItems(c)
		if left < 0 {
			return c, errExpansion
		}
		return c, ctx.Err()
	}
	first, err := transform(initialFleet(w))
	if err != nil {
		return 0, err
	}
	w.Agents, w.Drained, w.Config = first.Agents, first.Drained, first.Config
	if len(w.Changes) == 0 {
		return left, nil
	}
	end := 0
	for end < len(w.Changes) && w.Changes[end].AtUs < w.DurationUs {
		end++
	}
	w.Changes = slices.Clone(w.Changes[:end])
	for i, c := range w.Changes {
		w.Changes[i], err = transform(c)
		if err != nil {
			return 0, err
		}
	}
	if w.DurationUs <= period {
		return left, nil
	}
	changes := w.Changes
	// Reject oversized repetitions before allocating their snapshots.
	perCycle := budget - left
	if changes[0].AtUs == 0 {
		perCycle -= fleetItems(first)
	}
	if w.DurationUs/period-1 > int64(left/perCycle) {
		return 0, errExpansion
	}
	for start := period; start < w.DurationUs; start += period {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		if changes[0].AtUs != 0 {
			first.AtUs = start
			left -= fleetItems(first)
			if left < 0 {
				return 0, errExpansion
			}
			w.Changes = append(w.Changes, first)
		}
		for _, c := range changes {
			c.AtUs += start
			if c.AtUs >= w.DurationUs {
				break
			}
			left -= fleetItems(c)
			if left < 0 {
				return 0, errExpansion
			}
			w.Changes = append(w.Changes, c)
		}
	}
	return left, nil
}

// Keep the lowest IDs when shrinking. When growing, clone the existing
// profiles round-robin in ID order, preserving heterogeneous capabilities.
func resize(agents []scheduler.Agent, s Scenario, removed map[string]bool, extraPool *string) ([]scheduler.Agent, error) {
	agents = slices.Concat(agents, s.Add)
	agents = slices.DeleteFunc(agents, func(a scheduler.Agent) bool { return removed[a.ID] })
	slices.SortFunc(agents, func(a, b scheduler.Agent) int {
		return cmp.Or(cmp.Compare(a.Pool, b.Pool), cmp.Compare(a.ID, b.ID))
	})
	taken := make(map[string]bool, len(agents))
	for _, a := range agents {
		taken[a.ID] = true
	}
	out := make([]scheduler.Agent, 0, len(agents))
	for len(agents) != 0 {
		pool := agents[0].Pool
		n := 1
		for n < len(agents) && agents[n].Pool == pool {
			n++
		}
		p := s.Fleet[pool]
		count := n
		if p.Replicas != nil {
			count = *p.Replicas
		}
		if extraPool != nil && *extraPool == pool {
			count++
		}
		if len(out)+count > 10000 {
			return nil, fmt.Errorf("expanded fleet exceeds 10000 agents")
		}
		var serial []int
		if count > n {
			serial = make([]int, n)
		}
		for i := 0; i < count; i++ {
			a := agents[i%n]
			if i >= n {
				for taken[a.ID] {
					serial[i%n]++
					a.ID = agents[i%n].ID + "~sim-" + strconv.Itoa(serial[i%n])
				}
			}
			if p.Slots > 0 {
				a.MaxConcurrent = p.Slots
			}
			if p.Capacity != nil {
				a.Capacity = *p.Capacity
			}
			out = append(out, a)
		}
		agents = agents[n:]
	}
	return out, nil
}

func visitFleet(w *Workload, visit func(scheduler.Agent)) {
	for _, a := range w.Agents {
		visit(a)
	}
	for _, c := range w.Changes {
		for _, a := range c.Agents {
			visit(a)
		}
	}
}

func checkTargets(w, candidate *Workload, s Scenario) error {
	if len(s.Remove)+len(s.Add)+len(s.Fleet)+len(s.Faults)+len(s.Workload) == 0 {
		return nil
	}
	agents, pools := map[string]bool{}, map[string]bool{}
	record := func(a scheduler.Agent) { agents[a.ID], pools[a.Pool] = true, true }
	visitFleet(w, record)
	for _, id := range s.Remove {
		if !agents[id] {
			return fmt.Errorf("unknown agent to remove %q", id)
		}
	}
	for _, a := range s.Add {
		if agents[a.ID] {
			return fmt.Errorf("agent %q already exists", a.ID)
		}
		record(a)
	}
	for _, pool := range slices.Sorted(maps.Keys(s.Fleet)) {
		if !pools[pool] {
			return fmt.Errorf("unknown pool %q", pool)
		}
		if c := s.Fleet[pool].Capacity; c != nil && min(c.CPUMillis, c.Memory, c.Disk) < 0 {
			return fmt.Errorf("invalid capacity for pool %q", pool)
		}
	}
	pipelines := map[string]bool{}
	for i := range w.Runs {
		pipelines[w.Runs[i].Pipeline] = true
	}
	queues := map[string]bool{"default": true}
	for q := range candidate.Config.Queues {
		queues[q] = true
	}
	for _, c := range candidate.Changes {
		for q := range c.Config.Queues {
			queues[q] = true
		}
	}
	for _, name := range slices.Sorted(maps.Keys(s.Workload)) {
		l := s.Workload[name]
		if !pipelines[name] {
			return fmt.Errorf("unknown pipeline %q", name)
		}
		if l.Queue != "" && !queues[l.Queue] {
			return fmt.Errorf("unknown queue %q", l.Queue)
		}
		switch l.Priority {
		case "", "idle", "low", "normal", "high", "critical":
		default:
			return fmt.Errorf("unknown priority %q", l.Priority)
		}
	}
	for _, f := range s.Faults {
		if f.Pipeline != "" && !pipelines[f.Pipeline] {
			return fmt.Errorf("unknown pipeline %q", f.Pipeline)
		}
		if f.Agent != "" || f.Pool != "" || f.Label != "" {
			found := false
			visitFleet(candidate, func(a scheduler.Agent) {
				if !found && matchesAgent(f, a) {
					found = true
				}
			})
			if !found {
				return fmt.Errorf("unknown fault target: agent %q, pool %q, label %q", f.Agent, f.Pool, f.Label)
			}
		}
	}
	return nil
}
