package simulation

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"nebula/internal/binding"
	"nebula/internal/engine"
	"nebula/internal/insights"
	"nebula/internal/scheduler"
)

func TestCaptureLogicalBindings(t *testing.T) {
	const id = "private-run"
	req := []binding.Request{
		{Env: "DB", Name: "orders", Type: "database/v1"},
		{Env: "KEY", Name: "api-key"},
		{Env: "SECOND_KEY", Name: "api-key"},
	}
	opt := &scheduler.Options{Bindings: req, Concurrency: scheduler.Concurrency{Group: "private-input", Limit: 1}}
	events := []engine.Event{
		{Kind: engine.Started, At: 10},
		{Kind: engine.Ready, At: 12, Changes: engine.Changes{Invocations: []engine.Invocation{{ID: 1, Kind: "step", Name: "query", Handler: "exec"}}},
			Attempts: []engine.Attempt{{Invocation: 1, Number: 1, Options: opt, Input: json.RawMessage(`"/private/path"`)}}},
		{Kind: engine.Authorized, At: 13, Authorizations: []engine.Authorization{{Invocation: 1, Number: 1, Agent: "worker"}}},
		captureSuccess(1, 15, 25), {Kind: engine.Finished, At: 30},
	}
	scope := &scheduler.Scope{Agents: map[string]string{"worker": "ci"}, BindingUses: map[string]bool{"secret:private-grant": true}}
	store := policyStore{
		&captureStore{rows: []insights.Projection{captureProjection(id, 10)}, events: map[string][]engine.Event{id: events}},
		map[string]RunPolicy{id: {Scope: scope, SubmittedUs: 10}},
	}
	q := insights.Query{From: 1, To: 100}
	w, err := Capture(t.Context(), store, q, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	if w.Runs[0].Scope.BindingUses != nil || len(scope.BindingUses) != 1 || opt.Concurrency.Group != "private-input" {
		t.Fatal("captured live grants or mutated source")
	}
	data, err := json.Marshal(w)
	if err != nil || strings.Contains(string(data), "private") {
		t.Fatalf("unsafe export: %s (%v)", data, err)
	}
	var portable Workload
	if err := json.Unmarshal(data, &portable); err != nil {
		t.Fatal(err)
	}
	if err := Validate(&portable, Scenario{}); err != nil {
		t.Fatal(err)
	}
	a, step := portable.Agents[0], portable.Runs[0].Steps[0]
	if a.ID != "worker" || len(a.Bindings) != 2 || a.Bindings[0].Name != "api-key" || a.Bindings[1].Name != "orders" ||
		!slices.Equal(step.Options.Bindings, req) || !a.Fits(step.Handler, *step.Options) {
		t.Fatalf("lost or duplicated inferred dependency: %s", data)
	}
	got, err := Simulate(t.Context(), &portable, Options{})
	if err != nil || got.Passed != 1 {
		t.Fatalf("inferred replay: %+v, %v", got.Metrics, err)
	}

	// A recorded snapshot overrides inference. The job must wait for the
	// missing resource even though this agent already has the direct secret.
	a.Bindings[0].Digest, a.Bindings[1].Digest = strings.Repeat("b", 64), strings.Repeat("a", 64)
	early := a
	early.Bindings = a.Bindings[:1]
	fleet := []FleetChange{{AtUs: 1, Agents: []scheduler.Agent{early}}, {AtUs: 20, Agents: []scheduler.Agent{a}}}
	w, err = Capture(t.Context(), store, q, fleet, 0)
	if err != nil {
		t.Fatal(err)
	}
	got, err = Simulate(t.Context(), w, Options{})
	if err != nil || got.Passed != 1 || got.QueueUs != 8 || !slices.Equal(w.Changes[0].Agents[0].Bindings, a.Bindings) {
		t.Fatalf("recorded replay: %+v, %v", got.Metrics, err)
	}
	a.Bindings[1].Digest = "/private/config"
	if got, err := Capture(t.Context(), store, q, fleet, 0); got != nil || err == nil || strings.Contains(err.Error(), "private") {
		t.Fatalf("unsafe fleet metadata: %v, %v", got, err)
	}
	req[0].Name = "/private/path"
	if got, err := Capture(t.Context(), store, q, nil, 0); got != nil || err == nil || strings.Contains(err.Error(), "private") {
		t.Fatalf("unsafe journal metadata: %v, %v", got, err)
	}
}

func TestAnalyzeBindingBudgets(t *testing.T) {
	w := studyWorkload()
	w.Agents[0].Bindings = []binding.Capability{{Name: "token", Digest: strings.Repeat("a", 64)}}
	w.Runs[0].Steps[0] = Step{Name: "exec", Options: &scheduler.Options{Bindings: []binding.Request{{Env: "TOKEN", Name: "token"}}}}
	for _, s := range []Scenario{
		{Frequency: 10},
		{Fleet: map[string]Pool{"linux": {Replicas: new(10)}}},
	} {
		if _, err := Analyze(t.Context(), w, s, Options{MaxItems: 25}); !errors.Is(err, errExpansion) {
			t.Errorf("unbounded binding expansion for %+v: %v", s, err)
		}
	}
	flow := &studyFlow{steps: slices.Repeat(w.Runs[0].Steps, 4)}
	opt := Options{MaxItems: 7, Flow: func(context.Context, Run) (Flow, error) { return flow, nil }}
	if _, err := Analyze(t.Context(), w, Scenario{}, opt); !errors.Is(err, errExpansion) || !flow.closed {
		t.Errorf("unbounded dynamic bindings: %v", err)
	}
}
