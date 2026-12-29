package insights

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"nebula/internal/engine"
	"nebula/internal/resource"
	"nebula/internal/scheduler"
)

// Only the projection cursor is available. Additional event or identity
// reads would fail, including for the preceding interval.
type projectionStore struct {
	Store
	rows  []Projection
	scans []Query
}

func (s *projectionStore) ScanStats(ctx context.Context, q Query, visit func(Projection)) error {
	s.scans = append(s.scans, q)
	for _, p := range s.rows {
		if err := ctx.Err(); err != nil {
			return err
		}
		if p.StartedAt >= q.From && p.StartedAt < q.To &&
			(q.Project == "" || q.Project == p.Project) && (q.Pipeline == "" || q.Pipeline == p.Pipeline) {
			visit(p)
		}
	}
	return nil
}

func TestExploreIntervals(t *testing.T) {
	s := &projectionStore{}
	for _, at := range []int64{600, 599, 310, 309, 300, 299, 0} {
		s.rows = append(s.rows, Projection{Run: Run{
			ID: fmt.Sprint(at), Identity: Identity{Project: "p", Pipeline: "job"},
			StartedAt: at, DurationUs: at, Status: "passed",
		}})
	}
	// A step present only before the selection cannot appear in the ranking.
	s.rows[5].Steps = map[string]*Distribution{"old": {Counters: Counters{Count: 2}}}
	svc := Service{Store: s}
	q := Query{From: 300, To: 600, Project: "p", Pipeline: "job"}
	got, err := svc.Explore(t.Context(), q, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.scans) != 1 || s.scans[0] != (Query{To: 600, StepsFrom: 300, Project: "p", Pipeline: "job"}) {
		t.Fatalf("scan: %+v", s.scans)
	}
	if got.From != q.From || got.To != q.To || got.Totals.Count != 4 || got.Totals.P50Us != 309 ||
		got.Previous == nil || got.Previous.Count != 2 || got.Previous.P50Us != 0 || got.Previous.P95Us != 299 ||
		got.StepCount != 0 || len(got.Recent) != 4 || got.Recent[3].ID != "300" {
		t.Fatalf("selection: %+v previous: %+v", got.Totals, got.Previous)
	}
	if len(got.Series) != 30 || got.Series[0].At != 300 || got.Series[0].Count != 2 ||
		got.Series[1].At != 310 || got.Series[1].Count != 1 || got.Series[29].Count != 1 {
		t.Fatalf("buckets: %+v", got.Series)
	}
	if len(got.PreviousSeries) != len(got.Series) || got.PreviousSeries[0].Count != 1 ||
		got.PreviousSeries[29].Count != 1 || got.Pipelines[0].Previous.Count != 2 {
		t.Fatalf("previous: %+v", got.PreviousSeries)
	}
	for i, b := range got.PreviousSeries {
		if b.At != got.Series[i].At-300 {
			t.Fatalf("misaligned bucket %d: %d", i, b.At)
		}
	}
	for _, tc := range []struct {
		q        Query
		previous bool
	}{{q, false}, {Query{From: 299, To: 600}, true}} {
		report, err := svc.Explore(t.Context(), tc.q, tc.previous)
		if err != nil || report.Previous != nil || report.PreviousSeries != nil ||
			report.Pipelines[0].Previous != nil || s.scans[len(s.scans)-1] != tc.q {
			t.Fatalf("unexpected previous: %+v %v", report.Previous, err)
		}
	}
	week := (7 * 24 * time.Hour).Microseconds()
	empty, err := svc.Explore(t.Context(), Query{From: week, To: 2 * week, Project: "other"}, true)
	if err != nil || len(empty.Series) != 28 || empty.Series[1].At != week+week/28 ||
		empty.Previous == nil || empty.Previous.Count != 0 || empty.PipelineCount != 0 || empty.Findings == nil {
		t.Fatalf("empty selection: %+v %v", empty.Previous, err)
	}
	if _, err := svc.Explore(t.Context(), Query{From: 10, To: 10}, true); !errors.Is(err, ErrInvalidRange) {
		t.Fatalf("invalid range: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := svc.Explore(ctx, q, true); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled scan: %v", err)
	}
}

