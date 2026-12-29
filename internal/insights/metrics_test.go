package insights

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"testing"

	"nebula/internal/engine"
)

type traceStore struct {
	Store
	events []engine.Event
}

func (s traceStore) InspectEvents(context.Context, string, bool) ([]engine.Event, error) {
	return s.events, nil
}

func (s traceStore) RunIdentity(context.Context, string) (Identity, error) {
	return Identity{Project: "acme", Pipeline: "ci"}, nil
}

// Go through the indexer and its JSON boundary. Nothing else can see events.
func indexTrace(t testing.TB, events ...engine.Event) Projection {
	t.Helper()
	p, err := (Service{Store: traceStore{events: events}}).Project(t.Context(), "test")
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(p)
	if err != nil || bytes.Contains(data, []byte("private")) || bytes.Contains(data, []byte("criticalPath")) {
		t.Fatalf("indexed data: %s %v", data, err)
	}
	var row Projection
	if err := json.Unmarshal(data, &row); err != nil {
		t.Fatal(err)
	}
	return row
}

func TestIndexCallMetrics(t *testing.T) {
	attempt := func(n int) engine.Attempt {
		return engine.Attempt{Invocation: 1, Number: n, Retry: &engine.Retry{Attempts: 3}}
	}
	retry := func(n int, start, end, at int64) engine.Event {
		return engine.Event{Kind: engine.Completed, At: at, Results: []engine.Result{{
			Invocation: 1, Attempt: n, Error: "private", Failure: &engine.Failure{Kind: "handler"},
			Cache: &engine.CacheInfo{Status: "miss", Key: "private"}, RetryAt: at,
			Timing: &engine.Timing{StartedAt: start, EndedAt: end},
		}}}
	}
	fire := func(n int, at int64) engine.Event {
		return engine.Event{Kind: engine.Fired, At: at, Attempts: []engine.Attempt{attempt(n)},
			Timers: []engine.Timer{{Invocation: 1, Deadline: at}}}
	}
	last := delivery(1, 41, 51)
	last.Results[0].Attempt = 3
	last.Results[0].Cache = &engine.CacheInfo{Status: "hit", Key: "private"}
	p := indexTrace(t,
		engine.Event{Kind: engine.Started, At: 1},
		engine.Event{Kind: engine.Dispatched, At: 10, Changes: engine.Changes{
			Invocations: []engine.Invocation{
				{ID: 1, Kind: "step", Name: "build"}, {ID: 2, Kind: "step", Name: "build"},
				{ID: 3, Kind: "step", Name: "build"}, {ID: 4, Kind: "step", Name: "build"},
			},
			Observations: []engine.ObservationRecord{{Kind: "log", Message: "private"}},
		}, Attempts: []engine.Attempt{attempt(1), {Invocation: 2, Number: 1}, {Invocation: 3, Number: 1}}},
		retry(1, 12, 22, 30), fire(2, 30),
		engine.Event{Kind: engine.Completed, At: 35, Results: []engine.Result{
			{Invocation: 2, Attempt: 1, Output: []byte("null"), Timing: &engine.Timing{StartedAt: 25, EndedAt: 35},
				Cache: &engine.CacheInfo{Status: "bypass", Reason: "private"}},
			{Invocation: 3, Attempt: 1, Error: "failed", Timing: &engine.Timing{StartedAt: 30, EndedAt: 31}},
		}},
		retry(2, 31, 36, 40), fire(3, 40), last,
		engine.Event{Kind: engine.Finished, At: 60, Failure: "failed"},
	)
	if d := p.Steps["build"]; d.CacheHits != 1 || d.Retries != 2 || d.Blocked != 1 || d.Count != 4 {
		t.Fatalf("projection: %+v", d)
	}

	r, err := (Service{Store: &projectionStore{rows: []Projection{p}}}).Explore(t.Context(), Query{To: 100}, false)
	if err != nil || len(r.Steps) != 1 || len(r.Pipelines) != 1 {
		t.Fatalf("report: %+v %v", r, err)
	}
	step := r.Steps[0]
	// Two retries belong to one pass. One sibling passed directly; one
	// failed. The fourth call was blocked, with no measured latency.
	if step.Timed != 3 || *step.FirstPassRate != 1.0/3 || *step.CriticalRate != 1.0/3 || *step.P95QueueUs != 20 {
		t.Fatalf("calls: %+v", step)
	}
	// The queue-only intervals are [10,12), [22,25), [40,41).
	if *r.Totals.P95QueueUs != 6 || r.Totals.CriticalRate != nil || *r.Totals.FirstPassRate != 0 {
		t.Fatalf("run: %+v", r.Totals)
	}
	for _, s := range []Stats{step.Stats, r.Totals, r.Series[0].Stats, r.Pipelines[0].Stats} {
		if s.ExecutionUs != 36 || s.QueueUs != 39 || *s.RetryTimeUs != 15 || *s.CacheHits != 1 || *s.CacheMisses != 2 {
			t.Fatalf("work: %+v", s)
		}
	}
}

