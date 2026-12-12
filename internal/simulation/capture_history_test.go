package simulation_test

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"nebula/internal/engine"
	"nebula/internal/history"
	"nebula/internal/insights"
	"nebula/internal/scheduler"
	"nebula/internal/simulation"
)

func TestCaptureEngineJournalRoundTrip(t *testing.T) {
	ctx := t.Context()
	db, err := history.Open(ctx, filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	run := engine.Run{ID: "private-run", Definition: "private-definition", History: db, StartData: []byte("private-checkpoint"),
		Steps: engine.Registry{"echo": engine.Step(func(_ context.Context, s string) (string, error) { return s + " private-output", nil })}}
	_, err = run.Execute(ctx, func(results []engine.Result) (engine.Turn, error) {
		if results == nil {
			return engine.Turn{
				Changes: engine.Changes{Invocations: []engine.Invocation{
					{ID: 1, Kind: "pipeline", Name: "example"},
					{ID: 2, Kind: "step", Name: "say", Handler: "echo", Parent: 1},
				}},
				Commands: []engine.Command{{ID: 2, Input: json.RawMessage(`"private-input"`)}},
			}, nil
		}
		return engine.Turn{Output: results[0].Output, Changes: engine.Changes{
			Settled:      []engine.Settlement{{ID: 1, Status: "passed"}},
			Observations: []engine.ObservationRecord{{Kind: "log", Message: "private-log"}},
		}}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = db.ProjectCompleted(ctx, []string{run.ID}); err != nil {
		t.Fatal(err)
	}
	measured, err := (insights.Service{Store: db}).Analyze(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err = db.InitSimulation(ctx); err != nil {
		t.Fatal(err)
	}
	if err = db.RecordSimulationAdmissions(ctx, []history.SimulationAdmission{
		{Run: run.ID, RunPolicy: simulation.RunPolicy{SubmittedUs: measured.StartedAt, Policy: scheduler.Policy{Queue: "ci"}, Parallelism: 1}},
		{RunPolicy: simulation.RunPolicy{SubmittedUs: measured.StartedAt}},
	}); err != nil {
		t.Fatal(err)
	}
	q := insights.Query{From: measured.StartedAt, To: measured.StartedAt + measured.DurationUs + 1, Pipeline: "example"}
	w, err := simulation.Capture(ctx, db, q, nil, 2)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(w)
	if err != nil || bytes.Contains(data, []byte("private")) {
		t.Fatalf("unexpected capture %s: %v", data, err)
	}
	var portable simulation.Workload
	if err = json.Unmarshal(data, &portable); err != nil {
		t.Fatal(err)
	}
	if err = simulation.Validate(&portable, simulation.Scenario{}); err != nil {
		t.Fatal(err)
	}
	if w.Rejected != 1 || w.Runs[0].Policy.Queue != "ci" || w.Runs[0].ObservedUs != measured.DurationUs ||
		len(w.Runs[0].Steps) != 1 || w.Runs[0].Steps[0].DurationUs != measured.ExecutionUs {
		t.Fatalf("public measurements differ: %+v, %s", measured.Run, data)
	}
	got, err := simulation.Simulate(ctx, &portable, simulation.Options{})
	if err != nil {
		t.Fatal(err)
	}
	// With no contention, replay must recover all wall time except the
	// original queue delay, including the turns before and after the step.
	if got.Passed != 1 || got.Attempts != 1 || got.QueueUs != 0 || got.P50Us != measured.DurationUs-measured.QueueUs {
		t.Fatalf("unexpected replay: %+v, measured: %+v", got.Metrics, measured.Run)
	}
}