func TestExploreTwoWeeksUsesAlignedDays(t *testing.T) {
	day := (24 * time.Hour).Microseconds()
	s := &projectionStore{rows: []Projection{
		{Run: Run{StartedAt: 27 * day, Status: "passed"}},
		{Run: Run{StartedAt: 13 * day, Status: "failed"}},
	}}
	report, err := (Service{Store: s}).Explore(t.Context(), Query{From: 14 * day, To: 28 * day}, true)
	if err != nil || len(report.Series) != 14 || len(report.PreviousSeries) != 14 ||
		report.Series[13].Passed != 1 || report.PreviousSeries[13].Failed != 1 {
		t.Fatalf("daily series: %v, %v (%v)", report.Series, report.PreviousSeries, err)
	}
}

func TestExplorePreviousRowsUseOnlyRunData(t *testing.T) {
	// Match ScanStats decoding only the embedded Run for old rows.
	var prior Projection
	if err := json.Unmarshal([]byte(`{"project":"a","pipeline":"ci","status":"passed","startedAt":99,
		"retries":2,"metrics":{"hits":1,"misses":2,"retryUs":10,"queueUs":0},"steps":{"old":{}}}`), &prior.Run); err != nil {
		t.Fatal(err)
	}
	s := &projectionStore{rows: []Projection{
		{Run: Run{Identity: prior.Identity, StartedAt: 110, Status: "passed"},
			Steps: map[string]*Distribution{"build": {Counters: Counters{Count: 1}}}},
		{Run: Run{Identity: Identity{Project: "b", Pipeline: "ci"}, StartedAt: 100, Status: "passed"}},
		prior,
		{Run: Run{Identity: Identity{Project: "other", Pipeline: "ci"}, StartedAt: 1, Status: "failed"}},
	}}
	r, err := (Service{Store: s}).Explore(t.Context(), Query{From: 100, To: 200}, true)
	if err != nil || len(s.scans) != 1 || s.scans[0].StepsFrom != 100 || r.Previous.Count != 2 ||
		r.PipelineCount != 2 || r.Pipelines[1].Previous != nil || r.StepCount != 1 || r.Steps[0].Previous != nil {
		t.Fatalf("preceding rows: %+v %v", r, err)
	}
	for _, stats := range []*Stats{r.Pipelines[0].Previous, &r.PreviousSeries[len(r.Series)-1].Stats} {
		if stats == nil || stats.Count != 1 || *stats.CacheHits != 1 || *stats.CacheMisses != 2 ||
			*stats.RetryTimeUs != 10 || *stats.P95QueueUs != 0 || *stats.FirstPassRate != 0 {
			t.Fatalf("previous metrics: %+v", stats)
		}
	}
}

func TestExploreMeasuredCallsAndLegacyProjection(t *testing.T) {
	var old Projection
	if err := json.Unmarshal([]byte(`{"project":"a","pipeline":"ci","status":"passed","id":"old",
		"startedAt":1,"steps":{"test":{"count":1,"passed":1,"durations":[0]}}}`), &old); err != nil {
		t.Fatal(err)
	}
	run := func(id, project string, at int64, status string) Run {
		return Run{ID: id, Identity: Identity{Project: project, Pipeline: "ci"}, StartedAt: at, Status: status}
	}
	s := &projectionStore{rows: []Projection{
		project(Analysis{Run: run("new", "a", 3, "failed"), Steps: []Step{
			{ID: 1, Name: "test", Status: "passed", Timed: true, DurationUs: 4, Work: Work{ExecutionUs: 4}},
			{ID: 2, Name: "test", Status: "blocked"},
			{ID: 3, Name: "test", Status: "failed", Timed: true, DurationUs: 9, Work: Work{ExecutionUs: 9, PeakMemoryBytes: new(int64(0))}},
			{ID: 4, Name: "test", Status: "canceled"},
		}}),
		project(Analysis{Run: run("blocked", "b", 2, "failed"), Steps: []Step{{ID: 8, Name: "test", Status: "blocked"}}}),
		old,
	}}
	svc := Service{Store: s}
	q := Query{To: 4}
	r, err := svc.Explore(t.Context(), q, false)
	if err != nil || r.StepCount != 2 || r.PipelineCount != 2 || r.Pipelines[0].Timed != 2 {
		t.Fatalf("rows: %+v %v", r.Steps, err)
	}
	a, b := r.Steps[0], r.Steps[1]
	if a.Project != "a" || a.Pipeline != "ci" || a.Name != "test" || a.Count != 5 || a.Timed != 3 ||
		a.P50Us != 4 || a.P95Us != 9 || a.ExecutionUs != 13 || len(a.Samples) != 2 ||
		b.Project != "b" || b.Blocked != 1 || b.Timed != 0 || b.Samples[0].DurationUs != nil {
		t.Fatalf("steps: %+v", r.Steps)
	}
	first, last := a.Samples[0], a.Samples[1]
	if first.ID != "new" || first.Status != "failed" || first.Calls != 4 || first.Invocation != 3 ||
		*first.DurationUs != 13 || *first.PeakMemoryBytes != 0 || last.ID != "old" || last.Invocation != 0 ||
		*last.DurationUs != 0 || last.PeakMemoryBytes != nil {
		t.Fatalf("samples: %+v", a.Samples)
	}
	legacy, err := svc.Overview(t.Context(), q)
	if err != nil || len(legacy.Steps) != 1 || legacy.Steps[0].Count != 6 {
		t.Fatalf("legacy grouping: %+v %v", legacy.Steps, err)
	}
}

