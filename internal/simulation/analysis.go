package simulation

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"
)

// Analyze compares the projection with an unmodified replay of equal length.
// Only the candidate retains playback events. Historical calibration always
// compares like windows, even when the projection repeats or clips history.
func Analyze(ctx context.Context, w *Workload, s Scenario, opt Options) (Report, error) {
	if err := ctx.Err(); err != nil {
		return Report{}, err
	}
	s.Seed = cmp.Or(s.Seed, opt.Seed)
	if len(opt.Faults) != 0 {
		s.Faults = slices.Concat(s.Faults, opt.Faults)
	}
	if err := Validate(w, s); err != nil {
		return Report{}, err
	}
	checks, err := newAssertions(s.Expectations)
	if err != nil {
		return Report{}, err
	}
	targets := targetsFor(s)
	candidate, err := candidateWorkload(ctx, w, s, opt, targets)
	if err != nil {
		return Report{}, err
	}
	report := Report{Name: s.Name, Seed: s.Seed, DurationUs: candidate.DurationUs, Warnings: slices.Clone(w.Warnings)}
	opt.Seed = s.Seed
	opt.Faults = scenarioFaults(s)
	rules := stepRules{s.Steps, cmp.Or(s.TransferSpeed, 1)}
	opt.Flow = rules.wrap(opt.Flow, targets)
	report.Candidate, err = Simulate(ctx, candidate, opt)
	if err != nil {
		return Report{}, fmt.Errorf("candidate: %w", err)
	}
	if err := targets.check(); err != nil {
		return Report{}, err
	}

	// A plain replay, including a duration-only projection, needs one pass.
	baseOpt := Options{Seed: s.Seed, MaxAttempts: opt.MaxAttempts, MaxItems: opt.MaxItems}
	report.Baseline = report.Candidate.Metrics
	if opt.Flow != nil || len(s.Faults)+len(s.Workload)+len(s.Steps)+len(s.Fleet)+len(s.Remove)+len(s.Add)+len(s.Queues) > 0 ||
		s.Preempt != nil || cmp.Or(s.Frequency, 1) != 1 || rules.speed != 1 {
		base, err := prepare(ctx, w, Scenario{Duration: s.Duration}, baseOpt)
		if err != nil {
			return Report{}, err
		}
		result, err := Simulate(ctx, base, baseOpt)
		if err != nil {
			return Report{}, fmt.Errorf("baseline: %w", err)
		}
		report.Baseline = result.Metrics
	}
	if err := report.calibrate(ctx, w, baseOpt); err != nil {
		return Report{}, err
	}
	report.Violations = checks.violations(report.Candidate.Metrics)
	if report.Candidate.Unfinished > 0 {
		report.Warnings = append(report.Warnings, "Duration percentiles exclude unfinished runs.")
	}

	opt.TraceLimit = 0
	study := study{source: w, candidate: candidate, scenario: s, opt: opt}
	if err := study.compare(ctx, &report); err != nil {
		return Report{}, err
	}
	if s.Iterations > 0 {
		if err := study.iterate(ctx, &report, checks); err != nil {
			return Report{}, err
		}
	}
	if err := ctx.Err(); err != nil {
		return Report{}, err
	}
	report.Findings = findings(report)
	return report, nil
}

func (r *Report) calibrate(ctx context.Context, w *Workload, opt Options) error {
	if w.Rejected > 0 {
		r.Warnings = append(r.Warnings, fmt.Sprintf("History excludes %d rejected runs.", w.Rejected))
	}
	m := Metrics{Arrivals: len(w.Runs)}
	var elapsed []int64
	missing, censored := 0, 0
	for i := range w.Runs {
		run := &w.Runs[i]
		if run.ObservedUs == 0 && run.Outcome == "" {
			missing++
			continue
		}
		if run.ObservedUs > w.DurationUs-run.AtUs {
			censored++
			continue
		}
		switch run.Outcome {
		case "passed":
			m.Passed++
		case "failed", "canceled":
			m.Failed++
		case "indeterminate":
			m.Indeterminate++
		case "":
			missing++
		default:
			missing++
			continue
		}
		elapsed = append(elapsed, run.ObservedUs)
	}
	if missing > 0 {
		r.Warnings = append(r.Warnings, fmt.Sprintf("Missing timing or outcome data for %d runs; historical calibration is incomplete.", missing))
	}
	if len(elapsed) == 0 && censored == 0 {
		return nil
	}
	if censored > 0 {
		r.Warnings = append(r.Warnings, fmt.Sprintf("%d observed runs extend past the historical window and count as unfinished.", censored))
	}
	slices.Sort(elapsed)
	m.P50Us, m.P95Us, m.P99Us = rank(elapsed, 50), rank(elapsed, 95), rank(elapsed, 99)
	m.Completed = len(elapsed)
	m.Unfinished = m.Arrivals - m.Completed
	m.Throughput = float64(m.Completed) * float64(time.Hour/time.Microsecond) / float64(w.DurationUs)
	r.Observed = &m
	sim := r.Baseline
	if r.DurationUs != w.DurationUs {
		original, err := prepare(ctx, w, Scenario{}, opt)
		if err != nil {
			return err
		}
		result, err := Simulate(ctx, original, opt)
		if err != nil {
			return fmt.Errorf("calibration: %w", err)
		}
		sim = result.Metrics
		r.Warnings = append(r.Warnings, "Calibration uses the original historical window, before the duration override.")
	}
	add := func(name string, observed, modeled float64) {
		d := Deviation{Metric: name, Actual: observed, Simulated: modeled}
		if observed != 0 {
			pct := 100 * (modeled - observed) / observed
			d.ErrorPct = &pct
		}
		r.Calibration = append(r.Calibration, d)
	}
	add("throughput", m.Throughput, sim.Throughput)
	if missing == 0 {
		add("failed", float64(m.Failed), float64(sim.Failed))
		add("indeterminate", float64(m.Indeterminate), float64(sim.Indeterminate))
	}
	if sim.Completed > 0 && m.Completed > 0 {
		add("p50Us", float64(m.P50Us), float64(sim.P50Us))
		add("p95Us", float64(m.P95Us), float64(sim.P95Us))
		add("p99Us", float64(m.P99Us), float64(sim.P99Us))
	} else {
		r.Warnings = append(r.Warnings, "Duration calibration requires both observed and simulated completions.")
	}
	return nil
}
