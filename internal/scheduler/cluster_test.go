package scheduler_test

import (
	"fmt"
	"math"
	"testing"
	"time"

	"nebula/internal/scheduler"
)

func TestClusterQueuePage(t *testing.T) {
	const now = int64(90_000_000)
	s := scheduler.New(scheduler.Config{
		Now:    func() time.Time { return time.UnixMicro(now) },
		Queues: map[string]scheduler.Queue{"bulk": {Weight: 2}},
	})
	check(t, s.Register(scheduler.Agent{ID: "agent", Handlers: []string{"build"}}))
	check(t, s.Register(scheduler.Agent{ID: "other", Handlers: []string{"publish"}}))
	check(t, s.Pause("default", true))
	check(t, open(t, s, "unrelated", scheduler.Policy{}).Submit(requests(4)))
	submit := func(run string, times ...int64) {
		batch := requests(len(times))
		for i, at := range times {
			batch[i].QueuedAt, batch[i].Step = at, "compile"
			batch[i].Options.Requires.Labels = []string{"gpu"}
		}
		check(t, open(t, s, run, scheduler.Policy{Queue: "bulk"}).Submit(batch))
	}
	// A recovered submission has older timestamps behind newer work.
	submit("a", 50, 20, 20, 40)
	submit("z", 60, 10, 20, 30)
	inventory := s.InspectCluster(scheduler.QueuePage{})
	if inventory.At != now || inventory.Total != 12 || inventory.Waiting == nil || len(inventory.Waiting) != 0 ||
		inventory.Selected != nil || len(inventory.Queues) != 2 || inventory.Queues[0].Waiting != 8 ||
		inventory.Queues[0].OldestAt != 10 || inventory.Queues[1].OldestAt != now || !inventory.Queues[1].Paused {
		t.Fatalf("inventory: %+v", inventory)
	}

	p := scheduler.QueuePage{Queue: "bulk", Offset: 2, Limit: 3, SelectedRun: "a", Invocation: 1, Attempt: 1}
	page := s.InspectCluster(p)
	if page.Total != 8 || len(page.Waiting) != 3 || page.Queues[0] != inventory.Queues[0] || page.Queues[1] != inventory.Queues[1] {
		t.Fatalf("page changed inventory: %+v", page)
	}
	for i, want := range []struct {
		run string
		id  int
		at  int64
	}{{"a", 3, 20}, {"z", 3, 20}, {"z", 4, 30}} {
		w := page.Waiting[i]
		if w.Run != want.run || w.Invocation != want.id || w.QueuedAt != want.at || w.Blocked != nil ||
			w.Reason != "no matching agent" || w.EffectivePriority != "high" || w.Step != "compile" || w.Handler != "build" {
			t.Fatalf("page[%d]: %+v", i, w)
		}
	}
	if w := page.Selected; w == nil || w.Run != "a" || w.Invocation != 1 || w.Step != "compile" || w.QueuedAt != 50 ||
		w.Reason != "no matching agent" || w.Blocked["agent"] != "missing label: gpu" || w.Blocked["other"] != "handler unavailable" {
		t.Fatalf("off-page selection: %+v", w)
	}
	page.Selected.Options.Requires.Labels[0] = "changed"
	legacy := s.Inspect("a", 1)
	if legacy.Total != 4 || legacy.At != 0 || legacy.Queues[0].OldestAt != 0 ||
		legacy.Waiting[0].Step != "" || legacy.Waiting[0].Blocked["agent"] != "missing label: gpu" {
		t.Fatalf("legacy inspect changed: %+v", legacy)
	}
	for _, invalid := range []scheduler.QueuePage{
		{Queue: "bulk", SelectedRun: "unrelated", Invocation: 1, Attempt: 1},
		{Queue: "bulk", SelectedRun: "a", Invocation: 1, Attempt: 2},
		{Queue: "bulk", SelectedRun: "a", Invocation: 1},
		{Queue: "missing", SelectedRun: "a", Invocation: 1, Attempt: 1},
	} {
		if got := s.InspectCluster(invalid); got.Selected != nil {
			t.Fatalf("unexpected selection for %+v: %+v", invalid, got.Selected)
		}
	}
}

