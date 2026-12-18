package scheduler_test

import (
	"fmt"
	"maps"
	"testing"
	"time"

	"nebula/internal/scheduler"
)

func checkActivity(t *testing.T, s *scheduler.Scheduler, want scheduler.Activity) {
	t.Helper()
	got := s.Activities([]string{"job"})
	if a, ok := got["job"]; !ok || a != want {
		t.Fatalf("activity: got %+v, want %+v", got, want)
	}
}

func TestActivitiesLeaseLifecycle(t *testing.T) {
	s := scheduler.New(scheduler.Config{})
	check(t, s.Register(scheduler.Agent{ID: "builder", MaxConcurrent: 2, Handlers: []string{"build"}}))
	c := open(t, s, "job", scheduler.Policy{})
	batch := requests(2)
	batch[0].QueuedAt, batch[1].QueuedAt = 20, 10
	batch[0].Options.Preemption = "restart"
	check(t, c.Submit(batch))
	pending := scheduler.Activity{Queued: 2, Reason: "dispatching", Since: 10}
	checkActivity(t, s, pending)
	leases, err := c.Take()
	check(t, err)
	if len(leases) != 2 {
		t.Fatalf("got %d leases", len(leases))
	}
	first, second := leases[0], leases[1]
	first.Accepted()
	checkActivity(t, s, pending)
	first.Authorized()
	checkActivity(t, s, pending)

	_, cancel := first.Running(t.Context())
	defer cancel()
	check(t, c.Submit(requests(1)))
	running := scheduler.Activity{Started: true, Executing: 1, Queued: 2}
	checkActivity(t, s, running)
	if q := s.Snapshot().Queues[0]; q.Running != running.Executing || q.Waiting != running.Queued {
		t.Fatalf("queue and run disagree: %+v", q)
	}
	check(t, s.Preempt("job"))
	checkActivity(t, s, running) // stopping still owns capacity
	second.Running(t.Context())
	checkActivity(t, s, scheduler.Activity{Started: true, Executing: 2, Queued: 1})
	c.Close()
	checkActivity(t, s, scheduler.Activity{Started: true, Executing: 2})
	first.Release()
	second.Release()
	checkActivity(t, s, scheduler.Activity{Started: true})
}

func TestActivitiesIgnoreOldRegistration(t *testing.T) {
	s := scheduler.New(scheduler.Config{})
	check(t, s.Register(scheduler.Agent{ID: "builder", MaxConcurrent: 2, Handlers: []string{"build"}}))
	old := open(t, s, "job", scheduler.Policy{})
	check(t, old.Submit(requests(1)))
	l := one(t, old)
	defer l.Release()
	l.Running(t.Context())
	s.End("job")

	fresh := open(t, s, "job", scheduler.Policy{})
	batch := requests(1)
	batch[0].QueuedAt = 42
	check(t, fresh.Submit(batch))
	checkActivity(t, s, scheduler.Activity{Queued: 1, Since: 42, Reason: "dispatching"})
}

