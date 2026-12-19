package simulation

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"runtime"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"

	"nebula/internal/scheduler"
)

const maxStudyItems = 20_000_000

var errStudySize = errors.New("study exceeds 20000000 items; reduce comparisons, iterations or workload")

type study struct {
	source, candidate *Workload
	scenario          Scenario
	opt               Options
	used              atomic.Int64
}

func workloadItems(w *Workload) int {
	n := fleetItems(initialFleet(w))
	for _, c := range w.Changes {
		n += fleetItems(c)
	}
	for i := range w.Runs {
		n += runItems(&w.Runs[i])
	}
	return n
}

func (s *study) measure(ctx context.Context, w *Workload, opt Options) (Result, error) {
	n := workloadItems(w)
	if n > opt.itemLimit() {
		return Result{}, errExpansion
	}
	if s.used.Add(int64(n)) > maxStudyItems {
		return Result{}, errStudySize
	}
	result, err := Simulate(ctx, w, opt)
	if err == nil && s.used.Add(int64(result.Attempts)) > maxStudyItems {
		return Result{}, errStudySize
	}
	return result, err
}

// Each comparison starts independently from the candidate. A sweep point
// replaces the global frequency; all per-pipeline overrides still apply.
func (s *study) compare(ctx context.Context, report *Report, factory Factory) error {
	sc := s.scenario
	if !sc.Sensitivity && !sc.NMinusOne && len(sc.Sweep) == 0 {
		return nil
	}
	steps, pools, agents := map[string]bool{}, map[string]bool{}, map[string]bool{}
	if sc.Sensitivity {
		for _, stat := range report.Candidate.Steps {
			steps[stat.Name] = true
		}
	}
	visitFleet(s.candidate, func(a scheduler.Agent) {
		if sc.Sensitivity {
			pools[a.Pool] = true
		}
		if sc.NMinusOne {
			agents[a.ID] = true
		}
	})
	if len(sc.Sweep)+len(steps)+len(pools)+len(agents) > 256 {
		return errors.New("at most 256 comparisons are supported; narrow the study")
	}
	add := func(kind, target string, w *Workload, opt Options) error {
		result, err := s.measure(ctx, w, opt)
		if err != nil {
			return fmt.Errorf("%s %q: %w", kind, target, err)
		}
		comp := Comparison{Kind: kind, Target: target, Metrics: result.Metrics}
		if kind == "removal" {
			comp.Stalled = stalledPipelines(result.Pipelines)
		}
		report.Comparisons = append(report.Comparisons, comp)
		return nil
	}
	frequencies := slices.Clone(sc.Sweep)
	slices.Sort(frequencies)
	for _, f := range frequencies {
		sc.Frequency = f
		w, err := prepare(ctx, s.source, sc, s.opt)
		if err != nil {
			return err
		}
		if err := add("sweep", strconv.FormatFloat(f, 'f', -1, 64), w, s.opt); err != nil {
			return err
		}
	}
	for _, name := range slices.Sorted(maps.Keys(steps)) {
		opt, w := s.opt, s.candidate
		rules := s.scenario.rules()
		if factory != nil {
			// Live steps are generated again. Wrap the original factory once.
			rules.faster = name
			opt.Flow = rules.wrap(factory, nil)
		} else {
			input, trial := w, Scenario{}
			if rules.active() {
				input, trial = s.source, s.scenario
			}
			rules.faster = name
			var err error
			w, err = prepareWithRules(ctx, input, trial, opt, rules)
			if err != nil {
				return err
			}
		}
		if err := add("step", name, w, opt); err != nil {
			return err
		}
	}
	for _, pool := range slices.Sorted(maps.Keys(pools)) {
		// Resize the original profiles exactly as a rerun would. Resizing
		// already-cloned agents could pick a different profile or clone ID.
		trial := s.scenario
		trial.Fleet = make(map[string]Pool, len(sc.Fleet)+1)
		maps.Copy(trial.Fleet, sc.Fleet)
		p := trial.Fleet[pool]
		if p.Replicas == nil {
			p.ExtraReplicas++
		} else {
			p.Replicas = new(*p.Replicas + 1)
		}
		trial.Fleet[pool] = p
		w := *s.source
		w.DurationUs, w.Runs = s.candidate.DurationUs, s.candidate.Runs
		if _, err := prepareFleet(ctx, &w, s.source.DurationUs, trial, s.opt.itemLimit()); err != nil {
			return err
		}
		if err := add("pool", pool, &w, s.opt); err != nil {
			return err
		}
	}
	for _, id := range slices.Sorted(maps.Keys(agents)) {
		w := *s.candidate
		if _, err := prepareFleet(ctx, &w, w.DurationUs, Scenario{Remove: []string{id}}, s.opt.itemLimit()); err != nil {
			return err
		}
		if err := add("removal", id, &w, s.opt); err != nil {
			return err
		}
	}
	return nil
}

