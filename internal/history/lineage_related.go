package history

import (
	"context"
	"database/sql"
	"strings"
)

// Only an accepted completion delivery proves causality. Webhooks, filtered
// events and manual replays have no such edge, even with identical payloads.
func (s *SQLite) completionEdges() string {
	prefix := `dedupe GLOB 'run:*'`
	if s.pg {
		prefix = `dedupe LIKE 'run:%'`
	}
	return `
	SELECT substr(dedupe,5),'triggered-by' FROM trigger_deliveries
	WHERE status='submitted' AND ` + prefix + ` AND run=:id
	UNION ALL
	SELECT run,'triggered' FROM trigger_deliveries
	WHERE status='submitted' AND ` + prefix + ` AND dedupe='run:'||:id`
}

// An export is authoritative; a reference is conservative. Two exports of
// the same content do not establish consumption. Never return the digest,
// which could have come from a private input. Start with this run's objects
// so the common case of an empty set requires no reverse lookups.
const artifactEdges = `
	SELECT producer.run,'artifact-producer'
	FROM (SELECT digest FROM run_objects WHERE run=:id ORDER BY digest LIMIT 100) ref
	CROSS JOIN run_exports producer
	WHERE producer.digest=ref.digest AND NOT EXISTS (SELECT 1 FROM run_exports WHERE run=:id AND digest=ref.digest)
	UNION ALL
	SELECT ref.run,'artifact-reference'
	FROM (SELECT digest FROM run_exports WHERE run=:id ORDER BY digest LIMIT 100) producer
	CROSS JOIN run_objects ref
	WHERE ref.digest=producer.digest AND NOT EXISTS (SELECT 1 FROM run_exports WHERE run=ref.run AND digest=ref.digest)`

func (s *SQLite) relatedRuns(ctx context.Context, tx *sql.Tx, triggers, artifacts bool, visible string, args []any) ([]RelatedRun, error) {
	var sources []string
	if triggers {
		sources = append(sources, s.completionEdges())
	}
	if artifacts {
		sources = append(sources, artifactEdges)
	}
	if len(sources) == 0 {
		return nil, nil
	}
	query := `WITH edge(id,kind) AS (` + strings.Join(sources, " UNION ALL ") + `)
		SELECT DISTINCT id,kind FROM edge WHERE id<>:id AND id<>''
		AND NOT EXISTS (SELECT 1 FROM retired_runs WHERE run=edge.id)` + visible + ` LIMIT 50`
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RelatedRun
	for rows.Next() {
		var edge RelatedRun
		if err := rows.Scan(&edge.ID, &edge.Kind); err != nil {
			return nil, err
		}
		out = append(out, edge)
	}
	return out, rows.Err()
}
