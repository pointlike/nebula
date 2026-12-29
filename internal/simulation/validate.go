package simulation

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"time"

	"nebula/internal/binding"
	"nebula/internal/scheduler"
)

const maxWindowUs = int64(366 * 24 * time.Hour / time.Microsecond)

// Validate checks portable inputs before expanding a scenario. Graph and
// placement checks belong to the runner: they also apply to dynamic flows.
func Validate(w *Workload, s Scenario) error {
	if w == nil || w.Version != Version {
		return fmt.Errorf("expected a version %d workload", Version)
	}
	if w.DurationUs <= 0 || w.DurationUs > maxWindowUs || s.Duration < 0 || int64(s.Duration) > maxWindowUs {
		return errors.New("expected a positive simulation window of at most 366 days")
	}
	if len(w.Runs) == 0 {
		return errors.New("no runs in the selected workload")
	}
	if err := validateFleet(w.Agents, w.Config); err != nil {
		return err
	}
	var last int64
	for _, c := range w.Changes {
		if c.AtUs < last || c.AtUs >= w.DurationUs {
			return errors.New("fleet changes must be ordered within the window")
		}
		if err := validateFleet(c.Agents, c.Config); err != nil {
			return err
		}
		last = c.AtUs
	}
	for i := range w.Runs {
		r := &w.Runs[i]
		switch r.Outcome {
		case "", "passed", "failed", "canceled", "indeterminate":
		default:
			return fmt.Errorf("invalid outcome in run %d", i+1)
		}
		if r.Pipeline == "" || r.AtUs < 0 || r.AtUs >= w.DurationUs || r.Parallelism < 0 ||
			r.TailUs < 0 || r.TailUs > maxWindowUs || r.ObservedUs < 0 {
			return fmt.Errorf("invalid pipeline, time or parallelism in run %d", i+1)
		}
		for j := range r.Steps {
			step := &r.Steps[j]
			if step.Name == "" || step.Workspace < 0 || step.DelayUs < 0 || step.DelayUs > maxWindowUs ||
				!validTiming(step.DurationUs, step.TransferUs) || !step.validRetry() ||
				step.Recovery != "" && step.Recovery != "stop" && step.Recovery != "repeat" {
				return fmt.Errorf("invalid step %d in run %d", j+1, i+1)
			}
			if step.Options != nil {
				if err := step.Options.Validate(); err != nil {
					return fmt.Errorf("step %q: %w", step.Name, err)
				}
			}
			for _, a := range step.Attempts {
				if !validTiming(a.DurationUs, a.TransferUs) || a.BackoffUs < 0 || a.BackoffUs > maxWindowUs {
					return fmt.Errorf("invalid attempt timing for %q", step.Name)
				}
				switch a.Status {
				case "", "passed", "failed", "canceled", "timeout", "preempted", "interrupted":
				default:
					return fmt.Errorf("invalid sample outcome %q", a.Status)
				}
			}
		}
	}
	horizon := cmp.Or(int64(s.Duration), w.DurationUs)
	for i, fault := range s.Faults {
		if int64(fault.At) >= horizon {
			return fmt.Errorf("fault %d starts outside the simulation window", i+1)
		}
	}
	return validateScenario(s)
}

func (s *Step) validRetry() bool {
	return s.Retry == nil || !s.Wait && s.Workspace == 0 && s.Retry.ValidFor(cmp.Or(s.Handler, s.Name))
}

func validTiming(duration, transfer int64) bool {
	return duration >= transfer && transfer >= 0 && duration <= maxWindowUs
}

func validateFleet(agents []scheduler.Agent, cfg scheduler.Config) error {
	if len(agents) > 10000 || cfg.MaxReady < 0 {
		return errors.New("invalid fleet size or ready limit")
	}
	ids := make(map[string]bool, len(agents))
	for _, a := range agents {
		// Avoid scheduler defaults that depend on the simulation host.
		if a.ID == "" || len(a.ID) > 1024 || len(a.Pool) > 1024 || ids[a.ID] || a.MaxConcurrent < 0 || a.MaxConcurrent > 1000000 ||
			(a.Capacity.CPUMillis == 0 && a.MaxConcurrent == 0) {
			return fmt.Errorf("agent %q needs a unique ID and positive CPU capacity or concurrency", a.ID)
		}
		if err := binding.ValidateCapabilities(a.Bindings); err != nil {
			return err
		}
		ids[a.ID] = true
	}
	for name, q := range cfg.Queues {
		if name == "" || q.Weight < 0 || q.MaxConcurrentRuns < 0 {
			return fmt.Errorf("invalid queue %q", name)
		}
	}
	return nil
}

