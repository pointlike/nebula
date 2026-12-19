package forecast_test

import (
	"context"
	"reflect"
	"testing"
	"time"

	"nebula/internal/forecast"
	"nebula/internal/scheduler"
)

func checkCapacity(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func capacitySession(t *testing.T, s *scheduler.Scheduler, id string, policy scheduler.Policy, scope *scheduler.Scope, limit int) *scheduler.Session {
	t.Helper()
	checkCapacity(t, s.BeginScoped(id, policy, scope))
	c, err := s.Open(t.Context(), id, limit)
	checkCapacity(t, err)
	t.Cleanup(func() { s.End(id) })
	return c
}

func capacityRequest(id int, step string) scheduler.Request {
	return scheduler.Request{Invocation: id, Attempt: 1, Step: step, Handler: "exec"}
}

func TestCapacityProjectionUsesRealDispatchAndLeavesLiveLeasesAlone(t *testing.T) {
	now := int64(100)
	s := scheduler.New(scheduler.Config{
		Now:    func() time.Time { return time.UnixMicro(now) },
		Queues: map[string]scheduler.Queue{"deploy": {MaxConcurrentRuns: 1}},
	})
	checkCapacity(t, s.Register(scheduler.Agent{ID: "one", Pool: "ci", Handlers: []string{"exec"}, MaxConcurrent: 2}))
	checkCapacity(t, s.Register(scheduler.Agent{ID: "other", Pool: "ci", Handlers: []string{"exec"}, MaxConcurrent: 2}))
	onlyOne := &scheduler.Scope{Agents: map[string]string{"one": "ci"}}
	busy := capacitySession(t, s, "busy", scheduler.Policy{}, onlyOne, 0)
	group := scheduler.Concurrency{Group: "serial", Limit: 1}
	a, b := capacityRequest(1, "fast"), capacityRequest(2, "slow")
	b.Options.Concurrency = group
	checkCapacity(t, busy.Submit([]scheduler.Request{a, b}))
	leases, err := busy.Take()
	checkCapacity(t, err)
	for _, l := range leases {
		l.Running(t.Context())
		defer l.Release()
	}
	first := capacitySession(t, s, "first", scheduler.Policy{Queue: "deploy"}, onlyOne, 1)
	blocked := capacityRequest(1, "group")
	blocked.Options.Concurrency = group
	checkCapacity(t, first.Submit([]scheduler.Request{blocked, capacityRequest(2, "fill")}))
	last := capacitySession(t, s, "last", scheduler.Policy{Queue: "deploy"}, onlyOne, 0)
	checkCapacity(t, last.Submit([]scheduler.Request{capacityRequest(1, "last")}))
	now += 5
	remaining := func(w scheduler.Assignment, elapsed int64) int64 {
		return map[string]int64{"fast": 10, "slow": 25, "fill": 7, "group": 9, "last": 6}[w.Step] - elapsed
	}
	before := s.Snapshot()
	stats := s.Stats()
	snap, p := s.InspectProjected(scheduler.QueuePage{Queue: "deploy", Limit: 1}, true)
	if len(snap.Waiting) != 1 || snap.Total != 3 {
		t.Fatalf("page: %+v", snap)
	}
	got := forecast.Backlog(t.Context(), p, snap.Queues[1], remaining)
	// At +5 the permit is still in use, so backfill starts. At +12 the
	// concurrent-run cap reopens and the second run uses that same slot.
	want := forecast.Capacity{NextStartUs: 5, DrainUs: 29, Starts: []forecast.Start{
		{Run: "first", Invocation: 2, Attempt: 1, StartUs: 5},
		{Run: "last", Invocation: 1, Attempt: 1, StartUs: 12},
		{Run: "first", Invocation: 1, Attempt: 1, StartUs: 20},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("projected backlog: %+v, want %+v", got, want)
	}
	if got := forecast.QueueStarts(t.Context(), s.ProjectRun("first"), "first", 2, remaining); got[2].StartUs != 5 || got[1].StartUs != 20 {
		t.Fatalf("run start times: %+v", got)
	}
	if !reflect.DeepEqual(before, s.Snapshot()) || !reflect.DeepEqual(stats, s.Stats()) {
		t.Fatal("projection changed live scheduler state")
	}
	if grants, _ := first.Take(); len(grants) != 0 {
		t.Fatalf("projection issued live grants: %+v", grants)
	}
	leases[0].Release()
	grants, err := first.Take()
	checkCapacity(t, err)
	if len(grants) != 1 || grants[0].Invocation != 2 {
		t.Fatalf("live permit or grant order changed: %+v", grants)
	}
	grants[0].Release()
}

func TestCapacityPartialAndUnknown(t *testing.T) {
	s := scheduler.New(scheduler.Config{})
	checkCapacity(t, s.Register(scheduler.Agent{ID: "cpu", Handlers: []string{"exec"}, MaxConcurrent: 1}))
	c := capacitySession(t, s, "build", scheduler.Policy{}, nil, 0)
	blocked := capacityRequest(2, "blocked")
	blocked.Options.Requires.Labels = []string{"gpu"}
	checkCapacity(t, c.Submit([]scheduler.Request{capacityRequest(1, "known"), blocked,
		capacityRequest(3, "unknown"), capacityRequest(4, "later")}))
	leases, err := c.Take()
	checkCapacity(t, err)
	defer leases[0].Release()
	backlog := func(ctx context.Context) forecast.Capacity {
		snap, p := s.InspectProjected(scheduler.QueuePage{Queue: "default"}, true)
		return forecast.Backlog(ctx, p, snap.Queues[0], func(w scheduler.Assignment, _ int64) int64 {
			if w.Step == "unknown" {
				return 0
			}
			return 100
		})
	}
	if got := backlog(t.Context()); got.DrainUs != 0 || got.NextStartUs != 0 {
		t.Fatalf("offered lease was timed: %+v", got)
	}
	leases[0].Running(t.Context())
	got := backlog(t.Context())
	if got.NextStartUs != 100 || got.DrainUs != 0 || len(got.Starts) != 1 || got.Starts[0].Invocation != 3 {
		t.Fatalf("ineligible or untimed work freed a slot: %+v", got)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if got := backlog(ctx); got.NextStartUs != 0 || len(got.Starts) != 0 {
		t.Fatal("forecast past budget")
	}
	checkCapacity(t, s.Drain("cpu", true))
	if got := backlog(t.Context()); got.NextStartUs != 0 || got.DrainUs != 0 {
		t.Fatalf("draining agent accepted work: %+v", got)
	}
	checkCapacity(t, s.Pause("default", true))
	if _, p := s.InspectProjected(scheduler.QueuePage{Queue: "default"}, true); p != nil {
		t.Fatal("paused queue was projected")
	}
}

func TestCapacitySlotsRequireCompleteEvidencePerAgent(t *testing.T) {
	snap := scheduler.Snapshot{At: 50}
	for _, id := range []string{"known", "partial", "draining"} {
		snap.Agents = append(snap.Agents, scheduler.AgentState{Agent: scheduler.Agent{ID: id}, Running: 2, Draining: id == "draining"})
		snap.Active = append(snap.Active,
			scheduler.Work{Agent: id, State: "running", Since: 45, Step: "a"},
			scheduler.Work{Agent: id, State: "running", Since: 40, Step: "b"})
	}
	got := forecast.NextSlots(t.Context(), snap, func(_ scheduler.Assignment, elapsed int64) int64 {
		return 30 - elapsed
	})
	if len(got) != 2 || got["known"] != 20 {
		t.Fatalf("first release: %+v", got)
	}
	snap.Active[3].State = "stopping"
	got = forecast.NextSlots(t.Context(), snap, func(_ scheduler.Assignment, elapsed int64) int64 { return 30 - elapsed })
	if len(got) != 1 || got["known"] != 20 {
		t.Fatalf("incomplete agent estimates: %+v", got)
	}
}
