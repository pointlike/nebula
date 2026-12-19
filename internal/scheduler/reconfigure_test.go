package scheduler_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"nebula/internal/scheduler"
)

func TestReconfigureDrainsOverLimit(t *testing.T) {
	s := scheduler.New(scheduler.Config{})
	check(t, s.Register(scheduler.Agent{ID: "host", Handlers: []string{"build"}, MaxConcurrent: 3}))
	update := func(limit, ready int) {
		s.Reconfigure(scheduler.Config{MaxReady: ready, Queues: map[string]scheduler.Queue{
			"build": {Weight: 2, MaxConcurrentRuns: limit},
		}})
	}
	update(2, 8)
	check(t, s.Pause("build", true))
	policy := scheduler.Policy{Queue: "build"}
	a, b, c := open(t, s, "a", policy), open(t, s, "b", policy), open(t, s, "c", policy)
	for _, session := range []*scheduler.Session{a, b, c} {
		check(t, session.Submit(requests(1)))
	}
	update(1, 1)
	if err := c.Submit(requests(1)); !errors.Is(err, scheduler.ErrQueueFull) {
		t.Fatal("new submission bypassed reduced ready ceiling:", err)
	}
	if st := s.Stats(); st.Ready != 3 || st.Blocked.QueuePaused != 3 || st.MaxReady != 1 {
		t.Fatalf("lost backlog or pause: %+v", st)
	}
	check(t, s.Pause("build", false))
	first := one(t, a)
	first.Running(t.Context())
	update(2, 1) // the extra slot must dispatch without another submission
	second := one(t, b)
	second.Running(t.Context())
	update(1, 1)
	q := s.Snapshot().Queues[0]
	if !first.Current() || !second.Current() || q.Name != "build" || q.ActiveRuns != 2 || q.Running != 2 || q.Waiting != 1 {
		t.Fatalf("lost leases or accounting: %+v", q)
	}
	first.Release()
	if st := s.Stats(); st.ActiveRuns != 1 || st.Blocked.QueueLimit != 1 {
		t.Fatalf("admitted a new run at the limit: %+v", st)
	}
	second.Release()
	one(t, c).Release()
	if st := s.Stats(); st.Active+st.Ready+st.ActiveRuns != 0 || st.Reservations != 3 {
		t.Fatalf("leaked or duplicated work: %+v", st)
	}
}

func TestReconfigureWeightedContention(t *testing.T) {
	now := int64(10)
	s := scheduler.New(scheduler.Config{
		Now:    func() time.Time { return time.UnixMicro(now) },
		Queues: map[string]scheduler.Queue{"bulk": {Weight: 1}},
	})
	bulk := open(t, s, "bulk", scheduler.Policy{Queue: "bulk"})
	other := open(t, s, "other", scheduler.Policy{})
	check(t, bulk.Submit(requests(64)))
	check(t, other.Submit(requests(64)))
	check(t, s.Register(scheduler.Agent{ID: "one", Handlers: []string{"build"}, MaxConcurrent: 1}))
	first := one(t, bulk)
	before, _, _ := s.Inventory(0)
	now = 20
	cfg := scheduler.Config{Queues: map[string]scheduler.Queue{"bulk": {Weight: 4}}}
	s.Reconfigure(cfg)
	if at, _, _ := s.Inventory(before); at != now {
		t.Fatalf("policy change timestamp: %d", at)
	}
	s.Reconfigure(cfg)
	if at, _, _ := s.Inventory(now); at != 0 {
		t.Fatal("unchanged policy triggered an inventory copy")
	}
	first.Release()
	one(t, other).Release() // bulk is still charged for its first grant
	count := 0
	for range 40 {
		grants, err := bulk.Take()
		check(t, err)
		if len(grants) == 1 {
			count++
			grants[0].Release()
		} else {
			one(t, other).Release()
		}
	}
	if count != 32 {
		t.Fatalf("want 4:1 service after the update, got %d:%d", count, 40-count)
	}
}

func TestReconfigureCriticalReclaim(t *testing.T) {
	s := scheduler.New(scheduler.Config{})
	check(t, s.Register(scheduler.Agent{ID: "one", Handlers: []string{"build"}, MaxConcurrent: 1}))
	normal := open(t, s, "normal", scheduler.Policy{})
	batch := requests(1)
	batch[0].Options.Preemption = "restart"
	check(t, normal.Submit(batch))
	active := one(t, normal)
	ctx, stop := active.Running(t.Context())
	defer stop()
	critical := open(t, s, "critical", scheduler.Policy{Priority: "critical"})
	check(t, critical.Submit(requests(1)))
	if ctx.Err() != nil {
		t.Fatal("preempted while disabled")
	}
	s.Reconfigure(scheduler.Config{PreemptForCritical: true})
	if context.Cause(ctx) != scheduler.ErrPreempted || s.Stats().Ready != 1 {
		t.Fatal("expected a reclaim request and no early capacity reuse")
	}
	active.Release()
	one(t, critical).Release()
}

func BenchmarkReconfigureBacklog(b *testing.B) {
	s := scheduler.New(scheduler.Config{})
	if err := s.Register(scheduler.Agent{ID: "host", Handlers: []string{"build"}}); err != nil {
		b.Fatal(err)
	}
	if err := s.Pause("default", true); err != nil {
		b.Fatal(err)
	}
	c := benchmarkSession(b, s, "backlog", "default", 0)
	if err := c.Submit(requests(10000)); err != nil {
		b.Fatal(err)
	}
	cfg := scheduler.Config{Queues: map[string]scheduler.Queue{"default": {Weight: 2}}}
	b.ReportAllocs()
	for b.Loop() {
		s.Reconfigure(cfg)
		cfg.Queues["default"] = scheduler.Queue{Weight: 3 - cfg.Queues["default"].Weight}
	}
	if s.Stats().Ready != 10000 {
		b.Fatal("lost backlog")
	}
}
