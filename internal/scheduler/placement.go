package scheduler

import (
	"cmp"
	"slices"

	"nebula/internal/binding"
)

const (
	groupLimit = "concurrency group limit"
	noMatch    = "no matching agent"
	noBinding  = "binding unavailable"
	draining   = "matching agent draining"
)

// One hold per mutable workspace, even when disk is unmetered or the
// workspace requests zero bytes. Only growth is charged on later operations.
type diskHold struct {
	owner    *Session
	bytes    int64
	released bool
}

func (t *ticket) need() Resources {
	need := t.Options.Resources
	if d := t.Affinity.held; d != nil {
		need.Disk = max(0, need.Disk-d.bytes)
	}
	return need
}

// Pin transfers the disk reservation to the workspace until scope cleanup.
// The engine pins each authorized operation, reusing the first operation's hold.
func (l *Lease) Pin() Affinity {
	s := l.ticket.owner.s
	s.mu.Lock()
	defer s.mu.Unlock()
	a := &l.ticket.Affinity
	a.runner = l.runner
	if _, active := s.active[l]; !active || s.agents[l.Agent] != l.runner {
		return *a
	}
	if a.held == nil {
		a.held = &diskHold{owner: l.ticket.owner}
		l.runner.pins++
	} else if a.held.released {
		return *a
	}
	a.held.bytes += l.resources.Disk
	l.runner.heldDisk += l.resources.Disk
	l.resources.Disk = 0
	return *a
}

func (a Affinity) Release() {
	if a.held == nil {
		return
	}
	s := a.held.owner.s
	s.mu.Lock()
	defer s.mu.Unlock()
	if a.held.released {
		return
	}
	a.held.released = true
	a.runner.pins--
	a.runner.used.Disk -= a.held.bytes
	a.runner.heldDisk -= a.held.bytes
	a.held.bytes = 0
	s.schedule()
}

// Use dominant resource share in core equivalents for weighted queue service.
// Unmetered dimensions cannot influence ordering.
func (a *runner) charge(r Resources) float64 {
	c := a.Capacity
	share := float64(r.CPUMillis) / float64(c.CPUMillis)
	if c.Memory > 0 {
		share = max(share, float64(r.Memory)/float64(c.Memory))
	}
	if c.Disk > 0 {
		share = max(share, float64(r.Disk)/float64(c.Disk))
	}
	return share * float64(c.CPUMillis) / 1000
}

func (a *Agent) mismatch(handler string, opt *Options) string {
	req := opt.Requires
	switch {
	case !slices.Contains(a.Handlers, handler) && !slices.Contains(a.Handlers, "*"):
		return "handler unavailable"
	case req.Pool != "" && req.Pool != a.Pool:
		return "pool mismatch"
	case req.OS != "" && req.OS != a.OS:
		return "OS mismatch"
	case req.Arch != "" && req.Arch != a.Arch:
		return "architecture mismatch"
	}
	if opt.Environment != nil || a.ContainerOnly {
		if err := a.CheckGrants(handler, opt.Environment); err != nil {
			return err.Error()
		}
		if env := opt.Environment; env != nil && (env.Pin.OS != a.OS || env.Pin.Arch != a.Arch) {
			return "environment platform mismatch"
		}
	}
	for _, label := range req.Labels {
		if !slices.Contains(a.Labels, label) {
			return "missing label: " + label
		}
	}
	if len(opt.Bindings) != 0 && !binding.Matches(a.Bindings, opt.Bindings) {
		return noBinding
	}
	return ""
}

