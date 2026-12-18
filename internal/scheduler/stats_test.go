package scheduler_test

import (
	"fmt"
	"testing"
	"time"

	"nebula/internal/scheduler"
)

func TestStatsBackfillAndCancellation(t *testing.T) {
	now := time.Unix(100, 0)
	s := scheduler.New(scheduler.Config{
		Now: func() time.Time { return now }, MaxReady: 10,
		Queues: map[string]scheduler.Queue{"bulk": {}},
	})
	check(t, s.Pause("bulk", true))
	bulk := open(t, s, "paused", scheduler.Policy{Queue: "bulk"})
	paused := requests(2)
	paused[0].QueuedAt = now.Add(-15 * time.Second).UnixMicro()
	paused[1].QueuedAt = now.Add(-20 * time.Second).UnixMicro()
	check(t, bulk.Submit(paused))

	c := open(t, s, "work", scheduler.Policy{})
	batch := requests(3)
	batch[0].Handler = "unavailable"
	batch[0].QueuedAt = now.Add(-10 * time.Second).UnixMicro()
	for i := 1; i < len(batch); i++ {
		batch[i].QueuedAt = now.Add(-50 * time.Second).UnixMicro()
		batch[i].Options.Resources = scheduler.Resources{CPUMillis: 500, Memory: 64, Disk: 20}
	}
	check(t, c.Submit(batch))
	before := s.Stats()
	if before.OldestReadySeconds != 50 || before.Ready != 5 || before.MaxReady != 10 ||
		before.Blocked.NoAgent != 5 || before.Queues != 2 || before.PausedQueues != 1 {
		t.Fatalf("no agents: %+v", before)
	}

	a := scheduler.Agent{
		ID: "agent", MaxConcurrent: 1, Handlers: []string{"build"},
		Capacity: scheduler.Resources{CPUMillis: 2000, Memory: 256, Disk: 64},
		Reserved: scheduler.Resources{CPUMillis: 100, Memory: 16, Disk: 4},
	}
	check(t, s.Register(a))
	first := one(t, c)
	active := s.Stats()
	if active.Runs != 2 || active.ActiveRuns != 1 || active.Active != 1 || active.Ready != 4 ||
		active.Reservations != 1 || active.Agents != 1 || active.Slots != 1 || active.Capacity != a.Capacity ||
		active.Used != batch[1].Options.Resources || active.Reserved != a.Reserved ||
		active.Blocked.Capacity != 4 || active.OldestReadySeconds != 50 {
		t.Fatalf("after backfill: %+v", active)
	}
	pin := first.Pin()
	first.Release()
	one(t, c).Release()
	now = now.Add(time.Second)
	after := s.Stats()
	if after.Ready != 3 || after.OldestReadySeconds != 21 || after.Reservations != 2 ||
		after.Active != 0 || after.ActiveRuns != 0 || after.HeldDiskBytes != 20 ||
		after.Used != (scheduler.Resources{Disk: 20}) ||
		after.Blocked != (scheduler.BlockedStats{QueuePaused: 2, NoAgent: 1}) ||
		after.DecisionDuration.Count <= before.DecisionDuration.Count {
		t.Fatalf("after draining batch: %+v", after)
	}
	bulk.Close()
	check(t, s.Drain(a.ID, true))
	if st := s.Stats(); st.DrainingAgents != 1 || st.OldestReadySeconds != 11 || st.Ready != 1 {
		t.Fatalf("after closing oldest session: %+v", st)
	}
	pin.Release()
	c.Close()
	if st := s.Stats(); st.Ready != 0 || st.OldestReadySeconds != 0 ||
		st.Blocked != (scheduler.BlockedStats{}) || st.HeldDiskBytes != 0 || st.Used != (scheduler.Resources{}) {
		t.Fatalf("leaked ready or reserved work: %+v", st)
	}
}

func TestStatsCountBlockedGroupsAndRuns(t *testing.T) {
	s := scheduler.New(scheduler.Config{Queues: map[string]scheduler.Queue{"limited": {MaxConcurrentRuns: 1}}})
	check(t, s.Register(scheduler.Agent{ID: "agent", MaxConcurrent: 8, Handlers: []string{"build"}}))
	limited := scheduler.Policy{Queue: "limited"}
	check(t, s.Begin("one", limited))
	t.Cleanup(func() { s.End("one") })
	one, err := s.Open(t.Context(), "one", 1)
	check(t, err)
	check(t, one.Submit(requests(3)))
	two := open(t, s, "two", limited)
	check(t, two.Submit(requests(4)))

	other := open(t, s, "three", scheduler.Policy{})
	batch := requests(6)
	for i := range batch {
		batch[i].Options.Concurrency = scheduler.Concurrency{Group: "group", Limit: 1}
	}
	check(t, other.Submit(batch))
	want := scheduler.BlockedStats{RunLimit: 2, QueueLimit: 4, Concurrency: 5}
	if st := s.Stats(); st.Blocked != want || st.Ready != 11 || st.Active != 2 {
		t.Fatalf("blocked fast paths: %+v", st)
	}
	tooLarge := requests(3)
	for i := range tooLarge {
		tooLarge[i].Options.Resources.CPUMillis = 9000
	}
	check(t, other.Submit(tooLarge))
	want.Capacity = 3
	if st := s.Stats(); st.Blocked != want || st.Ready != 14 {
		t.Fatalf("mixed placement groups: %+v", st)
	}
}

func BenchmarkStats(b *testing.B) {
	for _, n := range []int{1, 100000} {
		b.Run(fmt.Sprintf("ready=%d", n), func(b *testing.B) {
			s := scheduler.New(scheduler.Config{})
			if err := s.Begin("r", scheduler.Policy{}); err != nil {
				b.Fatal(err)
			}
			c, err := s.Open(b.Context(), "r", 0)
			if err != nil {
				b.Fatal(err)
			}
			defer c.Close()
			if err := c.Submit(requests(n)); err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			for b.Loop() {
				s.Stats()
			}
		})
	}
}
