package simulation

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"

	"nebula/internal/engine"
	"nebula/internal/scheduler"
)

func simWorkload(horizon int64, slots int, steps ...Step) *Workload {
	return &Workload{Version: Version, DurationUs: horizon,
		Agents: []scheduler.Agent{{ID: "a", Pool: "ci", Handlers: []string{"*"}, MaxConcurrent: slots}},
		Runs:   []Run{{Pipeline: "p", Steps: steps}}}
}

func replay(t *testing.T, w *Workload, opt Options) Result {
	t.Helper()
	m, err := Simulate(t.Context(), w, opt)
	if err != nil {
		t.Fatal(err)
	}
	var queue, wait, exec, busy int64
	for _, us := range m.Waiting {
		wait += us
	}
	for _, s := range m.Steps {
		queue += s.QueueUs
		exec += s.ExecutionUs
	}
	for _, a := range m.Agents {
		busy += a.BusyUs
	}
	if queue != m.QueueUs || wait != queue || exec != busy ||
		m.Unfinished+m.Completed != m.Arrivals || m.Passed+m.Failed+m.Indeterminate != m.Completed {
		t.Fatalf("inconsistent time or outcomes: %+v, steps=%v, agents=%v, waiting=%v", m.Metrics, m.Steps, m.Agents, m.Waiting)
	}
	return m
}

func TestSimulateForwardGraphWaitAndCriticalPath(t *testing.T) {
	w := simWorkload(17, 2,
		Step{Name: "publish", DurationUs: 5, After: []int{2, 3}, DelayUs: 1},
		Step{Name: "gate", Wait: true, DurationUs: 5, After: []int{4}},
		Step{Name: "build", DurationUs: 7},
		Step{Name: "lint", DurationUs: 4})
	w.Runs[0].TailUs = 2
	w.Runs = append(w.Runs, Run{Pipeline: "other", AtUs: 2, Steps: []Step{{Name: "check", DurationUs: 6}}})
	m := replay(t, w, Options{TraceLimit: 3})
	if m.Completed != 2 || m.P50Us != 8 || m.P95Us != 17 || m.QueueUs != 2 || m.Waiting["capacity"] != 2 ||
		m.Agents[0].BusyUs != 22 || m.Attempts != 4 || m.MaxBacklog != 1 || !m.Truncated || len(m.Trace) != 3 {
		t.Fatalf("unexpected schedule: %+v", m)
	}
	// The longer timer branch carries dependencies, not worker time.
	if m.Steps[0].Name != "build" || m.Steps[0].CriticalUs != 7 || m.Steps[2].CriticalUs != 0 || m.Steps[3].CriticalUs != 5 {
		t.Fatalf("critical contributions: %+v", m.Steps)
	}
	if len(m.Pipelines) != 2 || m.Pipelines[0].Pipeline != "other" || m.Pipelines[1].P95Us != 17 {
		t.Fatalf("pipeline durations: %+v", m.Pipelines)
	}
}

func TestSimulateHorizonAndPlacement(t *testing.T) {
	heavy := &scheduler.Options{Resources: scheduler.Resources{Memory: 8}}
	w := simWorkload(10, 2,
		Step{Name: "run", DurationUs: 10, Options: heavy},
		Step{Name: "next", DurationUs: 20, Options: heavy},
		Step{Name: "missing", Options: &scheduler.Options{Requires: scheduler.Requirements{Labels: []string{"gpu"}}}})
	w.Agents[0].Capacity.Memory = 10
	w.Runs = append(w.Runs, Run{Pipeline: "long", AtUs: 2, Steps: []Step{{Name: "long", DurationUs: 50}}})
	m := replay(t, w, Options{})
	if m.Completed != 0 || m.Attempts != 2 || m.Backlog != 2 || m.Blocked != 1 || m.QueueUs != 20 ||
		m.Unfinished != 2 || m.Agents[0].BusyUs != 18 || m.Agents[0].Utilization != 0.9 || m.Trace != nil || m.Truncated {
		t.Fatalf("horizon: %+v", m)
	}
	if last := m.Series[len(m.Series)-1]; last.AtUs != 10 || last.Queued != 2 || last.Running != 1 {
		t.Fatal(last)
	}
}

