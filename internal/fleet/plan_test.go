package fleet

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"nebula/internal/release"
	"nebula/internal/scheduler"
	"nebula/internal/simulation"
)

func worker(id string) Agent {
	build := release.Current()
	return Agent{
		AgentState: scheduler.AgentState{Agent: scheduler.Agent{
			ID: id, Pool: "ci", Labels: []string{"fast", "linux"}, Handlers: []string{"build"}, MaxConcurrent: 1,
		}},
		Version: build.Version, Build: &build, Protocol: build.MaxProtocol, Healthy: true, Connected: true, State: "available",
	}
}

func planFor(t *testing.T, agents []Agent, req Request, history *simulation.Workload) Plan {
	t.Helper()
	p, err := BuildPlan(t.Context(), agents, req, history)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func mentions(messages []string, text string) bool {
	return slices.ContainsFunc(messages, func(m string) bool { return strings.Contains(m, text) })
}

func TestPlanUpgradeCohort(t *testing.T) {
	target := release.Current()
	target.Version = "next"
	agents := []Agent{worker("c"), worker("local"), worker("d"), worker("a"), worker("b"), worker("e"), worker("z")}
	agents[0].Running = 1 // active work drains after start, not a lost registration
	agents[2].Version, agents[2].Build = target.Version, new(target)
	agents[5].Labels = []string{"linux"}
	agents[6].Pool = "other"
	req := Request{
		Kind: "upgrade", Selector: Selector{Pool: "ci", Labels: []string{"linux", "fast"}},
		Target: &target, BatchSize: 2,
	}
	p := planFor(t, agents, req, nil)
	want := []Batch{{IDs: []string{"a"}, Available: 3}, {IDs: []string{"b", "c"}, Available: 2}}
	if !p.Compatible || !p.Rollback || len(p.Blockers) != 0 || p.MinAvailable != 2 || !reflect.DeepEqual(p.Batches, want) {
		t.Fatalf("plan = %+v", p)
	}
	if agents[0].ID != "c" || agents[2].Version != target.Version {
		t.Fatal("mutated inventory")
	}
	slices.Reverse(agents)
	if q := planFor(t, agents, req, nil); !reflect.DeepEqual(p, q) {
		t.Fatalf("order-dependent: %+v vs %+v", p, q)
	}
	req.Canary, req.BatchSize = 2, 1
	q := planFor(t, agents, req, nil)
	if len(q.Batches) != 2 || !slices.Equal(q.Batches[0].IDs, []string{"a", "b"}) {
		t.Fatalf("explicit canary: %+v", q)
	}
	target.Version = "other"
	if p.Target.Version != "next" {
		t.Fatal("plan aliases caller's release manifest")
	}
}

func TestPlanAvailability(t *testing.T) {
	agents := []Agent{worker("a"), worker("b"), worker("c"), worker("d"), worker("e"), worker("f"), worker("g"), worker("local"), worker("other")}
	agents[1].Connected = false
	agents[2].Draining = true
	agents[3].Quarantined = true
	agents[4].Healthy = false
	agents[5].ManualDrain = true
	agents[8].Pool = "elsewhere"
	p := planFor(t, agents, Request{Kind: "maintenance", Selector: Selector{Pool: "ci"}, MinAvailable: 2}, nil)
	if p.MinAvailable != 2 || len(p.Batches) != 7 || !mentions(p.Blockers, "offline") || !mentions(p.Blockers, "minAvailable") {
		t.Fatalf("availability: %+v", p)
	}
	for i, want := range []int{1, 2, 2, 2, 2, 2, 1} {
		if got := p.Batches[i].Available; got != want {
			t.Errorf("batch %d: available = %d, want %d", i+1, got, want)
		}
	}
	p = planFor(t, []Agent{worker("a"), worker("b")}, Request{Kind: "maintenance", BatchSize: 2}, nil)
	if p.MinAvailable != 1 || !mentions(p.Blockers, "minAvailable") {
		t.Fatalf("implicit group outage: %+v", p)
	}
}

func TestPlanEmbeddedRequiresExplicitMaintenance(t *testing.T) {
	agents := []Agent{worker("local")}
	for _, req := range []Request{
		{Kind: "maintenance"}, {Kind: "upgrade", Selector: Selector{IDs: []string{"local"}}},
	} {
		if p := planFor(t, agents, req, nil); len(p.Batches) != 0 || len(p.Blockers) == 0 {
			t.Fatalf("embedded selected: %+v", p)
		}
	}
	p := planFor(t, agents, Request{Kind: "maintenance", Selector: Selector{IDs: []string{"local"}}}, nil)
	if len(p.Blockers) != 0 || len(p.Batches) != 1 || !slices.Equal(p.Batches[0].IDs, []string{"local"}) || p.MinAvailable != 0 {
		t.Fatalf("explicit maintenance: %+v", p)
	}
}

func TestPlanReleaseChecks(t *testing.T) {
	current := release.Current()
	agents := []Agent{worker("one")}
	p := planFor(t, agents, Request{Kind: "upgrade"}, nil)
	if !p.Compatible || *p.Target != current || len(p.Blockers) != 0 || len(p.Batches) != 0 {
		t.Fatalf("already current: %+v", p)
	}
	p = planFor(t, agents, Request{Kind: "upgrade", Version: "next"}, nil)
	if p.Compatible || p.Rollback || !mentions(p.Blockers, "unverified") || *p.Target != (release.Manifest{Version: "next"}) {
		t.Fatalf("invented release claims: %+v", p)
	}

	for _, tc := range []struct {
		name string
		edit func(*release.Manifest)
	}{
		{"protocol", func(m *release.Manifest) { m.MinProtocol, m.MaxProtocol = current.MaxProtocol+1, current.MaxProtocol+1 }},
		{"storage", func(m *release.Manifest) { m.Storage++ }},
		{"history", func(m *release.Manifest) { m.History++ }},
	} {
		target := current
		target.Version = "next"
		tc.edit(&target)
		p = planFor(t, agents, Request{Kind: "upgrade", Target: &target}, nil)
		if p.Compatible || p.Rollback || !mentions(p.Blockers, tc.name) {
			t.Errorf("unsupported %s: %+v", tc.name, p)
		}
	}

	agents[0].Version, agents[0].Protocol = "legacy/unknown", 5
	p = planFor(t, agents, Request{Kind: "upgrade"}, nil)
	if !p.Compatible || p.Rollback || len(p.Blockers) != 0 || len(p.Batches) != 1 || !mentions(p.Warnings, "v5") {
		t.Fatalf("legacy to current: %+v", p)
	}
	agents[0].Protocol = 4
	p = planFor(t, agents, Request{Kind: "upgrade"}, nil)
	if p.Compatible || p.Rollback || !mentions(p.Blockers, "protocol") {
		t.Fatalf("unsupported live protocol: %+v", p)
	}
}

func TestPlanRejectsInvalidInputs(t *testing.T) {
	current := release.Current()
	agents := []Agent{worker("a")}
	for _, req := range []Request{
		{}, {Kind: "maintenance", BatchSize: -1}, {Kind: "upgrade", Canary: -1},
		{Kind: "maintenance", MinAvailable: -1}, {Kind: "upgrade", Version: "bad version"},
		{Kind: "upgrade", Version: "other", Target: &current}, {Kind: "upgrade", Target: &release.Manifest{Version: "incomplete"}},
		{Kind: "maintenance", Target: &current}, {Kind: "maintenance", Selector: Selector{IDs: []string{"a", "missing"}}},
		{Kind: "maintenance", Selector: Selector{IDs: []string{"a"}, Pool: "other"}},
	} {
		if _, err := BuildPlan(t.Context(), agents, req, nil); err == nil {
			t.Errorf("accepted %+v", req)
		}
	}
	req := Request{Kind: "maintenance"}
	if _, err := BuildPlan(t.Context(), []Agent{worker("a"), worker("a")}, req, nil); err == nil {
		t.Fatal("counted duplicate capacity")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := BuildPlan(ctx, agents, req, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled plan: %v", err)
	}
}

func TestPlanMixedVersionsAndHolds(t *testing.T) {
	target := release.Current()
	target.Version = "next"
	target.MinProtocol = target.MaxProtocol
	agents := []Agent{worker("old"), worker("done"), worker("held")}
	agents[0].Version, agents[0].Protocol = "legacy/unknown", 5
	agents[1].Version, agents[1].Build = target.Version, new(target)
	agents[2].Maintenance = true
	req := Request{Kind: "upgrade", Target: &target, MinAvailable: 1}
	p := planFor(t, agents, req, nil)
	if !p.Compatible || p.Rollback || !mentions(p.Blockers, "held") || len(p.Batches) != 2 || p.Batches[1].Available != 1 {
		t.Fatalf("mixed cohort: %+v", p)
	}
	agents[2].Maintenance = false
	p = planFor(t, agents, req, nil)
	if !p.Compatible || p.Rollback || len(p.Blockers) != 0 || !slices.Equal(p.Batches[1].IDs, []string{"old"}) {
		t.Fatalf("upgrade over newly negotiated protocol: %+v", p)
	}
}

func TestPlanCoverageWithoutHistory(t *testing.T) {
	agents := []Agent{worker("a"), worker("b"), worker("c"), worker("local")}
	for i := range agents[:2] {
		agents[i].Handlers = []string{"build", "sign"}
		agents[i].Labels = []string{"hsm"}
	}
	agents[3].Handlers, agents[3].Draining = []string{"*"}, true
	req := Request{Kind: "maintenance", BatchSize: 2}
	p := planFor(t, agents, req, nil)
	if p.Baseline != nil || p.Batches[0].Projected != nil || !mentions(p.Warnings, `handler "sign"`) || !mentions(p.Warnings, `label "hsm"`) || mentions(p.Warnings, `handler "build"`) {
		t.Fatalf("loss of joint coverage: %+v", p)
	}
	agents[3].Draining = false
	p = planFor(t, agents, req, &simulation.Workload{})
	if mentions(p.Warnings, `handler "sign"`) || !mentions(p.Warnings, `label "hsm"`) || p.Baseline != nil {
		t.Fatalf("wildcard fallback: %+v", p)
	}
}

func TestPlanProjectsGraphOnCurrentFleet(t *testing.T) {
	agents := []Agent{worker("a"), worker("b"), worker("local"), worker("held")}
	agents[0].Labels = []string{"gpu"}
	agents[2].Handlers = []string{"publish"}
	agents[3].Labels, agents[3].Quarantined = []string{"gpu"}, true
	obsolete := agents[0].Agent
	obsolete.ID = "obsolete"
	history := &simulation.Workload{
		Version: simulation.Version, DurationUs: 20,
		Agents: []scheduler.Agent{obsolete}, Drained: []string{"a"},
		Changes:  []simulation.FleetChange{{AtUs: 3, Agents: []scheduler.Agent{obsolete}}},
		Warnings: []string{"sample warning"}, Rejected: 2,
		Runs: []simulation.Run{
			{Pipeline: "ci", AtUs: 8, Steps: []simulation.Step{
				{Name: "compile", Handler: "build", DurationUs: 2, Options: &scheduler.Options{Requires: scheduler.Requirements{Labels: []string{"gpu"}}}},
				{Name: "publish", DurationUs: 3, After: []int{1}},
			}},
			{Pipeline: "release", AtUs: 1, Steps: []simulation.Step{{Name: "publish", DurationUs: 1}}},
		},
	}
	req := Request{Kind: "maintenance", Selector: Selector{IDs: []string{"b", "a"}}}
	p := planFor(t, agents, req, history)
	if p.Baseline == nil || p.Baseline.Passed != 2 || p.Baseline.Attempts != 3 || p.Baseline.P95Us != 5 || len(p.Batches) != 2 {
		t.Fatalf("baseline: %+v", p.Baseline)
	}
	a, b := p.Batches[0], p.Batches[1]
	if a.Projected == nil || a.Projected.Passed != 1 || a.Projected.Blocked != 1 || !slices.Equal(a.Stalled, []string{"ci"}) {
		t.Fatalf("GPU absent: stalled=%v metrics=%+v", a.Stalled, a.Projected)
	}
	if b.Projected == nil || *b.Projected != *p.Baseline || len(b.Stalled) != 0 {
		t.Fatalf("cumulative batch removal: %+v", b.Projected)
	}
	if !mentions(p.Warnings, "sample warning") || !mentions(p.Warnings, "2 rejected") || !mentions(p.Warnings, "unfinished") {
		t.Fatalf("missing forecast caveats: %v", p.Warnings)
	}
	if history.Runs[0].Pipeline != "ci" || history.Agents[0].ID != "obsolete" || len(history.Changes) != 1 || len(history.Drained) != 1 {
		t.Fatal("mutated history")
	}
}

func TestPlanProjectsContention(t *testing.T) {
	history := &simulation.Workload{
		Version: simulation.Version, DurationUs: 12,
		Runs: []simulation.Run{{Pipeline: "ci", Steps: []simulation.Step{
			{Name: "build", DurationUs: 5}, {Name: "build", DurationUs: 5},
		}}},
	}
	p := planFor(t, []Agent{worker("a"), worker("b")}, Request{Kind: "maintenance"}, history)
	if p.Baseline == nil || p.Baseline.QueueUs != 0 || p.Baseline.P95Us != 5 {
		t.Fatalf("baseline = %+v", p.Baseline)
	}
	for _, b := range p.Batches {
		if b.Projected == nil || b.Projected.P95Us != 10 || b.Projected.QueueUs != 5 || b.Projected.Passed != 1 || len(b.Stalled) != 0 {
			t.Fatalf("remaining slot = %+v", b.Projected)
		}
	}
}

func TestPlanReplayBudget(t *testing.T) {
	agents := make([]Agent, 1000)
	for i := range agents {
		agents[i] = worker(fmt.Sprint(i))
	}
	history := &simulation.Workload{Version: simulation.Version, DurationUs: 10, Runs: []simulation.Run{{Pipeline: "ci"}}}
	p := planFor(t, agents, Request{Kind: "maintenance"}, history)
	if len(p.Batches) != len(agents) || p.Baseline != nil || p.Batches[0].Projected != nil || !mentions(p.Warnings, "budget") {
		t.Fatalf("unbounded study or truncated batches: %d batches, %v", len(p.Batches), p.Warnings)
	}
	history.Runs[0].Steps = []simulation.Step{{Name: "build", After: make([]int, 20_000)}}
	p = planFor(t, agents[:200], Request{Kind: "maintenance"}, history)
	if p.Baseline != nil || !mentions(p.Warnings, "budget") {
		t.Fatalf("unbounded fan-in: %+v", p.Warnings)
	}
}
