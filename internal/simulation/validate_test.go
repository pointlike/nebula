package simulation

import (
	"encoding/json"
	"testing"

	"nebula/internal/scheduler"
)

func TestScenarioRetryDefault(t *testing.T) {
	// Each attempt takes 10 µs. A replacement policy must override both
	// the recorded cap and any previously sampled backoff.
	w := simWorkload(5_000_000, 1, Step{Name: "upload", Attempts: []Sample{
		{Status: "failed", DurationUs: 10, BackoffUs: 77},
		{Status: "failed", DurationUs: 10, BackoffUs: 88},
		{Status: "passed", DurationUs: 10},
	}})
	for _, tc := range []struct {
		options string
		wantUs  int64
	}{
		{``, 2_000_030},
		{`,"exponential":true`, 3_000_030},
		{`,"exponential":true,"maxDelayMs":1500`, 2_500_030},
		{`,"maxDelayMs":0`, 30},
	} {
		var s Scenario
		if err := json.Unmarshal([]byte(`{"steps":{"upload":{"retry":{"attempts":3,"delayMs":1000`+tc.options+`}}}}`), &s); err != nil {
			t.Fatal(err)
		}
		candidate, err := Prepare(w, s)
		if err != nil {
			t.Fatal(err)
		}
		got := replay(t, candidate, Options{})
		if got.Passed != 1 || got.Retries != 2 || got.P95Us != tc.wantUs {
			t.Errorf("options %q: %+v, want %d us", tc.options, got.Metrics, tc.wantUs)
		}
	}
	var step Step
	if err := json.Unmarshal([]byte(`{"retry":{"attempts":2,"delayMs":1000}}`), &step); err != nil || step.Retry == nil || step.Retry.MaxDelayMs != 0 {
		t.Fatal("captured policy changed", err)
	}
	if json.Unmarshal([]byte(`{"retry":{"attempts":2,"delay":1000}}`), new(Modification)) == nil {
		t.Fatal("accepted unknown retry field")
	}
}

func TestPortableModel(t *testing.T) {
	var s Scenario
	if err := json.Unmarshal([]byte(`{"duration":"2h","faults":[{"at":"30m","type":"disconnect","duration":"1s","pool":"amd"}]}`), &s); err != nil {
		t.Fatal(err)
	}
	if s.Duration != 7200000000 || s.Faults[0].At != 1800000000 {
		t.Fatal(s)
	}
	for _, v := range []string{`{"duration":10}`, `{"duration":"1ns"}`, `{"duration":"-3s"}`} {
		if json.Unmarshal([]byte(v), &Scenario{}) == nil {
			t.Errorf("accepted ambiguous or out-of-range time: %s", v)
		}
	}
	w := Workload{Version: Version, DurationUs: 10000000000, Runs: []Run{{Pipeline: "test"}}}
	if err := Validate(&w, s); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []Scenario{
		{Faults: []Fault{{Type: "disconnect"}}},
		{Faults: []Fault{{Type: "unknown"}}},
		{Faults: []Fault{{Type: "outage", Service: "database", Agent: "agent"}}},
		{Faults: []Fault{{Type: "failure", At: Duration(w.DurationUs)}}},
		{Sweep: []float64{1e300}},
		{Fleet: map[string]Pool{"x": {Slots: -2}}},
		{Add: []scheduler.Agent{{ID: "host-dependent"}}},
	} {
		if err := Validate(&w, bad); err == nil {
			t.Errorf("accepted %#v", bad)
		}
	}
	w.Runs[0].Steps = []Step{{Name: "fetch", DurationUs: 10, TransferUs: 11}}
	if err := Validate(&w, s); err == nil {
		t.Fatal("accepted transfer longer than attempt")
	}
}
