package main

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"nebula/internal/access"
	"nebula/internal/forecast"
	"nebula/internal/insights"
	"nebula/internal/scheduler"
)

type capacityScan func(context.Context, insights.Query, func(insights.Projection)) error

func (f capacityScan) ScanStats(ctx context.Context, q insights.Query, visit func(insights.Projection)) error {
	return f(ctx, q, visit)
}

func TestCapacityViewsAndDelay(t *testing.T) {
	now := int64(100)
	s := scheduler.New(scheduler.Config{Now: func() time.Time { return time.UnixMicro(now) }})
	c := &coordinator{scheduler: s, live: make(map[string]*running)}
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check(s.Register(scheduler.Agent{ID: "builder", MaxConcurrent: 1, Handlers: []string{"exec"}}))
	open := func(id string) *scheduler.Session {
		check(s.Begin(id, scheduler.Policy{}))
		session, err := s.Open(t.Context(), id, 0)
		check(err)
		t.Cleanup(func() { s.End(id) })
		c.live[id] = &running{ID: id, who: access.Run{Scope: "team/demo", Revision: "new"}}
		return session
	}
	busy := open("busy")
	req := scheduler.Request{Invocation: 1, Attempt: 1, Handler: "exec", Step: "compile"}
	check(busy.Submit([]scheduler.Request{req}))
	leases, err := busy.Take()
	check(err)
	leases[0].Running(t.Context())
	defer leases[0].Release()
	now += 5
	waiting := open("queued")
	batch := make([]scheduler.Request, 12)
	for i := range batch {
		batch[i] = req
		batch[i].Invocation = i + 1
	}
	check(waiting.Submit(batch))
	ctx := t.Context()
	if got := c.queueStarts(ctx, "queued", 12); got != nil {
		t.Fatalf("no profile service: %+v", got)
	}
	scans := 0
	c.forecasts = forecast.New(capacityScan(func(ctx context.Context, q insights.Query, visit func(insights.Projection)) error {
		scans++
		if !c.mu.TryLock() {
			t.Fatal("profile lookup inside coordinator lock")
		}
		c.mu.Unlock()
		if s.ProjectRun("queued") == nil {
			t.Fatal("profile lookup inside scheduler lock")
		}
		if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > capacityBudget {
			t.Fatal("profile lookup has no short deadline")
		}
		if q.Project != "team" || q.Pipeline != "demo" || q.Limit <= 0 {
			t.Fatalf("unexpected scope: %+v", q)
		}
		for i := range 7 {
			revision, us := "new", int64(25)
			if i >= 3 {
				revision, us = "old", 90
			}
			visit(insights.Projection{
				Run: insights.Run{Identity: insights.Identity{Project: q.Project, Pipeline: q.Pipeline, Revision: revision},
					Status: "passed", ID: fmt.Sprint(i), StartedAt: int64(10 - i)},
				Steps: map[string]*insights.Distribution{
					"demo/compile": {Counters: insights.Counters{Passed: 1}, Durations: []int64{us}},
				},
			})
		}
		return nil
	}))
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if starts := c.queueStarts(canceled, "queued", 12); starts != nil {
		t.Fatalf("canceled: %+v", starts)
	}
	if _, got := c.clusterView(ctx, "queues", scheduler.QueuePage{}); got != nil {
		t.Fatal("inventory projected ready work")
	}
	check(s.Pause("default", true))
	if c.queueStarts(ctx, "queued", 12) != nil {
		t.Fatal("paused run was timed")
	}
	check(s.Pause("default", false))
	check(s.Drain("builder", true))
	if c.queueStarts(ctx, "queued", 12) != nil || scans != 0 {
		t.Fatal("queried history for a run without eligible agents")
	}
	check(s.Drain("builder", false))
	if starts := c.queueStarts(ctx, "queued", 12); starts[1].StartUs != 20 || starts[12].StartUs != 295 {
		t.Fatalf("predicted starts: %+v", starts)
	}
	_, agents := c.clusterView(ctx, "agents", scheduler.QueuePage{})
	if agents == nil || agents.NextSlotUs["builder"] != 20 {
		t.Fatalf("slot: %+v", agents)
	}
	page := scheduler.QueuePage{Queue: "default", Limit: 1, SelectedRun: "queued", Invocation: 12, Attempt: 1}
	snap, queue := c.clusterView(ctx, "queues", page)
	if queue == nil || queue.NextStartUs != 20 || queue.DrainUs != 320 || scans != 1 || snap.Total != len(batch) {
		t.Fatalf("backlog with off-page work: %+v, %d scans", queue, scans)
	}
	if len(queue.Starts) != 2 || queue.Starts[0].Invocation != 1 || queue.Starts[1].Invocation != 12 || queue.Starts[1].StartUs != 295 {
		t.Fatalf("expected page and off-page selection only: %+v", queue.Starts)
	}
	// A wide turn must fail closed even if the visible ready page is tiny.
	check(waiting.Submit(make([]scheduler.Request, 10000)))
	if _, got := c.clusterView(ctx, "queues", page); got != nil || c.queueStarts(ctx, "queued", 12) != nil {
		t.Fatal("forecast based on a truncated backlog")
	}
}

func TestCapacityScopeAndFailureBudget(t *testing.T) {
	scans := 0
	c := &coordinator{live: make(map[string]*running), forecasts: forecast.New(capacityScan(
		func(context.Context, insights.Query, func(insights.Projection)) error {
			scans++
			return errors.New("profile unavailable")
		},
	))}
	for i := range 12 {
		id := fmt.Sprint(i)
		c.live[id] = &running{who: access.Run{Scope: "team/" + id}}
	}
	remaining := c.capacityTimes(t.Context(), "")
	for i := range 12 {
		for range 50 {
			if remaining(scheduler.Assignment{Run: fmt.Sprint(i), Step: "compile"}, 0) != 0 {
				t.Fatal("inferred time from missing history")
			}
		}
	}
	if scans != 6 {
		t.Fatalf("got %d scans across failed scopes", scans)
	}
}
