package fleet

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"nebula/internal/extension"
	"nebula/internal/scheduler"
	"nebula/internal/simulation"
)

func releaseBundle() extension.Descriptor {
	return extension.Descriptor{
		Name: "release", Version: "1.0", Protocol: extension.Protocol,
		Digest: strings.Repeat("a", 64), Handlers: []string{"acme.deploy", "acme.sign"},
	}
}

func provider(id string, d extension.Descriptor) Agent {
	a := worker(id)
	a.Extensions = []extension.Descriptor{d}
	a.Handlers = append(a.Handlers, d.Handlers...)
	return a
}

func TestExtensionsDiscovery(t *testing.T) {
	if list := Extensions(nil, nil); list == nil || len(list) != 0 {
		t.Fatalf("empty inventory: %#v", list)
	}
	d := releaseBundle()
	missing, extra := d, d
	missing.Name, missing.Handlers = "missing", []string{"unused.test"}
	extra.Name, extra.Handlers = "extra", []string{"other.test"}
	agents := []Agent{
		provider("offline", d), provider("held", d), provider("enabled", d),
		provider("disabled", d), provider("extra", extra), worker("builtin"),
	}
	agents[0].Connected = false
	agents[1].Maintenance, agents[1].State = true, "verifying"
	agents[3].Handlers = []string{"acme.sign"}
	expected := []extension.Descriptor{missing, d}
	list := Extensions(expected, agents)
	if len(list) != 4 || list[0].Handler != "acme.deploy" || list[1].Handler != "acme.sign" ||
		list[2].Handler != "other.test" || list[3].Handler != "unused.test" {
		t.Fatalf("catalog: %+v", list)
	}
	want := []Provider{
		{Agent: "disabled", Name: d.Name, Version: d.Version, Digest: d.Digest, State: "disabled"},
		{Agent: "enabled", Name: d.Name, Version: d.Version, Digest: d.Digest, State: "available"},
		{Agent: "held", Name: d.Name, Version: d.Version, Digest: d.Digest, State: "verifying"},
		{Agent: "offline", Name: d.Name, Version: d.Version, Digest: d.Digest, State: "offline"},
	}
	if !reflect.DeepEqual(list[0].Expected, &d) || !slices.Equal(list[0].Providers, want) ||
		len(list[1].Providers) != 4 || list[1].Providers[0].State != "available" {
		t.Fatalf("granted bundle: %+v", list[:2])
	}
	if list[2].Expected != nil || len(list[2].Providers) != 1 || list[2].Providers[0].State != "ungranted" ||
		!reflect.DeepEqual(list[3].Expected, &missing) || list[3].Providers == nil || len(list[3].Providers) != 0 {
		t.Fatalf("one-sided entries: %+v", list[2:])
	}
	slices.Reverse(agents)
	if !reflect.DeepEqual(list, Extensions(expected, agents)) {
		t.Fatal("inventory depends on agent order")
	}
	list[0].Expected.Handlers[0] = "changed"
	if d.Handlers[0] != "acme.deploy" {
		t.Fatal("result aliases the caller's grant")
	}
}

func TestExtensionsRequireExactBundle(t *testing.T) {
	d := releaseBundle()
	for _, tc := range []struct {
		field string
		edit  func(*extension.Descriptor)
	}{
		{"name", func(g *extension.Descriptor) { g.Name = "other" }},
		{"version", func(g *extension.Descriptor) { g.Version = "2.0" }},
		{"protocol", func(g *extension.Descriptor) { g.Protocol++ }},
		{"digest", func(g *extension.Descriptor) { g.Digest = strings.Repeat("b", 64) }},
		{"handlers", func(g *extension.Descriptor) { g.Handlers = []string{"acme.deploy"} }},
		{"order", func(g *extension.Descriptor) { g.Handlers = []string{"acme.sign", "acme.deploy"} }},
	} {
		got := d
		tc.edit(&got)
		list := Extensions([]extension.Descriptor{d}, []Agent{provider("agent", got)})
		if len(list[0].Providers) != 1 || list[0].Providers[0].State != "mismatch" {
			t.Errorf("%s mismatch: %+v", tc.field, list)
		}
	}
}

