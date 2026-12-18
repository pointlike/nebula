package scheduler_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"nebula/internal/scheduler"
)

func scoped(t *testing.T, s *scheduler.Scheduler, id string, policy scheduler.Policy, scope *scheduler.Scope) *scheduler.Session {
	t.Helper()
	check(t, s.BeginScoped(id, policy, scope))
	t.Cleanup(func() { s.End(id) })
	c, err := s.Open(t.Context(), id, 0)
	check(t, err)
	t.Cleanup(c.Close)
	return c
}

func denied(t *testing.T, c *scheduler.Session) {
	t.Helper()
	select {
	case <-c.Wake():
	default:
		t.Fatal("revocation did not wake the session")
	}
	if grants, err := c.Take(); len(grants) != 0 || !errors.Is(err, scheduler.ErrAccess) {
		t.Fatalf("revoked session: got grants %v, error %v", grants, err)
	}
}

func TestScopeAdmissionAndOfflinePlacement(t *testing.T) {
	s := scheduler.New(scheduler.Config{MaxReady: 2})
	scope := &scheduler.Scope{Agents: map[string]string{"builder": "prod"}}
	c := scoped(t, s, "job", scheduler.Policy{}, scope)
	scope.Agents["local"] = "prod" // the run owns an immutable snapshot
	batch := requests(2)
	batch[1].Options.Requires.Pool = "other"
	if err := c.Submit(batch); !errors.Is(err, scheduler.ErrAccess) || s.Stats().Ready != 0 {
		t.Fatalf("forbidden turn: %v, %+v", err, s.Stats())
	}
	batch[1].Options.Requires.Pool = "prod"
	check(t, c.Submit(batch))
	forbidden := requests(1)
	forbidden[0].Options.Requires.Pool = "other"
	if err := c.Submit(forbidden); !errors.Is(err, scheduler.ErrAccess) {
		t.Fatalf("access denial hidden by backpressure: %v", err)
	}
	for _, a := range []scheduler.Agent{
		{ID: "local", Pool: "prod"},
		{ID: "builder", Pool: "other"},
		{ID: "unknown"},
	} {
		a.Handlers = []string{"build"}
		check(t, s.Register(a))
	}
	snap := s.Inspect("job", 0)
	if len(snap.Waiting) != 2 || len(snap.Active) != 0 {
		t.Fatalf("expected to wait for the offline agent: %+v", snap)
	}
	for _, w := range snap.Waiting {
		if w.Reason != "no matching agent" {
			t.Fatalf("unexpected placement reason: %+v", w)
		}
		for _, a := range snap.Agents {
			if w.Blocked[a.ID] != scheduler.ErrAccess.Error() {
				t.Fatalf("agent %q: %+v", a.ID, w)
			}
		}
	}
	s.Remove("builder")
	check(t, s.Register(scheduler.Agent{ID: "builder", Pool: "prod", MaxConcurrent: 1, Handlers: []string{"build"}}))
	for range batch {
		l := one(t, c)
		if l.Agent != "builder" {
			t.Fatalf("unexpected placement on %s", l.Agent)
		}
		l.Release()
	}
}

func TestScopeRevokesBlockedTurnAndReleasesPermits(t *testing.T) {
	s := scheduler.New(scheduler.Config{})
	check(t, s.Pause("default", true))
	c := open(t, s, "job", scheduler.Policy{})
	batch := requests(3)
	batch[2].Options.Requires.Pool = "prod"
	batch[2].Options.Concurrency = scheduler.Concurrency{Group: "deploy", Limit: 1}
	check(t, c.Submit(batch))
	s.SetScope("job", &scheduler.Scope{Agents: map[string]string{"offline": "dev"}})
	denied(t, c)
	if st := s.Stats(); st.Ready != 0 || st.Active != 0 || st.Blocked != (scheduler.BlockedStats{}) {
		t.Fatalf("revocation leaked work: %+v", st)
	}
	release, err := s.RestorePermit(scheduler.Concurrency{Group: "deploy", Limit: 2})
	check(t, err)
	release()
}

