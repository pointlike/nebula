package scheduler_test

import (
	"context"
	"testing"
	"time"

	"nebula/internal/scheduler"
)

func TestVirtualTimeAndPriorityClasses(t *testing.T) {
	now := time.Unix(1, 0)
	s := scheduler.New(scheduler.Config{Queues: map[string]scheduler.Queue{"bulk": {Weight: 8}}, Now: func() time.Time { return now }})
	idle := open(t, s, "idle", scheduler.Policy{Queue: "bulk", Priority: "idle"})
	normal := open(t, s, "normal", scheduler.Policy{Queue: "bulk", Priority: "normal"})
	critical := open(t, s, "critical", scheduler.Policy{Priority: "critical"})
	check(t, idle.Submit(requests(1)))
	check(t, normal.Submit(requests(1)))
	now = now.Add(24 * time.Hour)
	check(t, critical.Submit(requests(1)))
	check(t, s.Register(scheduler.Agent{ID: "a", Handlers: []string{"build"}, MaxConcurrent: 1}))
	snap := s.Snapshot()
	if snap.Active[0].Run != "critical" || snap.Waiting[0].EffectivePriority != "idle" || snap.Waiting[1].EffectivePriority != "high" {
		t.Fatalf("wrong priority classes: %+v", snap)
	}
	one(t, critical).Release()
	one(t, normal).Release()
	one(t, idle).Release()
}

func TestCompetingHeadsAgeRotateAndChangePriority(t *testing.T) {
	now := time.Unix(100, 0)
	s := scheduler.New(scheduler.Config{Now: func() time.Time { return now }})
	a := open(t, s, "a", scheduler.Policy{})
	b := open(t, s, "b", scheduler.Policy{})
	c := open(t, s, "c", scheduler.Policy{})
	check(t, a.Submit(requests(2)))
	older := requests(2)
	older[0].QueuedAt = now.Add(-30 * time.Second).UnixMicro()
	check(t, b.Submit(older))
	check(t, c.Submit(requests(2)))
	check(t, s.Register(scheduler.Agent{ID: "one", MaxConcurrent: 1, Handlers: []string{"build"}}))

	// Recovered age beats submission order. After the first rotation,
	// raising b's priority must move it ahead of the as-yet unserved c.
	one(t, b).Release()
	first := one(t, a)
	check(t, s.SetPriority("b", "critical"))
	first.Release()
	for _, owner := range []*scheduler.Session{b, c, a, c} {
		one(t, owner).Release()
	}
}

func TestBlockedEquivalentHeadsProtectAndBackfill(t *testing.T) {
	now := time.Unix(100, 0)
	s := scheduler.New(scheduler.Config{Now: func() time.Time { return now }})
	for _, id := range []string{"z", "a"} {
		check(t, s.Register(scheduler.Agent{ID: id, MaxConcurrent: 2, Handlers: []string{"build"}}))
	}
	busy := open(t, s, "busy", scheduler.Policy{})
	check(t, busy.Submit(requests(2)))
	leases, err := busy.Take()
	check(t, err)
	if len(leases) != 2 || leases[0].Agent != "a" || leases[1].Agent != "z" {
		t.Fatalf("expected one lease per agent in ID order, got %+v", leases)
	}
	defer leases[1].Release()

	first := open(t, s, "first", scheduler.Policy{})
	second := open(t, s, "second", scheduler.Policy{})
	batch := requests(2)
	batch[0].Options.Resources.CPUMillis = 2000
	check(t, first.Submit(batch[:1]))
	batch[0].QueuedAt = now.Add(-30 * time.Second).UnixMicro()
	check(t, second.Submit(batch))
	// Both heads are blocked. The older request in the second session
	// collects capacity on a while its smaller sibling can still use z.
	filler := one(t, second)
	defer filler.Release()
	if filler.Invocation != 2 || filler.Agent != "z" || s.Stats().Blocked.Capacity != 2 {
		t.Fatalf("wrong backfill or blocked count: %+v", s.Snapshot())
	}
	leases[0].Release()
	large := one(t, second)
	if large.Invocation != 1 || large.Agent != "a" {
		t.Fatalf("wrong protected grant: %+v", large)
	}
	large.Release()
	one(t, first).Release()
}