func TestClusterLeaseAdmission(t *testing.T) {
	now := int64(100)
	s := scheduler.New(scheduler.Config{Now: func() time.Time { return time.UnixMicro(now) }})
	check(t, s.Register(scheduler.Agent{ID: "agent", MaxConcurrent: 1, Handlers: []string{"build"}}))
	c := open(t, s, "job", scheduler.Policy{})
	batch := requests(3)
	for i := range batch {
		batch[i].QueuedAt = 30
	}
	// Backfill removes a ticket from the middle of a batch.
	batch[0].Handler = "unavailable"
	batch[1].Step, batch[1].Options.Preemption = "link", "restart"
	check(t, c.Submit(batch))
	l := one(t, c)
	defer l.Release()
	p := scheduler.QueuePage{Queue: "default", SelectedRun: "job", Invocation: 2, Attempt: 1}
	assert := func(state string, running, queued, ready int, oldest int64) {
		t.Helper()
		now++
		view := s.InspectCluster(p)
		q := view.Queues[0]
		if view.At != now || view.Selected != nil || view.Total != ready || len(view.Waiting) != ready ||
			q.OldestAt != oldest || q.Running != running || q.Waiting != queued {
			t.Fatalf("%s: %+v", state, view)
		}
		if state != "" {
			if len(view.Active) != 1 || view.Active[0].State != state || view.Active[0].Step != "link" || view.Active[0].Since != 100 {
				t.Fatalf("expected %s: %+v", state, view.Active)
			}
		} else if len(view.Active) != 0 {
			t.Fatalf("unexpected active leases: %+v", view.Active)
		}
		at, counts := s.QueueCounts()
		if at != now || counts[0].Running != running || counts[0].Waiting != queued || counts[0].OldestAt != 0 {
			t.Fatalf("sample during %s: %+v at %d", state, counts, at)
		}
	}
	assert("offered", 0, 3, 2, 30)
	if got := s.InspectCluster(p).Waiting; got[0].Invocation != 1 || got[1].Invocation != 3 || got[1].Reason != "agent concurrency limit" {
		t.Fatalf("backfill: %+v", got)
	}
	l.Accepted()
	assert("accepted", 0, 3, 2, 30)
	// Closing drops ready tickets, but the handed-off lease is still queued.
	c.Close()
	l.Authorized()
	assert("authorized", 0, 1, 0, 30)
	_, cancel := l.Running(t.Context())
	defer cancel()
	assert("running", 1, 0, 0, 0)
	check(t, s.Preempt("job"))
	assert("stopping", 1, 0, 0, 0)
	l.Release()
	assert("", 0, 0, 0, 0)
}

func TestClusterReservationOwnerAndSiblings(t *testing.T) {
	s := scheduler.New(scheduler.Config{})
	check(t, s.Register(scheduler.Agent{ID: "agent", MaxConcurrent: 1, Handlers: []string{"build"}}))
	// Keep a slot open for backfill so the scheduler considers protection.
	check(t, s.Register(scheduler.Agent{ID: "other", Handlers: []string{"test"}}))
	c := open(t, s, "job", scheduler.Policy{})
	batch := requests(3)
	queued := time.Now().Add(-time.Minute).UnixMicro()
	for i := range batch {
		batch[i].QueuedAt = queued
	}
	check(t, c.Submit(batch))
	defer one(t, c).Release()
	legacy := s.Inspect("job", 0)
	page := s.InspectCluster(scheduler.QueuePage{Queue: "default"})
	for _, snap := range []scheduler.Snapshot{legacy, page} {
		if len(snap.Waiting) != 2 || snap.Waiting[0].Reason != "collecting capacity on agent" ||
			snap.Waiting[1].Reason != "capacity protected for older work" {
			t.Fatalf("reservation shared with sibling: %+v", snap.Waiting)
		}
	}
	if legacy.Waiting[0].Blocked["agent"] != "agent concurrency limit" ||
		legacy.Waiting[1].Blocked["agent"] != "capacity protected for older work" {
		t.Fatalf("incorrect agent placement: %+v", legacy.Waiting)
	}
}

