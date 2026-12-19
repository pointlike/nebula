package simulation

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestAnalyzeHistoricalWindow(t *testing.T) {
	w := studyWorkload()
	w.Runs[0].ObservedUs, w.Runs[0].Outcome = 25, "passed"
	w.Runs = append(w.Runs, Run{
		Pipeline: "org/ci", AtUs: 50, Steps: []Step{{Name: "build", DurationUs: 10}},
		ObservedUs: 10, Outcome: "canceled",
	})
	w.Warnings, w.Rejected = []string{"inferred fleet"}, 2
	s := Scenario{Duration: 130, Steps: map[string]Modification{"build": {Multiplier: .5}}}
	r, err := Analyze(t.Context(), w, s, Options{TraceLimit: 3})
	if err != nil {
		t.Fatal(err)
	}
	if r.Baseline.Completed != 3 || r.Baseline.P95Us != 20 || r.Candidate.P95Us != 10 ||
		len(r.Candidate.Trace) != 3 || !r.Candidate.Truncated || r.Observed == nil ||
		r.Observed.Completed != 2 || r.Observed.Failed != 1 || r.Observed.P95Us != 25 || !slices.Contains(r.Warnings, "inferred fleet") {
		t.Fatalf("unexpected projection: %+v", r)
	}
	deviation := map[string]Deviation{}
	for _, d := range r.Calibration {
		deviation[d.Metric] = d
	}
	p95 := deviation["p95Us"]
	if p95.ErrorPct == nil || *p95.ErrorPct != -20 || p95.Simulated != 20 || deviation["indeterminate"].ErrorPct != nil ||
		deviation["throughput"].Simulated != 2*3.6e9/100 {
		t.Fatalf("calibration used the wrong horizon or baseline: %+v", r.Calibration)
	}
}