func TestPriorityAgainstBackfill(t *testing.T) {
	now := time.Unix(100, 0)
	for _, tc := range []struct {
		priority  string
		recovered bool
		wantBulk  bool
	}{
		{"high", false, false},
		{"normal", false, true}, // equal priority: earlier submission wins
		{"high", true, true},    // recovered backfill has aged to high
	} {
		s := scheduler.New(scheduler.Config{Now: func() time.Time { return now }})
		bulk := open(t, s, "bulk", scheduler.Policy{})
		short := open(t, s, "short", scheduler.Policy{Priority: tc.priority})
		batch := requests(2)
		batch[0].Options.Resources.CPUMillis = 2000
		if tc.recovered {
			batch[1].QueuedAt = now.Add(-30 * time.Second).UnixMicro()
		}
		check(t, bulk.Submit(batch))
		check(t, short.Submit(requests(1)))
		check(t, s.Register(scheduler.Agent{ID: "one", MaxConcurrent: 1, Handlers: []string{"build"}}))
		first, second := short, bulk
		if tc.wantBulk {
			first, second = bulk, short
		}
		one(t, first).Release()
		one(t, second).Release()
		if st := s.Stats(); st.Ready != 1 || st.Blocked.Capacity != 1 {
			t.Fatalf("%+v: wrong blocked counts: %+v", tc, st)
		}
	}
}

func TestBackfillProtectionAgainstHighPriority(t *testing.T) {
	s := scheduler.New(scheduler.Config{Now: func() time.Time { return time.Unix(100, 0) }})
	check(t, s.Register(scheduler.Agent{ID: "two", MaxConcurrent: 2, Handlers: []string{"build"}}))
	busy := open(t, s, "busy", scheduler.Policy{})
	check(t, busy.Submit(requests(1)))
	held := one(t, busy)
	bulk := open(t, s, "bulk", scheduler.Policy{})
	batch := requests(2)
	batch[0].Options.Resources.CPUMillis = 3000 // impossible
	batch[1].Options.Resources.CPUMillis = 2000 // needs both slots
	check(t, bulk.Submit(batch))
	high := open(t, s, "high", scheduler.Policy{Priority: "high"})
	check(t, high.Submit(requests(9)))
	for range 8 {
		one(t, high).Release()
	}
	// The ninth high-priority start must wait for the second bulk ticket.
	held.Release()
	large := one(t, bulk)
	if large.Invocation != 2 {
		t.Fatalf("wrong protected grant: %+v", large)
	}
	large.Release()
	one(t, high).Release()
}

func TestPlacementTiesUsePreferenceThenLocalityThenID(t *testing.T) {
	s := scheduler.New(scheduler.Config{})
	for _, id := range []string{"z", "a", "m"} {
		cpus := 2
		if id == "a" {
			cpus = 1
		}
		check(t, s.Register(scheduler.Agent{ID: id, MaxConcurrent: cpus, Handlers: []string{"build"}}))
	}
	s.Remember("a", "warm")
	s.Remember("z", "warm")
	c := open(t, s, "job", scheduler.Policy{})
	for _, tc := range []struct{ digest, want string }{{"", "m"}, {"warm", "z"}} {
		batch := requests(1)
		batch[0].InputDigest = tc.digest
		batch[0].Options.PreferredCPUMillis = 2000
		check(t, c.Submit(batch))
		l := one(t, c)
		if l.Agent != tc.want {
			t.Fatalf("digest %q: got %s, want %s", tc.digest, l.Agent, tc.want)
		}
		l.Release()
	}
}

func TestEqualWeightsChargeDominantResources(t *testing.T) {
	s := scheduler.New(scheduler.Config{Queues: map[string]scheduler.Queue{"bulk": {Weight: 1}}})
	a := open(t, s, "big", scheduler.Policy{Queue: "bulk"})
	b := open(t, s, "small", scheduler.Policy{})
	big := requests(40)
	for i := range big {
		big[i].Options.Resources.Memory = 400
	}
	check(t, a.Submit(big))
	check(t, b.Submit(requests(40)))
	check(t, s.Register(scheduler.Agent{ID: "agent", MaxConcurrent: 1, Handlers: []string{"build"}, Capacity: scheduler.Resources{CPUMillis: 4000, Memory: 400}}))
	large := 0
	for range 25 {
		if s.Snapshot().Active[0].Run == "big" {
			large++
			one(t, a).Release()
		} else {
			one(t, b).Release()
		}
	}
	if large != 5 {
		t.Fatalf("large assignments: %d; expected equal dominant shares (5 large / 20 small)", large)
	}
}