func (a *runner) static(t *ticket) string {
	if !t.owner.run.scope.allows(a) {
		return ErrAccess.Error()
	}
	if t.Affinity.runner != nil && a != t.Affinity.runner {
		return "workspace pinned to " + t.Affinity.runner.ID
	}
	if reason := a.mismatch(t.Handler, &t.Options); reason != "" {
		return reason
	}
	if a.hardDrain || a.maintenance && (t.Affinity.held == nil || t.Affinity.held.released) {
		return draining
	}
	if !a.Capacity.fits(Resources{}, t.Options.Resources) {
		return "request exceeds agent capacity"
	}
	// Holding this agent cannot help if the workspace itself needs another
	// operation here before it can return its retained disk.
	if a.Capacity.Disk > 0 && a.Capacity.Disk-a.heldDisk < t.need().Disk {
		return "workspace disk reserved"
	}
	if t.class() != 2 && !a.fits(t.need()) {
		return "reserved for critical work"
	}
	return ""
}
func (a *runner) fits(r Resources) bool {
	return a.Capacity.fits(a.Reserved, r)
}
func (a *runner) blocked(t *ticket, held *runner) string {
	switch {
	case a == held && t.class() != 2 && t.Affinity.runner == nil:
		return "capacity protected for older work"
	case a.MaxConcurrent > 0 && a.active >= a.MaxConcurrent:
		return "agent concurrency limit"
	case !a.Capacity.fits(a.used, t.need()):
		return "waiting for free resources"
	}
	if t.class() != 2 {
		available := a.Capacity
		available.add(a.Reserved, -1)
		if !available.fits(a.used, t.need()) || a.Reserved.Memory != 0 && available.Memory == 0 && t.need().Memory > 0 ||
			a.Reserved.Disk != 0 && available.Disk == 0 && t.need().Disk > 0 {
			return "reserved for critical work"
		}
	}
	return ""
}

func (a *runner) space() bool {
	return (a.MaxConcurrent == 0 || a.active < a.MaxConcurrent) && a.used.CPUMillis < a.Capacity.CPUMillis
}

func (s *Scheduler) placement(t *ticket, held *runner) (free, feasible *runner, reason string) {
	if g := s.groups[t.Options.Concurrency.Group]; g != nil && g.active >= g.limit {
		return nil, nil, groupLimit
	}
	reason = noMatch
	fleet := s.fleet
	if pin := t.Affinity.runner; pin != nil {
		// Submit validates the registration; Remove closes pinned waiters.
		fleet = []*runner{pin}
	}
	for _, a := range fleet {
		// The first feasible ID determines protection and diagnostics.
		// Later full agents can't affect either or win the placement.
		if feasible != nil && !a.space() {
			continue
		}
		if why := a.static(t); why != "" {
			if feasible == nil {
				switch why {
				case noBinding:
					if reason == noMatch {
						reason = why
					}
				case draining, "request exceeds agent capacity", "workspace disk reserved", "reserved for critical work":
					// Prefer a more specific blocker on an agent with the binding.
					if reason == noMatch || reason == noBinding || why < reason {
						reason = why
					}
				}
			}
			continue
		}
		why := a.blocked(t, held)
		if feasible == nil {
			feasible, reason = a, why
		}
		if why == "" && (free == nil || betterAgent(a, free, t)) {
			free = a
			if a.active == 0 && t.InputDigest == "" && a.Capacity.CPUMillis >= t.Options.PreferredCPUMillis {
				break // idle, meets preference and wins the ID tie
			}
		}
	}
	if free != nil {
		reason = ""
	}
	return
}

func betterAgent(a, b *runner, t *ticket) bool {
	preferred := t.Options.PreferredCPUMillis
	meets := a.Capacity.CPUMillis-a.used.CPUMillis >= preferred
	if meets != (b.Capacity.CPUMillis-b.used.CPUMillis >= preferred) {
		return meets
	}
	_, cachedA := a.recent[t.InputDigest]
	_, cachedB := b.recent[t.InputDigest]
	if cachedA != cachedB {
		return cachedA
	}
	return cmp.Or(cmp.Compare(a.active, b.active), cmp.Compare(a.ID, b.ID)) < 0
}

// Locality is advisory and bounded. A cache miss or eviction is still safe:
// the executor verifies the object or fetches it by digest.
func (s *Scheduler) Remember(id, digest string) {
	if digest == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	a := s.agents[id]
	if a == nil {
		return
	}
	if a.recent == nil {
		a.recent = make(map[string]struct{})
	}
	if _, ok := a.recent[digest]; ok {
		return
	}
	if len(a.order) >= 256 {
		delete(a.recent, a.order[0])
		a.order = a.order[1:]
	}
	a.recent[digest] = struct{}{}
	a.order = append(a.order, digest)
}