func TestScopeEmptyAndRevokedUnclaimedOffer(t *testing.T) {
	s := scheduler.New(scheduler.Config{})
	check(t, s.Register(scheduler.Agent{ID: "a", Pool: "dev", Handlers: []string{"build"}}))
	c := scoped(t, s, "job", scheduler.Policy{}, &scheduler.Scope{})
	if err := c.Submit(requests(1)); !errors.Is(err, scheduler.ErrAccess) {
		t.Fatalf("empty scope: %v", err)
	}
	s.SetScope("job", nil)
	check(t, c.Submit(requests(1)))
	s.SetScope("job", &scheduler.Scope{Agents: map[string]string{}})
	denied(t, c)
	if st := s.Stats(); st.Active != 0 || st.Ready != 0 || st.Reservations != 1 {
		t.Fatalf("unclaimed grant was not released: %+v", st)
	}
}

func TestScopeRechecksOffersAndRetries(t *testing.T) {
	s := scheduler.New(scheduler.Config{})
	for _, id := range []string{"a", "b"} {
		check(t, s.Register(scheduler.Agent{ID: id, Pool: "dev", MaxConcurrent: 1, Handlers: []string{"build"}}))
	}
	s.Remember("a", "warm")
	c := open(t, s, "job", scheduler.Policy{})
	req := requests(1)
	req[0].InputDigest = "warm"
	check(t, c.Submit(req))
	stale := one(t, c)
	stale.Accepted()
	s.SetScope("job", &scheduler.Scope{Agents: map[string]string{"offline": "dev"}})
	if stale.Current() || s.Stats().Active != 1 {
		t.Fatal("revoked offer remained current or returned capacity before release")
	}
	stale.Release()
	check(t, c.Submit(req))
	if st := s.Stats(); st.Ready != 1 || st.Active != 0 {
		t.Fatalf("stale offer retry escaped scope: %+v", st)
	}
	next := &scheduler.Scope{Agents: map[string]string{"b": "dev"}}
	s.SetScope("job", next)
	delete(next.Agents, "b")
	for attempt := 1; attempt <= 2; attempt++ {
		if attempt == 2 {
			req[0].Attempt = attempt
			req[0].Preemptions = 1
			check(t, c.Submit(req))
		}
		l := one(t, c)
		if l.Agent != "b" || !l.Current() {
			t.Fatalf("attempt %d misplaced on %q", attempt, l.Agent)
		}
		l.Release()
	}
}

func TestScopeForbidsPinnedWorkspace(t *testing.T) {
	s := scheduler.New(scheduler.Config{})
	for _, id := range []string{"a", "b"} {
		check(t, s.Register(scheduler.Agent{ID: id, Pool: "prod", Handlers: []string{"build"}}))
	}
	c := open(t, s, "job", scheduler.Policy{})
	req := requests(1)
	req[0].Options.Resources.Disk = 10
	check(t, c.Submit(req))
	l := one(t, c)
	pin := l.Pin()
	defer pin.Release()
	l.Release()
	<-c.Wake()
	req[0].Affinity = pin
	other := &scheduler.Scope{Agents: map[string]string{"b": "prod"}}
	s.SetScope("job", other)
	if err := c.Submit(req); !errors.Is(err, scheduler.ErrAccess) {
		t.Fatalf("forbidden pin: %v", err)
	}
	s.SetScope("job", nil)
	check(t, s.Drain("a", true))
	check(t, c.Submit(req))
	s.SetScope("job", other)
	denied(t, c)
	if st := s.Stats(); st.Ready != 0 || st.Reservations != 1 || st.HeldDiskBytes != 10 {
		t.Fatalf("workspace relocated or released: %+v", st)
	}
}

