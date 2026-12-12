package simulation

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"nebula/internal/engine"
	"nebula/internal/insights"
	"nebula/internal/resource"
	"nebula/internal/scheduler"
)

// A database cursor must be closed before any other store operation. The
// embedded interface deliberately supplies no private checkpoint access.
type captureStore struct {
	insights.Store
	query    insights.Query
	scanning bool
	rows     []insights.Projection
	events   map[string][]engine.Event
}

func (s *captureStore) ScanStats(ctx context.Context, q insights.Query, visit func(insights.Projection)) error {
	s.query, s.scanning = q, true
	defer func() { s.scanning = false }()
	for _, row := range s.rows {
		visit(row)
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	return nil
}

func (s *captureStore) InspectEvents(_ context.Context, id string, previews bool) ([]engine.Event, error) {
	if s.scanning || previews {
		return nil, errors.New("nested read or preview requested")
	}
	e, ok := s.events[id]
	if !ok {
		return nil, errors.New("unexpected read")
	}
	return e, nil
}

type policyStore struct {
	*captureStore
	policies map[string]RunPolicy
}

func (s policyStore) SimulationPolicies(_ context.Context, from, to int64) (map[string]RunPolicy, int, error) {
	if s.scanning || s.query.From != from || s.query.To != to {
		return nil, 0, errors.New("nested read or wrong policy window")
	}
	return s.policies, 3, nil
}

func captureProjection(id string, at int64) insights.Projection {
	return insights.Projection{Run: insights.Run{ID: id, StartedAt: at, Status: "passed"}}
}

func captureSuccess(id engine.ID, start, end int64) engine.Event {
	return engine.Event{Kind: engine.Completed, At: end + 1, Results: []engine.Result{{
		Invocation: id, Attempt: 1, Output: json.RawMessage(`"private-output"`),
		Timing: &engine.Timing{StartedAt: start, EndedAt: end},
	}}}
}

func TestCaptureGraphTimingAndPrivacy(t *testing.T) {
	const id = "private-run"
	q := insights.Query{From: 80, To: 310, Project: "app", Pipeline: "ci"}
	row := captureProjection(id, 100)
	row.Identity = insights.Identity{Project: q.Project, Pipeline: q.Pipeline, Revision: "private-revision"}
	opt := &scheduler.Options{Concurrency: scheduler.Concurrency{Group: "private-customer", Limit: 2}}
	retry := &engine.Retry{Attempts: 2}
	attempt := func(n int) []engine.Attempt {
		return []engine.Attempt{{Invocation: 2, Number: n, Retry: retry, Options: opt, Recovery: "repeat",
			InputHash: "private-hash", Input: json.RawMessage(`"private-input"`)}}
	}
	second := captureSuccess(2, 153, 170)
	second.Results[0].Attempt = 2
	second.Results[0].Usage = &resource.Usage{ArtifactUs: 8}
	timer := engine.Timer{Invocation: 6, Deadline: 211}
	events := []engine.Event{
		{Kind: engine.Started, At: 100, Definition: "private-definition"},
		{Kind: engine.Dispatched, At: 107, Changes: engine.Changes{Invocations: []engine.Invocation{
			{ID: 1, Kind: "pipeline", Name: "release"},
			{ID: 2, Kind: "step", Name: "fetch", Parent: 1},
			{ID: 3, Kind: "pipeline", Name: "workspace", Parent: 1, Handler: "workspace", Data: []engine.ID{2}},
			{ID: 4, Kind: "step", Name: "publish", Parent: 1, Data: []engine.ID{3}},
		}}, Attempts: attempt(1)},
		{Kind: engine.Completed, At: 133, Results: []engine.Result{{
			Invocation: 2, Attempt: 1, Timing: &engine.Timing{StartedAt: 119, EndedAt: 129}, Usage: &resource.Usage{ArtifactUs: 6},
			Error: "private-message", Failure: &engine.Failure{Kind: "handler"}, Cache: &engine.CacheInfo{Key: "private-key"}, RetryAt: 133,
		}}},
		{Kind: engine.Fired, At: 138, Timers: []engine.Timer{{Invocation: 2, Deadline: 133}}, Attempts: attempt(2)},
		second,
		{Kind: engine.Dispatched, At: 180, Changes: engine.Changes{Invocations: []engine.Invocation{
			{ID: 5, Kind: "step", Name: "compile", Handler: "workspace.exec", Parent: 3},
			{ID: 6, Kind: "timer", Name: "sleep", Parent: 3},
			{ID: 7, Kind: "join", Name: "all", Parent: 3, Control: []engine.ID{5, 6, 6}},
			{ID: 8, Kind: "step", Name: "snapshot", Handler: "workspace.snapshot", Parent: 3, Control: []engine.ID{7}},
		}}, Attempts: []engine.Attempt{{Invocation: 5, Number: 1}}, Timers: []engine.Timer{timer}},
		captureSuccess(5, 197, 204),
		{Kind: engine.Fired, At: 212, Timers: []engine.Timer{timer}},
		{Kind: engine.Dispatched, At: 218, Changes: engine.Changes{Settled: []engine.Settlement{{ID: 7, Status: "passed"}}},
			Attempts: []engine.Attempt{{Invocation: 8, Number: 1}}},
		captureSuccess(8, 220, 231),
		{Kind: engine.Dispatched, At: 236, Changes: engine.Changes{Settled: []engine.Settlement{{ID: 3, Status: "passed"}}},
			Attempts: []engine.Attempt{{Invocation: 4, Number: 1, Options: opt}}},
		captureSuccess(4, 246, 259),
		{Kind: engine.Dispatched, At: 266, Changes: engine.Changes{Invocations: []engine.Invocation{
			{ID: 9, Kind: "signal", Name: "private-signal", Parent: 1, Control: []engine.ID{4}},
		}}, Signals: []engine.SignalWait{{Invocation: 9, Name: "private-signal", Key: "private-key", Deadline: 300}}},
		{Kind: engine.Signaled, At: 283, Signal: &engine.SignalResolution{Invocation: 9, ReceivedAt: 280,
			Digest: strings.Repeat("a", 64)}},
		{Kind: engine.Finished, At: 300, Changes: engine.Changes{Settled: []engine.Settlement{{ID: 1, Status: "passed"}},
			Observations: []engine.ObservationRecord{{Kind: "log", Message: "private-log"}}}},
	}
	if _, err := engine.Inspect(events); err != nil {
		t.Fatal(err)
	}
	p := RunPolicy{Policy: scheduler.Policy{Queue: "ci", Priority: "high"}, Parallelism: 2,
		Scope: &scheduler.Scope{Agents: map[string]string{"local": "build"}}, SubmittedUs: 90}
	store := policyStore{&captureStore{rows: []insights.Projection{row}, events: map[string][]engine.Event{id: events}}, map[string]RunPolicy{id: p}}
	fleet := []FleetChange{{AtUs: 20}, {AtUs: 80, Agents: []scheduler.Agent{{ID: "local", Pool: "build", MaxConcurrent: 2, Handlers: []string{"*"}}},
		Config: scheduler.Config{Queues: map[string]scheduler.Queue{"ci": {Weight: 3}}}},
		{AtUs: 305, Drained: []string{"local"}, Paused: []string{"ci"}}, {AtUs: 310}}
	w, err := Capture(t.Context(), store, q, fleet, 9)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(w)
	if err != nil || strings.Contains(string(data), "private") || strings.Contains(string(data), strings.Repeat("a", 64)) {
		t.Fatalf("unexpected private data: %s (%v)", data, err)
	}
	if store.query != q || w.FromUs != 80 || w.DurationUs != 230 || len(w.Runs) != 1 || w.Rejected != 3 ||
		len(w.Agents) != 1 || w.Config.Queues["ci"].Weight != 3 || len(w.Changes) != 1 ||
		w.Changes[0].AtUs != 225 || w.Changes[0].Drained[0] != "local" || w.Changes[0].Paused[0] != "ci" || fleet[2].AtUs != 305 {
		t.Fatalf("incorrect window or sampling: %s", data)
	}
	r := w.Runs[0]
	if r.Pipeline != "app/ci" || r.AtUs != 10 || r.ObservedUs != 210 || r.TailUs != 17 || r.Outcome != "passed" ||
		r.Policy != p.Policy || r.Parallelism != 2 || r.Scope.Agents["local"] != "build" || len(r.Steps) != 8 {
		t.Fatalf("run metadata: %+v", r)
	}
	fetch, exit, publish, compile, sleep, join, snapshot, signal := r.Steps[0], r.Steps[1], r.Steps[2], r.Steps[3], r.Steps[4], r.Steps[5], r.Steps[6], r.Steps[7]
	if fetch.DelayUs != 17 || fetch.DurationUs != 17 || fetch.TransferUs != 8 || fetch.Recovery != "repeat" || *fetch.Retry != *retry ||
		!slices.Equal(fetch.Attempts, []Sample{{Status: "failed", DurationUs: 10, TransferUs: 6, BackoffUs: 9}, {Status: "passed", DurationUs: 17, TransferUs: 8}}) {
		t.Fatalf("queue or backoff counted as work: %+v", fetch)
	}
	if fetch.Options.Concurrency.Group == "" || fetch.Options.Concurrency != publish.Options.Concurrency || opt.Concurrency.Group != "private-customer" {
		t.Fatal("lost concurrency correlation or mutated history")
	}
	if !exit.Wait || !slices.Contains(exit.After, 7) || exit.DelayUs != 5 || !slices.Equal(publish.After, []int{2}) || publish.DelayUs != 0 ||
		compile.Workspace != 3 || snapshot.Workspace != 3 || compile.Handler != "workspace.exec" || compile.DelayUs != 10 || !slices.Equal(compile.After, []int{1}) ||
		!sleep.Wait || sleep.DelayUs != 10 || sleep.DurationUs != 32 || !join.Wait || !slices.Equal(join.After, []int{1, 4, 5}) || join.DelayUs != 6 ||
		!slices.Contains(snapshot.After, 6) || !signal.Wait || signal.DelayUs != 7 || signal.DurationUs != 17 || !slices.Equal(signal.After, []int{3}) {
		t.Fatalf("bad dependencies or waits: %+v", r.Steps)
	}
	if got, err := Capture(t.Context(), store, q, fleet, 8); err == nil || got != nil {
		t.Fatal("silently truncated captures must not be returned")
	}
	// Historical queueing on fetch, snapshot and publish (12+15+2+10)
	// disappears. The parallel sleep still outlasts compilation.
	got, err := Simulate(t.Context(), w, Options{})
	if err != nil || got.Passed != 1 || got.Attempts != 5 || got.Retries != 1 || got.QueueUs != 0 || got.P50Us != 171 {
		t.Fatalf("replayed graph: %+v, %v", got.Metrics, err)
	}
}

func TestCaptureInferredCapacityAndOrdering(t *testing.T) {
	q := insights.Query{From: 1, To: 200}
	store := &captureStore{events: make(map[string][]engine.Event)}
	add := func(id, name string, start, end, cpu int64) {
		store.rows = append(store.rows, captureProjection(id, 10))
		opt := &scheduler.Options{
			Resources: scheduler.Resources{CPUMillis: cpu, Memory: 10, Disk: 20},
			Requires:  scheduler.Requirements{OS: "linux", Arch: "arm64", Pool: "builders", Labels: []string{name}},
		}
		store.events[id] = []engine.Event{
			{Kind: engine.Started, At: 10},
			{Kind: engine.Ready, At: 12, Changes: engine.Changes{Invocations: []engine.Invocation{{ID: 1, Kind: "step", Name: name, Handler: "build"}}},
				Attempts: []engine.Attempt{{Invocation: 1, Number: 1, Options: opt}}},
			{Kind: engine.Authorized, At: start - 1, Authorizations: []engine.Authorization{{Invocation: 1, Number: 1, Agent: "a"}}},
			captureSuccess(1, start, end), {Kind: engine.Finished, At: end + 4},
		}
	}
	add("z", "compile", 35, 60, 500)
	add("a", "lint", 20, 40, 1200)
	add("b", "test", 40, 50, 1000)
	live := captureProjection("live", 100)
	live.Status = "running"
	store.rows = append(store.rows, live)
	w, err := Capture(t.Context(), store, q, nil, 6)
	if err != nil {
		t.Fatal(err)
	}
	if len(w.Agents) != 1 || len(w.Runs) != 3 || !strings.Contains(strings.Join(w.Warnings, " "), "inferred") {
		t.Fatalf("incomplete workload: %+v", w)
	}
	a := w.Agents[0]
	if a.ID != "a" || a.MaxConcurrent != 2 || a.Capacity != (scheduler.Resources{CPUMillis: 1700, Memory: 20, Disk: 40}) ||
		!slices.Equal(a.Labels, []string{"compile", "lint", "test"}) || !slices.Equal(a.Handlers, []string{"build"}) {
		t.Fatalf("capacity should follow physical overlap, not queue or aggregate: %+v", a)
	}
	for i, want := range []string{"lint", "test", "compile"} {
		r := w.Runs[i]
		step := r.Steps[0]
		if r.Pipeline != want || r.AtUs != 9 || step.DelayUs != 2 || r.TailUs != 4 || !a.Fits(step.Handler, *step.Options) {
			t.Fatalf("run %d: %+v", i, r)
		}
	}
	slices.Reverse(store.rows)
	again, err := Capture(t.Context(), store, q, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	first, _ := json.Marshal(w)
	second, _ := json.Marshal(again)
	if string(first) != string(second) {
		t.Fatal("capture depends on scan order")
	}
	if got, err := Capture(t.Context(), store, q, nil, 2); err == nil || got != nil || !strings.Contains(err.Error(), "limit") {
		t.Fatalf("expected early run limit: %v, %v", got, err)
	}
}

func TestCaptureChildrenAndLateBranches(t *testing.T) {
	childID := engine.ChildID("parent", 5)
	events := []engine.Event{
		{Kind: engine.Started, At: 10},
		{Kind: engine.Dispatched, At: 12, Changes: engine.Changes{Invocations: []engine.Invocation{
			{ID: 1, Kind: "pipeline", Name: "race"},
			{ID: 2, Kind: "step", Name: "winner", Parent: 1},
			{ID: 3, Kind: "step", Name: "late", Parent: 1},
			{ID: 4, Kind: "step", Name: "use", Data: []engine.ID{1}},
		}}, Attempts: []engine.Attempt{{Invocation: 2, Number: 1}, {Invocation: 3, Number: 1}}},
		captureSuccess(2, 13, 16),
		{Kind: engine.Dispatched, At: 18, Changes: engine.Changes{Settled: []engine.Settlement{{ID: 1, Status: "passed"}}},
			Attempts: []engine.Attempt{{Invocation: 4, Number: 1}}},
		captureSuccess(4, 18, 19),
		{Kind: engine.Dispatched, At: 21, Changes: engine.Changes{Invocations: []engine.Invocation{
			{ID: 5, Kind: "child", Name: "build", Data: []engine.ID{4}},
		}}, Children: []engine.ChildRequest{{Invocation: 5, ID: childID, Name: "build", InputHash: strings.Repeat("b", 64)}}},
		captureSuccess(3, 14, 30),
		{Kind: engine.ChildCompleted, At: 42, Results: []engine.Result{{Invocation: 5, Output: json.RawMessage(`"private"`)}}},
		{Kind: engine.Finished, At: 44},
	}
	store := &captureStore{rows: []insights.Projection{captureProjection("parent", 10)}, events: map[string][]engine.Event{"parent": events}}
	w, err := Capture(t.Context(), store, insights.Query{From: 1, To: 45}, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	steps := w.Runs[0].Steps
	if !slices.Equal(steps[0].After, []int{2}) || !slices.Equal(steps[3].After, []int{1}) ||
		!steps[4].Wait || steps[4].DurationUs != 21 || steps[4].DelayUs != 2 || w.Agents[0].ID != "local" ||
		!strings.Contains(strings.Join(w.Warnings, " "), "Child") {
		t.Fatalf("late branch or child wait misrepresented: %+v", w)
	}
	data, _ := json.Marshal(w)
	if strings.Contains(string(data), childID) {
		t.Fatal("child run ID exported")
	}
}

func TestCaptureMissingWorkAndCancellation(t *testing.T) {
	q := insights.Query{From: 1, To: 100}
	launch, canceled := captureProjection("a", 10), captureProjection("b", 20)
	launch.Status, launch.DurationUs, launch.Pipeline = "failed", 7, "ci"
	canceled.Status = "canceled"
	store := &captureStore{rows: []insights.Projection{canceled, launch}, events: map[string][]engine.Event{
		"a": nil,
		"b": {
			{Kind: engine.Started, At: 20},
			{Kind: engine.Ready, At: 23, Changes: engine.Changes{Invocations: []engine.Invocation{{ID: 1, Kind: "step", Name: "compile"}}},
				Attempts: []engine.Attempt{{Invocation: 1, Number: 1}}},
			{Kind: engine.Canceled, At: 50, Failure: "private-error"},
		},
	}}
	w, err := Capture(t.Context(), store, q, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(w.Agents) != 0 || !w.Runs[0].Steps[0].Wait || w.Runs[0].Steps[0].DurationUs != 7 ||
		w.Runs[0].Outcome != "failed" || w.Runs[1].Outcome != "canceled" || !w.Runs[1].Steps[0].Wait || w.Runs[1].ObservedUs != 30 {
		t.Fatalf("generated work that never ran: %+v", w)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Capture(ctx, store, q, nil, 0); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := Capture(t.Context(), store, insights.Query{From: 100, To: 5}, nil, 0); !errors.Is(err, insights.ErrInvalidRange) {
		t.Fatal(err)
	}
}

func TestCaptureReconciledAttempt(t *testing.T) {
	// No worker clock on a recovered receipt. Model the interval between
	// authorization and delivery only; the retry deadline is 1ms later.
	retry := &engine.Retry{Attempts: 2, DelayMs: 1, MaxDelayMs: 1}
	events := []engine.Event{
		{Kind: engine.Started, At: 10},
		{Kind: engine.Ready, At: 20, Changes: engine.Changes{Invocations: []engine.Invocation{{ID: 1, Kind: "step", Name: "build"}}},
			Attempts: []engine.Attempt{{Invocation: 1, Number: 1, Retry: retry}}},
		{Kind: engine.Authorized, At: 80, Authorizations: []engine.Authorization{{Invocation: 1, Number: 1, Agent: "worker-a"}}},
		{Kind: engine.Completed, At: 100, Results: []engine.Result{{Invocation: 1, Attempt: 1, RetryAt: 1100,
			Failure: &engine.Failure{Kind: "handler"}, Error: "private-message"}}},
		{Kind: engine.Fired, At: 1110, Queued: true, Timers: []engine.Timer{{Invocation: 1, Deadline: 1100}},
			Attempts: []engine.Attempt{{Invocation: 1, Number: 2, Retry: retry}}},
		{Kind: engine.Authorized, At: 1120, Authorizations: []engine.Authorization{{Invocation: 1, Number: 2, Agent: "worker-b"}}},
		{Kind: engine.Completed, At: 1170, Results: []engine.Result{{Invocation: 1, Attempt: 2, Checkpoint: &engine.Checkpoint{Hash: "private-hash"}}}},
		{Kind: engine.Finished, At: 1180},
	}
	store := &captureStore{rows: []insights.Projection{captureProjection("r", 10)}, events: map[string][]engine.Event{"r": events}}
	w, err := Capture(t.Context(), store, insights.Query{From: 1, To: 1200}, nil, 2)
	if err != nil {
		t.Fatal(err)
	}
	want := []Sample{{Status: "failed", DurationUs: 20, BackoffUs: 1010}, {Status: "passed", DurationUs: 50}}
	if got := w.Runs[0].Steps[0]; got.DelayUs != 10 || !slices.Equal(got.Attempts, want) || len(w.Agents) != 2 ||
		!strings.Contains(strings.Join(w.Warnings, " "), "estimated") || events[3].Results[0].Timing != nil {
		t.Fatalf("reconciled samples: %+v; agents: %+v", got, w.Agents)
	}
}

func TestCapturePrivateDiagnostics(t *testing.T) {
	// The engine's duplicate-registration error includes the actual key.
	const name, key = "private-name", "private-key"
	events := []engine.Event{
		{Kind: engine.Started, At: 10},
		{Kind: engine.Dispatched, At: 11, Changes: engine.Changes{Invocations: []engine.Invocation{
			{ID: 1, Kind: "signal", Name: name}, {ID: 2, Kind: "signal", Name: name},
		}}, Signals: []engine.SignalWait{{Invocation: 1, Name: name, Key: key, Deadline: 18}, {Invocation: 2, Name: name, Key: key, Deadline: 19}}},
	}
	if _, err := engine.Inspect(events); err == nil || !strings.Contains(err.Error(), key) {
		t.Fatalf("invalid test journal: %v", err)
	}
	store := &captureStore{rows: []insights.Projection{captureProjection("private-id", 10)}, events: map[string][]engine.Event{"private-id": events}}
	if w, err := Capture(t.Context(), store, insights.Query{From: 1, To: 20}, nil, 0); w != nil || err == nil || strings.Contains(err.Error(), "private") {
		t.Fatalf("expected a safe inspection error: %+v %v", w, err)
	}
}