func TestWorkspaceHoldsOnlyDiskAndLocalityBreaksTies(t *testing.T) {
	s := scheduler.New(scheduler.Config{})
	for _, id := range []string{"a", "b"} {
		check(t, s.Register(scheduler.Agent{ID: id, Handlers: []string{"build"}, Capacity: scheduler.Resources{CPUMillis: 1000, Disk: 100}}))
	}
	s.Remember("b", "tree")
	r := open(t, s, "r", scheduler.Policy{})
	batch := requests(1)
	batch[0].InputDigest = "tree"
	batch[0].Options.Resources.Disk = 80
	check(t, r.Submit(batch))
	l := one(t, r)
	if l.Agent != "b" {
		t.Fatal("did not prefer the warm agent")
	}
	pin := l.Pin()
	l.Release()
	defer pin.Release()
	if used := s.Snapshot().Agents[1].Used; used != (scheduler.Resources{Disk: 80}) {
		t.Fatalf("scope lost disk or held CPU: %+v", used)
	}
	check(t, s.Drain("a", true))
	other := open(t, s, "other", scheduler.Policy{})
	check(t, other.Submit(batch))
	if got := s.Snapshot().Waiting[0].Blocked["b"]; got != "workspace disk reserved" {
		t.Fatal(got)
	}
	batch[0].Affinity = pin
	check(t, r.Submit(batch))
	one(t, r).Release()
	pin.Release()
	one(t, other).Release()
}

func TestCriticalReservationAndConfirmedTermination(t *testing.T) {
	s := scheduler.New(scheduler.Config{PreemptForCritical: true})
	check(t, s.Register(scheduler.Agent{ID: "a", Handlers: []string{"build"}, Capacity: scheduler.Resources{CPUMillis: 2000}, Reserved: scheduler.Resources{CPUMillis: 1000}}))
	regular := open(t, s, "normal", scheduler.Policy{})
	batch := requests(2)
	batch[0].Options.Preemption = "restart"
	check(t, regular.Submit(batch))
	l := one(t, regular)
	ctx, cancel := l.Running(t.Context())
	defer cancel()
	critical := open(t, s, "hot", scheduler.Policy{Priority: "critical"})
	big := requests(1)
	big[0].Options.Resources.CPUMillis = 2000
	check(t, critical.Submit(big))
	if context.Cause(ctx) != scheduler.ErrPreempted {
		t.Fatal("no preemption requested")
	}
	if got := s.Snapshot(); len(got.Active) != 1 || got.Active[0].State != "stopping" || len(got.Waiting) != 2 {
		t.Fatalf("resources reused before termination: %+v", got)
	}
	l.Release()
	one(t, critical).Release()
	next := one(t, regular)
	next.Running(t.Context())
	if s.Preempt("normal") == nil {
		t.Fatal("preempted a non-restartable step")
	}
	next.Release()
}

func TestInterleavedPermitsAllowBackfillAcrossTurns(t *testing.T) {
	s := scheduler.New(scheduler.Config{})
	check(t, s.Register(scheduler.Agent{ID: "a", Handlers: []string{"build"}, MaxConcurrent: 3}))
	c := open(t, s, "r", scheduler.Policy{})
	batch := requests(12)
	for i := range batch {
		batch[i].Options.Concurrency = scheduler.Concurrency{Group: []string{"east", "west"}[i%2], Limit: 1}
	}
	check(t, c.Submit(batch))
	grants, err := c.Take()
	check(t, err)
	if len(grants) != 2 {
		t.Fatalf("expected one slot per group, got %d", len(grants))
	}
	check(t, c.Submit([]scheduler.Request{{Handler: "build", Invocation: 13}}))
	filler := one(t, c)
	if filler.Invocation != 13 {
		t.Fatalf("expected ungrouped work, got %v", filler.Invocation)
	}
	filler.Release()
	for i := 2; i < len(batch); i++ {
		grants[i%2].Release()
		next := one(t, c)
		if next.Invocation != i+1 {
			t.Fatalf("grant %v out of order, expected %v", next.Invocation, i+1)
		}
		grants[i%2] = next
	}
	for _, l := range grants {
		l.Release()
	}
}
