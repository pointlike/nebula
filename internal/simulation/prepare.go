package simulation

import (
	"cmp"
	"context"
	"errors"
	"math"
	"math/rand/v2"
	"slices"
)

const maxPreparedItems = 2_000_000

var errExpansion = errors.New("simulation expansion exceeds the workload budget; reduce the window, workload or frequency")

// Prepare applies a scenario to a portable workload. Unchanged graphs and
// snapshot data are shared and must be treated as immutable.
func Prepare(w *Workload, s Scenario) (*Workload, error) {
	if err := Validate(w, s); err != nil {
		return nil, err
	}
	return candidateWorkload(context.Background(), w, s, Options{}, targetsFor(s))
}

func candidateWorkload(ctx context.Context, w *Workload, s Scenario, opt Options, targets stepTargets) (*Workload, error) {
	if workloadItems(w) > opt.itemLimit() {
		return nil, errExpansion
	}
	out, err := prepare(ctx, w, s, opt)
	if err != nil {
		return nil, err
	}
	if err := checkTargets(w, out, s); err != nil {
		return nil, err
	}
	if opt.Flow == nil && len(targets) != 0 {
		// Selectors can legitimately refer to runs excluded by the new
		// window or frequency. Validate against the original graphs.
		for i := range w.Runs {
			targets.observe(w.Runs[i].Pipeline, w.Runs[i].Steps)
			if len(targets) == 0 {
				break
			}
		}
		if err := targets.check(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func runItems(r *Run) int {
	n := 1
	if r.Scope != nil {
		n += len(r.Scope.Agents)
	}
	for i := range r.Steps {
		step := &r.Steps[i]
		// The first attempt and one predecessor fit in the step's base
		// charge. Count extra attempts and fan-in separately. This bounds
		// both attempts and edges by maxPreparedItems without billing a
		// linear chain twice.
		attempts := max(1, len(step.Attempts))
		if step.Retry != nil {
			attempts = max(attempts, step.Retry.Attempts)
		}
		n += attempts + max(0, len(step.After)-1)
		if step.Options != nil {
			n += len(step.Options.Requires.Labels) + len(step.Options.Bindings)
		}
	}
	return n
}

func runOrder(a, b Run) int { return cmp.Compare(a.AtUs, b.AtUs) }

func (opt Options) itemLimit() int {
	if opt.MaxItems > 0 {
		return min(opt.MaxItems, maxPreparedItems)
	}
	return maxPreparedItems
}

func prepare(ctx context.Context, w *Workload, s Scenario, opt Options) (*Workload, error) {
	return prepareWithRules(ctx, w, s, opt, s.rules())
}

func prepareWithRules(ctx context.Context, w *Workload, s Scenario, opt Options, rules stepRules) (*Workload, error) {
	dynamic := opt.Flow != nil
	out := *w
	out.DurationUs = cmp.Or(int64(s.Duration), w.DurationUs)
	cycles := 1 + (out.DurationUs-1)/w.DurationUs
	// Bound work even if thinning or an empty pipeline would emit no runs.
	if cycles > int64(opt.itemLimit()/max(1, len(w.Runs))) {
		return nil, errExpansion
	}
	left, err := prepareFleet(ctx, &out, w.DurationUs, s, opt.itemLimit())
	if err != nil {
		return nil, err
	}

	modified := rules.active()
	runs := w.Runs
	sorted := slices.IsSortedFunc(runs, runOrder)
	if !sorted || len(s.Workload) != 0 || modified || dynamic {
		runs = slices.Clone(runs)
		if !sorted {
			slices.SortStableFunc(runs, runOrder)
		}
	}
	for len(runs) > 0 && runs[len(runs)-1].AtUs >= out.DurationUs {
		runs = runs[:len(runs)-1]
	}
	for i := range runs {
		if i%1024 == 0 && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		r := &runs[i]
		if l, ok := s.Workload[r.Pipeline]; ok {
			r.Policy.Priority = cmp.Or(l.Priority, r.Policy.Priority)
			r.Policy.Queue = cmp.Or(l.Queue, r.Policy.Queue)
			r.Parallelism = cmp.Or(l.Parallelism, r.Parallelism)
		}
		if dynamic {
			r.Steps = nil
			r.TailUs = 0
		} else if modified {
			r.Steps, err = rules.apply(r.Pipeline, r.Steps)
			if err != nil {
				return nil, err
			}
		}
	}
	out.Runs, err = expandRuns(ctx, runs, w.DurationUs, out.DurationUs, s, left)
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// A probabilistic burst is one event, sampled once for its whole interval.
// Its RNG stream is independent of the runner's attempt-level fault draws.
func activeBursts(s Scenario) []Fault {
	var bursts []Fault
	rng := rand.New(rand.NewPCG(uint64(s.Seed), 1))
	for _, f := range s.Faults {
		if f.Type == "burst" && (f.Probability == nil || rng.Float64() < *f.Probability) {
			bursts = append(bursts, f)
		}
	}
	return bursts
}

// Traffic is expanded before scheduling, but its onset and end still
// delimit the recovery measurement. Reproduce the same draws as expansion
// without consuming the runner's command-failure stream.
func scenarioFaults(s Scenario) []Fault {
	faults := slices.DeleteFunc(slices.Clone(s.Faults), func(f Fault) bool { return f.Type == "burst" })
	for _, burst := range activeBursts(s) {
		burst.Probability = nil
		faults = append(faults, burst)
	}
	return faults
}

// Keep the real timeline, including simultaneous arrivals and quiet periods.
// Accumulate fractional copies per pipeline rather than rounding each arrival
// or flattening the trace into a uniform rate. Reuse each complete run graph.
func expandRuns(ctx context.Context, runs []Run, period, horizon int64, s Scenario, left int) ([]Run, error) {
	bursts := activeBursts(s)
	rate := cmp.Or(s.Frequency, 1)
	scale := rate != 1 || len(bursts) > 0 || horizon > period
	for _, l := range s.Workload {
		scale = scale || l.Frequency != nil
	}
	if !scale {
		for i := range runs {
			left -= runItems(&runs[i])
			if left < 0 {
				return nil, errExpansion
			}
		}
		return runs, nil
	}

	// Count first so an invalid combination of individually valid factors
	// fails before allocating the expanded run slice.
	counts := make([]int, 0, len(runs)*int(1+(horizon-1)/period))
	carry := make(map[string]float64)
	total := 0
	for start := int64(0); start < horizon; start += period {
		for i := range runs {
			if len(counts)%1024 == 0 && ctx.Err() != nil {
				return nil, ctx.Err()
			}
			r := &runs[i]
			at := start + r.AtUs
			if at >= horizon {
				break
			}
			factor := rate
			if f := s.Workload[r.Pipeline].Frequency; f != nil {
				factor *= *f
			}
			for _, b := range bursts {
				if (b.Pipeline == "" || b.Pipeline == r.Pipeline) && at >= int64(b.At) && (b.Duration == 0 || at < int64(b.At+b.Duration)) {
					factor *= b.Multiplier
				}
			}
			copies := factor + carry[r.Pipeline]
			n := math.Floor(copies + 0.5)
			if n > float64(maxPreparedItems) {
				return nil, errExpansion
			}
			carry[r.Pipeline] = copies - n
			if n > 0 {
				cost := runItems(r)
				if cost > left/int(n) {
					return nil, errExpansion
				}
				left -= int(n) * cost
			}
			counts = append(counts, int(n))
			total += int(n)
		}
	}
	out := make([]Run, 0, total)
	for i, count := range counts {
		if i%1024 == 0 && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		r := runs[i%len(runs)]
		r.AtUs += int64(i/len(runs)) * period
		for j := range count {
			if j != 0 && j%1024 == 0 && ctx.Err() != nil {
				return nil, ctx.Err()
			}
			out = append(out, r)
		}
	}
	return out, nil
}