func TestProjectionMemoryUsesPerInvocationRequest(t *testing.T) {
	dispatch := engine.Event{Kind: engine.Dispatched, At: 2}
	completed := engine.Event{Kind: engine.Completed, At: 9}
	for i, tc := range []struct {
		request, peak int64
		source        string
	}{{1000, 800, resource.Rusage}, {100, 110, resource.CgroupV2}, {0, 5000, resource.Rusage}, {10, 500, ""}} {
		id := engine.ID(i + 1)
		dispatch.Invocations = append(dispatch.Invocations, engine.Invocation{ID: id, Kind: "step", Name: "work"})
		dispatch.Attempts = append(dispatch.Attempts, engine.Attempt{Number: 1, Invocation: id,
			Options: &scheduler.Options{Resources: scheduler.Resources{Memory: tc.request}}})
		completed.Results = append(completed.Results, engine.Result{Attempt: 1, Invocation: id, Output: []byte("null"),
			Timing: &engine.Timing{StartedAt: 4, EndedAt: 8},
			Usage:  &resource.Usage{PeakMemorySource: tc.source, PeakMemoryBytes: tc.peak}})
	}
	a := analyzeEvents(t, engine.Event{Kind: engine.Started, At: 1}, dispatch, completed, engine.Event{Kind: engine.Finished, At: 10})
	data, err := json.Marshal(project(a))
	if err != nil {
		t.Fatal(err)
	}
	var p Projection
	if err := json.Unmarshal(data, &p); err != nil {
		t.Fatal(err)
	}
	d := p.Steps["work"]
	if d.Invocation != 1 || d.MemoryInvocation != 2 || *d.MemoryPercent != 110 || *d.PeakMemoryBytes != 5000 {
		t.Fatalf("projection: %s", data)
	}
}

func TestExploreRanksAcrossAllPipelines(t *testing.T) {
	s := &projectionStore{}
	for i := range 15 {
		for n := range 105 {
			// The strongest regression is outside both the recent list and
			// the busiest 100 pipelines. All groups share a step name.
			if n >= 100 && i >= 10 {
				continue
			}
			duration := int64(1_000_000)
			if i < 5 {
				duration += int64(400_000 + n)
			}
			run := Run{ID: fmt.Sprintf("%03d-%02d", n, i), Identity: Identity{Project: fmt.Sprintf("p%03d", n), Pipeline: "job"},
				StartedAt: int64(15 - i), Status: "passed", DurationUs: duration}
			s.rows = append(s.rows, project(Analysis{Run: run, Steps: []Step{
				{Name: "test", Status: "passed", Timed: true, DurationUs: int64(n * n), Work: Work{ExecutionUs: int64(n * n)}},
			}}))
		}
	}
	r, err := (Service{Store: s}).Explore(t.Context(), Query{To: 16}, false)
	if err != nil {
		t.Fatal(err)
	}
	if r.PipelineCount != 105 || r.StepCount != 105 || len(r.Pipelines) != 100 || len(r.Steps) != 100 || len(r.Recent) != 100 ||
		r.Pipelines[99].Project != "p099" || r.Steps[0].Project != "p099" || len(r.Findings) != 20 ||
		r.Findings[0].Project != "p104" || r.Findings[19].Project != "p085" || len(r.Alerts) != 20 {
		t.Fatalf("rankings: pipelines=%d steps=%d recent=%d alerts=%d findings=%+v", r.PipelineCount, r.StepCount, len(r.Recent), len(r.Alerts), r.Findings)
	}
	for _, row := range []Row{r.Pipelines[99], r.Steps[0]} {
		if len(row.Samples) != 12 || row.Samples[0].ID != "099-00" || row.Samples[11].ID != "099-11" {
			t.Fatalf("samples: %+v", row.Samples)
		}
	}
}