func TestInspectExtensionLosesBundleNotAgent(t *testing.T) {
	d := releaseBundle()
	other := d
	other.Name, other.Handlers = "audit", []string{"other.audit"}
	expected := []extension.Descriptor{other, d}
	agents := []Agent{provider("b", d), provider("a", d), provider("held", d)}
	agents[0].Handlers = []string{"build", "acme.deploy"} // only a sibling of the requested handler
	agents[1].Extensions = append(agents[1].Extensions, other)
	agents[1].Handlers = []string{"acme.deploy", "build", "acme.sign", "other.audit"}
	agents[1].Labels = []string{"hsm"}
	agents[2].ManualDrain = true
	stale := agents[1].Agent
	stale.ID = "obsolete"
	history := &simulation.Workload{
		Version: simulation.Version, DurationUs: 50, Rejected: 3, Warnings: []string{"partial capture"},
		Agents: []scheduler.Agent{stale}, Drained: []string{"a"},
		Changes: []simulation.FleetChange{{AtUs: 2, Agents: []scheduler.Agent{stale}}},
		Config:  scheduler.Config{Queues: map[string]scheduler.Queue{"hold": {Weight: 1}}}, Paused: []string{"hold"},
		Runs: []simulation.Run{
			{Pipeline: "sign", AtUs: 5, Steps: []simulation.Step{{Name: "acme.sign", DurationUs: 1}}},
			{Pipeline: "deploy", Steps: []simulation.Step{{
				Name: "push", Handler: "acme.deploy", DurationUs: 1,
				Options: &scheduler.Options{Requires: scheduler.Requirements{Labels: []string{"hsm"}}},
			}}},
			{Pipeline: "ship", Steps: []simulation.Step{{Name: "acme.deploy", DurationUs: 2}}},
			{Pipeline: "ship", AtUs: 10, Steps: []simulation.Step{{Name: "acme.deploy", DurationUs: 2}}},
			{Pipeline: "paused", Policy: scheduler.Policy{Queue: "hold"}, Steps: []simulation.Step{{Name: "acme.sign"}}},
			{Pipeline: "missing", Steps: []simulation.Step{{Name: "absent"}}},
			{Pipeline: "unrelated", Scope: &scheduler.Scope{Agents: map[string]string{"a": "ci"}}, Steps: []simulation.Step{
				{Name: "acme.deploy", Handler: "build", DurationUs: 1},
				{Name: "acme.sign", Wait: true, After: []int{1}, DurationUs: 1},
				{Name: "other.audit", After: []int{2}, DurationUs: 1},
			}},
		},
	}

	req := ExtensionRequest{Handler: "acme.sign", Agents: []string{"a"}, Since: "6h"}
	inspect := func() ExtensionImpact {
		t.Helper()
		v, err := InspectExtension(t.Context(), expected, agents, req, history)
		if err != nil {
			t.Fatal(err)
		}
		if v.Since != req.Since || v.Baseline == nil || v.Baseline.Passed != 5 || v.Baseline.Blocked != 2 ||
			!slices.Equal(v.Pipelines, []string{"deploy", "paused", "ship", "sign"}) {
			t.Fatalf("usage, baseline: %+v, %+v", v, v.Baseline)
		}
		if !mentions(v.Warnings, "partial capture") || !mentions(v.Warnings, "3 rejected") ||
			!mentions(v.Warnings, "paused") || !mentions(v.Warnings, "unfinished") {
			t.Fatalf("missing caveats: %v", v.Warnings)
		}
		return v
	}
	v := inspect()
	if !slices.Equal(v.Removed, []string{"a"}) || !slices.Equal(v.Stalled, []string{"deploy", "sign"}) ||
		v.Projected == nil || v.Projected.Passed != 3 || v.Projected.Blocked != 4 {
		t.Fatalf("one provider: %+v, %+v", v, v.Projected)
	}
	req.Agents = nil
	v = inspect()
	if !slices.Equal(v.Removed, []string{"a", "b"}) || !slices.Equal(v.Stalled, []string{"deploy", "ship", "sign"}) ||
		v.Projected == nil || v.Projected.Passed != 1 || v.Projected.Blocked != 6 || !mentions(v.Warnings, "no available provider") {
		t.Fatalf("all providers: %+v, %+v", v, v.Projected)
	}
	if !slices.Equal(agents[1].Handlers, []string{"acme.deploy", "build", "acme.sign", "other.audit"}) ||
		history.Runs[0].Pipeline != "sign" || history.Agents[0].ID != "obsolete" || len(history.Drained) != 1 || len(history.Changes) != 1 {
		t.Fatal("mutated caller's fleet or history")
	}
}

