package history

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"nebula/internal/postgres"
	"nebula/internal/simulation"
)

// Simulation data is optional and disposable. No journal write, trigger or
// recovery depends on these tables. Only a recording coordinator creates them.
func (s *Store) InitSimulation(ctx context.Context) error {
	schema := `
		CREATE TABLE IF NOT EXISTS simulation_fleet (
			at INTEGER PRIMARY KEY, value BLOB NOT NULL
		) WITHOUT ROWID;
		CREATE TABLE IF NOT EXISTS simulation_demand (
			at INTEGER NOT NULL, run TEXT NOT NULL, value BLOB
		);
		CREATE INDEX IF NOT EXISTS simulation_time ON simulation_demand(at);
		CREATE INDEX IF NOT EXISTS simulation_run ON simulation_demand(run,at) WHERE run<>'';`
	if s.pg {
		schema = postgres.DDL(schema)
	}
	_, err := s.db.ExecContext(ctx, schema)
	return err
}

func (s *Store) RecordSimulationFleet(ctx context.Context, f simulation.FleetChange) error {
	data, err := json.Marshal(f)
	if err != nil {
		return err
	}
	if len(data) > 4<<20 {
		return errors.New("simulation fleet snapshot exceeds 4 MiB")
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO simulation_fleet(at,value) VALUES(?,?)
		ON CONFLICT(at) DO UPDATE SET value=excluded.value`, f.AtUs, data)
	return err
}

// SimulationAdmission contains only the placement inputs for a new run.
// An empty Run denotes a capacity rejection: preserve only the timestamp.
type SimulationAdmission struct {
	Run string
	simulation.RunPolicy
}

func (s *Store) RecordSimulationAdmissions(ctx context.Context, batch []SimulationAdmission) error {
	if len(batch) == 0 {
		return nil
	}
	args := make([]any, 0, len(batch)*3)
	for _, a := range batch {
		var data []byte
		if a.Run != "" {
			var err error
			if data, err = json.Marshal(a.RunPolicy); err != nil {
				return err
			}
		}
		args = append(args, a.SubmittedUs, a.Run, data)
	}
	// A single statement, including on the fenced PostgreSQL writer.
	values := `(?,?,?)` + strings.Repeat(`,(?,?,?)`, len(batch)-1)
	_, err := s.db.ExecContext(ctx, `INSERT INTO simulation_demand(at,run,value) VALUES `+values, args...)
	return err
}

// PruneSimulation bounds each writer turn. Preserve the last fleet preceding
// the cutoff, even if a stable fleet hasn't changed during the entire window.
func (s *Store) PruneSimulation(ctx context.Context, before int64) (more bool, err error) {
	for _, query := range []string{
		`DELETE FROM simulation_demand WHERE at IN
			(SELECT at FROM simulation_demand WHERE at<? ORDER BY at LIMIT 1024)`,
		`DELETE FROM simulation_fleet WHERE at IN
			(SELECT at FROM simulation_fleet WHERE at<(SELECT max(at) FROM simulation_fleet WHERE at<=?)
			ORDER BY at LIMIT 1024)`,
	} {
		result, err := s.db.ExecContext(ctx, query, before)
		if err != nil {
			return false, err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return false, err
		}
		more = more || n >= 1024
	}
	return more, nil
}

func (s *Store) simulationTable(ctx context.Context, name string) (bool, error) {
	query := `SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name=?)`
	if s.pg {
		query = `SELECT to_regclass(?) IS NOT NULL`
	}
	var ok bool
	err := s.readers.QueryRowContext(ctx, query, name).Scan(&ok)
	return ok, err
}

// Reject oversized windows rather than returning a silently truncated replay.
const simulationReadBytes = 64 << 20

// SimulationFleet includes the initial state (latest at or before from) and
// subsequent changes before to. Timestamps here are absolute Unix microseconds.
func (s *Store) SimulationFleet(ctx context.Context, from, to int64) ([]simulation.FleetChange, error) {
	if ok, err := s.simulationTable(ctx, "simulation_fleet"); err != nil || !ok {
		return nil, err
	}
	rows, err := s.readers.QueryContext(ctx, `SELECT value FROM simulation_fleet
		WHERE at>=coalesce((SELECT max(at) FROM simulation_fleet WHERE at<=?1),?1)
		AND at<?2 ORDER BY at`, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []simulation.FleetChange
	left := simulationReadBytes
	for rows.Next() {
		var data sql.RawBytes
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		left -= len(data)
		if left < 0 {
			return nil, errors.New("simulation fleet history exceeds 64 MiB; select a shorter window")
		}
		var f simulation.FleetChange
		if err := json.Unmarshal(data, &f); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// SimulationPolicies looks up admissions in [from,to). Capture selects runs
// by journal start, so include earlier admissions that started in the window
// using the existing run_time index. A buffered write racing retirement must
// not make a retired run visible again.
func (s *Store) SimulationPolicies(ctx context.Context, from, to int64) (map[string]simulation.RunPolicy, int, error) {
	if ok, err := s.simulationTable(ctx, "simulation_demand"); err != nil || !ok {
		return nil, 0, err
	}
	start := started
	if s.pg {
		start = postgresStarted
	}
	rows, err := s.readers.QueryContext(ctx, `
		WITH admissions AS (
			SELECT run,value FROM simulation_demand WHERE at>=?1 AND at<?2 AND run<>''
			UNION ALL
			SELECT run,value FROM simulation_demand WHERE at<?1 AND run<>'' AND run IN
				(SELECT run FROM events WHERE seq=1 AND `+start+`>=?1 AND `+start+`<?2)
		)
		SELECT run,value,0 FROM admissions a WHERE NOT EXISTS (SELECT 1 FROM retired_runs WHERE run=a.run)
		UNION ALL SELECT '',NULL,count(*) FROM simulation_demand WHERE at>=?1 AND at<?2 AND run=''`, from, to)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := make(map[string]simulation.RunPolicy)
	var rejected int
	left := simulationReadBytes
	for rows.Next() {
		var run string
		var data sql.RawBytes
		var n int
		if err := rows.Scan(&run, &data, &n); err != nil {
			return nil, 0, err
		}
		if run == "" {
			rejected = n
			continue
		}
		left -= len(data) + len(run)
		if left < 0 {
			return nil, 0, errors.New("simulation demand history exceeds 64 MiB; select a shorter window")
		}
		var policy simulation.RunPolicy
		if err := json.Unmarshal(data, &policy); err != nil {
			return nil, 0, err
		}
		out[run] = policy
	}
	return out, rejected, rows.Err()
}
