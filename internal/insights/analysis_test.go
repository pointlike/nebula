package insights

import (
	"slices"
	"testing"

	"nebula/internal/engine"
	"nebula/internal/resource"
	"nebula/internal/scheduler"
)

func analyzeEvents(t *testing.T, events ...engine.Event) Analysis {
	t.Helper()
	trace, err := engine.Inspect(events)
	if err != nil {
		t.Fatal(err)
	}
	a := summarize("test", Identity{}, trace)
	a.criticalPath(trace.Nodes, events, true)
	return a
}

func delivery(id engine.ID, start, end int64) engine.Event {
	return engine.Event{Kind: engine.Completed, At: end, Results: []engine.Result{{
		Invocation: id, Attempt: 1, Timing: &engine.Timing{StartedAt: start, EndedAt: end}, Output: []byte("null"),
	}}}
}

func TestCriticalPathThroughNestedJoinAndRecovery(t *testing.T) {
	// publish(verify(fetch())) declares the consumer before verify's body.
	// Both checks become ready together; a long queue on lint does not make
	// test -> lint a dependency. The recovery step depends on a failed step.
	a := analyzeEvents(t,
		engine.Event{Kind: engine.Started, At: 1},
		engine.Event{Kind: engine.Dispatched, At: 2, Changes: engine.Changes{Invocations: []engine.Invocation{
			{ID: 1, Kind: "pipeline", Name: "release"},
			{ID: 2, Kind: "step", Name: "fetch", Parent: 1},
			{ID: 3, Kind: "pipeline", Name: "verify", Parent: 1, Data: []engine.ID{2}},
			{ID: 4, Kind: "step", Name: "publish", Parent: 1, Data: []engine.ID{3}},
		}}, Attempts: []engine.Attempt{{Invocation: 2, Number: 1}}},
		delivery(2, 5, 14),
		engine.Event{Kind: engine.Dispatched, At: 20, Changes: engine.Changes{Invocations: []engine.Invocation{
			{ID: 5, Kind: "step", Name: "test", Parent: 3},
			{ID: 6, Kind: "step", Name: "lint", Parent: 3},
			{ID: 7, Kind: "join", Name: "all", Parent: 3, Control: []engine.ID{5, 6}},
		}}, Attempts: []engine.Attempt{{Invocation: 5, Number: 1}, {Invocation: 6, Number: 1}}},
		delivery(5, 20, 60), delivery(6, 90, 100),
		engine.Event{Kind: engine.Dispatched, At: 101, Changes: engine.Changes{
			Settled:     []engine.Settlement{{ID: 7, Status: "passed"}},
			Invocations: []engine.Invocation{{ID: 8, Kind: "step", Name: "report", Parent: 3, Control: []engine.ID{7}}},
		}, Attempts: []engine.Attempt{{Invocation: 8, Number: 1}}},
		engine.Event{Kind: engine.Completed, At: 107, Results: []engine.Result{{
			Invocation: 8, Attempt: 1, Error: "offline", Timing: &engine.Timing{StartedAt: 102, EndedAt: 107},
		}}},
		engine.Event{Kind: engine.Dispatched, At: 108, Changes: engine.Changes{Invocations: []engine.Invocation{
			{ID: 9, Kind: "step", Name: "recover", Parent: 3, Control: []engine.ID{8}},
		}}, Attempts: []engine.Attempt{{Invocation: 9, Number: 1}}},
		delivery(9, 109, 119),
		engine.Event{Kind: engine.Dispatched, At: 120, Changes: engine.Changes{
			Settled: []engine.Settlement{{ID: 3, Status: "passed"}},
		}, Attempts: []engine.Attempt{{Invocation: 4, Number: 1}}},
		delivery(4, 121, 129),
		engine.Event{Kind: engine.Finished, At: 130, Changes: engine.Changes{Settled: []engine.Settlement{{ID: 1, Status: "passed"}}}},
	)
	if !slices.Equal(a.CriticalPath, []engine.ID{2, 5, 8, 9, 4}) {
		t.Fatalf("path %v", a.CriticalPath)
	}
	if a.QueueUs != 76 || a.ExecutionUs != 82 || a.DurationUs != 129 || len(a.Steps) != 6 || a.Steps[2].Name != "release/verify/test" {
		t.Fatalf("analysis: %+v", a)
	}
}