func TestSimulateProductionLimits(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		configure    func(*Workload)
	}{
		{"concurrency", "concurrency group limit", func(w *Workload) {
			for i := range w.Runs[0].Steps {
				w.Runs[0].Steps[i].Options = &scheduler.Options{Concurrency: scheduler.Concurrency{Group: "deploy", Limit: 1}}
			}
		}},
		{"parallelism", "run parallelism limit", func(w *Workload) { w.Runs[0].Parallelism = 1 }},
		{"queue", "queue run limit", func(w *Workload) {
			w.Config.Queues = map[string]scheduler.Queue{"default": {MaxConcurrentRuns: 1}}
			w.Runs = append(w.Runs, Run{Pipeline: "peer", Steps: w.Runs[0].Steps[1:]})
			w.Runs[0].Steps = w.Runs[0].Steps[:1]
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := simWorkload(10, 2, Step{Name: "one", DurationUs: 7}, Step{Name: "two", DurationUs: 3})
			tc.configure(w)
			m := replay(t, w, Options{})
			if m.Waiting[tc.reason] != 7 || m.P95Us != 10 || m.Unfinished != 0 {
				t.Fatalf("%+v %v", m.Metrics, m.Waiting)
			}
		})
	}
}

func TestSimulateFleetChangesAndPins(t *testing.T) {
	w := simWorkload(20, 1, Step{Name: "write", DurationUs: 2, Workspace: 1},
		Step{Name: "snapshot", DurationUs: 3, After: []int{1}, DelayUs: 2, Workspace: 1})
	w.Agents[0].ID = "b"
	w.Paused = []string{"default"}
	b := w.Agents[0]
	a := b
	a.ID = "a"
	w.Changes = []FleetChange{{AtUs: 1, Agents: []scheduler.Agent{b}},
		{AtUs: 4, Agents: []scheduler.Agent{a, b}, Drained: []string{"b"}},
		{AtUs: 8, Agents: []scheduler.Agent{a, b}}}
	m := replay(t, w, Options{})
	if m.P95Us != 11 || m.Waiting["queue paused"] != 1 || m.Waiting["no matching agent"] != 3 ||
		m.Agents[0].Attempts != 0 || m.Agents[1].BusyUs != 5 {
		t.Fatalf("moved live workspace: %+v", m)
	}
	w.Changes[1].Agents = []scheduler.Agent{a}
	m = replay(t, w, Options{})
	if m.Indeterminate != 1 || m.Attempts != 1 || m.Recoveries != 0 {
		t.Fatalf("restored lost workspace: %+v", m.Metrics)
	}
}

func TestSimulatePreemptionBudget(t *testing.T) {
	w := simWorkload(40, 1, Step{Name: "bulk", DurationUs: 15, Options: &scheduler.Options{Preemption: "restart"}})
	w.Config.PreemptForCritical = true
	for _, at := range []int64{3, 8, 12} {
		w.Runs = append(w.Runs, Run{Pipeline: "urgent", AtUs: at, Policy: scheduler.Policy{Priority: "critical"}, Steps: []Step{{Name: "hot", DurationUs: 2}}})
	}
	m := replay(t, w, Options{TraceLimit: 100})
	if m.Passed != 4 || m.Attempts != 6 || m.Preemptions != 2 || m.Retries != 0 || m.WastedUs != 6 ||
		m.Agents[0].BusyUs != 27 || m.P95Us != 25 || m.QueueUs != 17 {
		t.Fatalf("preemption: %+v %v", m.Metrics, m.Trace)
	}
}

func TestSimulateShortenedRetryChain(t *testing.T) {
	w := simWorkload(100, 1, Step{Name: "check", Retry: &engine.Retry{Attempts: 1},
		Attempts: []Sample{{Status: "failed", DurationUs: 5}, {Status: "passed", DurationUs: 7}}},
		Step{Name: "deploy", After: []int{1}, DurationUs: 10})
	w.Runs[0].Outcome = "passed"
	m := replay(t, w, Options{})
	if m.Failed != 1 || m.Attempts != 1 || m.P95Us != 5 {
		t.Fatalf("published after exhausting retries: %+v", m.Metrics)
	}
	w.Runs[0].Outcome = "canceled"
	w.Runs[0].Steps = w.Runs[0].Steps[:1]
	w.Runs[0].Steps[0].Retry.Attempts = 3
	w.Runs[0].Steps[0].Attempts = []Sample{{Status: "timeout", DurationUs: 20}}
	if m := replay(t, w, Options{}); m.Attempts != 1 || m.Retries != 0 || m.P95Us != 20 {
		t.Fatalf("retried a recorded timeout: %+v", m.Metrics)
	}
}

