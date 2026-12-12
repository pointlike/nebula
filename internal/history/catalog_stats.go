package history

import "context"

type CatalogStats struct {
	Total    int    `json:"total"`
	Passed   int    `json:"passed"`
	Decided  int    `json:"decided"`
	Pending  int    `json:"pending"`
	MedianUs *int64 `json:"medianUs,omitempty"`
}

// Catalog totals include unfinished runs and rejected launches, but only
// passes and failures contribute to the success rate and median. Exclude
// submissions that haven't started or failed yet, just as Page does.
func (s *SQLite) CatalogStats(ctx context.Context, project, pipeline string) (CatalogStats, error) {
	var stats CatalogStats
	at := started
	if s.pg {
		at = postgresStarted
	}
	err := s.readers.QueryRowContext(ctx, `
		WITH scope AS (
			SELECT CASE WHEN f.run IS NOT NULL THEN 'failed' ELSE e.status END AS status,
				coalesce(f.ended,e.ended) - coalesce(f.accepted,`+at+`) AS duration
			FROM pipeline_runs p
			LEFT JOIN events ON events.run=p.run AND events.seq=1
			LEFT JOIN launch_failures f ON f.run=p.run
			LEFT JOIN run_endings e ON e.run=p.run
			WHERE p.project=? AND p.pipeline=? AND (events.run IS NOT NULL OR f.run IS NOT NULL)
				AND NOT EXISTS (SELECT 1 FROM child_runs WHERE child=p.run)
		), ranked AS (
			SELECT duration, row_number() OVER (ORDER BY duration) AS i, count(*) OVER () AS n
			FROM scope WHERE status IN ('passed','failed') AND duration>=0
		)
		SELECT count(*), count(*) FILTER (WHERE status='passed'),
			count(*) FILTER (WHERE status IN ('passed','failed')), count(*) FILTER (WHERE status IS NULL),
			(SELECT CAST(round(avg(duration)) AS BIGINT) FROM ranked WHERE i BETWEEN (n+1)/2 AND (n+2)/2)
		FROM scope`, project, pipeline).Scan(&stats.Total, &stats.Passed, &stats.Decided, &stats.Pending, &stats.MedianUs)
	return stats, err
}
