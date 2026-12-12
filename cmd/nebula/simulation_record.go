package main

import (
	"cmp"
	"context"
	"runtime"
	"time"

	"nebula/internal/history"
	"nebula/internal/scheduler"
	"nebula/internal/simulation"
)

// The insights worker owns sampling, encoding, retention and storage. Producers
// only hand off immutable admission inputs; no step or lease hooks are needed.
type simulationRecorder struct {
	obs        *observation
	config     scheduler.Config
	admissions chan history.SimulationAdmission
	initial    *simulation.FleetChange
	last       int64
	nextPrune  time.Time
}

func newSimulationRecorder(obs *observation, cfg scheduler.Config) *simulationRecorder {
	r := &simulationRecorder{
		obs: obs, config: cfg, admissions: make(chan history.SimulationAdmission, 1024),
	}
	// Enable the inventory clock before accepting submissions.
	r.initial = r.fleet()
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

func (r *simulationRecorder) fleet() *simulation.FleetChange {
	at, states, paused := r.obs.scheduler.Inventory(r.last)
	if at == 0 {
		return nil
	}
	f := simulation.FleetChange{AtUs: at, Config: r.config, Paused: paused, Agents: make([]scheduler.Agent, 0, len(states))}
	for _, a := range states {
		f.Agents = append(f.Agents, a.Agent)
		if a.Draining {
			f.Drained = append(f.Drained, a.ID)
		}
	}
	return &f
}

func (r *simulationRecorder) flush(db *history.Store) {
	now := time.Now()
	f := r.initial
	r.initial = nil
	if f == nil {
		f = r.fleet()
	}
	n := len(r.admissions) // Bound this drain even under continuous submissions.
	if f == nil && n == 0 && now.Before(r.nextPrune) {
		return
	}
	// Coordinator cancellation precedes the final drain. Bound even an
	// in-progress flush separately, still subject to the PostgreSQL fence.
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if f != nil {
		if err := db.RecordSimulationFleet(ctx, *f); err != nil {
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
