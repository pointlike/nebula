package fleet

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"nebula/internal/binding"
	"nebula/internal/scheduler"
	"nebula/internal/simulation"
)

func bindingWorker(id string, caps ...binding.Capability) Agent {
	a := worker(id)
	a.Handlers = []string{"exec", "acme.query"}
	a.Bindings = caps
	return a
}

func TestInspectBindingRemovesOnlySelectedGrant(t *testing.T) {
	db := binding.Capability{Name: "orders", Type: "database/v1", Digest: strings.Repeat("a", 64)}
	key := binding.Capability{Name: "token", Digest: strings.Repeat("b", 64)}
	expected := []binding.Capability{db, key}
	stale := db
	stale.Digest = strings.Repeat("c", 64)
	agents := []Agent{
		bindingWorker("b", db), bindingWorker("a", db, key), bindingWorker("held", db),
		bindingWorker("stale", stale), bindingWorker("plain"),
	}
	agents[2].ManualDrain = true
	if got := BindingAgents(db, agents); !slices.Equal(got, []string{"a", "b"}) {
		t.Fatalf("available agents: %v", got)
	}
	resource := binding.Request{Env: "DB", Name: db.Name, Type: db.Type}
	secret := binding.Request{Env: "TOKEN", Name: key.Name}
	query := simulation.Step{Name: "query", Handler: "acme.query", DurationUs: 1, Options: &scheduler.Options{Bindings: []binding.Request{resource}}}
	onA := &scheduler.Scope{Agents: map[string]string{"a": "ci"}}
	history := &simulation.Workload{
		Version: simulation.Version, DurationUs: 100, Warnings: []string{"partial capture"}, Rejected: 3,
		Drained: []string{"a"}, Changes: []simulation.FleetChange{{AtUs: 2, Agents: []scheduler.Agent{agents[1].Agent}}},
		Config: scheduler.Config{Queues: map[string]scheduler.Queue{"hold": {Weight: 1}}}, Paused: []string{"hold"},
		Runs: []simulation.Run{
			{Pipeline: "shared", AtUs: 10, Steps: []simulation.Step{query}},
			{Pipeline: "shared", Steps: []simulation.Step{query}},
			{Pipeline: "scoped", Scope: onA, Steps: []simulation.Step{query}},
			{Pipeline: "mixed", Steps: []simulation.Step{{Name: "exec", Options: &scheduler.Options{Bindings: []binding.Request{resource, secret}}}}},
			{Pipeline: "sign", Steps: []simulation.Step{{Name: "exec", Options: &scheduler.Options{Bindings: []binding.Request{secret}}}}},
			{Pipeline: "unrelated", Scope: onA, Steps: []simulation.Step{{Name: db.Name, Handler: "exec", DurationUs: 1}}},
			{Pipeline: "paused", Policy: scheduler.Policy{Queue: "hold"}, Steps: []simulation.Step{query}},
			{Pipeline: "absent", Steps: []simulation.Step{{Name: "missing"}}},
		},
	}
	for _, tc := range []struct {
		name                              string
		selected, removed, users, stalled []string
		passed                            int
	}{
		{db.Name, []string{"a"}, []string{"a"}, []string{"mixed", "paused", "scoped", "shared"}, []string{"mixed", "scoped"}, 4},
		{db.Name, nil, []string{"a", "b"}, []string{"mixed", "paused", "scoped", "shared"}, []string{"mixed", "scoped", "shared"}, 2},
		{key.Name, nil, []string{"a"}, []string{"mixed", "sign"}, []string{"mixed", "sign"}, 4},
	} {
		req := BindingRequest{Name: tc.name, Agents: tc.selected, Since: "6h"}
		v, err := InspectBinding(t.Context(), expected, agents, req, history)
		if err != nil {
			t.Fatal(err)
		}
		if v.Name != tc.name || v.Since != req.Since || !slices.Equal(v.Removed, tc.removed) || !slices.Equal(v.Pipelines, tc.users) ||
			!slices.Equal(v.Stalled, tc.stalled) || v.Baseline == nil || v.Baseline.Passed != 6 || v.Baseline.Blocked != 2 ||
			v.Projected == nil || v.Projected.Passed != tc.passed || v.Projected.Blocked != 8-tc.passed {
			t.Fatalf("request %+v: %+v, baseline %+v, projected %+v", req, v, v.Baseline, v.Projected)
		}
		if !mentions(v.Warnings, "partial capture") || !mentions(v.Warnings, "3 rejected") || !mentions(v.Warnings, "unfinished") ||
			!mentions(v.Warnings, "paused") || mentions(v.Warnings, "no available provider") != (tc.selected == nil) {
			t.Fatalf("missing caveats: %v", v.Warnings)
		}
		slices.Reverse(agents)
		again, err := InspectBinding(t.Context(), expected, agents, req, history)
		if err != nil || !reflect.DeepEqual(v, again) {
			t.Fatalf("depends on inventory order: %+v, %v", again, err)
		}
		slices.Reverse(agents)
	}
	if !slices.Equal(agents[1].Bindings, expected) || agents[3].Bindings[0] != stale || history.Runs[0].AtUs != 10 ||
		len(history.Changes) != 1 || len(history.Drained) != 1 {
		t.Fatal("mutated caller's inventory or history")
	}
}

