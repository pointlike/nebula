package scheduler_test

import (
	"context"
	"errors"
	"testing"

	"nebula/internal/scheduler"
)

func TestBulkReleaseBalancesFirstGrants(t *testing.T) {
	s := scheduler.New(scheduler.Config{})
	for _, id := range []string{"a", "b"} {
		check(t, s.RegisterDrained(scheduler.Agent{ID: id, MaxConcurrent: 2, Handlers: []string{"build"}}, true))
	}
	c := open(t, s, "queued", scheduler.Policy{})
	check(t, c.Submit(requests(2)))
	s.ApplyGates([]scheduler.Gate{{ID: "a"}, {ID: "offline"}, {ID: "b"}})
	leases, err := c.Take()
	check(t, err)
	if len(leases) != 2 || leases[0].Agent == leases[1].Agent {
		t.Fatal("pool was only partially available on dispatch")
	}
	for _, l := range leases {
		l.Release()
	}
}

func TestMaintenanceContinuesOnlyLiveWorkspaces(t *testing.T) {
	s := scheduler.New(scheduler.Config{})
	check(t, s.Register(scheduler.Agent{ID: "a", MaxConcurrent: 1, Handlers: []string{"*"}, Capacity: scheduler.Resources{Disk: 50}}))
	c := open(t, s, "job", scheduler.Policy{})
	check(t, c.Submit([]scheduler.Request{{Invocation: 1, Handler: "workspace.exec"}}))
	first := one(t, c)
	zero := first.Pin()
	if first.Pin() != zero {
		t.Fatal("pinning one lease twice created two workspaces")
	}
	first.Release()

	// A second workspace already has an offer when maintenance starts.
	second := scheduler.Request{Invocation: 2, Handler: "workspace.exec"}
	second.Options.Resources.Disk = 30
	check(t, c.Submit([]scheduler.Request{second}))
	hot := open(t, s, "critical", scheduler.Policy{Priority: "critical"})
	check(t, hot.Submit(requests(1)))
	check(t, s.Maintenance("a", true))
	if a := s.Agents()[0]; a.Running != 1 || a.Pins != 1 || !a.Maintenance || !a.Draining {
		t.Fatalf("missed offer or zero-byte workspace: %+v", a)
	}
	offered := one(t, c)
	if !offered.Current() {
		t.Fatal("maintenance revoked an existing offer")
	}
	disk := offered.Pin()
	offered.Release()
	if a := s.Agents()[0]; a.Running != 0 || a.Pins != 2 || a.Used.Disk != 30 {
		t.Fatalf("between operations: %+v", a)
	}

	// Backfill behind both a new workspace and a bare agent affinity.
	batch := []scheduler.Request{
		{Invocation: 3, Handler: "workspace.exec"},
		{Invocation: 4, Handler: "workspace.snapshot", Affinity: first.Affinity()},
		{Invocation: 5, Handler: "workspace.snapshot", Affinity: zero},
		{Invocation: 6, Handler: "workspace.exec", Affinity: disk},
	}
	batch[3].Options.Resources.Disk = 50
	check(t, c.Submit(batch))
	snapshot := one(t, c)
	if snapshot.Invocation != 5 || snapshot.Pin() != zero {
		t.Fatal("zero-byte workspace did not retain its pin")
	}
	snapshot.Release()
	zero.Release()
	zero.Release()
	next := one(t, c)
	if next.Invocation != 6 || next.Pin() != disk {
		t.Fatal("second workspace lost its pin")
	}
	next.Release()
	if a := s.Agents()[0]; a.Pins != 1 || a.Used != (scheduler.Resources{Disk: 50}) {
		t.Fatalf("disk growth or duplicate release: %+v", a)
	}
	check(t, c.Submit([]scheduler.Request{{Invocation: 7, Handler: "workspace.exec", Affinity: zero}}))
	check(t, hot.Submit([]scheduler.Request{{Invocation: 2, Handler: "workspace.exec", Affinity: disk}}))
	if snap := s.Snapshot(); len(snap.Active) != 0 || len(snap.Waiting) != 5 {
		t.Fatalf("new work, expired pin or borrowed pin bypassed maintenance: %+v", snap)
	}
	disk.Release()
	disk.Release()
	if a := s.Agents()[0]; a.Pins != 0 || a.Used != (scheduler.Resources{}) {
		t.Fatalf("leaked workspace: %+v", a)
	}
	check(t, s.Maintenance("a", false))
	winner := one(t, hot)
	if winner.Invocation != 1 {
		t.Fatalf("critical work lost its turn: %+v", winner)
	}
	winner.Release()
}

