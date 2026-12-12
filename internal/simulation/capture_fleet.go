package simulation

import (
	"cmp"
	"errors"
	"maps"
	"slices"

	"nebula/internal/engine"
	"nebula/internal/scheduler"
)

func (c *capture) fleet(w *Workload, fleet []FleetChange) error {
	var initial bool
	for i, f := range fleet {
		if i > 0 && f.AtUs < fleet[i-1].AtUs {
			return errors.New("expected fleet snapshots in timestamp order")
		}
		f.AtUs -= w.FromUs
		f.Config.Now = nil
		switch {
		case f.AtUs <= 0:
			w.Agents, w.Drained, w.Paused, w.Config = f.Agents, f.Drained, f.Paused, f.Config
			initial = true
		case f.AtUs < w.DurationUs:
			w.Changes = append(w.Changes, f)
		}
	}
	if !initial {
		if len(w.Changes) != 0 {
			f := w.Changes[0]
			w.Agents, w.Drained, w.Paused, w.Config = f.Agents, f.Drained, f.Paused, f.Config
			c.warn("Fleet history starts inside the window; using the first snapshot for the missing interval.")
		} else {
			c.agents = make(map[string]*observedAgent)
			c.warn("Fleet inferred from observed execution overlaps and requirements. Idle agents, spare capacity, reservations and queue policies are unknown.")
		}
	}
	return nil
}

type observedAgent struct {
	scheduler.Agent
	labels, handlers map[string]bool
	changes          []resourceChange
}

type resourceChange struct {
	at int64
	scheduler.Resources
}

func (c *capture) observe(scope *scheduler.Scope, handler string, opt *scheduler.Options, h *engine.AttemptDetail) {
	id := cmp.Or(h.Agent, "local")
	a := c.agents[id]
	if a == nil {
		a = &observedAgent{handlers: make(map[string]bool), labels: make(map[string]bool)}
		a.ID = id
		c.agents[id] = a
	}
	a.handlers[handler] = true
	var need scheduler.Resources
	var req scheduler.Requirements
	if opt != nil {
		need, req = opt.Resources, opt.Requires
		for _, label := range req.Labels {
			a.labels[label] = true
		}
		if opt.Environment != nil {
			pin := opt.Environment.Pin // validated by engine.Inspect
			req.OS, req.Arch = pin.OS, pin.Arch
			a.Container = a.Container || pin.Executor == "container"
			a.Network = a.Network || pin.Network == "bridge"
		}
	}
	if scope != nil {
		req.Pool = cmp.Or(req.Pool, scope.Agents[id])
	}
	if a.OS != "" && req.OS != "" && a.OS != req.OS ||
		a.Arch != "" && req.Arch != "" && a.Arch != req.Arch ||
		a.Pool != "" && req.Pool != "" && a.Pool != req.Pool {
		c.warn("Agent platform or pool changed without fleet snapshots; using the first observed requirements.")
	}
	a.OS, a.Arch, a.Pool = cmp.Or(a.OS, req.OS), cmp.Or(a.Arch, req.Arch), cmp.Or(a.Pool, req.Pool)

	need.CPUMillis = cmp.Or(need.CPUMillis, 1000)
	if h.Usage != nil && h.Usage.PeakMemorySource != "" {
		need.Memory = max(need.Memory, h.Usage.PeakMemoryBytes)
	}
	// Zero-length work must still be individually schedulable, but it does
	// not hold capacity over any measured interval.
	if h.StartedAt == h.EndedAt {
		a.peak(1, need)
		return
	}
	a.changes = append(a.changes, resourceChange{h.StartedAt, need}, resourceChange{h.EndedAt, scheduler.Resources{
		CPUMillis: -need.CPUMillis, Memory: -need.Memory, Disk: -need.Disk,
	}})
}

func (a *observedAgent) peak(active int, used scheduler.Resources) {
	a.MaxConcurrent = max(a.MaxConcurrent, active)
	a.Capacity.CPUMillis = max(a.Capacity.CPUMillis, used.CPUMillis)
	a.Capacity.Memory = max(a.Capacity.Memory, used.Memory)
	a.Capacity.Disk = max(a.Capacity.Disk, used.Disk)
}

func (c *capture) infer(w *Workload) error {
	for _, id := range slices.Sorted(maps.Keys(c.agents)) {
		a := c.agents[id]
		// Half-open intervals: release capacity before acquiring at a tie.
		slices.SortFunc(a.changes, func(x, y resourceChange) int {
			return cmp.Or(cmp.Compare(x.at, y.at), cmp.Compare(x.CPUMillis, y.CPUMillis))
		})
		var active int
		var used scheduler.Resources
		for _, d := range a.changes {
			if d.CPUMillis > 0 {
				active++
			} else {
				active--
			}
			used.CPUMillis += d.CPUMillis
			used.Memory += d.Memory
			used.Disk += d.Disk
			if min(used.CPUMillis, used.Memory, used.Disk) < 0 {
				return errors.New("inferred agent capacity exceeds resource limits")
			}
			a.peak(active, used)
		}
		a.Labels = slices.Sorted(maps.Keys(a.labels))
		a.Handlers = slices.Sorted(maps.Keys(a.handlers))
		w.Agents = append(w.Agents, a.Agent)
	}
	for i := range w.Runs {
		if queue := w.Runs[i].Policy.Queue; queue != "" {
			if w.Config.Queues == nil {
				w.Config.Queues = make(map[string]scheduler.Queue)
			}
			w.Config.Queues[queue] = scheduler.Queue{Weight: 1}
		}
	}
	return nil
}
