package simulation

import (
	"testing"

	"nebula/internal/engine"
	"nebula/internal/scheduler"
)

func TestSimulateOverlappingServiceOutages(t *testing.T) {
	w := simWorkload(40, 1, Step{Name: "one", DurationUs: 5})
	for _, at := range []int64{3, 5} {
		w.Runs = append(w.Runs, Run{Pipeline: "p", AtUs: at, Steps: []Step{{Name: "two", DurationUs: 4}}})
	}
	m := replay(t, w, Options{Faults: []Fault{
		{Type: "outage", Service: "coordinator", At: 2, Duration: 8},
		{Type: "outage", Service: "database", At: 8, Duration: 7},
	}})
	// One physical attempt finishes at 5. Its verified result waits until
	// both services return at 15. The remaining queue drains by 19.
	if m.Passed != 3 || m.P95Us != 18 || m.Attempts != 3 || m.Agents[0].BusyUs != 13 ||
		m.Waiting["service outage"] != 22 || m.Waiting["capacity"] != 4 || m.Unrecovered ||
		m.ServiceRecoveryUs != 13 || m.WorkloadRecoveryUs != 4 || m.RecoveryUs != 17 {
		t.Fatalf("outages: %+v %v", m.Metrics, m.Waiting)
	}
}

func TestSimulateLossAndRecovery(t *testing.T) {
	w := simWorkload(100, 1, Step{Name: "write", DurationUs: 20, Retry: &engine.Retry{Attempts: 3}})
	w.Agents = append(w.Agents, scheduler.Agent{ID: "b", MaxConcurrent: 1, Handlers: []string{"write"}})
	opt := Options{Faults: []Fault{{Type: "crash", Agent: "a", At: 5, Duration: 10}}}
	m := replay(t, w, opt)
	if m.Indeterminate != 1 || m.Attempts != 1 || m.Retries != 0 || m.WastedUs != 5 {
		t.Fatalf("repeated uncertain work: %+v", m.Metrics)
	}
	w.Runs[0].Steps[0].Recovery = "repeat"
	m = replay(t, w, opt)
	if m.Passed != 1 || m.P95Us != 25 || m.Attempts != 2 || m.Recoveries != 1 || m.Retries != 0 ||
		m.Agents[0].BusyUs != 5 || m.Agents[1].BusyUs != 20 {
		t.Fatalf("bad recovery: %+v", m.Metrics)
	}
	opt.Faults = append(opt.Faults, Fault{Type: "crash", Agent: "b", At: 9, Duration: 10})
	m = replay(t, w, opt)
	if m.Indeterminate != 1 || m.Attempts != 2 || m.Recoveries != 1 || m.Retries != 0 || m.WastedUs != 9 {
		t.Fatalf("exhausted recovery repeated: %+v", m.Metrics)
	}
}

func TestSimulateDisconnectAndReceiptDeadline(t *testing.T) {
	const second = 1_000_000
	for _, tc := range []struct {
		name            string
		length, offline int64
		wantPassed      int
		elapsed, busy   int64
	}{
		{"reattach running", 20, 5, 1, 20, 20},
		{"receipt after grace", 5, 19, 1, 20, 5},
		{"lost execution", 20, 19, 0, 20, 16},
		{"expired receipt", 5, 35, 0, 31, 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := simWorkload(60*second, 1, Step{Name: "test", DurationUs: tc.length * second})
			m := replay(t, w, Options{Faults: []Fault{{Type: "disconnect", At: second, Agent: "a", Duration: Duration(tc.offline * second)}}})
			if m.Passed != tc.wantPassed || m.Indeterminate != 1-tc.wantPassed || m.Attempts != 1 || m.P95Us != tc.elapsed*second ||
				m.Agents[0].BusyUs != tc.busy*second {
				t.Fatalf("disconnect: %+v %v", m.Metrics, m.Agents)
			}
		})
	}
}

func TestSimulateDrainMasksAndServiceRestart(t *testing.T) {
	w := simWorkload(30, 1, Step{Name: "work", DurationUs: 6}, Step{Name: "next", DurationUs: 2})
	w.Agents[0].Labels = []string{"west"}
	w.Changes = []FleetChange{{AtUs: 10, Agents: w.Agents, Drained: []string{"a"}}, {AtUs: 16, Agents: w.Agents}}
	m := replay(t, w, Options{Faults: []Fault{
		{Type: "drain", Pool: "ci", At: 1, Duration: 7},
		{Type: "drain", Label: "west", At: 2, Duration: 11},
		{Type: "outage", Service: "coordinator", At: 3, Duration: 9},
	}})
	if m.Attempts != 2 || m.Passed != 1 || m.P95Us != 18 || m.QueueUs != 16 || m.Agents[0].BusyUs != 8 {
		t.Fatalf("drain interrupted or restored early: %+v", m.Metrics)
	}
}

func TestSimulateLeaseExpiresDuringDatabaseOutage(t *testing.T) {
	const second = 1_000_000
	w := simWorkload(60*second, 1, Step{Name: "write", DurationUs: 5 * second})
	w.Runs = append(w.Runs, Run{Pipeline: "timer", Steps: []Step{{Name: "sleep", Wait: true, DurationUs: 4 * second}}})
	m := replay(t, w, Options{Faults: []Fault{
		{Type: "disconnect", Agent: "a", At: second, Duration: 35 * second},
		{Type: "outage", Service: "database", At: 2 * second, Duration: 40 * second},
	}})
	// Reconnecting before the database returns cannot revive an expired
	// receipt, and neither run can commit before the database is writable.
	if m.Indeterminate != 1 || m.Passed != 1 || m.P50Us != 42*second || m.P95Us != 42*second || m.Attempts != 1 {
		t.Fatalf("reconciled expired receipt: %+v", m.Metrics)
	}
}

func TestSimulateTargetedLatencyAndFailure(t *testing.T) {
	w := simWorkload(100, 2, Step{Name: "get", DurationUs: 10, TransferUs: 4}, Step{Name: "local", DurationUs: 5})
	w.Runs = append(w.Runs, Run{AtUs: 40, Pipeline: "peer", Steps: w.Runs[0].Steps})
	w.Agents[0].Labels = []string{"east"}
	m := replay(t, w, Options{Faults: []Fault{
		{Type: "latency", Storage: "s3", Multiplier: 3},
		{Type: "latency", Step: "p/get", Pool: "ci", Label: "east", Service: "network", Multiplier: 2},
		{Type: "latency", Step: "get", Agent: "a", Label: "west", Multiplier: 10},
		{Type: "failure", Pipeline: "p", Step: "local", Probability: new(0.)},
		{Type: "outage", Storage: "s3", At: 30, Duration: 30},
	}})
	if m.Passed != 1 || m.Failed != 1 || m.P50Us != 18 || m.P95Us != 36 || m.WastedUs != 18 || m.Steps[1].ExecutionUs != 10 {
		t.Fatalf("fault selection: %+v %v", m.Metrics, m.Steps)
	}
}
