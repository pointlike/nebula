package scheduler_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"nebula/internal/scheduler"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestInventoryTracksChangeTime(t *testing.T) {
	now := int64(10)
	s := scheduler.New(scheduler.Config{Now: func() time.Time { return time.UnixMicro(now) }})
	first, _, _ := s.Inventory(0)
	now = 20
	check(t, s.Register(scheduler.Agent{ID: "builder", MaxConcurrent: 2}))
	now = 30 // a recording worker reads later than the registration
	at, agents, _ := s.Inventory(first)
	if at != 20 || len(agents) != 1 || agents[0].ID != "builder" {
		t.Fatalf("registration at %d: %+v", at, agents)
	}
	check(t, s.Drain("builder", false))
	if next, _, _ := s.Inventory(at); next != 0 {
		t.Fatal("unchanged inventory was recopied")
	}
	s.Remove("builder")
	check(t, s.Pause("default", true))
	if next, live, paused := s.Inventory(at); next <= at || len(live) != 0 || !slices.Equal(paused, []string{"default"}) {
		t.Fatalf("coalesced state: %d %v %v", next, live, paused)
	}
}

func open(t *testing.T, s *scheduler.Scheduler, run string, policy scheduler.Policy) *scheduler.Session {
	t.Helper()
	check(t, s.Begin(run, policy))
	t.Cleanup(func() { s.End(run) })
	c, err := s.Open(t.Context(), run, 0)
	check(t, err)
	t.Cleanup(c.Close)
	return c
}

func requests(count int) []scheduler.Request {
	r := make([]scheduler.Request, count)
	for i := range r {
		r[i] = scheduler.Request{Invocation: i + 1, Attempt: 1, Handler: "build"}
	}
	return r
}

func one(t *testing.T, c *scheduler.Session) *scheduler.Lease {
	t.Helper()
	grants, err := c.Take()
	check(t, err)
	if len(grants) != 1 {
		t.Fatalf("want one grant, got %d", len(grants))
	}
	return grants[0]
}

func TestExpireReservedAndBackdatedTickets(t *testing.T) {
	now := int64(2000)
	s := scheduler.New(scheduler.Config{MaxReady: 128, Now: func() time.Time { return time.UnixMicro(now) }})
	check(t, s.Register(scheduler.Agent{ID: "one", MaxConcurrent: 1, Handlers: []string{"build"}}))
	c := open(t, s, "job", scheduler.Policy{})
	batch := requests(128)
	for i := range batch {
		batch[i].Options = scheduler.Options{
			Concurrency: scheduler.Concurrency{Group: "serial", Limit: 1}, QueueTimeoutMs: 2,
		}
		switch i % 4 {
		case 0:
			// Restored attempts can have older queue timestamps even in
			// the middle of a sequence with identical placement constraints.
			batch[i].QueuedAt = 1000
		case 2:
			batch[i].Options.QueueTimeoutMs = 1
		}
	}
	check(t, c.Submit(batch))
	// Includes the first reservation, which the owner hasn't taken.
	now = 3000
	c.Expire(now)
	first := one(t, c)
	if first.Invocation != 2 {
		t.Fatalf("wrong surviving grant: %d", first.Invocation)
	}
	now = 4000
	c.Expire(now)
	if !first.Current() {
		t.Fatal("expiration took a lease away from its owner")
	}
	first.Release()
	if got := s.Snapshot(); got.Total != 0 || len(got.Active) != 0 {
		t.Fatalf("leaked ready or reserved work: %+v", got)
	}
	// Neither max-ready accounting nor the original group limit survives.
	for i := range batch {
		batch[i].QueuedAt = now
		batch[i].Options.Concurrency.Limit = 2
	}
	check(t, c.Submit(batch))
	one(t, c).Release()
}

func TestQueueShareAndRotation(t *testing.T) {
	s := scheduler.New(scheduler.Config{Queues: map[string]scheduler.Queue{"fast": {Weight: 3}}})
	clients := make(map[string]*scheduler.Session)
	for _, id := range []string{"a", "b", "c"} {
		var p scheduler.Policy
		if id != "c" {
			p.Queue = "fast"
		}
		c := open(t, s, id, p)
		clients[id] = c
		check(t, c.Submit(requests(20)))
	}
	check(t, s.Register(scheduler.Agent{ID: "one", MaxConcurrent: 1, Handlers: []string{"build"}}))
	counts := make(map[string]int)
	last := ""
	for range 24 {
		active := s.Snapshot().Active
		if len(active) != 1 {
			t.Fatalf("one slot: %+v", active)
		}
		id := active[0].Run
		if id != "c" {
			if last == id {
				t.Fatalf("no rotation: %s", id)
			}
			last = id
		}
		counts[id]++
		one(t, clients[id]).Release()
	}
	if counts["a"] != 9 || counts["b"] != 9 || counts["c"] != 6 {
		t.Fatalf("unexpected 3:1 split: %v", counts)
	}
}