func TestIndexZeroAndMissingMeasurements(t *testing.T) {
	p := indexTrace(t, engine.Event{Kind: engine.Started, At: 1},
		engine.Event{Kind: engine.Dispatched, At: 2, Changes: engine.Changes{
			Invocations: []engine.Invocation{
				{ID: 1, Kind: "step", Name: "zero"}, {ID: 2, Kind: "step", Name: "unknown"},
			},
		}, Attempts: []engine.Attempt{{Invocation: 1, Number: 1}, {Invocation: 2, Number: 1}}},
		delivery(1, 2, 2),
		engine.Event{Kind: engine.Completed, At: 3, Results: []engine.Result{{Invocation: 2, Attempt: 1, Output: []byte("null")}}},
		engine.Event{Kind: engine.Finished, At: 4},
	)
	svc := Service{Store: &projectionStore{rows: []Projection{p}}}
	r, err := svc.Overview(t.Context(), Query{To: 10})
	if err != nil || len(r.Steps) != 2 {
		t.Fatalf("report: %+v %v", r, err)
	}
	missing, zero := r.Steps[0], r.Steps[1]
	if missing.P95QueueUs != nil || missing.CriticalRate != nil || zero.Name != "zero" ||
		*zero.P95QueueUs != 0 || *zero.CriticalRate != 0 || *r.Totals.P95QueueUs != 0 {
		t.Fatalf("measurements: %+v", r.Steps)
	}
	wire, err := json.Marshal(r)
	if err != nil || bytes.Contains(wire, []byte(`"metrics"`)) {
		t.Fatalf("report leaked index metadata: %s %v", wire, err)
	}
	for _, field := range []string{"cacheHits", "cacheMisses", "retryTimeUs", "p95QueueUs", "criticalRate"} {
		if !bytes.Contains(wire, []byte(`"`+field+`":0`)) {
			t.Fatalf("missing measured zero %s: %s", field, wire)
		}
	}
}

func TestUntimedRetryAndRecovery(t *testing.T) {
	for _, kind := range []string{"handler", "interrupted"} {
		first := engine.Attempt{Number: 1, Invocation: 1, Recovery: "repeat", Retry: &engine.Retry{Attempts: 2}}
		second := first
		second.Number = 2
		last := delivery(1, 4, 6)
		last.Results[0].Attempt = 2
		p := indexTrace(t,
			engine.Event{Kind: engine.Started, At: 1},
			engine.Event{Kind: engine.Dispatched, At: 2, Attempts: []engine.Attempt{first}, Changes: engine.Changes{
				Invocations: []engine.Invocation{{ID: 1, Kind: "step", Name: "build"}},
			}},
			engine.Event{Kind: engine.Completed, At: 3, Results: []engine.Result{{
				Invocation: 1, Attempt: 1, Error: "lost", Failure: &engine.Failure{Kind: kind}, RetryAt: 3,
			}}},
			engine.Event{Kind: engine.Fired, At: 3, Attempts: []engine.Attempt{second},
				Timers: []engine.Timer{{Invocation: 1, Deadline: 3}}},
			last, engine.Event{Kind: engine.Finished, At: 7},
		)
		r := newRollup(Query{To: 10})
		r.add(p)
		o := r.overview()
		for _, s := range []Stats{o.Totals, o.Steps[0].Stats} {
			if kind == "handler" && (s.RetryTimeUs != nil || *s.FirstPassRate != 0) ||
				kind == "interrupted" && (*s.RetryTimeUs != 0 || *s.FirstPassRate != 1) {
				t.Fatalf("%s: %+v", kind, s)
			}
		}
	}
}

func TestQueuePercentilesPerRunAndCall(t *testing.T) {
	store := &projectionStore{}
	for i := int64(20); i > 0; i-- {
		p := indexTrace(t, engine.Event{Kind: engine.Started, At: i},
			engine.Event{Kind: engine.Dispatched, At: 30, Changes: engine.Changes{
				Invocations: []engine.Invocation{{ID: 1, Kind: "step", Name: "a"}, {ID: 2, Kind: "step", Name: "a"}},
			}, Attempts: []engine.Attempt{{Invocation: 1, Number: 1}, {Invocation: 2, Number: 1}}},
			delivery(1, 30+i, 60), delivery(2, 60+i, 100), engine.Event{Kind: engine.Finished, At: 110})
		store.rows = append(store.rows, p)
	}
	r, err := (Service{Store: store}).Overview(t.Context(), Query{To: 30})
	// Each run has i us waiting before execution and i between executions.
	// Its two calls see i and 30+i us of queue delay individually.
	if err != nil || *r.Totals.P95QueueUs != 38 || *r.Steps[0].P95QueueUs != 48 {
		t.Fatalf("queue: %+v %+v %v", r.Totals, r.Steps, err)
	}
}

