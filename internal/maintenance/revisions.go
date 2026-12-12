package maintenance

import (
	"context"
	"database/sql"
	"strings"
	"time"

	"nebula/internal/postgres"
)

// A trigger (including a paused source subscription) stores its explicit pin
// in triggers.revision. A delivery still targets the pipeline in its original
// config, even after an edit retargets the trigger. Mirror trigger.Replay:
// schedules need no payload, and a retained source payload lives off-row.
const liveDeliveries = `FROM trigger_deliveries d
	WHERE d.status='pending' OR d.scheduled>0 OR d.payload IS NOT NULL
	OR EXISTS (SELECT 1 FROM source_routes s WHERE s.delivery=d.id AND s.retain<>0)`

func deliveryPins(pg bool) string {
	pipeline := `json_extract(CAST(c.spec AS TEXT),'$.pipeline')`
	if pg {
		pipeline = `convert_from(c.spec,'UTF8')::json->>'pipeline'`
	}
	return `SELECT d.project,d.revision,` + pipeline + ` AS pipeline
		FROM live_deliveries d LEFT JOIN trigger_configs c ON c.hash=d.config`
}

// Missing delivery metadata conservatively pins the digest project-wide.
const unusedRevision = `r.created<?1
	AND NOT EXISTS (SELECT 1 FROM pipelines p WHERE p.project=r.project AND p.pipeline=r.pipeline AND p.current=r.digest)
	AND NOT EXISTS (SELECT 1 FROM execution_pins p WHERE p.project=r.project AND p.pipeline=r.pipeline AND p.revision=r.digest)
	AND NOT EXISTS (SELECT 1 FROM run_refs u WHERE u.project=r.project AND u.pipeline=r.pipeline AND u.revision=r.digest)
	AND NOT EXISTS (SELECT 1 FROM trigger_pins t WHERE t.project=r.project AND t.pipeline=r.pipeline AND t.revision=r.digest)
	AND NOT EXISTS (SELECT 1 FROM delivery_pins d WHERE d.project=r.project AND d.revision=r.digest
		AND coalesce(d.pipeline,r.pipeline)=r.pipeline)`

// On a first dry run the lookup indexes need not exist. Let SQLite index
// statement-local sets instead, and collapse repeated deliveries before
// decoding configs. Only a digest losing its last membership frees a bundle.
func estimateRevisions(pg bool) string {
	return `WITH
	run_refs AS MATERIALIZED (SELECT DISTINCT project,pipeline,revision FROM pipeline_runs),
	trigger_pins AS MATERIALIZED (SELECT project,pipeline,revision FROM triggers WHERE revision<>''),
	live_deliveries AS (SELECT DISTINCT project,revision,config ` + liveDeliveries + `),
	delivery_pins AS MATERIALIZED (` + deliveryPins(pg) + `),
	members AS MATERIALIZED (
		SELECT r.digest,CASE WHEN ` + unusedRevision + ` THEN 1 ELSE 0 END AS unused
		FROM pipeline_revisions r
	), totals AS (
		SELECT digest,count(*) AS members,sum(unused) AS removed FROM members GROUP BY digest
	)
	SELECT coalesce(sum(t.removed),0),count(b.digest),coalesce(sum(length(b.code)+length(b.metadata)),0)
	FROM totals t LEFT JOIN bundles b ON b.digest=CASE WHEN t.removed=t.members THEN t.digest END`
}

const revisionIndexes = `
	CREATE INDEX IF NOT EXISTS revision_digest ON pipeline_revisions(digest);
	CREATE INDEX IF NOT EXISTS revision_run ON pipeline_runs(project,pipeline,revision);
	CREATE INDEX IF NOT EXISTS revision_trigger ON triggers(project,pipeline,revision) WHERE revision<>'';
	CREATE INDEX IF NOT EXISTS revision_delivery ON trigger_deliveries(project,revision);`

func revisionLookups(pg bool) string {
	return `WITH
	run_refs AS (SELECT project,pipeline,revision FROM pipeline_runs),
	trigger_pins AS (SELECT project,pipeline,revision FROM triggers WHERE revision<>''),
	live_deliveries AS (SELECT project,revision,config ` + liveDeliveries + `),
	delivery_pins AS (` + deliveryPins(pg) + `) `
}

