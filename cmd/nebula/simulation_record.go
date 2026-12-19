package main

import (
	"cmp"
	"context"
	"runtime"
	"sync"
	"time"

	"nebula/internal/history"
	"nebula/internal/scheduler"
	"nebula/internal/simulation"
)

// The insights worker owns encoding, retention and storage. Producers only
// hand off immutable snapshots; no step or lease hooks are needed.
type simulationRecorder struct {
	obs        *observation
	admissions chan history.SimulationAdmission
	last       int64
	nextPrune  time.Time

	mu      sync.Mutex
	config  scheduler.Config
	pending []simulation.FleetChange
}

func newSimulationRecorder(obs *observation, cfg scheduler.Config) *simulationRecorder {
	r := &simulationRecorder{
		obs: obs, admissions: make(chan history.SimulationAdmission, 1024),
	}
	// Enable the inventory clock before accepting submissions.
	r.recordPolicy(cfg)
	return r
}

// The scope constructed for BeginScoped is immutable; later access changes
// build a new scope. Preserve the effective worker default on the original host.
func (r *simulationRecorder) admit(id string, policy scheduler.Policy, jobs int, scope *scheduler.Scope) *history.SimulationAdmission {
	if jobs == 0 {
		jobs = max(2, runtime.GOMAXPROCS(0))
	}
	a := history.SimulationAdmission{Run: id, RunPolicy: simulation.RunPolicy{
		SubmittedUs: time.Now().UnixMicro(), Policy: policy, Parallelism: jobs, Scope: scope,
	}}
	if policy.Queue != "" && policy.Priority != "" {
		r.offer(a)
		return nil
	}
	return &a // wait for the VM to supply any missing root defaults
}

func (r *simulationRecorder) reject() {
	r.offer(history.SimulationAdmission{RunPolicy: simulation.RunPolicy{SubmittedUs: time.Now().UnixMicro()}})
}

func (r *simulationRecorder) offer(a history.SimulationAdmission) {
	if a.Run != "" {
		a.Policy.Queue = cmp.Or(a.Policy.Queue, "default")
		a.Policy.Priority = cmp.Or(a.Policy.Priority, "normal")
		// Avoid pinning arbitrarily large maps in the backlog. Dropping the
		// record is preferable to silently broadening an execution scope.
		if len(a.Policy.Queue) > 1024 || a.Scope != nil && len(a.Scope.Agents) > 1024 {
			r.obs.Dropped.Add(1)
			return
		}
	}
	select {
	case r.admissions <- a:
	default:
		r.obs.Dropped.Add(1)
	}
}

func fleetSnapshot(s *scheduler.Scheduler, cfg scheduler.Config, after int64) simulation.FleetChange {
	at, states, paused := s.Inventory(after)
	f := simulation.FleetChange{AtUs: at, Config: cfg, Paused: paused, Agents: make([]scheduler.Agent, 0, len(states))}
	for _, a := range states {
		f.Agents = append(f.Agents, a.Agent)
		if a.Draining {
			f.Drained = append(f.Drained, a.ID)
		}
	}
	return f
}

// A run may have been submitted between two edits in the same sampling
// interval. Keep those policies separately, bounded even if storage stalls.
// Called before startup or with mu held through scheduler reconfiguration.
func (r *simulationRecorder) recordPolicy(cfg scheduler.Config) {
	r.config = cfg
	if len(r.pending) == 8 {
		// Prefer the latest snapshot on overflow, preserving the initial one.
		r.pending = r.pending[:len(r.pending)-1]
		r.obs.Dropped.Add(1)
	}
	r.pending = append(r.pending, fleetSnapshot(r.obs.scheduler, cfg, 0))
}

func (r *simulationRecorder) fleetChanges() []simulation.FleetChange {
	r.mu.Lock()
	defer r.mu.Unlock()
	changes := r.pending
	r.pending = nil
	after := r.last
	if len(changes) > 0 {
		after = changes[len(changes)-1].AtUs
	}
	if f := fleetSnapshot(r.obs.scheduler, r.config, after); f.AtUs != 0 {
		changes = append(changes, f)
	}
	return changes
}

func (r *simulationRecorder) flush(db *history.Store) {
	now := time.Now()
	changes := r.fleetChanges()
	n := len(r.admissions) // Bound this drain even under continuous submissions.
	if len(changes) == 0 && n == 0 && now.Before(r.nextPrune) {
		return
	}
	// Coordinator cancellation precedes the final drain. Bound even an
	// in-progress flush separately, still subject to the PostgreSQL fence.
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	for _, f := range changes {
		if err := db.RecordSimulationFleet(ctx, f); err != nil {
			r.obs.Dropped.Add(1)
		} else {
			r.last = f.AtUs
		}
	}
	for n > 0 {
		batch := make([]history.SimulationAdmission, min(n, 128))
		for i := range batch {
			batch[i] = <-r.admissions
		}
		if err := db.RecordSimulationAdmissions(ctx, batch); err != nil {
			r.obs.Dropped.Add(uint64(len(batch)))
		}
		n -= len(batch)
	}
	if !now.Before(r.nextPrune) {
		more, err := db.PruneSimulation(ctx, now.Add(-30*24*time.Hour).UnixMicro())
		switch {
		case err != nil:
			r.obs.Dropped.Add(1)
			r.nextPrune = now.Add(time.Minute)
		case !more:
			r.nextPrune = now.Add(time.Hour)
		}
	}
}