func TestReprioritizeAgeAndRunLimit(t *testing.T) {
	s := scheduler.New(scheduler.Config{Queues: map[string]scheduler.Queue{"default": {Weight: 1, MaxConcurrentRuns: 1}}})
	check(t, s.Register(scheduler.Agent{ID: "two", MaxConcurrent: 2, Handlers: []string{"build"}}))
	check(t, s.Pause("default", true))
	low := open(t, s, "low", scheduler.Policy{Priority: "low"})
	high := open(t, s, "high", scheduler.Policy{Priority: "high"})
	old := open(t, s, "old", scheduler.Policy{Priority: "idle"})
	aged := requests(1)
	aged[0].QueuedAt = time.Now().Add(-3 * time.Minute).UnixMicro()
	check(t, old.Submit(aged))
	check(t, high.Submit(requests(1)))
	check(t, low.Submit(requests(1)))
	check(t, s.SetPriority("low", "critical"))
	check(t, s.Pause("default", false))
	snap := s.Snapshot()
	if len(snap.Active) != 1 || snap.Active[0].Run != "low" || snap.Active[0].EffectivePriority != "critical" ||
		snap.Queues[0].ActiveRuns != 1 || snap.Waiting[0].Reason != "queue run limit" || snap.Waiting[0].EffectivePriority != "idle" {
		t.Fatalf("wrong aging or admission: %+v", snap)
	}
	one(t, low).Release()
	one(t, high).Release()
	one(t, old).Release()
}

func TestPlacementCapacityPermitsAndDrain(t *testing.T) {
	s := scheduler.New(scheduler.Config{})
	first := open(t, s, "first", scheduler.Policy{})
	second := open(t, s, "second", scheduler.Policy{})
	target := scheduler.Agent{ID: "x", OS: "linux", Arch: "arm64", Pool: "prod", Labels: []string{"ssd", "gcc"},
		Handlers: []string{"build"}, Capacity: scheduler.Resources{CPUMillis: 1000, Memory: 128, Disk: 32}}
	for i, change := range []func(*scheduler.Agent){
		func(a *scheduler.Agent) { a.OS = "darwin" }, func(a *scheduler.Agent) { a.Arch = "amd64" },
		func(a *scheduler.Agent) { a.Pool = "dev" }, func(a *scheduler.Agent) { a.Labels = []string{"gcc"} },
		func(a *scheduler.Agent) { a.Handlers = []string{"lint"} },
	} {
		a := target
		a.ID = string(rune('a' + i))
		change(&a)
		check(t, s.Register(a))
	}
	req := requests(1)
	req[0].Options = scheduler.Options{
		Requires:    scheduler.Requirements{OS: "linux", Arch: "arm64", Pool: "prod", Labels: []string{"gcc", "ssd"}},
		Resources:   scheduler.Resources{CPUMillis: 500, Memory: 64, Disk: 16},
		Concurrency: scheduler.Concurrency{Group: "deploy", Limit: 1},
	}
	check(t, first.Submit(req))
	if snap := s.Snapshot(); len(snap.Active) != 0 || snap.Waiting[0].Reason != "no matching agent" {
		t.Fatalf("unexpected placement: %+v", snap)
	}
	check(t, s.Register(target))
	a := one(t, first)
	check(t, s.Drain("x", true))
	check(t, second.Submit(req))
	extra := slices.Clone(req)
	extra[0].Invocation = 2
	extra[0].Options.Concurrency = scheduler.Concurrency{}
	check(t, second.Submit(extra))
	if len(s.Snapshot().Active) != 1 {
		t.Fatal("new work on draining agent")
	}
	check(t, s.Drain("x", false))
	b := one(t, second)
	if b.Invocation != 2 || a.Agent != "x" || b.Agent != "x" {
		t.Fatalf("group bypass: %+v %+v", a, b)
	}
	snap := s.Snapshot()
	if snap.Agents[len(snap.Agents)-1].Used != target.Capacity || snap.Waiting[0].Reason != "concurrency group limit" {
		t.Fatalf("accounting: %+v", snap)
	}
	// Snapshot slices must not alias live configuration.
	snap.Waiting[0].Options.Requires.Labels[0] = "changed"
	a.Release()
	a.Release()
	one(t, second).Release()
	b.Release()
	if snap := s.Snapshot(); snap.Agents[len(snap.Agents)-1].Used != (scheduler.Resources{}) {
		t.Fatalf("leaked capacity: %+v", snap)
	}
}

