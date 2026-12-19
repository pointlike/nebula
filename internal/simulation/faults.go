package simulation

import (
	"cmp"
	"math"
	"slices"
	"time"

	"nebula/internal/engine"
	"nebula/internal/scheduler"
)

// Mirror the agent's detached execution grace and the coordinator's lease.
// A short disconnect preserves live work. A completed receipt can survive
// beyond the grace, but only until the original lease expires.
const leaseUs = int64(30 * time.Second / time.Microsecond)

type simAgent struct {
	spec                                scheduler.Agent
	stats                               AgentStats
	present, crashed, detached, expired bool
	generation                          int
	active                              []*command
	pins                                []*workspace
	capacity                            float64
	lastChange                          int64
}

func (a *simAgent) integrate(now int64) {
	if a.present {
		slots := int64(a.spec.MaxConcurrent)
		if slots == 0 {
			slots = max(1, a.spec.Capacity.CPUMillis/1000)
		}
		a.capacity += float64(slots) * float64(now-a.lastChange)
	}
	a.lastChange = now
}

func matchesAgent(f Fault, a scheduler.Agent) bool {
	return (f.Agent == "" || f.Agent == a.ID) && (f.Pool == "" || f.Pool == a.Pool) && (f.Label == "" || slices.Contains(a.Labels, f.Label))
}

func (s *simulator) hit(f Fault) bool {
	return f.Probability == nil || s.random.Float64() < *f.Probability
}

func control(f Fault) bool {
	switch f.Type {
	case "drain", "crash", "disconnect":
		return true
	case "outage":
		return f.Storage == "" && f.Step == "" && f.Pipeline == ""
	}
	return false
}

// Latency and command failures are sampled once at grant. Storage selects
// the measured transfer component; the model carries no bucket identity.
func (s *simulator) perturb(c *command, n *simNode, sample Sample) int64 {
	if len(s.faults) == 0 {
		return sample.DurationUs
	}
	work, transfer := float64(sample.DurationUs-sample.TransferUs), float64(sample.TransferUs)
	for i, on := range s.faults {
		if !on {
			continue
		}
		f := s.opt.Faults[i]
		if f.Type == "burst" || control(f) || !matchesAgent(f, c.agent.spec) || f.Pipeline != "" && f.Pipeline != c.run.Pipeline ||
			f.Step != "" && f.Step != n.Name && f.Step != c.run.Pipeline+"/"+n.Name ||
			f.Storage != "" && sample.TransferUs == 0 || !s.hit(f) {
			continue
		}
		switch f.Type {
		case "latency":
			if f.Storage == "" {
				work *= f.Multiplier
			}
			transfer *= f.Multiplier
		case "failure", "outage":
			if c.status != "timeout" {
				c.status = "failed"
				c.failure = nil
				if f.ExitCode != nil {
					c.failure = &engine.Failure{Kind: "process", ExitCode: f.ExitCode}
				}
			}
			c.sampled = false
		case "timeout":
			c.status = "timeout"
			c.sampled = false
		}
	}
	// A compounded slowdown can exceed even the int64 range. Such a
	// completion is outside the window and needs no calendar entry.
	return int64(min(math.Round(work+transfer), float64(s.w.DurationUs+1)))
}

type recoveryWindow struct {
	started          bool
	first, restored  int64
	baseline, active int
}

func (s *simulator) toggle(i int, on bool) bool {
	f := s.opt.Faults[i]
	if f.Probability != nil && *f.Probability == 0 || on && control(f) && !s.hit(f) || !on && !s.faults[i] {
		return false
	}
	s.faults[i] = on
	r := &s.recovery
	if !r.started {
		r.started = true
		r.first, r.baseline = s.now, s.queued
	}
	kind := "fault"
	if on {
		r.active++
		s.result.Unrecovered = true
	} else {
		kind = "restore"
		r.active--
		r.restored = s.now
	}
	detail := f.Type
	if target := cmp.Or(f.Service, f.Pool, f.Label, f.Step, f.Pipeline, f.Storage); target != "" {
		detail += " " + target
	}
	s.record(kind, nil, 0, f.Agent, detail)
	return control(f)
}