func TestAnalyzeIndependentComparisons(t *testing.T) {
	w := studyWorkload()
	s := Scenario{
		Sweep: []float64{4, 1, 2}, Sensitivity: true, NMinusOne: true,
		Frequency: 3, Fleet: map[string]Pool{"linux": {Replicas: new(2)}},
		Steps: map[string]Modification{"org/ci/build": {Multiplier: .5}},
	}
	r, err := Analyze(t.Context(), w, s, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if r.Baseline.Arrivals != 1 || r.Candidate.Arrivals != 3 || r.Candidate.P95Us != 20 ||
		r.Observed != nil || len(r.Warnings) == 0 || len(r.Findings) != 2 {
		t.Fatalf("expected two measured improvements: %+v", r)
	}
	var order []string
	var durations []int64
	for _, c := range r.Comparisons {
		order = append(order, c.Kind+" "+c.Target)
		durations = append(durations, c.P95Us)
	}
	if !slices.Equal(order, []string{"sweep 1", "sweep 2", "sweep 4", "step build", "pool linux", "removal host", "removal host~sim-1"}) ||
		!slices.Equal(durations, []int64{10, 10, 20, 16, 10, 30, 30}) {
		t.Fatalf("comparisons: %v %v", order, durations)
	}
	single, err := Analyze(t.Context(), w, Scenario{NMinusOne: true}, Options{})
	if err != nil || len(single.Comparisons) != 1 || !slices.Equal(single.Comparisons[0].Stalled, []string{"org/ci"}) {
		t.Fatalf("stalled pipelines: %+v %v", single.Comparisons, err)
	}
}

func TestStepSensitivityRoundsOnce(t *testing.T) {
	w := studyWorkload()
	w.Runs[0].Steps[0] = Step{Name: "build", DurationUs: 13, TransferUs: 2}
	s := Scenario{
		TransferSpeed: 1.5, Frequency: 2, Sensitivity: true, Sweep: []float64{1, 3},
		Steps: map[string]Modification{"org/ci/build": {Multiplier: .86}},
	}
	r, err := Analyze(t.Context(), w, s, Options{})
	if err != nil {
		t.Fatal(err)
	}
	s.Sensitivity, s.Sweep = false, nil
	s.Steps["org/ci/build"] = Modification{Multiplier: .688}
	rerun, err := Analyze(t.Context(), w, s, Options{})
	if err != nil || r.Comparisons[2].Kind != "step" || r.Comparisons[2].Metrics != rerun.Candidate.Metrics {
		t.Fatalf("sensitivity differs from rerun: %+v vs %+v, %v", r.Comparisons, rerun.Candidate, err)
	}
}

func TestAnalyzeSeededIterations(t *testing.T) {
	w := studyWorkload()
	s := Scenario{
		Seed: 42, Iterations: 128,
		Faults:       []Fault{{Type: "crash", Agent: "host", At: 5, Duration: 10, Probability: new(.5)}},
		Expectations: Expectations{IndeterminateRuns: new(0)},
	}
	run := func() Report {
		t.Helper()
		r, err := Analyze(t.Context(), w, s, Options{TraceLimit: 64})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	r := run()
	d := r.Distribution
	if d == nil || d.Iterations != 128 || d.P95RecoveryUs != 10 || d.P99RecoveryUs != 10 ||
		d.IndeterminateRisk <= 0 || d.IndeterminateRisk >= 1 || d.PassRate+d.IndeterminateRisk != 1 || len(r.Violations) == 0 {
		t.Fatalf("bad recovery distribution: %+v", d)
	}
	if !reflect.DeepEqual(r, run()) {
		t.Fatal("seed did not reproduce complete report")
	}

	s.Faults = []Fault{{Type: "burst", Pipeline: "org/ci", Probability: new(.5), Multiplier: 3, Duration: 10}}
	s.Expectations = Expectations{MaxBacklog: new(0)}
	r = run()
	if d := r.Distribution; d.PassRate <= 0 || d.PassRate >= 1 || d.P95Backlog != 2 || d.P95RecoveryUs != 40 {
		t.Fatalf("burst distribution: %+v", d)
	}
	if r.Candidate.Unrecovered || r.Candidate.RecoveryUs != int64(r.Candidate.MaxBacklog)*20 {
		t.Fatal("burst recovery did not match actual arrivals")
	}

	w.Runs[0].Outcome, w.Runs[0].ObservedUs = "passed", 20
	other := w.Runs[0]
	other.AtUs, other.Outcome = 50, "failed"
	w.Runs = append(w.Runs, other)
	s.Faults = nil
	s.Expectations = Expectations{FailedRuns: new(1)}
	r = run()
	if r.Candidate.Failed != 1 || r.Distribution.PassRate <= 0 || r.Distribution.PassRate >= 1 || len(r.Violations) == 0 {
		t.Fatalf("expected sampled histories to trigger the gate: %+v, %v", r.Distribution, r.Violations)
	}
}

func TestAnalyzeExpectationBoundaries(t *testing.T) {
	w := studyWorkload()
	s := Scenario{
		Faults:       []Fault{{Type: "drain", Agent: "host", At: 25, Duration: 10}},
		Expectations: Expectations{P95Duration: "<=20us", RecoveryTime: "<=10us", MinThroughput: new(3.6e7)},
	}
	r, err := Analyze(t.Context(), w, s, Options{})
	if err != nil || len(r.Violations) != 0 {
		t.Fatalf("inclusive: %v, %v", r.Violations, err)
	}
	s.Expectations = Expectations{P95Duration: "<20us", RecoveryTime: "<10us", MinThroughput: new(3.7e7)}
	r, err = Analyze(t.Context(), w, s, Options{})
	if err != nil || len(r.Violations) != 3 {
		t.Fatalf("strict: %v, %v", r.Violations, err)
	}
	s.Faults = []Fault{{Type: "drain", Agent: "host"}}
	s.Expectations = Expectations{P95Duration: "<30m", RecoveryTime: "<=1h"}
	r, err = Analyze(t.Context(), w, s, Options{})
	if err != nil || !r.Candidate.Unrecovered || r.Candidate.Unfinished != 1 || len(r.Violations) != 2 {
		t.Fatalf("unfinished: %+v %v", r, err)
	}
	s.Expectations.P95Duration = "<=not-a-duration"
	if _, err := Analyze(t.Context(), w, s, Options{}); err == nil || !strings.Contains(err.Error(), "p95Duration") {
		t.Fatalf("invalid check: %v", err)
	}
}

type studyFlow struct {
	steps  []Step
	closed bool
}

func (f *studyFlow) Advance(index int, outcome Outcome) ([]Step, string, error) {
	if index == 0 {
		return f.steps, "", nil
	}
	return nil, outcome.Status, nil
}
func (f *studyFlow) Close() { f.closed = true }

func TestAnalyzeDynamicSteps(t *testing.T) {
	w := studyWorkload()
	w.Runs[0].TailUs = 5
	flow := &studyFlow{steps: []Step{{Name: "dynamic", DurationUs: 40, TransferUs: 20}}}
	opt := Options{Flow: func(ctx context.Context, r Run) (Flow, error) { return flow, nil }}
	s := Scenario{TransferSpeed: 2, Steps: map[string]Modification{"org/ci/dynamic": {Multiplier: .5}}}
	r, err := Analyze(t.Context(), w, s, opt)
	if err != nil || r.Candidate.P95Us != 15 || r.Baseline.P95Us != 25 || !flow.closed || flow.steps[0].DurationUs != 40 {
		t.Fatalf("dynamic invocation: %+v %v", r, err)
	}
	// 13µs × .5 × .8 = 5.2µs. Rounding the candidate before applying
	// the trial instead produces 7µs × .8 = 5.6µs.
	flow.steps[0] = Step{Name: "dynamic", DurationUs: 13}
	s.Sensitivity = true
	r, err = Analyze(t.Context(), w, s, opt)
	if err != nil || len(r.Comparisons) == 0 || r.Comparisons[0].Target != "dynamic" || r.Comparisons[0].P95Us != 5 {
		t.Fatalf("dynamic sensitivity: %+v %v", r.Comparisons, err)
	}
	s.Steps = map[string]Modification{"build": {Multiplier: .5}}
	if _, err := Analyze(t.Context(), w, s, opt); err == nil || !strings.Contains(err.Error(), "unknown step") {
		t.Fatalf("accepted historical step missing in dynamic flow: %v", err)
	}
}

func TestAnalyzeLimitsAndCancellation(t *testing.T) {
	w := studyWorkload()
	if _, err := Analyze(t.Context(), w, Scenario{Sweep: []float64{1000}}, Options{MaxItems: 100}); !errors.Is(err, errExpansion) {
		t.Fatalf("sweep exceeded interactive budget: %v", err)
	}
	r, err := Analyze(t.Context(), w, Scenario{Frequency: 6, Expectations: Expectations{MaxUnfinished: new(0)}}, Options{})
	if err != nil || r.Candidate.Unfinished != 1 || len(r.Violations) != 1 || !strings.Contains(r.Violations[0], "maxUnfinished") {
		t.Fatalf("unfinished gate: %+v %v", r.Violations, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Analyze(ctx, w, Scenario{}, Options{}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	w.Runs[0].Steps[0].Attempts = make([]Sample, 2100)
	if _, err := Analyze(t.Context(), w, Scenario{Iterations: 10000}, Options{}); !errors.Is(err, errStudySize) {
		t.Fatalf("unbounded study: %v", err)
	}
}

func TestIncompleteSensitivityDoesNotClaimSpeedup(t *testing.T) {
	for _, outcome := range []Metrics{{Unfinished: 1}, {Failed: 1}, {Indeterminate: 1}} {
		outcome.Arrivals, outcome.Passed, outcome.P95Us = 2, 1, 100
		outcome.Completed = 2 - outcome.Unfinished
		r := Report{Candidate: Result{Metrics: outcome}}
		faster := Comparison{Kind: "step", Target: "test", Metrics: outcome}
		faster.P95Us = 80
		r.Comparisons = []Comparison{faster}
		if notes := findings(r); len(notes) != 0 {
			t.Fatalf("misleading P95 finding: %v", notes)
		}
		r.Comparisons[0].Metrics = Metrics{Arrivals: 2, Passed: 2, Completed: 2}
		if notes := findings(r); len(notes) != 1 || !strings.Contains(notes[0], "more successful") {
			t.Fatalf("missing success finding: %v", notes)
		}
	}
}