func TestMaintenanceAndHardDrainAreIndependent(t *testing.T) {
	s := scheduler.New(scheduler.Config{})
	check(t, s.Register(scheduler.Agent{ID: "a", MaxConcurrent: 1, Handlers: []string{"build"}}))
	c := open(t, s, "job", scheduler.Policy{})
	check(t, c.Submit(requests(2)))
	l := one(t, c)
	expiring := l.Pin()
	l.Release()
	l = one(t, c)
	pin := l.Pin()
	l.Release()
	at, _, _ := s.Inventory(0)
	check(t, s.Maintenance("a", true))
	at, agents, _ := s.Inventory(at)
	if at == 0 || !agents[0].Maintenance || !agents[0].Draining || agents[0].Pins != 2 || s.Stats().DrainingAgents != 1 {
		t.Fatalf("maintenance inventory: %+v", agents)
	}
	check(t, s.Maintenance("a", true))
	if changed, _, _ := s.Inventory(at); changed != 0 {
		t.Fatal("duplicate maintenance changed inventory")
	}
	check(t, s.Drain("a", true))
	batch := requests(3)
	batch[1].Affinity = expiring
	batch[2].Affinity = pin
	check(t, c.Submit(batch))
	expiring.Release() // Must recheck the hold at placement, not just at Submit.
	check(t, s.Maintenance("a", false))
	if snap := s.Snapshot(); snap.Agents[0].Maintenance || !snap.Agents[0].Draining || len(snap.Active) != 0 || len(snap.Waiting) != 3 {
		t.Fatalf("maintenance overrode hard drain: %+v", snap)
	}
	check(t, s.Maintenance("a", true))
	check(t, s.Drain("a", false))
	continued := one(t, c)
	if continued.Invocation != 3 || s.Stats().DrainingAgents != 1 {
		t.Fatalf("hard drain release overrode maintenance: %+v", s.Snapshot())
	}
	continued.Release()
	pin.Release()
	check(t, s.Maintenance("a", false))
	for range 2 {
		one(t, c).Release()
	}
	if a := s.Agents()[0]; a.Draining || a.Maintenance || a.Pins != 0 {
		t.Fatalf("agent did not resume: %+v", a)
	}
}

func TestMaintenanceReclaimRequiresEligibleContinuation(t *testing.T) {
	s := scheduler.New(scheduler.Config{PreemptForCritical: true})
	check(t, s.Register(scheduler.Agent{ID: "a", MaxConcurrent: 1, Handlers: []string{"build"}}))
	hot := open(t, s, "hot", scheduler.Policy{Priority: "critical"})
	check(t, hot.Submit(requests(1)))
	l := one(t, hot)
	pin := l.Pin()
	defer pin.Release()
	l.Release()

	busy := open(t, s, "busy", scheduler.Policy{})
	work := requests(1)
	work[0].Options.Preemption = "restart"
	check(t, busy.Submit(work))
	victim := one(t, busy)
	ctx, cancel := victim.Running(t.Context())
	defer cancel()
	check(t, s.Maintenance("a", true))
	check(t, s.Register(scheduler.Agent{ID: "b", MaxConcurrent: 1, Handlers: []string{"build"}}))
	check(t, busy.Submit(requests(1)))
	defer one(t, busy).Release() // no free non-draining agents
	check(t, hot.Submit(requests(1)))
	if ctx.Err() != nil {
		t.Fatal("new critical work reclaimed a maintenance agent")
	}
	cont := requests(1)
	cont[0].Affinity = pin
	check(t, hot.Submit(cont))
	if context.Cause(ctx) != scheduler.ErrPreempted || s.Stats().Ready != 2 {
		t.Fatalf("expected reclaim pending confirmed termination: %+v", s.Snapshot())
	}
	victim.Release()
	continuation := one(t, hot)
	if continuation.Agent != "a" || continuation.Pin() != pin {
		t.Fatalf("wrong continuation: %+v", continuation)
	}
	continuation.Release()
}

func TestMaintenanceCancellationAndScopeCleanup(t *testing.T) {
	s := scheduler.New(scheduler.Config{})
	check(t, s.Register(scheduler.Agent{ID: "a", MaxConcurrent: 1, Handlers: []string{"build"}}))
	check(t, s.Begin("job", scheduler.Policy{}))
	defer s.End("job")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c, err := s.Open(ctx, "job", 0)
	check(t, err)
	check(t, c.Submit(requests(1)))
	l := one(t, c)
	pin := l.Pin()
	l.Release()
	check(t, s.Maintenance("a", true))
	batch := requests(2)
	batch[0].Affinity = pin
	check(t, c.Submit(batch))
	cancel()
	c.Close()
	if grants, err := c.Take(); len(grants) != 0 || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled offers: %v, %v", grants, err)
	}
	if a := s.Agents()[0]; a.Running != 0 || a.Pins != 1 || s.Stats().Ready != 0 {
		t.Fatalf("cancellation must return offers but retain the scope until cleanup: %+v", a)
	}
	pin.Release()
	if s.Agents()[0].Pins != 0 {
		t.Fatal("pin survived scope cleanup")
	}
}

func TestMaintenanceDoesNotFollowAgentID(t *testing.T) {
	s := scheduler.New(scheduler.Config{})
	a := scheduler.Agent{ID: "a", MaxConcurrent: 1, Handlers: []string{"build"}}
	check(t, s.Register(a))
	old := open(t, s, "old", scheduler.Policy{})
	check(t, old.Submit(requests(1)))
	l := one(t, old)
	pin := l.Pin()
	check(t, s.Maintenance(a.ID, true))
	cont := requests(1)
	cont[0].Affinity = pin
	check(t, old.Submit(cont))
	s.Remove(a.ID)
	if _, err := old.Take(); err == nil || s.Maintenance(a.ID, true) == nil {
		t.Fatal("disconnected workspace or maintenance gate survived removal")
	}
	fresh := open(t, s, "new", scheduler.Policy{})
	check(t, fresh.Submit(requests(1)))
	check(t, s.Register(a))
	next := one(t, fresh)
	current := next.Pin()
	l.Release()
	pin.Release()
	if err := fresh.Submit(cont); err == nil {
		t.Fatal("replacement adopted a lost workspace")
	}
	if state := s.Agents()[0]; state.Draining || state.Maintenance || state.Running != 1 || state.Pins != 1 {
		t.Fatalf("replacement inherited state: %+v", state)
	}
	next.Release()
	current.Release()
}