func TestLateBranchDoesNotDelayConsumer(t *testing.T) {
	a := analyzeEvents(t,
		engine.Event{Kind: engine.Started, At: 1},
		engine.Event{Kind: engine.Dispatched, At: 2, Changes: engine.Changes{Invocations: []engine.Invocation{
			{ID: 1, Kind: "pipeline", Name: "race"},
			{ID: 2, Kind: "step", Name: "winner", Parent: 1},
			{ID: 3, Kind: "step", Name: "late", Parent: 1},
			{ID: 4, Kind: "step", Name: "use", Data: []engine.ID{1}},
		}}, Attempts: []engine.Attempt{{Invocation: 2, Number: 1}, {Invocation: 3, Number: 1}}},
		delivery(2, 2, 5),
		engine.Event{Kind: engine.Dispatched, At: 6, Changes: engine.Changes{
			Settled: []engine.Settlement{{ID: 1, Status: "passed"}},
		}, Attempts: []engine.Attempt{{Invocation: 4, Number: 1}}},
		delivery(3, 2, 11), delivery(4, 6, 14),
		engine.Event{Kind: engine.Finished, At: 15},
	)
	if !slices.Equal(a.CriticalPath, []engine.ID{2, 4}) || a.ExecutionUs != 20 || a.DurationUs != 14 {
		t.Fatalf("analysis: %+v", a)
	}
}

func TestTimerCarriesControlButIsNotWorkerTime(t *testing.T) {
	timer := engine.Timer{Invocation: 2, Deadline: 1000}
	a := analyzeEvents(t,
		engine.Event{Kind: engine.Started, At: 1},
		engine.Event{Kind: engine.Dispatched, At: 2, Changes: engine.Changes{
			Invocations: []engine.Invocation{{ID: 1, Kind: "step", Name: "before"}},
		}, Attempts: []engine.Attempt{{Invocation: 1, Number: 1}}},
		delivery(1, 2, 12),
		engine.Event{Kind: engine.Dispatched, At: 13, Changes: engine.Changes{
			Invocations: []engine.Invocation{{ID: 2, Kind: "timer", Name: "sleep", Control: []engine.ID{1}}},
		}, Timers: []engine.Timer{timer}},
		engine.Event{Kind: engine.Waiting, At: 14, WakeAt: timer.Deadline},
		engine.Event{Kind: engine.Fired, At: 1001, Timers: []engine.Timer{timer}},
		engine.Event{Kind: engine.Dispatched, At: 1002, Changes: engine.Changes{
			Invocations: []engine.Invocation{{ID: 3, Kind: "step", Name: "after", Control: []engine.ID{2}}},
		}, Attempts: []engine.Attempt{{Invocation: 3, Number: 1}}},
		delivery(3, 1002, 1022),
		engine.Event{Kind: engine.Finished, At: 1023},
	)
	if !slices.Equal(a.CriticalPath, []engine.ID{1, 3}) || a.ExecutionUs != 30 || a.QueueUs != 0 || len(a.Steps) != 2 {
		t.Fatalf("analysis: %+v", a)
	}
}