func TestActivitiesContention(t *testing.T) {
	s := scheduler.New(scheduler.Config{
		Now:    func() time.Time { return time.UnixMicro(100) },
		Queues: map[string]scheduler.Queue{"limited": {MaxConcurrentRuns: 1}},
	})
	check(t, s.Register(scheduler.Agent{ID: "private-agent", MaxConcurrent: 1, Handlers: []string{"build"}}))
	limited := scheduler.Policy{Queue: "limited"}
	check(t, s.Begin("owner", limited))
	t.Cleanup(func() { s.End("owner") })
	owner, err := s.Open(t.Context(), "owner", 1)
	check(t, err)
	batch := requests(2)
	batch[0].Options.Concurrency = scheduler.Concurrency{Group: "private-group", Limit: 1}
	batch[0].QueuedAt = 50
	check(t, owner.Submit(batch))
	check(t, open(t, s, "queue", limited).Submit(requests(2)))
	check(t, open(t, s, "group", scheduler.Policy{}).Submit(batch[:1]))
	check(t, open(t, s, "busy", scheduler.Policy{}).Submit(requests(1)))
	check(t, s.Begin("idle", scheduler.Policy{}))
	check(t, s.Begin("other", scheduler.Policy{}))

	// Even when a full fleet short-circuits scheduling, report the specific
	// gate for each run. Include registered runs before Open, once per ID.
	ids := []string{"owner", "queue", "group", "busy", "idle", "missing", "owner"}
	want := map[string]scheduler.Activity{
		"owner": {Queued: 2, Reason: "run_limit", Since: 50},
		"queue": {Queued: 2, Reason: "queue_limit", Since: 100},
		"group": {Queued: 1, Reason: "concurrency", Since: 50},
		"busy":  {Queued: 1, Reason: "capacity", Since: 100},
		"idle":  {},
	}
	if got := s.Activities(ids); !maps.Equal(got, want) {
		t.Fatalf("activities: got %+v, want %+v", got, want)
	}
	check(t, s.Pause("limited", true))
	if got := s.Activities(ids); got["queue"].Reason != "queue_paused" || got["owner"].Reason != "queue_paused" {
		t.Fatalf("paused: %+v", got)
	}
}

func TestActivitiesPlacementAndReplay(t *testing.T) {
	s := scheduler.New(scheduler.Config{})
	c := open(t, s, "job", scheduler.Policy{})
	c.MarkStarted()
	batch := requests(1)
	batch[0].QueuedAt = 42
	batch[0].Options.Requires.Labels = []string{"private-label"}
	batch[0].Options.Resources.CPUMillis = 2000
	check(t, c.Submit(batch))
	want := scheduler.Activity{Started: true, Queued: 1, Since: 42, Reason: "no_agent"}
	a := scheduler.Agent{ID: "a", MaxConcurrent: 1, Handlers: []string{"build"}}
	check(t, s.Register(a))
	checkActivity(t, s, want)
	a.ID, a.Labels = "private-agent", batch[0].Options.Requires.Labels
	check(t, s.RegisterDrained(a, true))
	want.Reason = "draining"
	checkActivity(t, s, want)
	check(t, s.Drain(a.ID, false))
	want.Reason = "resources"
	checkActivity(t, s, want)
	c.Close()
	checkActivity(t, s, scheduler.Activity{Started: true})
	s.End("job")
	if got := s.Activities([]string{"job"}); len(got) != 0 {
		t.Fatalf("ended run: %+v", got)
	}
	check(t, s.Begin("job", scheduler.Policy{}))
	checkActivity(t, s, scheduler.Activity{})
}

func BenchmarkActivities(b *testing.B) {
	for _, tc := range []struct{ runs, fanout int }{{2, 1}, {2, 100000}, {50, 1}} {
		b.Run(fmt.Sprintf("runs=%d/fanout=%d", tc.runs, tc.fanout), func(b *testing.B) {
			s := scheduler.New(scheduler.Config{})
			if err := s.Register(scheduler.Agent{ID: "worker", MaxConcurrent: 1, Handlers: []string{"build"}}); err != nil {
				b.Fatal(err)
			}
			busy := benchmarkSession(b, s, "busy", "default", 0)
			if err := busy.Submit(requests(1)); err != nil {
				b.Fatal(err)
			}
			leases, err := busy.Take()
			if err != nil || len(leases) != 1 {
				b.Fatalf("expected one lease: %v, %v", leases, err)
			}
			leases[0].Running(b.Context())
			b.Cleanup(leases[0].Release)
			batch := requests(tc.fanout)
			// Ensure a walk of equivalent sibling groups would still be linear.
			for i := 1; i < len(batch); i += 2 {
				batch[i].Options.Resources.CPUMillis = 500
			}
			ids := make([]string, tc.runs)
			ids[0] = "busy"
			for i := 1; i < len(ids); i++ {
				ids[i] = fmt.Sprintf("waiting-%d", i)
				if err := benchmarkSession(b, s, ids[i], "default", 0).Submit(batch); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportAllocs()
			for b.Loop() {
				s.Activities(ids)
			}
		})
	}
}