func TestIndexQueueSamples(t *testing.T) {
	missing := Step{Name: "test", Status: "passed", Timed: true}
	zero := Step{Name: "test", Status: "passed", Timed: true, timedQueue: true}
	wait := zero
	wait.QueueUs = 12
	for _, tc := range []struct {
		steps []Step
		want  []int64
	}{
		{[]Step{missing}, nil}, {[]Step{zero}, []int64{0}}, {[]Step{wait}, []int64{12}},
		{[]Step{missing, zero}, []int64{0}}, {[]Step{wait, missing}, []int64{12}},
		{[]Step{missing, missing}, nil}, {[]Step{zero, wait, missing}, []int64{0, 12}},
	} {
		p := project(Analysis{Run: Run{Status: "passed"}, Steps: tc.steps})
		raw, err := json.Marshal(p)
		if err != nil || len(tc.steps) == 1 && bytes.Contains(raw, []byte(`"queues"`)) {
			t.Fatalf("single call duplicated queue data: %s (%v)", raw, err)
		}
		var decoded Projection
		if err := json.Unmarshal(raw, &decoded); err != nil {
			t.Fatal(err)
		}
		var group aggregate
		group.mergeStep(decoded.Steps["test"], decoded.Metrics != nil)
		if !slices.Equal(group.Metrics.Queues, tc.want) {
			t.Fatalf("%s: got %v, want %v", raw, group.Metrics.Queues, tc.want)
		}
	}
}

func TestProjectionSamplesJSON(t *testing.T) {
	// The optimized arrays must accept exactly the same samples as []int64,
	// including legacy JSON and measurements too large for a float64.
	for _, wire := range []string{
		`[0,9,0,9007199254740993,9223372036854775807,-9223372036854775808]`,
		`[0]`, `[]`, `null`, `[ 2, 1, 0 ]`, `[3,null,4]`,
		`[9223372036854775808]`, `[-9223372036854775809]`, `[1.1]`, `[1e2]`, `["1"]`, `[[1]]`, `[1,]`, `{}`,
	} {
		var want []int64
		var got samples
		wantErr := json.Unmarshal([]byte(wire), &want)
		err := json.Unmarshal([]byte(wire), &got)
		if (err == nil) != (wantErr == nil) || err == nil && ((got == nil) != (want == nil) || !slices.Equal(got, want)) {
			t.Errorf("%s: got %v (%v), want %v (%v)", wire, got, err, want, wantErr)
		}
	}
}

func TestWideStepPercentiles(t *testing.T) {
	var group aggregate
	// Vary the fan-out across runs, mixing single calls and batches. Insert
	// the same 10,000 timings in opposite orders for execution and queue.
	for end, batch := 0, 1; end < 10_000; batch *= 2 {
		count := min(batch, 10_000-end)
		d := Distribution{Counters: Counters{Count: count, Passed: count}}
		for i := range count {
			d.Durations = append(d.Durations, int64(9999-end-i))
			if count > 1 {
				d.Metrics.Queues = append(d.Metrics.Queues, int64(end+i))
			}
		}
		group.mergeStep(&d, true)
		end += count
	}
	s := group.stats()
	if s.P50Us != 4999 || s.P95Us != 9499 || s.P99Us != 9899 || s.P95QueueUs == nil || *s.P95QueueUs != 9499 {
		t.Fatalf("step timings: %+v", s)
	}
}

func TestMixedProjectionCoverage(t *testing.T) {
	var old Projection
	if err := json.Unmarshal([]byte(`{"project":"a","pipeline":"ci","status":"passed","startedAt":2,"retries":2,
		"steps":{"build":{"count":2,"passed":2,"retries":2,"cacheHits":1,"durations":[0,8]}}}`), &old); err != nil {
		t.Fatal(err)
	}
	id := old.Identity
	fresh := project(Analysis{Run: Run{Identity: id, StartedAt: 3, Status: "passed"},
		Steps: []Step{{Name: "build", Status: "passed", Timed: true, timedQueue: true}}})
	fresh.Metrics.QueueUs = new(int64(1))
	store := &projectionStore{rows: []Projection{
		fresh, old, {Run: Run{Identity: id, StartedAt: 1, Status: "failed"}},
		{Run: Run{Identity: id, Status: "canceled"}},
	}}
	r, err := (Service{Store: store}).Explore(t.Context(), Query{To: 4}, false)
	if err != nil || *r.Totals.FirstPassRate != 1.0/3 || *r.Series[2].FirstPassRate != 0 ||
		*r.Series[3].FirstPassRate != 1 || *r.Series[3].P95QueueUs != 1 || r.Steps[0].FirstPassRate != nil {
		t.Fatalf("coverage: %+v %+v %v", r.Totals, r.Steps, err)
	}
	for _, s := range []Stats{r.Totals, r.Series[2].Stats, r.Pipelines[0].Stats, r.Steps[0].Stats} {
		if s.CacheHits != nil || s.CacheMisses != nil || s.RetryTimeUs != nil || s.P95QueueUs != nil || s.CriticalRate != nil {
			t.Fatalf("partial data presented as complete: %+v", s)
		}
	}
}
