package history

import (
	"path/filepath"
	"reflect"
	"testing"

	"nebula/internal/engine"
	"nebula/internal/pgtest"
	"nebula/internal/scheduler"
	"nebula/internal/simulation"
)

func TestSimulationHistory(t *testing.T) {
	t.Run("SQLite", func(t *testing.T) {
		testSimulationHistory(t, filepath.Join(t.TempDir(), "runs.db"))
	})
	t.Run("Postgres", func(t *testing.T) {
		testSimulationHistory(t, pgtest.Path(t))
	})
}

func testSimulationHistory(t *testing.T, path string) {
	ctx := t.Context()
	reader := statsDB(t, path)
	if f, err := reader.SimulationFleet(ctx, 1, 5); err != nil || len(f) != 0 {
		t.Fatalf("disabled fleet: %v %v", f, err)
	}
	if p, n, err := reader.SimulationPolicies(ctx, 1, 5); err != nil || len(p) != 0 || n != 0 {
		t.Fatalf("disabled demand: %v %d %v", p, n, err)
	}
	db, err := OpenAnalytics(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.InitSimulation(ctx); err != nil {
		t.Fatal(err)
	}
	const start = 1_800_000_000_000_000
	for _, offset := range []int64{40, 10, 30, 20} {
		f := simulation.FleetChange{AtUs: start + offset, Drained: []string{"worker"}}
		if err := db.RecordSimulationFleet(ctx, f); err != nil {
			t.Fatal(err)
		}
	}
	for _, from := range []int64{20, 25} {
		f, err := reader.SimulationFleet(ctx, start+from, start+40)
		if err != nil || len(f) != 2 || f[0].AtUs != start+20 || f[1].AtUs != start+30 {
			t.Fatalf("fleet from %d: %+v %v", from, f, err)
		}
	}
	p := simulation.RunPolicy{
		SubmittedUs: start + 25, Policy: scheduler.Policy{Queue: "bulk", Priority: "low"},
		Parallelism: 7, Scope: &scheduler.Scope{Agents: map[string]string{"worker": "prod"}},
	}
	if _, err := reader.db.ExecContext(ctx, `INSERT INTO retired_runs(run) VALUES('gone')`); err != nil {
		t.Fatal(err)
	}
	record(t, reader, "early", engine.Event{Kind: engine.Started, At: start + 28})
	batch := []SimulationAdmission{{"old", simulation.RunPolicy{SubmittedUs: start}}, {"good", p}, {"gone", p},
		{"early", simulation.RunPolicy{SubmittedUs: start + 24}}, {"", p}, {"", p}, {"", simulation.RunPolicy{SubmittedUs: start + 40}}}
	if err := db.RecordSimulationAdmissions(ctx, batch); err != nil {
		t.Fatal(err)
	}
	got, n, err := reader.SimulationPolicies(ctx, start+25, start+40)
	if err != nil || n != 2 || len(got) != 2 || got["early"].SubmittedUs != start+24 || !reflect.DeepEqual(got["good"], p) {
		t.Fatalf("demand: %+v, rejected: %d, err: %v", got, n, err)
	}
	if more, err := db.PruneSimulation(ctx, start+26); more || err != nil {
		t.Fatalf("prune: %v %v", more, err)
	}
	got, n, err = reader.SimulationPolicies(ctx, start, start+41)
	if err != nil || n != 1 || len(got) != 0 {
		t.Fatalf("expired demand: %+v %d %v", got, n, err)
	}
	if f, err := reader.SimulationFleet(ctx, start, start+41); err != nil || len(f) != 3 || f[0].AtUs != start+20 {
		t.Fatalf("expired fleet: %+v %v", f, err)
	}
}
