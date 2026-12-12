package simulation

import (
	"encoding/json"
	"testing"

	"nebula/internal/scheduler"
)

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