func TestScopedCriticalReclaim(t *testing.T) {
	s := scheduler.New(scheduler.Config{PreemptForCritical: true})
	busy := open(t, s, "busy", scheduler.Policy{})
	work := requests(1)
	work[0].Options.Preemption = "restart"
	var running []context.Context
	var leases []*scheduler.Lease
	for _, id := range []string{"a", "b"} {
		check(t, s.Register(scheduler.Agent{ID: id, Pool: "prod", MaxConcurrent: 1, Handlers: []string{"build"}}))
		check(t, busy.Submit(work))
		l := one(t, busy)
		ctx, cancel := l.Running(t.Context())
		defer cancel()
		running = append(running, ctx)
		leases = append(leases, l)
	}
	s.Remove("b") // an outstanding lease cannot free capacity on a disconnected registration
	hot := scoped(t, s, "hot", scheduler.Policy{Priority: "critical"}, &scheduler.Scope{Agents: map[string]string{"b": "prod"}})
	check(t, hot.Submit(requests(1)))
	if running[0].Err() != nil || running[1].Err() != nil {
		t.Fatal("offline target preempted unrelated or disconnected work")
	}
	s.SetScope("hot", &scheduler.Scope{Agents: map[string]string{"a": "prod"}})
	if context.Cause(running[0]) != scheduler.ErrPreempted || running[1].Err() != nil {
		t.Fatal("did not reclaim exactly the eligible agent")
	}
	leases[0].Release()
	one(t, hot).Release()
	leases[1].Release()
}

func TestScopeChangesQueueHeadProtection(t *testing.T) {
	now := time.Unix(100, 0)
	s := scheduler.New(scheduler.Config{Now: func() time.Time { return now }})
	for _, id := range []string{"a", "b"} {
		check(t, s.Register(scheduler.Agent{ID: id, Pool: "prod", MaxConcurrent: 2, Handlers: []string{"build"}}))
	}
	a := &scheduler.Scope{Agents: map[string]string{"a": "prod"}}
	b := &scheduler.Scope{Agents: map[string]string{"b": "prod"}}
	high := scheduler.Policy{Priority: "high"}
	first := scoped(t, s, "first", high, a)
	second := scoped(t, s, "second", high, a)
	// Give both runs prior service so a new small request wins unless
	// the selector notices the second head needs to protect b.
	for _, c := range []*scheduler.Session{first, second} {
		check(t, c.Submit(requests(1)))
		one(t, c).Release()
	}
	busy := scoped(t, s, "busy", high, b)
	check(t, busy.Submit(requests(1)))
	defer one(t, busy).Release()
	check(t, s.Pause("default", true))
	big := requests(1)
	big[0].Options.Resources.CPUMillis = 2000
	check(t, first.Submit(big))
	big[0].QueuedAt = now.Add(-time.Minute).UnixMicro()
	check(t, second.Submit(big))
	s.SetScope("second", b)
	small := scoped(t, s, "small", high, b)
	check(t, small.Submit(requests(1)))
	check(t, s.Pause("default", false))

	large := one(t, first)
	snap := s.Inspect("second", 0)
	if large.Agent != "a" || len(snap.Waiting) != 1 || snap.Waiting[0].Reason != "collecting capacity on b" || s.Stats().Ready != 2 {
		t.Fatalf("wrong protection: %+v", s.Snapshot())
	}
	// Only the smaller request is behind protected work. The protected
	// request itself is waiting for the busy lease to release one core.
	for run, want := range map[string]string{"second": "waiting for free resources", "small": "capacity protected for older work"} {
		page := scheduler.QueuePage{Queue: "default", SelectedRun: run, Invocation: 1, Attempt: 1}
		if w := s.InspectCluster(page).Selected; w == nil || w.Blocked["b"] != want {
			t.Fatalf("placement on b for %q: %+v, want %q", run, w, want)
		}
	}
	s.SetScope("second", a) // moving protection must immediately free b
	filler := one(t, small)
	defer filler.Release()
	large.Release()
	l := one(t, second)
	if l.Agent != "a" || filler.Agent != "b" {
		t.Fatalf("misplaced protected or backfill work: %s %s", l.Agent, filler.Agent)
	}
	l.Release()
}
