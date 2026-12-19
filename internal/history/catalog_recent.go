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

// Both catalog views count a rejected launch once, at acceptance, even if a
// completion trigger also recorded its failure in run_endings.
func (s *Store) catalogStarts() (query, order string) {
	at, id := started, "p.run"
	if s.pg {
		at, id = postgresStarted, `p.run COLLATE "C"`
	}
	return `SELECT p.run, p.project, p.pipeline, coalesce(f.accepted,` + at + `) AS started, f.ended AS rejected
		FROM pipeline_runs p
		LEFT JOIN events ON events.run=p.run AND events.seq=1
		LEFT JOIN launch_failures f ON f.run=p.run
		WHERE (events.run IS NOT NULL OR f.run IS NOT NULL)
			AND NOT EXISTS (SELECT 1 FROM child_runs WHERE child=p.run)
			AND NOT EXISTS (SELECT 1 FROM run_attempts WHERE run=p.run AND diagnostic=1)`,
		` ORDER BY started DESC NULLS LAST, ` + id + ` DESC`
}

const catalogPipeline = ` AND p.project=? AND p.pipeline=?`

const catalogOutcome = `CASE WHEN p.rejected IS NOT NULL THEN 'failed' ELSE e.status END AS status,
	coalesce(p.rejected,e.ended) AS ended`

// PostgreSQL can reuse one parameterized plan for every pipeline. SQLite
// has no LATERAL, so combine independently limited seeks in one statement.
func (s *Store) catalogPicks(n int) (query, order string) {
	starts, order := s.catalogStarts()
	if s.pg && n > 1 {
		values := strings.Repeat(`(?,?),`, n-1) + `(?,?)`
		return `SELECT recent.* FROM (VALUES ` + values + `) AS k(project,pipeline)
			CROSS JOIN LATERAL (` + starts + ` AND p.project=k.project AND p.pipeline=k.pipeline` +
			order + ` LIMIT 12) AS recent`, order
	}
	arm := `SELECT * FROM (` + starts + catalogPipeline + order + ` LIMIT 12) AS recent`
	return strings.Repeat(arm+` UNION ALL `, n-1) + arm, order
}

// CatalogRecent reads the newest root runs for distinct, authorized keys.
// Each arm uses pipeline_scope and keeps only its top 12 before looking up
// outcomes and activity. A global limit would hide less frequent pipelines.
func (s *Store) CatalogRecent(ctx context.Context, keys []string) ([]runs.Summary, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	picked, order := s.catalogPicks(len(keys))
	args := make([]any, 0, 2*len(keys))
	for _, key := range keys {
		project, pipeline, _ := strings.Cut(key, "/")
		args = append(args, project, pipeline)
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
