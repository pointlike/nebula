package engine

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func planAttempts(ids ...ID) []Attempt {
	var attempts []Attempt
	for _, id := range ids {
		input := json.RawMessage(strconv.Itoa(int(id)))
		attempts = append(attempts, Attempt{Invocation: id, Number: 1, Input: input, InputHash: digest(input)})
	}
	return attempts
}

func planResults(ids ...ID) []Result {
	var results []Result
	for _, id := range ids {
		results = append(results, Result{Invocation: id, Attempt: 1, Output: json.RawMessage(strconv.Itoa(int(id)))})
	}
	return results
}

func checkPlan(t *testing.T, plan *RerunPlan, run, reuse, skip []ID) {
	t.Helper()
	byAction := map[string][]ID{"run": run, "reuse": reuse, "skip": skip}
	var last ID
	for _, d := range plan.Decisions {
		want := byAction[d.Action]
		if len(want) == 0 || want[0] != d.ID || d.ID <= last || d.Name == "" || d.Reason == "" {
			t.Fatalf("unexpected decision %+v; remaining %v", d, byAction)
		}
		byAction[d.Action], last = want[1:], d.ID
	}
	for action, ids := range byAction {
		if len(ids) != 0 {
			t.Fatalf("missing %s decisions for %v", action, ids)
		}
	}
}