// Resample whole historical runs, preserving their graphs, retry chains and
// policy correlations. Keep the candidate's pipeline and timestamp sequence.
func historicalRuns(w *Workload) map[string][]int {
	var groups map[string][]int
	for i := range w.Runs {
		r := &w.Runs[i]
		if r.Outcome == "" && r.ObservedUs == 0 {
			continue
		}
		if groups == nil {
			groups = make(map[string][]int)
		}
		groups[r.Pipeline] = append(groups[r.Pipeline], i)
	}
	maps.DeleteFunc(groups, func(_ string, g []int) bool { return len(g) < 2 })
	return groups
}

func resample(w *Workload, groups map[string][]int, seed int64) *Workload {
	if len(groups) == 0 {
		return w
	}
	rng := rand.New(rand.NewPCG(uint64(seed), 2))
	sample := *w
	sample.Runs = slices.Clone(w.Runs)
	for i := range sample.Runs {
		r := &sample.Runs[i]
		g := groups[r.Pipeline]
		if len(g) > 1 && (r.Outcome != "" || r.ObservedUs > 0) {
			at := r.AtUs
			*r = w.Runs[g[rng.IntN(len(g))]]
			r.AtUs = at
		}
	}
	return &sample
}

func (s *study) iterate(ctx context.Context, report *Report, checks assertions) error {
	n := s.scenario.Iterations
	size := workloadItems(s.candidate)
	randomFault, randomBurst := false, false
	for _, f := range s.scenario.Faults {
		if f.Probability != nil && *f.Probability > 0 && *f.Probability < 1 {
			randomFault = true
			randomBurst = randomBurst || f.Type == "burst"
		}
	}
	if randomBurst {
		cycles := 1 + (s.candidate.DurationUs-1)/s.source.DurationUs
		size = max(size, workloadItems(s.source), len(s.source.Runs)*int(cycles))
	}
	if int64(size)*int64(n-1)+s.used.Load() > maxStudyItems {
		return errStudySize
	}
	var groups map[string][]int
	if !randomBurst && s.opt.Flow == nil {
		groups = historicalRuns(s.candidate)
	}
	trial := func(i int) (Metrics, error) {
		if !randomFault && len(groups) == 0 && s.opt.Flow == nil {
			return report.Candidate.Metrics, nil
		}
		if err := ctx.Err(); err != nil {
			return Metrics{}, err
		}
		opt := s.opt
		opt.Seed += int64(i)
		w, samples := s.candidate, groups
		if randomBurst {
			sc := s.scenario
			sc.Seed = opt.Seed
			opt.Faults = scenarioFaults(sc)
			var err error
			w, err = prepare(ctx, s.source, sc, opt)
			if err != nil {
				return Metrics{}, err
			}
			if opt.Flow == nil {
				samples = historicalRuns(w)
			}
		}
		result, err := s.measure(ctx, resample(w, samples, opt.Seed), opt)
		return result.Metrics, err
	}

	// Bound simultaneous replicated graphs. Local factories can own mutable
	// state; never call them concurrently. Seeds and slots depend only on i.
	workers := min(4, runtime.GOMAXPROCS(0), max(1, 200_000/size), n-1)
	if s.opt.Flow != nil || randomBurst {
		workers = min(workers, 1)
	}
	results := make([]Metrics, n)
	results[0] = report.Candidate.Metrics
	errs := make([]error, n)
	var wg sync.WaitGroup
	for offset := range workers {
		wg.Go(func() {
			for i := offset + 1; i < n; i += workers {
				results[i], errs[i] = trial(i)
				if errs[i] != nil {
					return
				}
			}
		})
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return err
		}
	}

	recovery := make([]int64, n)
	backlog := make([]int, n)
	var passes, risk, censored int
	for i, m := range results {
		recovery[i], backlog[i] = m.RecoveryUs, m.MaxBacklog
		if m.Unrecovered {
			censored++
		}
		if m.Indeterminate != 0 {
			risk++
		}
		if failures := checks.violations(m); len(failures) == 0 {
			passes++
		} else if len(report.Violations) == 0 {
			report.Violations = append(report.Violations, fmt.Sprintf("iteration %d: %s", i+1, failures[0]))
		}
	}
	if censored != 0 {
		report.Warnings = append(report.Warnings, fmt.Sprintf("%d iterations did not recover by the horizon; recovery times are lower bounds.", censored))
	}
	slices.Sort(recovery)
	slices.Sort(backlog)
	report.Distribution = &Distribution{
		Iterations: n, PassRate: float64(passes) / float64(n), IndeterminateRisk: float64(risk) / float64(n),
		P50RecoveryUs: rank(recovery, 50), P95RecoveryUs: rank(recovery, 95), P99RecoveryUs: rank(recovery, 99),
		P95Backlog: rank(backlog, 95),
	}
	return nil
}