type revisionKey struct {
	project, pipeline, digest string
}

func pruneRevisions(ctx context.Context, db *sql.DB, p Policy, now time.Time, apply bool) (Pruned, int64, error) {
	var total Pruned
	var bytes int64
	if p.Revisions <= 0 {
		return total, 0, nil
	}
	if ok, err := hasTable(ctx, db, "pipeline_revisions"); err != nil || !ok {
		return total, 0, err
	}
	cutoff := now.Add(-p.Revisions).UnixMicro()
	pg := postgres.IsDB(db)
	if !apply {
		err := readPlan(ctx, db, func(q planner) error {
			return q.QueryRowContext(ctx, estimateRevisions(pg), cutoff).Scan(&total.Revisions, &total.Bundles, &bytes)
		})
		return total, bytes, err
	}
	if _, err := db.ExecContext(ctx, revisionIndexes); err != nil {
		return total, 0, err
	}

	// Seek the membership primary key outside the writer. Even a catalog
	// full of protected revisions need not stall admissions during the scan.
	page := revisionLookups(pg) + `SELECT r.project,r.pipeline,r.digest FROM pipeline_revisions r
		WHERE (r.project,r.pipeline,r.digest)>(?2,?3,?4) AND ` + unusedRevision + `
		ORDER BY r.project,r.pipeline,r.digest LIMIT 64`
	var last revisionKey
	var batch []revisionKey
	for {
		err := readPlan(ctx, db, func(q planner) error {
			rows, err := q.QueryContext(ctx, page, cutoff, last.project, last.pipeline, last.digest)
			if err != nil {
				return err
			}
			defer rows.Close()
			batch = batch[:0]
			for rows.Next() {
				if err := rows.Scan(&last.project, &last.pipeline, &last.digest); err != nil {
					return err
				}
				batch = append(batch, last)
			}
			return rows.Err()
		})
		if err != nil || len(batch) == 0 {
			return total, bytes, err
		}
		n, size, err := deleteRevisions(ctx, db, cutoff, batch)
		if err != nil {
			return total, bytes, err
		}
		total.Revisions += n.Revisions
		total.Bundles += n.Bundles
		bytes += size
	}
}

func deleteRevisions(ctx context.Context, db *sql.DB, cutoff int64, batch []revisionKey) (Pruned, int64, error) {
	var n Pruned
	keys := make([]any, 1, 1+3*len(batch))
	keys[0] = cutoff
	digests := make([]any, 0, len(batch))
	for _, k := range batch {
		keys = append(keys, k.project, k.pipeline, k.digest)
		digests = append(digests, k.digest)
	}
	values := `(?,?,?)` + strings.Repeat(`,(?,?,?)`, len(batch)-1)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return n, 0, err
	}
	defer tx.Rollback()
	// Recheck age, current pointers and every pin under the writer lock.
	// A publish or admission can have committed since the candidate scan.
	result, err := tx.ExecContext(ctx, revisionLookups(postgres.IsDB(db))+`DELETE FROM pipeline_revisions AS r
		WHERE `+unusedRevision+` AND (project,pipeline,digest) IN (VALUES `+values+`)`, keys...)
	if err != nil {
		return n, 0, err
	}
	if n.Revisions, err = result.RowsAffected(); err != nil {
		return n, 0, err
	}
	rows, err := tx.QueryContext(ctx, `DELETE FROM bundles WHERE digest IN (?`+strings.Repeat(",?", len(digests)-1)+`)
		AND NOT EXISTS (SELECT 1 FROM pipeline_revisions r WHERE r.digest=bundles.digest)
		RETURNING length(code)+length(metadata)`, digests...)
	if err != nil {
		return n, 0, err
	}
	defer rows.Close()
	var bytes int64
	for rows.Next() {
		var size int64
		if err := rows.Scan(&size); err != nil {
			return n, 0, err
		}
		n.Bundles++
		bytes += size
	}
	if err := rows.Err(); err != nil {
		return n, 0, err
	}
	return n, bytes, tx.Commit()
}
