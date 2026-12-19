package forecast

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"nebula/internal/engine"
	"nebula/internal/insights"
	"nebula/internal/runs"
	"nebula/internal/scheduler"
)

type profileScan func(context.Context, insights.Query, func(insights.Projection)) error

func (f profileScan) ScanStats(ctx context.Context, q insights.Query, visit func(insights.Projection)) error {
	return f(ctx, q, visit)
}

func profileRows(rows ...insights.Projection) profileScan {
	return func(_ context.Context, _ insights.Query, visit func(insights.Projection)) error {
		for _, row := range rows {
			visit(row)
		}
		return nil
	}
}

func successAt(start, us int64, revision string) insights.Projection {
	return insights.Projection{SingleTurn: true, Run: insights.Run{
		Identity: insights.Identity{Project: "app", Pipeline: "ci", Revision: revision},
		Status:   "passed", StartedAt: start, DurationUs: us,
	}}
}

func mustProfile(t testing.TB, s *Service, id insights.Identity) *Profile {
	t.Helper()
	p, err := s.Profile(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestProfileResidualsAndRevisions(t *testing.T) {
	var rows []insights.Projection
	for i := int64(20); i > 0; i-- {
		r := successAt((i+3)*1000, i*10, "new")
		if i >= 18 {
			r.StartDelayUs = new((i - 18) * 10)
		}
		rows = append(rows, r)
	}
	for i := range 3 {
		r := successAt(int64(3-i)*1000, 900, "old")
		r.StartDelayUs = new(int64(800))
		rows = append(rows, r)
	}
	s := New(profileRows(rows...))
	p := mustProfile(t, s, rows[0].Identity)
	e := p.Run(0)
	if !e.RevisionMatch || e.Samples != 20 || e.TypicalUs != 105 || e.P90Us != 180 || e.P95Us != 190 ||
		e.RemainingUs != 105 || e.Source != "history" || e.Confidence != "high" || p.StartDelayUs() != 10 {
		t.Fatalf("start: %+v; delay=%d", e, p.StartDelayUs())
	}
	for _, test := range []struct {
		elapsed, remaining int64
		slow               bool
	}{
		{-1, 105, false}, {100, 55, false}, {170, 20, false},
		{180, 0, false}, {181, 0, true}, {201, 0, true},
	} {
		got := p.Run(test.elapsed)
		if got.RemainingUs != test.remaining || got.Slow != test.slow || got.TypicalUs != 105 {
			t.Errorf("elapsed %d: %+v", test.elapsed, got)
		}
	}
	r := p.Review()
	if r.PreviousUs != 900 || r.CurrentUs != 105 || r.SuggestedTimeoutUs != 237 {
		t.Fatalf("review: %+v", r)
	}
	id := rows[0].Identity
	id.Revision = "unseen"
	if e := mustProfile(t, s, id).Run(0); e.Samples != 23 || e.RevisionMatch || e.Confidence == "high" {
		t.Fatalf("fallback: %+v", e)
	}
	p = mustProfile(t, New(profileRows(rows[0])), rows[0].Identity)
	if e := p.Run(0); e.TypicalUs != 200 || e.RemainingUs != 0 || !e.RevisionMatch || e.Confidence != "low" {
		t.Fatalf("one sample: %+v", e)
	}
}

func TestProfileReviewExcludesOverlapsAndUsesHistoricalRevision(t *testing.T) {
	// At start 100, a long run is still in flight. Two tied starts at
	// 100 cannot predict one another. Only the earlier 10,20,30 are known.
	rows := []insights.Projection{
		successAt(100, 25, "a"), successAt(100, 45, "b"),
		successAt(90, 900, "a"), successAt(60, 30, "a"),
		successAt(30, 20, "a"), successAt(10, 10, "a"),
	}
	r := mustProfile(t, New(profileRows(rows...)), rows[0].Identity).Review()
	// Predictions: 20 for 900 (error 880), 20 for 25 (5), 20 for 45 (25).
	if r.Tested != 3 || r.Eligible != 6 || r.MedianErrorUs != 25 || r.PreviousUs != 0 || r.CurrentUs != 0 {
		t.Fatalf("review: %+v", r)
	}
}

func TestPlacementFallbackAndTurnBudget(t *testing.T) {
	var history []insights.Projection
	for i := range 12 {
		p := successAt(20000-int64(i)*1000, 900, "r")
		d := &insights.Distribution{
			Counters:  insights.Counters{Count: 1, Passed: 1},
			Placement: insights.Placement{Pool: "render", CPU: 1000, Agent: "fast"},
			Durations: []int64{40}, TailUs: 300,
		}
		if i >= 3 {
			d.Placement.Agent, d.Durations[0], d.TailUs = "slow", 100, 360
		}
		if i >= 6 {
			d.Placement.CPU, d.Durations[0], d.TailUs = 500, 400, 660
		}
		p.Steps = map[string]*insights.Distribution{"ci/work": d}
		history = append(history, p)
	}
	id := history[0].Identity
	profile := mustProfile(t, New(profileRows(history...)), id)
	d := runs.Detail{Trace: engine.Trace{StartedAt: 1, Status: "running", Nodes: []engine.Node{
		{Invocation: engine.Invocation{ID: 1, Kind: "pipeline", Name: "ci"}, Status: "pending"},
		{Invocation: engine.Invocation{ID: 2, Kind: "step", Name: "work", Parent: 1}, Status: "running",
			Timing: &engine.Timing{StartedAt: 100}, Agent: "fast", Options: &scheduler.Options{
				Requires: scheduler.Requirements{Pool: "render"}, Resources: scheduler.Resources{CPUMillis: 1000}}},
	}}}
	// One step fits the budget but the remainder of the run does not.
	forecast := func() *Prediction { return Live(profile, &d, 110, Hints{Deadline: 250}) }
	if p := forecast(); p.RemainingUs != 290 || p.Steps[2].RemainingUs != 30 || p.Steps[2].Samples != 3 || !p.AtRisk {
		t.Fatalf("worker cohort or turn budget: %+v", p)
	}
	d.Nodes[1].Agent = "new"
	if p := forecast(); p.RemainingUs != 320 || p.Steps[2].RemainingUs != 60 || p.Steps[2].Samples != 6 {
		t.Fatalf("pool fallback mixed CPU classes: %+v", p)
	}
	history[0].SingleTurn = false
	profile = mustProfile(t, New(profileRows(history...)), id)
	if p := forecast(); p.AtRisk || profile.Review().SuggestedTimeoutUs != 0 {
		t.Fatalf("charged a durable wait to the execution timeout: %+v", p)
	}
}

func TestProfileScopeOutcomesAndChildren(t *testing.T) {
	base := successAt(100, 90, "r")
	child := func(i engine.ID, name string) insights.Projection {
		p := successAt(101, int64(i), "r")
		p.ID, p.Root = engine.ChildID("parent", i), name
		return p
	}
	rows := []insights.Projection{base, child(1, "lint"), child(2, "build"), child(3, "")}
	for i := range 7 {
		r := successAt(102, 5000, "r")
		switch i {
		case 0:
			r.Project = "other"
		case 1:
			r.Pipeline = "other"
		case 2:
			r.Status = "failed"
		case 3:
			r.Status = "canceled"
		case 4:
			r.SignalWaitUs = 4990
		case 5:
			r.SignalsTimedOut = 1
		case 6:
			r.Steps = map[string]*insights.Distribution{
				"ci/build": {Counters: insights.Counters{Passed: 1}, CacheHits: 1, Durations: []int64{5}},
			}
		}
		rows = append(rows, r)
	}
	standalone, branch := base, child(4, "ci")
	standalone.Project, branch.Project = "", ""
	standalone.DurationUs = 300
	rows = append(rows, standalone, branch)
	s := New(profileRows(rows...))
	root := mustProfile(t, s, base.Identity)
	if e := root.Run(0); e.Samples != 1 || e.TypicalUs != 90 || root.Review().Eligible != 1 || root.Assigned(scheduler.Assignment{Step: "build"}, 0).Samples != 0 {
		t.Fatalf("parent: %+v", e)
	}
	for name, want := range map[string]int64{"lint": 1, "build": 2, "unknown": 0, "": 0} {
		p, err := s.Child(t.Context(), base.Identity, name)
		if err != nil || p.Run(0).TypicalUs != want {
			t.Fatalf("child %q: %+v %v", name, p.Run(0), err)
		}
	}
	if got := mustProfile(t, s, standalone.Identity).Run(0); got.Samples != 1 || got.TypicalUs != 300 {
		t.Fatalf("standalone: %+v", got)
	}
	p, err := s.Child(t.Context(), insights.Identity{Pipeline: "parent"}, "ci")
	if err != nil || p.Run(0).TypicalUs != 4 || p.Review().Eligible != 1 {
		t.Fatalf("standalone child: %+v %v", p.Run(0), err)
	}
}

func TestProfileStepNamesAndWideCalls(t *testing.T) {
	calls := make([]int64, 100000)
	for i := range calls {
		calls[i] = 10
	}
	d := func(us int64) *insights.Distribution {
		return &insights.Distribution{Counters: insights.Counters{Passed: 1}, Durations: []int64{us}}
	}
	r := successAt(100, 1000, "r")
	r.Steps = map[string]*insights.Distribution{
		"ci/a/test": d(1), "ci/b/test": d(2), "ci/ship~1~0": d(3),
		"ci/ci~1a~1test": d(7), "ci/ci~1other": d(8),
		"ci/mixed": {Counters: insights.Counters{Passed: 1, Failed: 1}, Durations: []int64{5, 6}},
		"ci/fan":   {Counters: insights.Counters{Passed: len(calls)}, Durations: calls},
	}
	p := mustProfile(t, New(profileRows(r)), r.Identity)
	for name, want := range map[string]int64{
		"test": 0, "ci/a/test": 7, "ci/other": 8, "ship/~": 3, "mixed": 0, "unknown": 0,
	} {
		if got := p.Assigned(scheduler.Assignment{Step: name}, 0).TypicalUs; got != want {
			t.Errorf("label %s: %d want %d", name, got, want)
		}
	}
	for path, want := range map[string]int64{"ci/a/test": 1, "ci/b/test": 2, "ci/ship~1~0": 3, "ci/other": 0} {
		if got, _ := p.Stage(path, 0, insights.Placement{}); got.TypicalUs != want {
			t.Errorf("path %s: %d want %d", path, got.TypicalUs, want)
		}
	}
	clear(calls) // the profile must not retain the projection's backing array
	e, tail := p.Stage("ci/fan", 0, insights.Placement{})
	if e.TypicalUs != 10 || e.Samples > 4 || e.RemainingUs != 0 || e.Confidence != "low" {
		t.Fatalf("wide calls: %+v", e)
	}
	if tail.Samples != 0 || p.StartDelayUs() != 0 {
		t.Fatal("invented a phase for an old projection")
	}
}

func TestProfileBoundsKeepNewestEvidence(t *testing.T) {
	first := successAt(5000, 20, "v2")
	step := &insights.Distribution{Counters: insights.Counters{Passed: 1}, Durations: []int64{12}}
	first.Steps = map[string]*insights.Distribution{"ci/unit/test": step}
	wide := successAt(4900, 30, "v1")
	wide.Steps = map[string]*insights.Distribution{"ci/integration/test": step}
	for i := range stepLimit {
		wide.Steps[fmt.Sprintf("ci/generated/%d", i)] = step
	}
	rows := []insights.Projection{first, wide}
	for i := range historyLimit {
		rows = append(rows, successAt(4800-int64(i)*50, 40, "v1"))
	}
	p := mustProfile(t, New(profileRows(rows...)), first.Identity)
	if e := p.Run(0); e.Samples != historyLimit || e.RevisionMatch || e.RemainingUs != 40 {
		t.Fatalf("sparse revision fallback: %+v", e)
	}
	e, _ := p.Stage("ci/unit/test", 0, insights.Placement{})
	if e.TypicalUs != 12 || p.Assigned(scheduler.Assignment{Step: "test"}, 0).Samples != 0 || len(p.h.steps) > stepLimit {
		t.Fatalf("lost newest evidence or invented a unique alias (%d names)", len(p.h.steps))
	}
}

func TestProfileCache(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var scans atomic.Int32
		gate := make(chan struct{})
		row := successAt(1, 10, "r")
		s := New(profileScan(func(ctx context.Context, q insights.Query, visit func(insights.Projection)) error {
			if q.Limit <= 0 || q.Limit > historyLimit || !q.ExactProject || q.Project != row.Project || q.To <= 0 {
				t.Errorf("unbounded query: %+v", q)
			}
			if q.Pipeline == row.Pipeline {
				switch scans.Add(1) {
				case 1:
					return errors.New("analytics unavailable")
				case 2:
					<-gate
				}
				visit(row)
			}
			return ctx.Err()
		}))
		if _, err := s.Profile(t.Context(), row.Identity); err == nil {
			t.Fatal("missing scan error")
		}
		for i := range 8 {
			go func() {
				id := row.Identity
				id.Revision = fmt.Sprint(i)
				p, err := s.Profile(t.Context(), id)
				if err != nil || p.Run(0).TypicalUs != 10 {
					t.Errorf("profile %+v %v", p, err)
				}
			}()
		}
		synctest.Wait()
		id := row.Identity
		id.Pipeline = "other"
		mustProfile(t, s, id) // another scope must not wait on the blocked DB
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if _, err := s.Profile(ctx, row.Identity); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("canceled waiter: %v", err)
		}
		close(gate)
		synctest.Wait()
		if _, err := s.Child(t.Context(), row.Identity, "branch"); err != nil || scans.Load() != 2 {
			t.Fatalf("shared scan: %d, %v", scans.Load(), err)
		}
		time.Sleep(cacheTTL)
		mustProfile(t, s, row.Identity)
		if scans.Load() != 3 {
			t.Fatalf("expired entry: %d scans", scans.Load())
		}
		for i := range cacheLimit + 1 {
			id.Pipeline = fmt.Sprint(i)
			mustProfile(t, s, id)
		}
		if len(s.cache) > cacheLimit {
			t.Fatalf("cached %d scopes", len(s.cache))
		}
	})
}

func BenchmarkProfile(b *testing.B) {
	var rows []insights.Projection
	for i := range historyLimit {
		r := successAt(int64(historyLimit-i)*1000, 200+int64(i*17%100), "abc")
		r.Steps = map[string]*insights.Distribution{
			"ci/build": {Counters: insights.Counters{Passed: 1}, Durations: []int64{int64(i*17%100 + 1)}, TailUs: r.DurationUs - 10},
		}
		rows = append(rows, r)
	}
	id := rows[0].Identity
	store := profileRows(rows...)
	s := New(store)
	p := mustProfile(b, s, id)
	b.Run("Cold", func(b *testing.B) {
		for b.Loop() {
			New(store).Profile(b.Context(), id)
		}
	})
	b.Run("CachedRun", func(b *testing.B) {
		for b.Loop() {
			v, _ := s.Profile(b.Context(), id)
			v.Run(100)
		}
	})
	b.Run("StepAndTail", func(b *testing.B) {
		for b.Loop() {
			p.Stage("ci/build", 50, insights.Placement{})
		}
	})
}
