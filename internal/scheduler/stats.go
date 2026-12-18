package scheduler

import "time"

// Stats is the fleet-wide operational view. Active counts outstanding leases
// (including offers); Reservations counts all grants since scheduler creation.
// Resource totals cover currently registered agents, including draining ones.
type Stats struct {
	Runs               int              `json:"runs"`
	ActiveRuns         int              `json:"activeRuns"`
	Active             int              `json:"active"`
	Ready              int              `json:"ready"`
	MaxReady           int              `json:"maxReady"`
	Queues             int              `json:"queues"`
	PausedQueues       int              `json:"pausedQueues"`
	Agents             int              `json:"agents"`
	Slots              int              `json:"slots"` // zero when any agent has no concurrency limit
	DrainingAgents     int              `json:"drainingAgents"`
	OldestReadySeconds float64          `json:"oldestReadySeconds"`
	Capacity           Resources        `json:"capacity"`
	Used               Resources        `json:"used"`
	Reserved           Resources        `json:"reserved"`
	HeldDiskBytes      int64            `json:"heldDiskBytes"`
	Reservations       uint64           `json:"reservations"`
	Blocked            BlockedStats     `json:"blocked"`
	DecisionDuration   DurationSnapshot `json:"decisionDuration"`
}

// BlockedStats partitions ready work by the gate that stopped the last
// scheduling pass. Fleet-wide gates can stop the pass before individual
// constraints are checked. Inspect provides per-request explanations.
type BlockedStats struct {
	NoAgent     int `json:"noAgent"`
	Capacity    int `json:"capacity"`
	QueuePaused int `json:"queuePaused"`
	QueueLimit  int `json:"queueLimit"`
	RunLimit    int `json:"runLimit"`
	Concurrency int `json:"concurrency"`
	Canceled    int `json:"canceled"`
}

func (b *BlockedStats) add(reason string, n int) {
	switch reason {
	case noMatch, noBinding, draining:
		b.NoAgent += n
	case queuePaused:
		b.QueuePaused += n
	case queueLimit:
		b.QueueLimit += n
	case runLimit:
		b.RunLimit += n
	case groupLimit:
		b.Concurrency += n
	case canceled:
		b.Canceled += n
	default:
		b.Capacity += n
	}
}

// Stats takes O(agents + configured queues), independent of run count and
// fan-out. It never visits individual requests or computes placement.
func (s *Scheduler) Stats() Stats {
	s.mu.Lock()
	stats := Stats{
		Runs: len(s.runs), Active: len(s.active), Ready: s.waiting, MaxReady: s.maxReady,
		Queues: len(s.queues), Agents: len(s.agents), Reservations: s.grants, Blocked: s.blocked,
	}
	if len(s.batches) > 0 {
		oldest := time.UnixMicro(s.batches[0].queuedAt)
		stats.OldestReadySeconds = max(0, s.now().Sub(oldest).Seconds())
	}
	for _, q := range s.queues {
		stats.ActiveRuns += q.activeRuns
		if q.paused {
			stats.PausedQueues++
		}
	}
	var unlimited bool
	for _, a := range s.agents {
		unlimited = unlimited || a.MaxConcurrent == 0
		stats.Slots += a.MaxConcurrent
		if a.draining() {
			stats.DrainingAgents++
		}
		stats.Capacity.add(a.Capacity, 1)
		stats.Used.add(a.used, 1)
		stats.Reserved.add(a.Reserved, 1)
		stats.HeldDiskBytes += a.heldDisk
	}
	if unlimited {
		stats.Slots = 0
	}
	s.mu.Unlock()
	stats.DecisionDuration = s.decisionDuration.Snapshot()
	return stats
}