func TestSimulateFilteredRetries(t *testing.T) {
	step := Step{Name: "exec", DurationUs: 5, Retry: &engine.Retry{
		Attempts: 2, DelayMs: 100, MaxDelayMs: 100, Jitter: true,
		When: &engine.RetryWhen{ExitCodes: []int{75}},
	}}
	w := simWorkload(200000, 1, step)
	opt := Options{Faults: []Fault{{Type: "failure", Duration: 10, ExitCode: new(75)}}}
	m := replay(t, w, opt)
	if m.Retries != 1 || m.Passed != 1 || m.P95Us < 50010 || m.P95Us > 100010 {
		t.Fatalf("matching injected exit: %+v", m.Metrics)
	}
	for _, code := range []*int{nil, new(1)} {
		opt.Faults[0].ExitCode = code
		if got := replay(t, w, opt); got.Retries != 0 || got.Failed != 1 {
			t.Fatalf("unexpected retry of nonmatching fault: %+v", got.Metrics)
		}
	}
	w.Runs[0].Steps[0].Attempts = []Sample{{Status: "failed", DurationUs: 5, Failure: &engine.Failure{Kind: "process", ExitCode: new(75)}}}
	if got := replay(t, w, Options{}); got.Retries != 1 || got.P95Us != m.P95Us {
		t.Fatalf("sampled failure differs from injected exit: %+v", got.Metrics)
	}
}

func TestSimulationExecutionAndQueueBudgets(t *testing.T) {
	retry := &engine.Retry{Attempts: 3}
	w := simWorkload(30000, 1,
		Step{Name: "long", DurationUs: 15000, Options: &scheduler.Options{TimeoutMs: 10}, Retry: retry},
		Step{Name: "queued", DurationUs: 500, Options: &scheduler.Options{QueueTimeoutMs: 10}, Retry: retry},
		Step{Name: "next", DurationUs: 3000, Options: &scheduler.Options{QueueTimeoutMs: 11}},
	)
	m := replay(t, w, Options{})
	if m.Attempts != 2 || m.Retries != 0 || m.P95Us != 13000 || m.QueueUs != 20000 || m.WastedUs != 10000 {
		t.Fatalf("deadline tie started expired work: %+v", m.Metrics)
	}
	w.Runs[0].Steps = w.Runs[0].Steps[:1]
	w.Runs[0].Outcome = "passed"
	w.Runs[0].Steps[0].Attempts = []Sample{{Status: "passed", DurationUs: 6000}}
	opt := Options{Faults: []Fault{{Type: "latency", Multiplier: 2, Duration: 20000}}}
	if m := replay(t, w, opt); m.P95Us != 10000 || m.Failed != 1 || m.Attempts != 1 {
		t.Fatalf("new timeout incorrectly treated as caught: %+v", m.Metrics)
	}
}

func TestSimulateSamplesAndBackoff(t *testing.T) {
	w := simWorkload(30, 1, Step{Name: "read", DurationUs: 5, Attempts: []Sample{
		{DurationUs: 2, Status: "failed", BackoffUs: 5}, {DurationUs: 3, Status: "interrupted", BackoffUs: 1},
		{DurationUs: 6, Status: "preempted"}, {DurationUs: 4, Status: "failed"}}},
		Step{Name: "fallback", After: []int{1}, DurationUs: 2})
	w.Runs[0].Outcome = "passed"
	m := replay(t, w, Options{})
	if m.Passed != 1 || m.Attempts != 5 || m.Retries != 1 || m.Recoveries != 1 || m.Preemptions != 1 ||
		m.P95Us != 23 || m.WastedUs != 15 || m.QueueUs != 0 {
		t.Fatalf("recorded replay: %+v", m.Metrics)
	}
	w.Runs[0].Steps[0] = Step{Name: "read", DurationUs: 5, Attempts: []Sample{{DurationUs: 2}}, Retry: &engine.Retry{Attempts: 3, DelayMs: 1, MaxDelayMs: 2, Exponential: true}}
	w.DurationUs = 4000
	m = replay(t, w, Options{Faults: []Fault{{Type: "failure", Step: "read", Duration: 1500}}})
	if m.Passed != 1 || m.Attempts != 4 || m.Retries != 2 || m.P95Us != 3014 || m.WastedUs != 7 {
		t.Fatalf("extra attempts or exponential backoff: %+v", m.Metrics)
	}
	m = replay(t, w, Options{Faults: []Fault{{Type: "timeout", Step: "read"}}})
	if m.Failed != 1 || m.Attempts != 1 || m.Retries != 0 || m.P95Us != 2 {
		t.Fatalf("timeout: %+v", m.Metrics)
	}
}

