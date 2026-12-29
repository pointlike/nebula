package history

import (
	"context"
	"database/sql"
	"strings"

	"nebula/internal/runs"
)

// CatalogRun includes the same safe execution hints as run history, without
// journal metadata, launch inputs or failure messages.
type CatalogRun struct {
	ID        string `json:"id"`
	StartedAt int64  `json:"startedAt"`
	EndedAt   int64  `json:"endedAt,omitempty"`
	Status    string `json:"status"`
	WakeAt    int64  `json:"wakeAt,omitempty"`
	runs.Execution
}

// SQLite can't index a start time from a joined journal by pipeline.
// Materialize only the immutable launch facts. The first open backfills
// existing history once, atomically with the indexes and triggers.
const catalogLookup = `SELECT p.run,p.project,p.pipeline,
	coalesce(f.accepted,` + started + `) AS started,f.ended AS rejected
	FROM pipeline_runs p
	LEFT JOIN events ON events.run=p.run AND events.seq=1
	LEFT JOIN launch_failures f ON f.run=p.run`

const catalogIndex = `
SAVEPOINT catalog_index;
CREATE TABLE IF NOT EXISTS catalog_starts AS ` + catalogLookup + `;
CREATE UNIQUE INDEX IF NOT EXISTS catalog_run ON catalog_starts(run);
CREATE INDEX IF NOT EXISTS catalog_time ON catalog_starts(project,pipeline,started,run);
CREATE TRIGGER IF NOT EXISTS catalog_link AFTER INSERT ON pipeline_runs BEGIN
	INSERT INTO catalog_starts ` + catalogLookup + ` WHERE p.run=NEW.run;
END;
CREATE TRIGGER IF NOT EXISTS catalog_close AFTER INSERT ON run_endings BEGIN
	UPDATE catalog_starts SET started=(SELECT ` + started + ` FROM events WHERE run=NEW.run AND seq=1)
	WHERE run=NEW.run AND started IS NULL;
END;
CREATE TRIGGER IF NOT EXISTS catalog_reject AFTER INSERT ON launch_failures BEGIN
	UPDATE catalog_starts SET started=NEW.accepted,rejected=NEW.ended WHERE run=NEW.run;
END;
CREATE TRIGGER IF NOT EXISTS catalog_unlink AFTER DELETE ON pipeline_runs BEGIN
	DELETE FROM catalog_starts WHERE run=OLD.run;
END;
RELEASE catalog_index;`

const catalogPipeline = ` AND p.project=? AND p.pipeline=?`

// Children and isolated diagnostics share catalog membership with a launch.
// Filter before pagination, including the rejected-launch arm of both queries.
func catalogLaunchSQL(run string) string {
	return ` AND NOT EXISTS (SELECT 1 FROM child_runs WHERE child=` + run + `)
		AND NOT EXISTS (SELECT 1 FROM run_attempts WHERE run=` + run + ` AND diagnostic=1)`
}

// Rejected launches count once, at acceptance.
func (s *Store) catalogStarts(filter string) (query, order string) {
	eligible := catalogLaunchSQL("p.run")
	if s.pg {
		return `SELECT p.run,p.project,p.pipeline,coalesce(f.accepted,` + postgresStarted + `) AS started,f.ended AS rejected
			FROM pipeline_runs p
			LEFT JOIN events ON events.run=p.run AND events.seq=1
			LEFT JOIN launch_failures f ON f.run=p.run
			WHERE (events.run IS NOT NULL OR f.run IS NOT NULL)` + filter + eligible,
			` ORDER BY started DESC NULLS LAST, p.run COLLATE "C" DESC`
	}
	// Keep triggers off the hot events table. Until an outcome commits,
	// resolve outstanding starts from their journals in this same snapshot.
	return `SELECT p.run,p.project,p.pipeline,p.started,p.rejected FROM catalog_starts p
			WHERE p.started IS NOT NULL` + filter + eligible + `
		UNION ALL
		SELECT p.run,p.project,p.pipeline,` + started + `,NULL FROM catalog_starts p
			JOIN events ON events.run=p.run AND events.seq=1
			WHERE p.started IS NULL` + filter + eligible,
		` ORDER BY started DESC NULLS LAST, p.run DESC`
}

func (s *Store) catalogArgs(args []any, project, pipeline string) []any {
	if !s.pg {
		args = append(args, project, pipeline) // SQLite's second merge arm
	}
	return append(args, project, pipeline)
}

const catalogOutcome = `CASE WHEN p.rejected IS NOT NULL THEN 'failed' ELSE e.status END AS status,
	coalesce(p.rejected,e.ended) AS ended`

// PostgreSQL can reuse one parameterized plan for every pipeline. SQLite
// has no LATERAL, so combine independently limited seeks in one statement.
func (s *Store) catalogPicks(n int) (query, order string) {
	if s.pg && n > 1 {
		starts, order := s.catalogStarts(` AND p.project=k.project AND p.pipeline=k.pipeline`)
		values := strings.Repeat(`(?,?),`, n-1) + `(?,?)`
		return `SELECT recent.* FROM (VALUES ` + values + `) AS k(project,pipeline)
			CROSS JOIN LATERAL (` + starts + order + ` LIMIT 12) AS recent`, order
	}
	starts, order := s.catalogStarts(catalogPipeline)
	arm := `SELECT * FROM (` + starts + order + ` LIMIT 12) AS recent`
	return strings.Repeat(arm+` UNION ALL `, n-1) + arm, order
}

// CatalogRecent reads the newest root runs for distinct, authorized keys.
// Each arm keeps only its top 12 before looking up outcomes and activity.
// A global limit would hide less frequent pipelines.
func (s *Store) CatalogRecent(ctx context.Context, keys []string) ([]runs.Summary, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	picked, order := s.catalogPicks(len(keys))
	args := make([]any, 0, 4*len(keys))
	for _, key := range keys {
		project, pipeline, _ := strings.Cut(key, "/")
		args = s.catalogArgs(args, project, pipeline)
	}
	// Waits and endings are committed with their journal events. Only a
	// non-waiting, unfinished run can expire through a stale heartbeat.
	query := `WITH picked AS MATERIALIZED (` + picked + `)
		SELECT p.run,p.project,p.pipeline,p.started,` + catalogOutcome + `,
			CASE WHEN w.run IS NOT NULL THEN
				(SELECT body FROM events WHERE run=w.run AND seq=w.seq) END,
			coalesce(a.at,0)
		FROM picked p
		LEFT JOIN run_endings e ON e.run=p.run
		LEFT JOIN wakeups w ON w.run=p.run
		LEFT JOIN activity a ON a.run=p.run
		WHERE p.started IS NOT NULL` + order
	rows, err := s.readers.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cutoff := runs.InterruptionCutoff()
	list := make([]runs.Summary, 0, 12*len(keys))
	var status sql.NullString
	var ended sql.NullInt64
	var suspension sql.RawBytes
	for rows.Next() {
		var r runs.Summary
		if err := rows.Scan(&r.ID, &r.Project, &r.Pipeline, &r.StartedAt,
			&status, &ended, &suspension, &r.Heartbeat); err != nil {
			return nil, err
		}
		switch {
		case status.Valid:
			r.Status, r.EndedAt = status.String, ended.Int64
		case suspension != nil:
			r.Status = "waiting"
			if err := readWait(&r, suspension); err != nil {
				return nil, err
			}
		case max(r.StartedAt, r.Heartbeat) < cutoff:
			r.Status = "interrupted"
		default:
			r.Status = "running"
		}
		list = append(list, r)
	}
	return list, rows.Err()
}
