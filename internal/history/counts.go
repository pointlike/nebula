package history

import (
	"context"
	"database/sql"
	"strings"

	"nebula/internal/runs"
)

type RunCounts struct {
	All     int `json:"all"`
	Active  int `json:"active"`
	Failed  int `json:"failed"`
	Waiting int `json:"waiting"`
}

// Bound both journal lookups and live sampling. Never advertise partial totals.
const countBatch = 256

// HistoryCounts ignores the selected status tab and page. For text filters,
// apply Collect to at most one batch of authorized candidates: even a search
// with no matches must not start another sweep of journal headers.
func (s *Store) HistoryCounts(ctx context.Context, q runs.PageQuery, project func([]runs.Summary)) (*RunCounts, error) {
	q.Before, q.Status, q.Phase, q.Limit = nil, "", "", countBatch
	var counts RunCounts
	var extra []runs.Summary
	if strings.TrimSpace(q.Search) != "" || q.Revision != "" || q.Source != "" {
		keys := q
		keys.Search = ""
		if !s.revisionInSQL(q.Revision) {
			keys.Revision = "" // Keep PostgreSQL to a single batch as well.
		}
		var scanned int
		page, err := q.Collect(func(visit func(runs.Summary) bool) error {
			return s.scanRuns(ctx, keys, func(r runs.Summary) bool {
				scanned++
				return visit(r)
			})
		})
		if err != nil || scanned > countBatch {
			return nil, err
		}
		extra = page.Runs
		counts.All = len(extra)
	} else {
		var err error
		extra, err = s.countProjected(ctx, q, &counts)
		if err != nil || len(extra) > countBatch {
			return nil, err
		}
	}
	project(extra)
	counts.observe(extra)
	return &counts, nil
}

// CountsForPage can use the live phases already sampled by Service.Page
// when the page contains the entire authorized result across all statuses.
func CountsForPage(rows []runs.Summary) *RunCounts {
	counts := &RunCounts{All: len(rows)}
	counts.observe(rows)
	return counts
}

func (counts *RunCounts) observe(rows []runs.Summary) {
	for _, r := range rows {
		switch r.Status {
		case "failed":
			counts.Failed++
		case "running", "waiting":
			counts.Active++
			if r.Phase == "waiting" {
				counts.Waiting++
			}
		}
	}
}

// Count completed catalog runs and children from their synchronous projections.
// Only starts without an outcome need a last-event lookup (open runs, raw
// submissions and diagnostics). Rejections have no start; a trigger can also
// record them in run_endings, so count them separately exactly once.
func (s *Store) countSQL(q runs.PageQuery) (string, []any) {
	starts, failures, args := s.runScope(q, false)
	query := `WITH outcomes AS NOT MATERIALIZED (
		SELECT run,coalesce((SELECT status FROM run_endings WHERE run=events.run),
			(SELECT nullif(status,'') FROM child_runs WHERE child=events.run)) AS status` + starts + `
	), totals AS (
		SELECT count(*) AS total, count(*) FILTER (WHERE status='failed') AS failed FROM outcomes
	), rejected AS (
		SELECT count(*) AS n` + failures + `
	), pending AS MATERIALIZED (
		SELECT run FROM outcomes WHERE status IS NULL LIMIT :batch
	)
	SELECT total+n,failed+n,pending.run,
		coalesce((SELECT ` + s.startTimeSQL() + ` FROM events WHERE run=pending.run AND seq=1),0),
		coalesce(a.at,0),
		coalesce((SELECT CASE WHEN kind='finished' AND failed THEN 'failed'
			WHEN kind IN ('finished','canceled','waiting') THEN kind ELSE 'running' END
			FROM event_headers WHERE run=pending.run ORDER BY seq DESC LIMIT 1),'')
	FROM totals CROSS JOIN rejected LEFT JOIN pending ON TRUE
	LEFT JOIN activity a ON a.run=pending.run`
	return query, append(args, sql.Named("batch", countBatch+1))
}

func (s *Store) countProjected(ctx context.Context, q runs.PageQuery, counts *RunCounts) ([]runs.Summary, error) {
	query, args := s.countSQL(q)
	rows, err := s.readers.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cutoff := runs.InterruptionCutoff()
	var extra []runs.Summary
	for rows.Next() {
		var id sql.NullString
		var r runs.Summary
		if err := rows.Scan(&counts.All, &counts.Failed, &id, &r.StartedAt, &r.Heartbeat, &r.Status); err != nil {
			return nil, err
		}
		if id.Valid {
			r.ID = id.String
			if r.Status == "running" && max(r.StartedAt, r.Heartbeat) < cutoff {
				r.Status = "interrupted"
			}
			extra = append(extra, r)
		}
	}
	return extra, rows.Err()
}
