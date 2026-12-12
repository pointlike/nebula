package main

import (
	"bytes"
	"encoding/json"
	"io"
	"path/filepath"
	"testing"

	"nebula/internal/simulation"
)

// Exercise the actual shipped examples. Removing the only compiler must
// block every run; a busy GPU cannot substitute for the missing handler.
func TestSimulationWhatIf(t *testing.T) {
	dir := filepath.Join("..", "..", "examples", "capacity")
	args := []string{"simulate", filepath.Join(dir, "study.json"), "--workload", filepath.Join(dir, "workload.json"), "--json", "--trace", "128"}
	var first bytes.Buffer
	for i := range 2 {
		var out bytes.Buffer
		if err := run(t.Context(), args, &out, io.Discard); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			first = out
		} else if !bytes.Equal(first.Bytes(), out.Bytes()) {
			t.Fatal("virtual playback changed with identical input")
		}
	}
	var report simulation.Report
	if err := json.Unmarshal(first.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	c := report.Candidate
	if report.Baseline.Completed != 90 || c.Arrivals != 180 || c.MaxBacklog < 2 || c.P95Us <= report.Baseline.P95Us || len(c.Trace) != 128 || !c.Truncated {
		t.Fatalf("missed queueing during maintenance: baseline=%+v candidate=%+v", report.Baseline, c.Metrics)
	}
	for _, s := range report.Comparisons {
		if s.Kind == "removal" && s.Target == "builder" && s.Completed == 0 && s.Blocked == 180 && s.Unfinished == 180 {
			return
		}
	}
	t.Fatalf("missing single point of failure: %+v", report.Comparisons)
}
