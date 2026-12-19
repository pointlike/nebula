package engine

import (
	"context"
	"encoding/json"
	"errors"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"nebula/internal/environment"
	"nebula/internal/scheduler"
)

// Keep the same split as the durable adapter: normal replay cannot see
// private command inputs. After pruning, only the diagnostic is readable.
type diagnosticHistory map[string][]Event

func (h diagnosticHistory) Load(_ context.Context, id string) ([]Event, error) {
	events := slices.Clone(h[id])
	for i := range events {
		events[i].Attempts = slices.Clone(events[i].Attempts)
		for j := range events[i].Attempts {
			events[i].Attempts[j].Input = nil
		}
	}
	return events, nil
}

func (h diagnosticHistory) LoadRerun(_ context.Context, id string) ([]Event, error) {
	if h[id] == nil {
		return nil, errors.New("retired run")
	}
	return h[id], nil
}

func (h diagnosticHistory) Append(_ context.Context, id string, version int, e Event) error {
	if version != len(h[id]) {
		return ErrConflict
	}
	h[id] = append(h[id], e)
	return nil
}

func TestDiagnosticIsolatedExecutionAndReplay(t *testing.T) {
	input := ` { "resolved": "` + strings.Repeat("x", PreviewLimit+1) + `" } `
	pin := environment.Pin{Version: 1, Executor: "host", OS: runtime.GOOS, Arch: runtime.GOARCH}
	opt := &scheduler.Options{
		Environment: &environment.Spec{Name: "tools", Image: "tools:v1", Network: "none", Pin: &pin},
		TimeoutMs:   5000, QueueTimeoutMs: 30000, Concurrency: scheduler.Concurrency{Group: "build", Limit: 1},
	}
	retry := &Retry{Attempts: 2, When: &RetryWhen{Kinds: []string{"handler"}}}
	source := []Event{
		{Kind: Started, Definition: "v1"},
		{Kind: Dispatched, Changes: Changes{Invocations: []Invocation{
			{ID: 1, Kind: "pipeline", Name: "original"},
			{ID: 2, Kind: "step", Name: "producer", Parent: 1},
			{ID: 3, Kind: "step", Name: "compile", Handler: "exec", Parent: 1, Data: []ID{2}},
			{ID: 4, Kind: "step", Name: "publish", Parent: 1, Control: []ID{3}},
		}}, Attempts: planAttempts(2)},
		{Kind: Completed, Results: planResults(2)},
		{Kind: Ready, Attempts: []Attempt{{Invocation: 3, Number: 1, Input: []byte(input), InputHash: digest([]byte(input)),
			Options: opt, Retry: retry, Recovery: "repeat"}}},
		{Kind: Authorized, Authorizations: []Authorization{{Invocation: 3, Number: 1, Agent: "original-agent"}}},
		{Kind: Completed, Results: planResults(3)},
		{Kind: Dispatched, Attempts: planAttempts(4)},
		{Kind: Completed, Results: planResults(4)},
		{Kind: Finished, Changes: Changes{Settled: []Settlement{{1, "passed"}}}},
	}
	req := Rerun{Source: "src", Mode: "selected", Steps: []ID{3}, Only: true}
	plan, err := PlanRerun(t.Context(), req, source, func(context.Context, string, json.RawMessage) error {
		t.Fatal("verified an unrelated output")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	checkPlan(t, plan, []ID{3}, nil, []ID{2, 4})
	h := diagnosticHistory{"src": source}
	var starts atomic.Int32
	var resolutions int
	run := Run{
		ID: "diag", Definition: "v1", History: h, Rerun: &plan.Rerun,
		ResolveEnvironment: func(_ context.Context, spec environment.Spec, _ scheduler.Requirements) (environment.Pin, error) {
			if spec.Pin != nil || spec.Name != "tools" {
				t.Fatalf("unexpected authored environment %+v", spec)
			}
			resolutions++
			return pin, nil
		},
		Steps: Registry{"exec": func(ctx context.Context, b json.RawMessage) (Result, error) {
			n := starts.Add(1)
			name, id, attempt := ObservedAttempt(ctx)
			if name != "diag" || id != 2 || attempt != int(n) || string(b) != input {
				t.Errorf("unexpected diagnostic command %q step %d attempt %d, input length %d", name, id, attempt, len(b))
			}
			if n == 1 {
				return Result{}, errors.New("transient")
			}
			return Result{Output: json.RawMessage(`"rebuilt"`)}, nil
		}},
	}
	next := func([]Result) (Turn, error) {
		t.Fatal("diagnostic entered the original pipeline body")
		return Turn{}, nil
	}
	execute := func() {
		t.Helper()
		output, err := run.Execute(t.Context(), next)
		if err != nil || string(output) != `["rebuilt"]` || starts.Load() != 2 || resolutions != 1 {
			t.Fatalf("output %s, error %v, starts %d, resolutions %d", output, err, starts.Load(), resolutions)
		}
	}
	execute()
	trace, err := Inspect(h["diag"])
	if err != nil || len(trace.Nodes) != 2 || trace.Nodes[0].Status != "passed" || len(h["diag"][1].Attempts) != 1 {
		t.Fatalf("diagnostic trace %+v, error %v", trace, err)
	}
	n := trace.Nodes[1]
	if n.Name != "compile" || n.Handler != "exec" || n.Parent != 1 || len(n.Data)+len(n.Control) != 0 ||
		n.Agent != "local" || n.Recovery != "repeat" || !n.Retry.Equal(retry) || n.Attempts != 2 || !sameOptions(opt, n.Options) || opt.Environment.Pin == nil {
		t.Fatalf("unexpected command or scheduling history: %+v", n)
	}
	delete(h, "src")
	run.Resume, run.Rerun, run.Steps, run.ResolveEnvironment = true, nil, nil, nil
	execute()
	h["diag"][1].Attempts[0].Input = []byte(`"corrupt"`)
	if _, err := run.Execute(t.Context(), next); err == nil || strings.Contains(err.Error(), "corrupt") {
		t.Fatalf("corrupted diagnostic input: %v", err)
	}
}

func TestDiagnosticPreflightFailureReplaysWithoutSource(t *testing.T) {
	h := diagnosticHistory{"src": simplePlanSource()}
	req := &Rerun{Root: "src", Source: "src", Mode: "selected", Only: true, Steps: []ID{1}}
	run := Run{ID: "diag", History: h, Definition: "v1", Rerun: req}
	never := func([]Result) (Turn, error) {
		t.Fatal("diagnostic invoked the original orchestration")
		return Turn{}, nil
	}
	_, first := run.Execute(t.Context(), never)
	if first == nil || len(h["diag"]) != 2 || h["diag"][1].Kind != Finished {
		t.Fatalf("expected a missing handler failure, got %v", first)
	}
	delete(h, "src")
	run.Resume, run.Rerun = true, nil
	if _, err := run.Execute(t.Context(), never); err == nil || err.Error() != first.Error() {
		t.Fatalf("replayed error %v, want %v", err, first)
	}
}

func TestDiagnosticWaitsForEveryResult(t *testing.T) {
	source := simplePlanSource()
	req := Rerun{Source: "src", Mode: "selected", Steps: []ID{2, 1}, Only: true}
	plan, err := PlanRerun(t.Context(), req, source, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, fail := range []bool{false, true} {
		next, err := diagnosticAdvance(plan, source)
		if err != nil {
			t.Fatal(err)
		}
		start, err := next(nil)
		if err != nil || len(start.Commands) != 2 || string(start.Commands[0].Input) != "1" || string(start.Commands[1].Input) != "2" {
			t.Fatalf("initial turn %+v, error %v", start, err)
		}
		first := Result{Invocation: 3, Output: json.RawMessage("42")}
		if fail {
			first = Result{Invocation: 3, Error: "private failure"}
		}
		mid, err := next([]Result{first})
		if err != nil || mid.Output != nil || len(mid.Settled)+len(mid.Commands) != 0 {
			t.Fatalf("ended early: %+v, error %v", mid, err)
		}
		end, err := next([]Result{{Invocation: 2, Output: json.RawMessage("true")}})
		if fail {
			if err == nil || !strings.Contains(err.Error(), "step 2") || end.Output != nil || !slices.Equal(end.Settled, []Settlement{{1, "failed"}}) {
				t.Fatalf("lost failure: %+v, error %v", end, err)
			}
		} else if err != nil || string(end.Output) != `[true,42]` || !slices.Equal(end.Settled, []Settlement{{1, "passed"}}) {
			t.Fatalf("unordered results: %+v, error %v", end, err)
		}
	}
}

func TestDiagnosticRejectsUnusableInputs(t *testing.T) {
	req := Rerun{Source: "src", Mode: "selected", Steps: []ID{1}, Only: true}
	for _, input := range []string{"", `"private"`, `not JSON`} {
		source := simplePlanSource()
		a := &source[1].Attempts[0]
		a.Input = []byte(input)
		if input == "not JSON" {
			a.InputHash = digest(a.Input)
		}
		if _, err := PlanRerun(t.Context(), req, source, nil); err == nil || strings.Contains(err.Error(), "private") {
			t.Errorf("diagnostic planning: %v", err)
		}
		if _, err := diagnosticAdvance(&RerunPlan{Rerun: req}, source); err == nil {
			t.Error("constructed a diagnostic with unusable input")
		}
	}
}

func TestDiagnosticCanceledAfterSourceRetirement(t *testing.T) {
	req := &Rerun{Source: "retired", Root: "original", Mode: "selected", Steps: []ID{42}, Only: true}
	h := diagnosticHistory{"diag": {
		{Kind: Started, Definition: "v1", Rerun: req},
		{Kind: Ready, Changes: Changes{Invocations: []Invocation{
			diagnosticRoot(), {ID: 2, Kind: "step", Name: "echo", Parent: 1},
		}}, Attempts: planAttempts(2)},
	}}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	run := Run{ID: "diag", History: h, Definition: "v1", Resume: true,
		Steps: Registry{"echo": func(ctx context.Context, b json.RawMessage) (Result, error) {
			cancel()
			return Result{}, ctx.Err()
		}},
	}
	if _, err := run.Execute(ctx, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("diagnostic cancellation: %v", err)
	}
	trace, err := Inspect(h["diag"])
	if err != nil || trace.Status != Canceled || trace.Nodes[1].Status != Canceled || trace.Nodes[1].CompletedAttempts != 1 {
		t.Fatalf("incomplete diagnostic cancellation: %+v, %v", trace, err)
	}
}