// Recovery is measured from the first fault until service is restored and
// the ready backlog returns to its pre-fault level after the last fault.
func (s *simulator) checkRecovery() {
	r, m := s.recovery, &s.result
	if !m.Unrecovered {
		return
	}
	m.RecoveryUs = s.now - r.first
	m.ServiceRecoveryUs = m.RecoveryUs
	if r.active == 0 {
		m.ServiceRecoveryUs = r.restored - r.first
		m.Unrecovered = s.queued > r.baseline || len(s.receipts) > 0
	}
	m.WorkloadRecoveryUs = m.RecoveryUs - m.ServiceRecoveryUs
}

// Recompute effective state only at control boundaries. Fault masks layer
// over the latest complete snapshot, never the state before an earlier fault.
func (s *simulator) syncFleet() error {
	for _, a := range s.roster {
		a.integrate(s.now)
		a.present = false
	}
	for _, spec := range s.fleet.Agents {
		a := s.agents[spec.ID]
		if a == nil {
			a = &simAgent{stats: AgentStats{ID: spec.ID}, lastChange: s.now}
			s.agents[spec.ID] = a
			s.roster = append(s.roster, a)
		}
		a.spec, a.present, a.stats.Pool = spec, true, spec.Pool
	}
	s.down = false
	for i, active := range s.faults {
		f := s.opt.Faults[i]
		if active && f.Type == "outage" && control(f) && (f.Service == "coordinator" || f.Service == "database") {
			s.down = true
		}
	}
	drained := slices.Clone(s.fleet.Drained)
	for _, a := range s.roster {
		crash, disconnect, drain := !a.present, false, false
		for i, active := range s.faults {
			f := s.opt.Faults[i]
			if !active || !control(f) || !matchesAgent(f, a.spec) {
				continue
			}
			switch f.Type {
			case "drain":
				drain = true
			case "disconnect":
				disconnect = true
			case "crash":
				crash = true
			case "outage":
				if f.Service == "network" || f.Service == "" {
					disconnect = true
				}
			}
		}
		if drain || disconnect || crash {
			drained = append(drained, a.spec.ID)
		}
		if err := s.connection(a, crash, disconnect && !crash); err != nil {
			return err
		}
	}
	if err := s.driver.ConfigureFleet(s.fleet.Config, s.fleet.Agents, drained, s.fleet.Paused); err != nil {
		return err
	}
	return s.reconcile()
}

func (s *simulator) connection(a *simAgent, crash, disconnect bool) error {
	if a.crashed == crash && a.detached == disconnect {
		return nil
	}
	a.crashed, a.detached, a.expired = crash, disconnect, false
	a.generation++
	if crash || disconnect {
		// Finishing a flow can unpin multiple scopes in any order. Keep
		// simultaneous losses stable even after those removals.
		slices.SortFunc(a.pins, func(x, y *workspace) int { return cmp.Compare(y.run.number, x.run.number) })
		for i, ws := range a.pins {
			ws.slot = i
		}
		for len(a.pins) > 0 {
			ws := a.pins[len(a.pins)-1]
			s.abort(ws.run, "indeterminate", "mutable workspace lost")
		}
	}
	if crash {
		return s.loseActive(a)
	}
	if disconnect && len(a.active) > 0 {
		s.schedule(&alarm{at: s.now + leaseUs/2, kind: stopDetached, agent: a, id: a.generation})
		s.schedule(&alarm{at: s.now + leaseUs, kind: expireLease, agent: a, id: a.generation})
	}
	return nil
}

func (s *simulator) loseActive(a *simAgent) error {
	for len(a.active) > 0 {
		c := a.active[len(a.active)-1]
		c.sampled = false
		if err := s.stop(c, "interrupted"); err != nil {
			return err
		}
	}
	return nil
}

func (s *simulator) detach(event *alarm) error {
	a := event.agent
	if a.generation != event.id {
		return nil
	}
	if event.kind == stopDetached {
		return s.loseActive(a)
	}
	a.expired = true
	return s.reconcile()
}

func (s *simulator) reconcile() error {
	if !s.down {
		for _, r := range s.commits {
			s.completeRun(r)
		}
		clear(s.commits)
		s.commits = s.commits[:0]
	}
	pending := s.receipts[:0]
	for _, c := range s.receipts {
		if c.lease == nil {
			continue
		}
		// Expiry is irreversible even when the coordinator cannot observe
		// it until after this agent has reconnected.
		if c.agent.expired {
			c.status, c.sampled = "interrupted", false
		}
		if s.down || c.agent.detached && !c.agent.expired {
			pending = append(pending, c)
			continue
		}
		if err := s.receive(c); err != nil {
			return err
		}
	}
	clear(s.receipts[len(pending):])
	s.receipts = pending
	return nil
}
