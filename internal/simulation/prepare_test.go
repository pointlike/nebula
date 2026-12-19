package simulation

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"nebula/internal/engine"
	"nebula/internal/scheduler"
)

func studyWorkload() *Workload {
	return &Workload{
		Version: Version, DurationUs: 100,
		Agents: []scheduler.Agent{{ID: "host", Pool: "linux", MaxConcurrent: 1, Handlers: []string{"*"}}},
		Runs:   []Run{{Pipeline: "org/ci", Steps: []Step{{Name: "build", DurationUs: 20}}}},
	}
}

func TestPrepareArrivalTimeline(t *testing.T) {
	w := studyWorkload()
	w.Runs = []Run{
		{Pipeline: "a", AtUs: 60}, {Pipeline: "b", AtUs: 10}, {Pipeline: "a", AtUs: 10},
		{Pipeline: "a", AtUs: 90}, {Pipeline: "c", AtUs: 15},
	}
	s := Scenario{
		Duration: 230, Frequency: 2,
		Workload: map[string]Load{"a": {Frequency: new(0.5)}, "b": {Frequency: new(0.5)}, "c": {Frequency: new(0.)}},
		Faults: []Fault{
			{Type: "burst", Pipeline: "a", Multiplier: 3, At: 10, Duration: 50},
			{Type: "burst", Multiplier: 100, Probability: new(0.)},
		},
	}
	got, err := Prepare(w, s)
	if err != nil {
		t.Fatal(err)
	}
	var times []int64
	var pipelines string
	for _, r := range got.Runs {
		times = append(times, r.AtUs)
		pipelines += r.Pipeline
	}
	if !slices.Equal(times, []int64{10, 10, 10, 10, 60, 90, 110, 110, 160, 190, 210, 210}) || pipelines != "baaaaabaaaba" {
		t.Fatalf("arrivals %v for %q", times, pipelines)
	}
	thinned, err := Prepare(w, Scenario{Duration: 90, Frequency: .5})
	if err != nil || len(thinned.Runs) != 3 || thinned.Runs[2].AtUs != 15 || w.Runs[0].AtUs != 60 {
		t.Fatalf("fractional rates and stable ties: %#v, %v", thinned, err)
	}
}

func TestRelativePoolSizeReproducesSensitivity(t *testing.T) {
	w := studyWorkload()
	first := w.Agents[0]
	second := first
	second.ID, second.MaxConcurrent = "second", 3
	w.Changes = []FleetChange{
		{AtUs: 40, Agents: []scheduler.Agent{first, second}},
		{AtUs: 90},
	}
	w.Runs = append(w.Runs, Run{Pipeline: "org/ci", AtUs: 41, Steps: w.Runs[0].Steps})
	for _, invalid := range []Pool{{ExtraReplicas: -1}, {ExtraReplicas: 10001}, {Replicas: new(2), ExtraReplicas: 1}} {
		if _, err := Prepare(w, Scenario{Fleet: map[string]Pool{"linux": invalid}}); err == nil {
			t.Fatalf("accepted invalid size %+v", invalid)
		}
	}
	for _, pair := range [][2]Pool{
		{{}, {ExtraReplicas: 1}},
		{{ExtraReplicas: 1}, {ExtraReplicas: 2}},
		{{Replicas: new(3)}, {Replicas: new(4)}},
	} {
		s := Scenario{Frequency: 10, Sensitivity: true, Duration: 180, Fleet: map[string]Pool{"linux": pair[0]}}
		r, err := Analyze(t.Context(), w, s, Options{})
		if err != nil {
			t.Fatal(err)
		}
		s.Sensitivity, s.Fleet["linux"] = false, pair[1]
		rerun, err := Analyze(t.Context(), w, s, Options{})
		if err != nil {
			t.Fatal(err)
		}
		last := r.Comparisons[len(r.Comparisons)-1]
		if last.Kind != "pool" || last.Metrics != rerun.Candidate.Metrics {
			t.Fatalf("pool trial %+v differed on rerun: %+v", pair, last)
		}
	}
	out, err := Prepare(w, Scenario{Fleet: map[string]Pool{"linux": {ExtraReplicas: 1}}})
	if err != nil || len(out.Agents) != 2 || len(out.Changes[0].Agents) != 3 || len(out.Changes[1].Agents) != 0 {
		t.Fatalf("expected 2, 3 and 0 agents: %+v, %v", out, err)
	}
}

