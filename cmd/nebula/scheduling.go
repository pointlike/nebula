package main

import (
	"slices"

	"nebula/internal/admin"
	"nebula/internal/scheduler"
)

// A lower ceiling or restored remote permits can temporarily leave more
// live runs than slots. Only future admissions wait for the excess to drain.
func (c *coordinator) runSlotsLocked() int {
	return max(0, c.management().Config.Settings.MaxRuns-len(c.live))
}

func (c *coordinator) queueAvailable(name string) bool {
	q, ok := c.management().Config.Queues[name]
	return ok && !q.Archived
}

func (c *coordinator) availableQueues() []string {
	queues := c.management().Config.Queues
	names := make([]string, 0, len(queues))
	for name, q := range queues {
		if !q.Archived {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

func (c *coordinator) schedulerConfig() scheduler.Config {
	return schedulingPolicy(c.management())
}

func schedulingPolicy(state *admin.State) scheduler.Config {
	settings := state.Config.Settings
	cfg := scheduler.Config{
		Queues:             make(map[string]scheduler.Queue, len(state.Config.Queues)),
		MaxReady:           settings.MaxReady,
		PreemptForCritical: *settings.PreemptForCritical,
	}
	// Archiving closes admission only. Already accepted work, including
	// suspended runs and outstanding receipts, still needs its queue.
	for name, q := range state.Config.Queues {
		cfg.Queues[name] = scheduler.Queue{Weight: q.Weight, MaxConcurrentRuns: q.MaxConcurrentRuns}
	}
	return cfg
}

// Called before startup recovery or under c.mu, serialized with admission.
func (c *coordinator) applyScheduling(state *admin.State) {
	cfg := schedulingPolicy(state)
	var recorder *simulationRecorder
	if c.obs != nil {
		recorder = c.obs.simulation
	}
	if recorder != nil {
		// Keep the worker from pairing this change's timestamp with an old policy.
		recorder.mu.Lock()
		defer recorder.mu.Unlock()
	}
	if changed := c.scheduler.Reconfigure(cfg); changed && recorder != nil {
		recorder.recordPolicy(cfg)
	}
	// Raising maxRuns can open slots without a run finishing.
	if len(c.live) < state.Config.Settings.MaxRuns {
		c.notifyWake()
		if c.ledger != nil {
			c.ledger.Catalog.Triggers.Wake()
		}
	}
}