type branchFlow struct {
	calls    []int
	outcomes []string
	closed   int
	cancel   context.CancelFunc
}

func (f *branchFlow) Advance(id int, outcome Outcome) ([]Step, string, error) {
	f.calls = append(f.calls, id)
	f.outcomes = append(f.outcomes, outcome.Status)
	if f.cancel != nil {
		f.cancel()
	}
	switch id {
	case 0:
		return []Step{{Name: "primary", DurationUs: 1, Retry: &engine.Retry{Attempts: 2}}, {Name: "slow", DurationUs: 10}}, "", nil
	case 1:
		if outcome.Status == "failed" {
			return []Step{{Name: "backup", DurationUs: 2}}, "", nil
		}
	case 3:
		return nil, "passed", nil
	}
	return nil, "", errors.New("unexpected continuation")
}

func (f *branchFlow) factory(context.Context, Run) (Flow, error) { return f, nil }
func (f *branchFlow) Close()                                     { f.closed++ }

func TestSimulateFlowSettlementAndCleanup(t *testing.T) {
	w := simWorkload(10, 2, Step{Name: "ignored", DurationUs: 300})
	f := &branchFlow{}
	m := replay(t, w, Options{Flow: f.factory, Faults: []Fault{{Type: "failure", Step: "primary"}}})
	if m.Passed != 1 || m.P95Us != 10 || m.Attempts != 4 || m.Retries != 1 || f.closed != 1 ||
		!slices.Equal(f.calls, []int{0, 1, 3}) || !slices.Equal(f.outcomes, []string{"", "failed", "passed"}) {
		t.Fatalf("dynamic delivery: %+v %+v", m.Metrics, f)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	f = &branchFlow{cancel: cancel}
	if _, err := Simulate(ctx, w, Options{Flow: f.factory}); !errors.Is(err, context.Canceled) || f.closed != 1 {
		t.Fatalf("cancellation: %+v %v", f, err)
	}
	f = &branchFlow{}
	if _, err := Simulate(t.Context(), w, Options{MaxAttempts: 1, Flow: f.factory}); err == nil || f.closed != 1 {
		t.Fatalf("limit: %+v %v", f, err)
	}
}

func TestSimulateLimitsBlockedFlows(t *testing.T) {
	w := simWorkload(10, 1)
	w.Agents = nil
	w.Runs = slices.Repeat(w.Runs, maxLiveFlows+1)
	f := &branchFlow{}
	if _, err := Simulate(t.Context(), w, Options{Flow: f.factory}); err == nil || f.closed != maxLiveFlows {
		t.Fatalf("blocked flows: %d closed, %v", f.closed, err)
	}
}

func TestSimulateInvalidGraph(t *testing.T) {
	for _, dep := range []int{0, 1, 2, 3} {
		w := simWorkload(1, 1, Step{Name: "a", After: []int{dep}}, Step{Name: "b", After: []int{1}})
		if _, err := Simulate(t.Context(), w, Options{}); err == nil {
			t.Fatalf("accepted dependency %d", dep)
		}
	}
}

func TestSimulateSeededReplay(t *testing.T) {
	w := simWorkload(160, 4)
	w.Runs = nil
	for i := range 160 {
		w.Runs = append(w.Runs, Run{Pipeline: "p", AtUs: int64(i), Steps: []Step{{Name: "test", DurationUs: 5}}})
	}
	probability := 0.37
	opt := Options{Seed: 723, TraceLimit: 2000, Faults: []Fault{{Type: "failure", Probability: &probability, Step: "p/test", Pool: "ci"}}}
	first, again := replay(t, w, opt), replay(t, w, opt)
	if !reflect.DeepEqual(first, again) || first.Failed == 0 || first.Passed == 0 || !first.GrowingQueue {
		t.Fatalf("replay: %+v %+v", first.Metrics, again.Metrics)
	}
	opt.Seed++
	if other := replay(t, w, opt); slices.Equal(first.Trace, other.Trace) {
		t.Fatal("different seeds produced identical playback")
	}
}
