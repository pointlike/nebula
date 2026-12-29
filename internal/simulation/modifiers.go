package simulation

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"

	"nebula/internal/scheduler"
)

// Both recorded graphs and steps issued by a live flow take the same path.
// A qualified selector refines the fields of a name-only selector.
type stepRules struct {
	mods   map[string]Modification
	speed  float64
	faster string // sensitivity applied after resolving qualified selectors
}

func (s Scenario) rules() stepRules {
	return stepRules{mods: s.Steps, speed: cmp.Or(s.TransferSpeed, 1)}
}

func (r stepRules) active() bool {
	return len(r.mods) != 0 || r.speed != 1 || r.faster != ""
}

func (r stepRules) apply(pipeline string, steps []Step) ([]Step, error) {
	if !r.active() {
		return steps, nil
	}
	var out []Step
	for i, step := range steps {
		m := r.mods[step.Name]
		if q, ok := r.mods[pipeline+"/"+step.Name]; ok {
			m.Multiplier = cmp.Or(q.Multiplier, m.Multiplier)
			m.Resources = cmp.Or(q.Resources, m.Resources)
			m.Concurrency = cmp.Or(q.Concurrency, m.Concurrency)
			m.Retry = cmp.Or(q.Retry, m.Retry)
		}
		if r.faster != "" && step.Name == r.faster {
			// Scale the source once: rounding a prepared candidate twice
			// can change the order of simultaneous grants on a rerun.
			m.Multiplier = cmp.Or(m.Multiplier, 1) * 4 / 5
		}
		if m == (Modification{}) && (r.speed == 1 || step.TransferUs == 0 && !slices.ContainsFunc(step.Attempts, func(a Sample) bool { return a.TransferUs != 0 })) {
			continue
		}
		if out == nil {
			out = slices.Clone(steps)
		}
		if err := modifyStep(&out[i], m, r.speed); err != nil {
			return nil, fmt.Errorf("step %s/%s: %w", pipeline, step.Name, err)
		}
	}
	if out != nil {
		return out, nil
	}
	return steps, nil
}

func modifyStep(step *Step, m Modification, speed float64) error {
	if m.Resources != nil || m.Concurrency != nil {
		var opt scheduler.Options
		if step.Options != nil {
			opt = *step.Options
		}
		if m.Resources != nil {
			opt.Resources = *m.Resources
			if opt.PreferredCPUMillis < cmp.Or(opt.Resources.CPUMillis, 1000) {
				opt.PreferredCPUMillis = 0
			}
		}
		if m.Concurrency != nil {
			opt.Concurrency = *m.Concurrency
		}
		step.Options = &opt
	}
	if m.Retry != nil {
		step.Retry = m.Retry.policy()
	}
	mult := cmp.Or(m.Multiplier, 1)
	if mult == 1 && speed == 1 && m.Retry == nil {
		return nil
	}
	scale := func(duration, transfer *int64) error {
		t := float64(*transfer) / speed
		d := math.Round((float64(*duration-*transfer) + t) * mult)
		if d > float64(maxWindowUs) {
			return fmt.Errorf("scaled duration exceeds 366 days")
		}
		*duration, *transfer = int64(d), int64(math.Round(t*mult))
		return nil
	}
	if err := scale(&step.DurationUs, &step.TransferUs); err != nil {
		return err
	}
	step.Attempts = slices.Clone(step.Attempts)
	for i := range step.Attempts {
		a := &step.Attempts[i]
		if err := scale(&a.DurationUs, &a.TransferUs); err != nil {
			return err
		}
		if m.Retry != nil {
			a.BackoffUs = 0 // use the new policy, not the recorded delay
		}
	}
	return nil
}

// Track only selectors the caller actually supplied. Dynamic graphs cannot
// be checked against the portable workload; observe what the factory issues.
type stepTargets map[string]bool

func targetsFor(s Scenario) stepTargets {
	t := stepTargets{}
	for name := range s.Steps {
		t[name] = true
	}
	for _, f := range s.Faults {
		if f.Step != "" {
			name := f.Step
			if f.Pipeline != "" && !strings.HasPrefix(name, f.Pipeline+"/") {
				name = f.Pipeline + "/" + name
			}
			t[name] = true
		}
	}
	return t
}

func (t stepTargets) observe(pipeline string, steps []Step) {
	for _, step := range steps {
		if len(t) == 0 {
			return
		}
		delete(t, step.Name)
		delete(t, pipeline+"/"+step.Name)
	}
}

func (t stepTargets) check() error {
	if len(t) != 0 {
		return fmt.Errorf("unknown step %q", slices.Sorted(maps.Keys(t))[0])
	}
	return nil
}

type modifiedFlow struct {
	Flow
	pipeline string
	rules    stepRules
	targets  stepTargets
}

func (r stepRules) wrap(factory Factory, targets stepTargets) Factory {
	if factory == nil || len(targets) == 0 && !r.active() {
		return factory
	}
	return func(ctx context.Context, run Run) (Flow, error) {
		flow, err := factory(ctx, run)
		if err != nil || flow == nil {
			return nil, err
		}
		return &modifiedFlow{flow, run.Pipeline, r, targets}, nil
	}
}

func (f *modifiedFlow) Advance(index int, outcome Outcome) ([]Step, string, error) {
	steps, terminal, err := f.Flow.Advance(index, outcome)
	if err != nil {
		return nil, "", err
	}
	f.targets.observe(f.pipeline, steps)
	steps, err = f.rules.apply(f.pipeline, steps)
	return steps, terminal, err
}