// The outer consumer and join are declared before the inline body. Steps
// 9 and 10 share a handler, but only 9 is selected in the first case.
func TestPlanRerunInlineGraph(t *testing.T) {
	events := []Event{
		{Kind: Started, Rerun: &Rerun{Mode: "all", Root: "original", Source: "previous"}},
		{Kind: Dispatched, Changes: Changes{Invocations: []Invocation{
			{ID: 1, Kind: "pipeline", Name: "root"},
			{ID: 2, Kind: "step", Name: "seed", Parent: 1},
			{ID: 3, Kind: "step", Name: "parallel", Parent: 1},
			{ID: 4, Kind: "pipeline", Name: "outer", Parent: 1, Data: []ID{2}},
			{ID: 5, Kind: "step", Name: "consume", Parent: 1, Data: []ID{4}},
			{ID: 6, Kind: "join", Name: "all", Parent: 1, Control: []ID{3, 5}},
			{ID: 7, Kind: "step", Name: "publish", Parent: 1, Control: []ID{6}},
		}}, Attempts: planAttempts(2, 3)},
		{Kind: Completed, Results: planResults(3, 2)},
		{Kind: Dispatched, Changes: Changes{Invocations: []Invocation{
			{ID: 8, Kind: "pipeline", Name: "inner", Parent: 4},
			{ID: 9, Kind: "step", Name: "left", Handler: "build", Parent: 8},
			{ID: 10, Kind: "step", Name: "right", Handler: "build", Parent: 8},
			{ID: 11, Kind: "step", Name: "outer sibling", Parent: 4},
			{ID: 12, Kind: "step", Name: "after inner", Parent: 4, Control: []ID{8}},
		}}, Attempts: planAttempts(9, 10, 11)},
		{Kind: Completed, Results: planResults(9, 10, 11)},
		{Kind: Dispatched, Changes: Changes{Settled: []Settlement{{8, "passed"}}}, Attempts: planAttempts(12)},
		{Kind: Completed, Results: planResults(12)},
		{Kind: Dispatched, Changes: Changes{Settled: []Settlement{{4, "passed"}}}, Attempts: planAttempts(5)},
		{Kind: Completed, Results: planResults(5)},
		{Kind: Dispatched, Changes: Changes{Settled: []Settlement{{6, "passed"}}}, Attempts: planAttempts(7)},
		{Kind: Completed, Results: planResults(7)},
		{Kind: Finished, Changes: Changes{Settled: []Settlement{{1, "passed"}}}},
	}
	var checked []string
	verify := func(_ context.Context, target string, output json.RawMessage) error {
		checked = append(checked, target+":"+string(output))
		return nil
	}
	req := Rerun{Source: "latest", Root: "untrusted", Mode: "selected", Steps: []ID{9}}
	plan, err := PlanRerun(t.Context(), req, events, verify)
	if err != nil {
		t.Fatal(err)
	}
	checkPlan(t, plan, []ID{5, 7, 9, 12}, []ID{2, 3, 10, 11}, nil)
	slices.Sort(checked)
	if plan.Root != "original" || !slices.Equal(checked, []string{"build:10", "outer sibling:11", "parallel:3", "seed:2"}) {
		t.Fatalf("root %q, verified %v", plan.Root, checked)
	}

	// Invalidating an input must enter the entire body even if a member
	// already dirtied its output. The other branch remains reusable.
	req.Steps = []ID{9, 2}
	plan, err = PlanRerun(t.Context(), req, events, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(plan.Steps, []ID{2, 9}) || !slices.Equal(req.Steps, []ID{9, 2}) {
		t.Fatalf("selection %v, request %v", plan.Steps, req.Steps)
	}
	checkPlan(t, plan, []ID{2, 5, 7, 9, 10, 11, 12}, []ID{3}, nil)
}

func TestPlanRerunFailedUsesFinalOutcome(t *testing.T) {
	attempts := planAttempts(3, 4)
	attempts[0].Retry = &Retry{Attempts: 2}
	retry := attempts[0]
	retry.Number, retry.Input = 2, nil
	events := []Event{
		{Kind: Started},
		{Kind: Dispatched, Changes: Changes{Invocations: []Invocation{
			{ID: 1, Kind: "pipeline", Name: "root"},
			{ID: 2, Kind: "pipeline", Name: "inner", Parent: 1},
			{ID: 3, Kind: "step", Name: "flaky", Parent: 2},
			{ID: 4, Kind: "step", Name: "broken", Parent: 2},
			{ID: 5, Kind: "step", Name: "blocked", Parent: 2, Data: []ID{4}},
			{ID: 6, Kind: "step", Name: "cleanup", Parent: 1, Control: []ID{2}},
		}}, Attempts: attempts},
		{Kind: Completed, At: 10, Results: []Result{
			{Invocation: 3, Attempt: 1, Error: "temporary", Failure: &Failure{Kind: "handler"}, RetryAt: 10},
			{Invocation: 4, Attempt: 1, Error: "failed", Failure: &Failure{Kind: "handler"}},
		}},
		{Kind: Fired, At: 10, Timers: []Timer{{3, 10}}, Attempts: []Attempt{retry}},
		{Kind: Completed, Results: []Result{{Invocation: 3, Attempt: 2, Output: json.RawMessage("true")}}},
		{Kind: Dispatched, Changes: Changes{Settled: []Settlement{{5, "blocked"}, {2, "failed"}}}, Attempts: planAttempts(6)},
		{Kind: Completed, Results: planResults(6)},
		{Kind: Finished, Failure: "failed", Changes: Changes{Settled: []Settlement{{1, "failed"}}}},
	}
	plan, err := PlanRerun(t.Context(), Rerun{Source: "job", Mode: "failed"}, events, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(plan.Steps, []ID{4}) || plan.Root != "job" {
		t.Fatalf("rerun %+v", plan.Rerun)
	}
	checkPlan(t, plan, []ID{4, 5, 6}, []ID{3}, nil)
	if _, err := PlanRerun(t.Context(), plan.Rerun, events, nil); err != nil {
		t.Fatalf("rebuilding the recorded plan: %v", err)
	}
	plan, err = PlanRerun(t.Context(), Rerun{Source: "job", Mode: "selected", Steps: []ID{3}}, events, nil)
	if err != nil {
		t.Fatal(err)
	}
	checkPlan(t, plan, []ID{3, 4, 5, 6}, nil, nil)
	events[3].Attempts[0].InputHash = digest([]byte("other"))
	if _, err := PlanRerun(t.Context(), plan.Rerun, events, nil); err == nil {
		t.Fatal("accepted a retry with a different input")
	}
}

func TestPlanRerunFreshWaitsAndScopes(t *testing.T) {
	events := []Event{
		{Kind: Started},
		{Kind: Dispatched, At: 1, Changes: Changes{Invocations: []Invocation{
			{ID: 1, Kind: "step", Name: "selected"},
			{ID: 2, Kind: "step", Name: "independent"},
			{ID: 3, Kind: "pipeline", Name: "scratch", Handler: "workspace"},
			{ID: 4, Kind: "step", Name: "compile", Handler: "workspace.exec", Parent: 3},
			{ID: 5, Kind: "step", Name: "snapshot", Handler: "workspace.snapshot", Parent: 3, Control: []ID{4}},
			{ID: 6, Kind: "timer", Name: "sleep"},
			{ID: 7, Kind: "child", Name: "subrun"},
			{ID: 8, Kind: "signal", Name: "approval"},
			{ID: 9, Kind: "step", Name: "after scope", Data: []ID{3}},
			{ID: 10, Kind: "step", Name: "after timer", Control: []ID{6}},
			{ID: 11, Kind: "step", Name: "after child", Data: []ID{7}},
			{ID: 12, Kind: "step", Name: "after signal", Data: []ID{8}},
		}}, Attempts: planAttempts(1, 2, 4),
			Timers: []Timer{{6, 2}}, Signals: []SignalWait{{8, "approval", "key", 3}},
			Children: []ChildRequest{{Invocation: 7, ID: ChildID("src", 7), Name: "subrun", InputHash: digest([]byte("null"))}}},
		{Kind: Completed, Results: planResults(1, 2, 4)},
		{Kind: Dispatched, Attempts: planAttempts(5)},
		{Kind: Completed, Results: planResults(5)},
		{Kind: Fired, At: 2, Timers: []Timer{{6, 2}}},
		{Kind: Signaled, At: 3, Signal: &SignalResolution{Invocation: 8}},
		{Kind: ChildCompleted, At: 4, Results: []Result{{Invocation: 7, Output: json.RawMessage("null")}}},
		{Kind: Dispatched, Changes: Changes{Settled: []Settlement{{3, "passed"}}}, Attempts: planAttempts(9, 10, 11, 12)},
		{Kind: Completed, Results: planResults(9, 10, 11, 12)},
		{Kind: Finished},
	}
	req := Rerun{Source: "src", Mode: "selected", Steps: []ID{1}}
	plan, err := PlanRerun(t.Context(), req, events, nil)
	if err != nil {
		t.Fatal(err)
	}
	checkPlan(t, plan, []ID{1, 4, 5, 6, 7, 8, 9, 10, 11, 12}, []ID{2}, nil)
	for _, id := range []ID{3, 4, 5, 6, 7, 8} {
		req.Steps, req.Only = []ID{id}, true
		if _, err := PlanRerun(t.Context(), req, events, nil); err == nil {
			t.Errorf("allowed invocation %d in isolation", id)
		}
	}
}

func simplePlanSource() []Event {
	return []Event{
		{Kind: Started, Definition: "v1"},
		{Kind: Dispatched, Changes: Changes{Invocations: []Invocation{
			{ID: 1, Kind: "step", Name: "a"},
			{ID: 2, Kind: "step", Name: "b"},
		}}, Attempts: planAttempts(1, 2)},
		{Kind: Completed, Results: planResults(1, 2)},
		{Kind: Finished},
	}
}

func TestPlanRerunRejectsInvalidSourceAndSelection(t *testing.T) {
	for _, req := range []Rerun{
		{Source: ChildID("parent", 1), Mode: "all"},
		{Source: "src", Mode: "all", Only: true},
		{Source: "src", Mode: "all", Steps: []ID{1}},
		{Source: "src", Mode: "failed", Only: true},
		{Source: "src", Mode: "unknown"},
		{Source: "src", Mode: "selected"},
		{Source: "src", Mode: "selected", Steps: []ID{1, -1}},
		{Source: "src", Mode: "selected", Steps: []ID{1, 1}},
		{Source: "src", Mode: "selected", Steps: []ID{3}},
		{Source: "src", Mode: "failed"},
	} {
		if _, err := PlanRerun(t.Context(), req, simplePlanSource(), nil); err == nil {
			t.Errorf("accepted %+v", req)
		}
	}
	req := Rerun{Source: "src", Mode: "selected", Steps: []ID{1}}
	for name, damage := range map[string]func([]Event) []Event{
		"not terminal":   func(e []Event) []Event { return e[:3] },
		"missing result": func(e []Event) []Event { e[2].Results = e[2].Results[:1]; return e },
		"diagnostic":     func(e []Event) []Event { e[0].Rerun = &Rerun{Only: true, Root: "src"}; return e },
		"bad JSON":       func(e []Event) []Event { e[2].Results[1].Output = []byte("private"); return e },
		"hash mismatch": func(e []Event) []Event {
			e[2].Results[1].Checkpoint = &Checkpoint{Size: 1, Hash: digest([]byte("1"))}
			return e
		},
		"missing private output": func(e []Event) []Event {
			e[2].Results[1].Checkpoint = &Checkpoint{Size: 1, Hash: digest([]byte("2"))}
			e[2].Results[1].Output = nil
			return e
		},
		"untrusted metadata": func(e []Event) []Event { e[1].Invocations[0].Kind = "private"; return e },
		"verification":       func(e []Event) []Event { return e },
	} {
		t.Run(name, func(t *testing.T) {
			var verify func(context.Context, string, json.RawMessage) error
			if name == "verification" {
				verify = func(context.Context, string, json.RawMessage) error { return errors.New("private") }
			}
			plan, err := PlanRerun(t.Context(), req, damage(simplePlanSource()), verify)
			if err == nil || plan != nil || strings.Contains(err.Error(), "private") {
				t.Fatalf("plan %+v, error %v", plan, err)
			}
		})
	}
	events := simplePlanSource()
	events[2].Results[1] = Result{Invocation: 2, Attempt: 1, Failure: &Failure{Kind: "indeterminate"}, Error: "unknown"}
	if _, err := PlanRerun(t.Context(), req, events, nil); !errors.Is(err, ErrIndeterminate) {
		t.Fatalf("indeterminate sibling: %v", err)
	}
	plan, err := PlanRerun(t.Context(), Rerun{Source: "src", Mode: "all"}, events, nil)
	if err != nil {
		t.Fatal(err)
	}
	checkPlan(t, plan, []ID{1, 2}, nil, nil)
}

func BenchmarkPlanRerunParallel(b *testing.B) {
	for _, count := range []int{1000, 10000} {
		b.Run(strconv.Itoa(count), func(b *testing.B) {
			ids := make([]ID, count)
			invocations := []Invocation{{ID: 1, Kind: "pipeline", Name: "root"}}
			for i := range ids {
				ids[i] = ID(i + 2)
				invocations = append(invocations, Invocation{ID: ids[i], Kind: "step", Name: "build", Parent: 1})
			}
			join := ID(count + 2)
			invocations = append(invocations, Invocation{ID: join, Kind: "join", Name: "all", Parent: 1, Control: ids},
				Invocation{ID: join + 1, Kind: "step", Name: "publish", Parent: 1, Control: []ID{join}})
			events := []Event{
				{Kind: Started},
				{Kind: Dispatched, Changes: Changes{Invocations: invocations}, Attempts: planAttempts(ids...)},
				{Kind: Completed, Results: planResults(ids...)},
				{Kind: Dispatched, Changes: Changes{Settled: []Settlement{{join, "passed"}}}, Attempts: planAttempts(join + 1)},
				{Kind: Completed, Results: planResults(join + 1)},
				{Kind: Finished, Changes: Changes{Settled: []Settlement{{1, "passed"}}}},
			}
			req := Rerun{Source: "src", Mode: "selected", Steps: ids[:count/2]}
			b.ReportAllocs()
			for b.Loop() {
				plan, err := PlanRerun(b.Context(), req, events, nil)
				if err != nil || len(plan.Decisions) != count+1 || plan.Decisions[count].Action != "run" {
					b.Fatalf("incorrect parallel plan: %v", err)
				}
			}
		})
	}
}
