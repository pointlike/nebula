package history

import "context"

type CatalogStats struct {
	Total    int          `json:"total"`
	Passed   int          `json:"passed"`
	Decided  int          `json:"decided"`
	Pending  int          `json:"pending"`
	MedianUs *int64       `json:"medianUs,omitempty"`
	Recent   []CatalogRun `json:"recent"`
}

// Catalog totals include unfinished runs and rejected launches, but only
// passes and failures contribute to the success rate and median. Exclude
// submissions that haven't started or failed yet, just as Page does.
func (s *Store) CatalogStats(ctx context.Context, project, pipeline string) (CatalogStats, error) {
	stats := CatalogStats{Recent: []CatalogRun{}}
	starts, order := s.catalogStarts(catalogPipeline)
	// Share the same snapshot and scoped start lookups between the all-time
	// aggregates and the completed sample, regardless of how many runs are open.
	rows, err := s.readers.QueryContext(ctx, `
		WITH scope AS MATERIALIZED (
			SELECT p.run,p.started,`+catalogOutcome+`
			FROM (`+starts+`) p
			LEFT JOIN run_endings e ON e.run=p.run
		), ranked AS (
			SELECT ended-started AS duration, row_number() OVER (ORDER BY ended-started) AS i, count(*) OVER () AS n
			FROM scope WHERE status IN ('passed','failed') AND ended>=started
		), totals AS (
			SELECT count(*), count(*) FILTER (WHERE status='passed'),
				count(*) FILTER (WHERE status IN ('passed','failed')), count(*) FILTER (WHERE status IS NULL),
				(SELECT CAST(round(avg(duration)) AS BIGINT) FROM ranked WHERE i BETWEEN (n+1)/2 AND (n+2)/2)
			FROM scope
		), completed AS (
			SELECT * FROM scope p WHERE status IN ('passed','failed','canceled') AND started IS NOT NULL
			`+order+` LIMIT 32
		)
		SELECT totals.*,coalesce(p.run,''),coalesce(p.started,0),coalesce(p.ended,0),coalesce(p.status,'')
		FROM totals LEFT JOIN completed p ON TRUE`+order, s.catalogArgs(nil, project, pipeline)...)
	if err != nil {
		return stats, err
	}
	defer rows.Close()
	for rows.Next() {
		var r CatalogRun
		if err := rows.Scan(&stats.Total, &stats.Passed, &stats.Decided, &stats.Pending, &stats.MedianUs,
			&r.ID, &r.StartedAt, &r.EndedAt, &r.Status); err != nil {
			return stats, err
		}
		if r.Status != "" {
			stats.Recent = append(stats.Recent, r)
		}
	}
	return stats, rows.Err()
}