func TestInspectExtensionInactiveAndPartialData(t *testing.T) {
	d := releaseBundle()
	req := ExtensionRequest{Handler: "acme.deploy"}
	agents := []Agent{provider("a", d)}
	agents[0].Handlers = []string{"build"}
	history := &simulation.Workload{
		Version: simulation.Version, DurationUs: 10,
		Runs: []simulation.Run{{Pipeline: "ship", Steps: []simulation.Step{{Name: req.Handler}}}},
	}
	for _, state := range []string{"ungranted", "mismatch"} {
		var expected []extension.Descriptor
		if state == "mismatch" {
			want := d
			want.Version = "2.0"
			expected = []extension.Descriptor{want}
		}
		v, err := InspectExtension(t.Context(), expected, agents, req, history)
		if err != nil || !mentions(v.Warnings, state) || len(v.Removed) != 0 || !slices.Equal(v.Pipelines, []string{"ship"}) ||
			v.Baseline == nil || v.Baseline.Blocked != 1 || v.Projected == nil || *v.Projected != *v.Baseline || len(v.Stalled) != 0 {
			t.Fatalf("%s: %+v, %v", state, v, err)
		}
	}
	agents[0] = provider("a", d)
	expected := []extension.Descriptor{d}
	v, err := InspectExtension(t.Context(), expected, agents, req, nil)
	if err != nil || v.Baseline != nil || v.Projected != nil || !mentions(v.Warnings, "No historical") || len(v.Removed) != 1 {
		t.Fatalf("missing history: %+v, %v", v, err)
	}
	history.Runs[0].Steps[0].After = make([]int, 250_000)
	v, err = InspectExtension(t.Context(), expected, agents, req, history)
	if err != nil || v.Baseline != nil || v.Projected != nil || !mentions(v.Warnings, "budget") || !slices.Equal(v.Pipelines, []string{"ship"}) {
		t.Fatalf("oversized replay: %+v, %v", v, err)
	}
}

func TestInspectExtensionRejectsInvalidRequests(t *testing.T) {
	d := releaseBundle()
	expected, agents := []extension.Descriptor{d}, []Agent{provider("a", d), worker("b")}
	for _, req := range []ExtensionRequest{
		{}, {Handler: "unknown"}, {Handler: "build"},
		{Handler: "acme.deploy", Agents: []string{"a", "missing"}},
		{Handler: "acme.deploy", Agents: []string{"a", "a"}},
		{Handler: "acme.deploy", Agents: []string{"b"}},
	} {
		if _, err := InspectExtension(t.Context(), expected, agents, req, nil); err == nil {
			t.Errorf("accepted %+v", req)
		}
	}
	if _, err := InspectExtension(t.Context(), expected, []Agent{agents[0], agents[0]}, ExtensionRequest{Handler: "acme.sign"}, nil); err == nil {
		t.Fatal("accepted duplicate provider ID")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := InspectExtension(ctx, expected, agents, ExtensionRequest{Handler: "acme.sign"}, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled inspection: %v", err)
	}
}