// Bound expansion factors independently of input size, including cases
// where multiplication and conversion to virtual microseconds would overflow.
func factor(v float64) bool {
	return v == 0 || v >= 0.0001 && v <= 10000
}

func validateScenario(s Scenario) error {
	if s.Iterations < 0 || s.Iterations > 10000 || len(s.Sweep) > 100 || len(s.Faults) > 256 {
		return errors.New("at most 10000 iterations, 100 sweep points and 256 faults are supported")
	}
	if !factor(s.Frequency) || !factor(s.TransferSpeed) {
		return errors.New("invalid frequency or transfer speed")
	}
	for _, m := range s.Sweep {
		if !factor(m) || m == 0 {
			return errors.New("expected positive sweep multipliers")
		}
	}
	for name, l := range s.Workload {
		if name == "" || l.Parallelism < 0 || l.Frequency != nil && !factor(*l.Frequency) {
			return fmt.Errorf("invalid workload override for %q", name)
		}
	}
	for name, p := range s.Fleet {
		if p.Slots < 0 || p.Slots > 1000000 || p.ExtraReplicas < 0 || p.ExtraReplicas > 10000 ||
			p.Replicas != nil && (p.ExtraReplicas != 0 || *p.Replicas < 0 || *p.Replicas > 10000) {
			return fmt.Errorf("invalid fleet size for %q", name)
		}
	}
	if err := validateFleet(s.Add, scheduler.Config{Queues: s.Queues}); err != nil {
		return err
	}
	for name, m := range s.Steps {
		var opts scheduler.Options
		if m.Resources != nil {
			opts.Resources = *m.Resources
		}
		if m.Concurrency != nil {
			opts.Concurrency = *m.Concurrency
		}
		if name == "" || !factor(m.Multiplier) || !m.Retry.policy().Valid() || opts.Validate() != nil {
			return fmt.Errorf("invalid step modification for %q", name)
		}
	}
	for i, f := range s.Faults {
		if err := validateFault(f); err != nil {
			return fmt.Errorf("fault %d: %w", i+1, err)
		}
	}
	e := s.Expectations
	if e.MinThroughput != nil && (*e.MinThroughput < 0 || math.IsNaN(*e.MinThroughput) || math.IsInf(*e.MinThroughput, 0)) ||
		e.MaxBacklog != nil && *e.MaxBacklog < 0 || e.MaxUnfinished != nil && *e.MaxUnfinished < 0 || e.IndeterminateRuns != nil && *e.IndeterminateRuns < 0 ||
		e.FailedRuns != nil && *e.FailedRuns < 0 {
		return errors.New("expectations must be nonnegative")
	}
	return nil
}

func validateFault(f Fault) error {
	if f.ExitCode != nil && (f.Type != "failure" || *f.ExitCode < 1 || *f.ExitCode > 255) {
		return errors.New("only failure faults accept an exitCode from 1 to 255")
	}
	if f.At < 0 || f.Duration < 0 || int64(f.At) > maxWindowUs || int64(f.Duration) > maxWindowUs ||
		f.Probability != nil && !(*f.Probability >= 0 && *f.Probability <= 1) || !factor(f.Multiplier) {
		return errors.New("invalid time, probability or multiplier")
	}
	switch f.Service {
	case "", "coordinator", "database", "network":
	default:
		return fmt.Errorf("unknown service %q", f.Service)
	}
	fleet := f.Agent != "" || f.Pool != "" || f.Label != ""
	if f.Type != "latency" && f.Type != "burst" && f.Multiplier != 0 {
		return errors.New("only latency and burst faults take a multiplier")
	}
	if f.Service == "database" || f.Service == "coordinator" {
		if f.Type != "outage" || fleet || f.Pipeline != "" || f.Step != "" || f.Storage != "" {
			return errors.New("database and coordinator outages apply to the whole workload")
		}
	}
	switch f.Type {
	case "crash", "disconnect", "drain":
		if !fleet || f.Step != "" || f.Pipeline != "" || f.Storage != "" || f.Service != "" {
			return errors.New("expected an agent, pool or label for a fleet fault")
		}
	case "latency":
		if f.Multiplier <= 0 {
			return errors.New("expected a positive latency multiplier")
		}
	case "failure", "timeout":
	case "outage":
		if f.Service == "" && f.Storage == "" && !fleet && f.Step == "" {
			return errors.New("outage requires a target")
		}
	case "burst":
		if f.Multiplier <= 0 || fleet || f.Step != "" || f.Service != "" || f.Storage != "" {
			return errors.New("expected a burst multiplier and optional pipeline")
		}
	default:
		return fmt.Errorf("unknown fault type %q", f.Type)
	}
	return nil
}