func TestBackfillAndProtectLargeTask(t *testing.T) {
	s := scheduler.New(scheduler.Config{})
	check(t, s.Register(scheduler.Agent{ID: "builder", Capacity: scheduler.Resources{CPUMillis: 2000}, Handlers: []string{"build"}}))
	c := open(t, s, "job", scheduler.Policy{})
	check(t, c.Submit(requests(1)))
	blocker := one(t, c)
	work := requests(24)
	work[0].Options.Resources.CPUMillis = 3000 // impossible; must not block
	work[1].Options.Resources.CPUMillis = 2000 // requires both cores
	check(t, c.Submit(work))
	backfills := 0
	for {
		grants, err := c.Take()
		check(t, err)
		if len(grants) == 0 {
			break
		}
		backfills++
		grants[0].Release()
	}
	if backfills == 0 || backfills == len(work)-2 {
		t.Fatalf("expected bounded backfill, got %d", backfills)
	}
	blocker.Release()
	big := one(t, c)
	if big.Invocation != 2 {
		t.Fatalf("protected work was skipped: %+v", big)
	}
	big.Release()
}

func TestCanceledSessionReleasesUnclaimedWork(t *testing.T) {
	s := scheduler.New(scheduler.Config{MaxReady: 2})
	check(t, s.Register(scheduler.Agent{ID: "x", MaxConcurrent: 1, Handlers: []string{"build"}}))
	check(t, s.Begin("a", scheduler.Policy{}))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	a, err := s.Open(ctx, "a", 1)
	check(t, err)
	if err := a.Submit(requests(3)); !errors.Is(err, scheduler.ErrQueueFull) || len(s.Snapshot().Active) != 0 {
		t.Fatalf("partial admission: %v", err)
	}
	check(t, a.Submit(requests(2)))
	b := open(t, s, "b", scheduler.Policy{})
	check(t, b.Submit(requests(1)))
	cancel()
	select {
	case <-b.Wake():
	case <-time.After(2 * time.Second):
		t.Fatal("cancel failed to release capacity")
	}
	one(t, b).Release()
	if snap := s.Snapshot(); len(snap.Active)+len(snap.Waiting) != 0 {
		t.Fatalf("leak: %+v", snap)
	}
}

func TestAgentReplacementCannotAdoptWorkspace(t *testing.T) {
	s := scheduler.New(scheduler.Config{})
	c := open(t, s, "job", scheduler.Policy{})
	agent := scheduler.Agent{ID: "agent", MaxConcurrent: 1, Handlers: []string{"build"}}
	check(t, s.Register(agent))
	check(t, c.Submit(requests(1)))
	old := one(t, c)
	s.Remove(agent.ID)
	check(t, s.Register(agent))
	pinned := requests(1)
	pinned[0].Affinity = old.Affinity()
	if err := c.Submit(pinned); err == nil {
		t.Fatal("replaced agent acquired lost workspace")
	}
	check(t, c.Submit(requests(1)))
	fresh := one(t, c)
	if old.Current() || !fresh.Current() {
		t.Fatal("old registration still eligible for authorization")
	}
	old.Release()
	if s.Snapshot().Agents[0].Running != 1 {
		t.Fatal("stale release corrupted replacement capacity")
	}
	fresh.Release()
}

func TestEachBudgetConstrainsAdmission(t *testing.T) {
	for name, extra := range map[string]scheduler.Resources{
		"cpu":    {CPUMillis: 501},
		"memory": {CPUMillis: 1, Memory: 51},
		"disk":   {CPUMillis: 1, Disk: 51},
	} {
		t.Run(name, func(t *testing.T) {
			s := scheduler.New(scheduler.Config{})
			check(t, s.Register(scheduler.Agent{ID: "x", Handlers: []string{"build"}, Capacity: scheduler.Resources{CPUMillis: 1000, Memory: 100, Disk: 100}}))
			c := open(t, s, "job", scheduler.Policy{})
			batch := requests(2)
			batch[0].Options.Resources = scheduler.Resources{CPUMillis: 500, Memory: 50, Disk: 50}
			batch[1].Options.Resources = extra
			check(t, c.Submit(batch))
			one(t, c).Release()
			one(t, c).Release()
		})
	}
}