func TestPrepareImmutableOverrides(t *testing.T) {
	w := studyWorkload()
	w.Runs[0].Steps = []Step{{
		Name: "build", DurationUs: 20, TransferUs: 8,
		Options:  &scheduler.Options{Requires: scheduler.Requirements{Pool: "linux"}},
		Attempts: []Sample{{DurationUs: 40, TransferUs: 4, Status: "failed", BackoffUs: 3}, {DurationUs: 20, TransferUs: 8}},
	}}
	w.Agents = append(w.Agents, scheduler.Agent{ID: "retire", MaxConcurrent: 1})
	w.Drained = []string{"retire"}
	w.Config.Queues = map[string]scheduler.Queue{"old": {Weight: 3}}
	w.Changes = []FleetChange{{AtUs: 50, Agents: []scheduler.Agent{{ID: "later", Pool: "linux", MaxConcurrent: 1}}}}
	s := Scenario{
		Duration: 230, Preempt: new(true), TransferSpeed: 2,
		Remove: []string{"retire"}, Add: []scheduler.Agent{{ID: "extra", Pool: "arm", MaxConcurrent: 1}},
		Fleet:    map[string]Pool{"linux": {Replicas: new(2), Slots: 3, Capacity: &scheduler.Resources{CPUMillis: 3000}}},
		Queues:   map[string]scheduler.Queue{"fast": {Weight: 5}},
		Workload: map[string]Load{"org/ci": {Priority: "high", Parallelism: 4, Queue: "fast"}},
		Steps: map[string]Modification{
			"build":        {Multiplier: 2, Resources: &scheduler.Resources{CPUMillis: 1500}},
			"org/ci/build": {Multiplier: .5, Concurrency: &scheduler.Concurrency{Group: "ci", Limit: 1}, Retry: &engine.Retry{Attempts: 2}},
		},
	}
	before, _ := json.Marshal([]any{w, s})
	got, err := Prepare(w, s)
	if err != nil {
		t.Fatal(err)
	}
	after, _ := json.Marshal([]any{w, s})
	if string(before) != string(after) {
		t.Fatal("mutated the input workload or scenario")
	}
	if len(got.Runs) != 3 || len(got.Changes) != 4 || len(got.Drained) != 0 || got.Config.Queues["old"].Weight != 3 {
		t.Fatalf("bad window or config: %+v", got)
	}
	for i, c := range append([]FleetChange{initialFleet(got)}, got.Changes...) {
		want := []string{"host", "later"}[i%2]
		if c.AtUs != int64(i)*50 || !c.Config.PreemptForCritical || c.Config.Queues["fast"].Weight != 5 ||
			len(c.Agents) != 3 || c.Agents[0].ID != "extra" || c.Agents[1].ID != want ||
			c.Agents[2].MaxConcurrent != 3 || c.Agents[2].Capacity.CPUMillis != 3000 {
			t.Fatalf("bad snapshot %d: %+v", i, c)
		}
	}
	r := got.Runs[0]
	step := r.Steps[0]
	if r.Policy.Queue != "fast" || r.Policy.Priority != "high" || r.Parallelism != 4 ||
		step.DurationUs != 8 || step.TransferUs != 2 || step.Attempts[0] != (Sample{DurationUs: 19, TransferUs: 1, Status: "failed"}) ||
		step.Retry.Attempts != 2 || step.Options.Concurrency.Group != "ci" || step.Options.Resources.CPUMillis != 1500 ||
		step.Options.Requires.Pool != "linux" || &got.Runs[1].Steps[0] != &r.Steps[0] {
		t.Fatalf("run overrides: %+v %+v", r, step)
	}
}

func TestPrepareRejectsUnknownTargetsAndOversizedScenarios(t *testing.T) {
	w := studyWorkload()
	for _, s := range []Scenario{
		{Workload: map[string]Load{"unknown": {}}},
		{Workload: map[string]Load{"org/ci": {Queue: "missing"}}},
		{Workload: map[string]Load{"org/ci": {Priority: "missing"}}},
		{Steps: map[string]Modification{"org/other/build": {Multiplier: .5}}},
		{Fleet: map[string]Pool{"arm": {Replicas: new(1)}}},
		{Fleet: map[string]Pool{"linux": {Capacity: &scheduler.Resources{Memory: -1}}}},
		{Add: w.Agents}, {Remove: []string{"missing"}},
		{Faults: []Fault{{Type: "crash", Label: "missing"}}},
		{Faults: []Fault{{Type: "failure", Step: "missing"}}},
		{Faults: []Fault{{Type: "burst", Pipeline: "missing", Multiplier: 2}}},
	} {
		if _, err := Prepare(w, s); err == nil {
			t.Errorf("accepted unknown target: %+v", s)
		}
	}
	w.Runs[0].Steps[0].Attempts = make([]Sample, 200)
	for _, s := range []Scenario{
		{Frequency: 10000},
		{Frequency: 3000, Steps: map[string]Modification{"build": {Retry: &engine.Retry{Attempts: 1000}}}},
		{Duration: Duration(maxWindowUs)},
		{Frequency: 10000, Workload: map[string]Load{"org/ci": {Frequency: new(10000.)}}},
	} {
		if _, err := Prepare(w, s); !errors.Is(err, errExpansion) {
			t.Fatalf("expansion limit: %v", err)
		}
	}
}

func TestPrepareMillionAttemptChain(t *testing.T) {
	w := studyWorkload()
	w.DurationUs = 12_500
	steps := make([]Step, 100)
	for i := range steps {
		steps[i] = Step{Name: "build", DurationUs: 1_000}
		if i > 0 {
			steps[i].After = []int{i}
		}
	}
	w.Runs[0].Steps = steps
	s := Scenario{Duration: 125_000_000}
	got, err := Prepare(w, s)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Runs) != 10_000 || got.Runs[9_999].AtUs != 124_987_500 {
		t.Fatalf("unexpected expansion: %d arrivals", len(got.Runs))
	}
	if _, err := Prepare(got, Scenario{}); err != nil {
		t.Fatalf("linear workload rejected on input: %v", err)
	}
	// The same step count with three dependencies per node would expand
	// to almost three million edges.
	for i := 3; i < len(steps); i++ {
		steps[i].After = []int{i, i - 1, i - 2}
	}
	if _, err := Prepare(w, s); !errors.Is(err, errExpansion) {
		t.Fatalf("unbounded graph expansion: %v", err)
	}
}