func TestClusterRecoveredSelection(t *testing.T) {
	s := scheduler.New(scheduler.Config{})
	check(t, s.Register(scheduler.Agent{ID: "agent", MaxConcurrent: 1, Handlers: []string{"build"}}))
	c := open(t, s, "job", scheduler.Policy{})
	check(t, c.Submit([]scheduler.Request{
		{Invocation: 4, Attempt: 1, Handler: "build", QueuedAt: 10},
		{Invocation: 3, Attempt: 2, Handler: "build", QueuedAt: 30},
		{Invocation: 1, Attempt: 2, Handler: "build", QueuedAt: 30},
		{Invocation: 2, Attempt: 2, Handler: "build", QueuedAt: 30},
	}))
	l := one(t, c)
	defer l.Release()
	p := scheduler.QueuePage{Queue: "default", SelectedRun: "job", Invocation: 1, Attempt: 2}
	got := s.InspectCluster(p)
	if got.Queues[0].OldestAt != 10 || got.Queues[0].Waiting != 4 || got.Total != 3 ||
		got.Selected == nil || got.Selected.Invocation != 1 || got.Selected.Blocked["agent"] != "agent concurrency limit" {
		t.Fatalf("recovered batch behind an offer: %+v", got)
	}
	l.Running(t.Context())
	if q := s.InspectCluster(p).Queues[0]; q.OldestAt != 30 || q.Waiting != 3 || q.Running != 1 {
		t.Fatalf("running ticket still contributes to queue age: %+v", q)
	}
}

func TestClusterPageBounds(t *testing.T) {
	s := scheduler.New(scheduler.Config{})
	check(t, s.Pause("default", true))
	check(t, open(t, s, "wide", scheduler.Policy{}).Submit(requests(10_000)))
	for _, tc := range []struct{ offset, limit, count int }{
		{0, 0, 50}, {-1, -1, 50}, {50, math.MaxInt, 200}, {9998, 50, 2}, {math.MaxInt, 50, 0},
	} {
		snap := s.InspectCluster(scheduler.QueuePage{Queue: "default", Limit: tc.limit, Offset: tc.offset})
		if snap.Total != 10_000 || snap.Waiting == nil || len(snap.Waiting) != tc.count {
			t.Fatalf("%+v: %d of %d", tc, len(snap.Waiting), snap.Total)
		}
		for i, w := range snap.Waiting {
			if w.Invocation != max(tc.offset, 0)+i+1 || w.Reason != "queue paused" || w.Blocked != nil {
				t.Fatalf("%+v [%d]: %+v", tc, i, w)
			}
		}
	}
}

func BenchmarkClusterSnapshot(b *testing.B) {
	s := scheduler.New(scheduler.Config{})
	for i := range 16 {
		if err := s.Register(scheduler.Agent{ID: fmt.Sprint(i), MaxConcurrent: 1, Handlers: []string{"build"}}); err != nil {
			b.Fatal(err)
		}
	}
	c := benchmarkSession(b, s, "wide", "default", 0)
	batch := requests(100_000)
	for i := 1; i < len(batch); i += 2 {
		batch[i].Options.Resources.CPUMillis = 2000
	}
	if err := c.Submit(batch); err != nil {
		b.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		read func()
	}{
		{"legacy200", func() { s.Inspect("", 200) }},
		{"inventory", func() { s.InspectCluster(scheduler.QueuePage{}) }},
		{"page50", func() { s.InspectCluster(scheduler.QueuePage{Queue: "default", Offset: 90_000}) }},
		{"selected", func() {
			s.InspectCluster(scheduler.QueuePage{Queue: "default", SelectedRun: "wide", Invocation: 100_000, Attempt: 1})
		}},
		{"sample", func() { s.QueueCounts() }},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				tc.read()
			}
		})
	}
}

func BenchmarkClusterManyTurns(b *testing.B) {
	s := scheduler.New(scheduler.Config{})
	batch := requests(100_000)
	for i := range batch {
		batch[i].QueuedAt = int64(i + 1)
	}
	if err := benchmarkSession(b, s, "wide", "default", 0).Submit(batch); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		s.InspectCluster(scheduler.QueuePage{Queue: "default", Offset: 90_000})
	}
}