func TestAttemptAccountingIncludesInterruptedBackoff(t *testing.T) {
	attempt := func(n int) []engine.Attempt {
		return []engine.Attempt{{
			Invocation: 1, Number: n, Retry: &engine.Retry{Attempts: 2},
			Options: &scheduler.Options{Preemption: "restart"},
		}}
	}
	fire := func(at int64, n int) engine.Event {
		return engine.Event{Kind: engine.Fired, At: at, Attempts: attempt(n),
			Timers: []engine.Timer{{Invocation: 1, Deadline: at}}}
	}
	events := []engine.Event{
		{Kind: engine.Started, At: 1},
		{Kind: engine.Dispatched, At: 10, Attempts: attempt(1),
			Changes: engine.Changes{Invocations: []engine.Invocation{{ID: 1, Kind: "step", Name: "build"}}}},
		{Kind: engine.Completed, At: 30, Results: []engine.Result{{
			Invocation: 1, Attempt: 1, Timing: &engine.Timing{StartedAt: 11, EndedAt: 21},
			Failure: &engine.Failure{Kind: "preempted"}, Error: "preempted", RetryAt: 30,
			Usage: &resource.Usage{CPUUs: 6, CPUSource: "rusage", PeakMemoryBytes: 900, PeakMemorySource: "rusage"},
		}}},
		fire(30, 2),
		{Kind: engine.Completed, At: 60, Results: []engine.Result{{
			Invocation: 1, Attempt: 2, Timing: &engine.Timing{StartedAt: 32, EndedAt: 52},
			Failure: &engine.Failure{Kind: "handler"}, Error: "transient", RetryAt: 60,
			Usage: &resource.Usage{CPUUs: 7, CPUSource: "rusage", IOSource: "procfs", WrittenBytes: 100},
		}}},
	}
	canceled := analyzeEvents(t, append(events, engine.Event{Kind: engine.Canceled, At: 60})...)
	if canceled.Retries != 0 || project(canceled).Metrics.RetryTimeUs != 0 ||
		canceled.Preemptions != 1 || canceled.ExecutionUs != 30 || canceled.QueueUs != 3 ||
		!slices.Equal(canceled.CriticalPath, []engine.ID{1}) || *canceled.CPUUs != 13 {
		t.Fatalf("canceled: %+v", canceled)
	}
	result := delivery(1, 63, 93)
	result.Results[0].Attempt = 3
	result.Results[0].Usage = &resource.Usage{CPUSource: "rusage", CPUUs: 8, PeakMemorySource: "rusage", PeakMemoryBytes: 800}
	a := analyzeEvents(t, append(events, fire(60, 3), result, engine.Event{Kind: engine.Finished, At: 100})...)
	if a.Retries != 1 || project(a).Metrics.RetryTimeUs != 20 ||
		a.Preemptions != 1 || a.ExecutionUs != 60 || a.QueueUs != 6 || a.Steps[0].Attempts != 3 ||
		*a.CPUUs != 21 || *a.PeakMemoryBytes != 900 || *a.ReadBytes != 0 || *a.WrittenBytes != 100 || a.ThrottledUs != nil {
		t.Fatalf("completed: %+v", a)
	}
}

func TestCanceledQueueDoesNotCountAsExecution(t *testing.T) {
	events := []engine.Event{
		engine.Event{Kind: engine.Started, At: 1},
		engine.Event{Kind: engine.Ready, At: 2, Changes: engine.Changes{Invocations: []engine.Invocation{
			{ID: 1, Kind: "step", Name: "offered"},
			{ID: 2, Kind: "step", Name: "queued"},
		}}, Attempts: []engine.Attempt{{Invocation: 1, Number: 1}, {Invocation: 2, Number: 1}}},
		engine.Event{Kind: engine.Authorized, At: 3, Authorizations: []engine.Authorization{{Invocation: 1, Number: 1, Agent: "local"}}},
		engine.Event{Kind: engine.Canceled, At: 4, Results: []engine.Result{{
			Invocation: 1, Error: "canceled", Failure: &engine.Failure{Kind: "canceled"},
		}}},
	}
	a := analyzeEvents(t, events...)
	if a.Steps[0].Attempts != 0 || a.Steps[1].Attempts != 0 || len(a.CriticalPath) != 0 {
		t.Fatal(a)
	}
	p := indexTrace(t, events...)
	if *p.Metrics.QueueUs != 2 || p.QueueUs != 0 || len(p.Steps["queued"].Metrics.Queues) != 0 {
		t.Fatal(p)
	}
}

func TestComparePairsOccurrencesIncludingUnmatched(t *testing.T) {
	old := Analysis{Steps: []Step{{ID: 1, Name: "a/check"}, {ID: 2, Name: "b/check"}, {ID: 3, Name: "a/check", DurationUs: 44}}}
	next := Analysis{Steps: []Step{{ID: 1, Name: "new"}, {ID: 2, Name: "a/check"}, {ID: 4, Name: "a/check", DurationUs: 55}, {ID: 9, Name: "a/check"}}}
	got := compare(old, next).Steps
	if len(got) != 5 || got[0].CandidateID != 2 || got[1].CandidateID != 0 || got[3].BaselineID != 0 ||
		got[2].BaselineUs != 44 || got[2].CandidateUs != 55 || got[4].Occurrence != 3 || got[4].CandidateID != 9 {
		t.Fatalf("comparison: %+v", got)
	}
}