func TestInspectBindingSelectionAndPartialData(t *testing.T) {
	c := binding.Capability{Name: "token", Digest: strings.Repeat("a", 64)}
	expected := []binding.Capability{c}
	agents := []Agent{bindingWorker("a", c), worker("b")}
	for _, req := range []BindingRequest{
		{}, {Name: "unknown"}, {Name: "/private/path"}, {Name: c.Name, Agents: []string{""}},
		{Name: c.Name, Agents: []string{"a", "missing"}}, {Name: c.Name, Agents: []string{"a", "a"}}, {Name: c.Name, Agents: []string{"b"}},
	} {
		if _, err := InspectBinding(t.Context(), expected, agents, req, nil); err == nil || strings.Contains(err.Error(), "private") {
			t.Errorf("bad request %+v: %v", req, err)
		}
	}
	req := BindingRequest{Name: c.Name, Agents: []string{"a"}}
	if _, err := InspectBinding(t.Context(), expected, []Agent{agents[0], agents[0]}, req, nil); err == nil {
		t.Fatal("accepted duplicate provider ID")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := InspectBinding(ctx, expected, agents, req, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled inspection: %v", err)
	}
	v, err := InspectBinding(t.Context(), expected, agents, req, nil)
	if err != nil || v.Baseline != nil || v.Projected != nil || len(v.Removed) != 1 || !mentions(v.Warnings, "No historical") {
		t.Fatalf("missing history: %+v, %v", v, err)
	}
	history := &simulation.Workload{
		Version: simulation.Version, DurationUs: 20,
		Runs: []simulation.Run{{Pipeline: "deploy", Steps: []simulation.Step{{Name: "exec", Options: &scheduler.Options{
			Bindings: []binding.Request{{Name: c.Name, Env: "TOKEN"}},
		}}}}},
	}
	agents[0].Bindings[0].Digest = strings.Repeat("b", 64)
	v, err = InspectBinding(t.Context(), expected, agents, req, history)
	if err != nil || !mentions(v.Warnings, "mismatch") || len(v.Removed) != 0 || !slices.Equal(v.Pipelines, []string{"deploy"}) ||
		v.Baseline == nil || v.Baseline.Blocked != 1 || v.Projected == nil || *v.Projected != *v.Baseline || len(v.Stalled) != 0 {
		t.Fatalf("incompatible grant: %+v, %v", v, err)
	}
	agents[0].Bindings[0] = c
	history.Runs[0].Steps[0].After = make([]int, 250_000)
	v, err = InspectBinding(t.Context(), expected, agents, req, history)
	if err != nil || v.Baseline != nil || v.Projected != nil || !mentions(v.Warnings, "budget") || !slices.Equal(v.Pipelines, []string{"deploy"}) {
		t.Fatalf("oversized replay: %+v, %v", v, err)
	}
}

func TestMaintenanceRespectsBindingCapacity(t *testing.T) {
	c := binding.Capability{Name: "token", Digest: strings.Repeat("a", 64)}
	agents := []Agent{bindingWorker("a", c), bindingWorker("b")}
	step := simulation.Step{Name: "exec", Options: &scheduler.Options{Bindings: []binding.Request{{Name: c.Name, Env: "TOKEN"}}}}
	history := &simulation.Workload{Version: simulation.Version, DurationUs: 10, Runs: []simulation.Run{{Pipeline: "deploy", Steps: []simulation.Step{step}}}}
	p := planFor(t, agents, Request{Kind: "maintenance"}, history)
	if p.Baseline == nil || p.Baseline.Completed != 1 || len(p.Batches) != 2 || !slices.Equal(p.Batches[0].Stalled, []string{"deploy"}) ||
		len(p.Batches[1].Stalled) != 0 || !mentions(p.Warnings, `last available provider of binding "token"`) {
		t.Fatalf("incorrect maintenance forecast: %+v", p)
	}
}
