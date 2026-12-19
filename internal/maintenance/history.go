package maintenance

import (
	"context"
	"database/sql"
	"time"

	"nebula/internal/postgres"
	"nebula/internal/runs"
)

// Pin and pruning serialize on the same writer. Never leave a pin on an
// unknown ID, or resurrect an ID retired just before we acquired the lock.
func Pin(ctx context.Context, db *sql.DB, id string, pin bool) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var tables historyTables
	if err := tables.load(ctx, tx, postgres.IsDB(db)); err != nil {
		return err
	}
	query := `SELECT EXISTS(SELECT 1 FROM events WHERE run=?1)
		OR EXISTS(SELECT 1 FROM launch_failures WHERE run=?1)
		OR EXISTS(SELECT 1 FROM pipeline_runs WHERE run=?1)`
	if tables.inbox {
		query += ` OR EXISTS(SELECT 1 FROM submissions WHERE run=?1)`
	}
	if tables.children {
		query += ` OR EXISTS(SELECT 1 FROM child_runs WHERE child=?1)`
	}
	var exists bool
	if err := tx.QueryRowContext(ctx, query, id).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return runs.ErrNotFound
	}
	query = `DELETE FROM run_pins WHERE run=?`
	if pin {
		query = `INSERT OR IGNORE INTO run_pins(run) VALUES(?)`
	}
	if _, err := tx.ExecContext(ctx, query, id); err != nil {
		return err
	}
	return tx.Commit()
}

func historyScratch(pg bool) string {
	schema := "temp."
	if pg {
		schema = "pg_temp."
	}
	return `
	DROP TABLE IF EXISTS ` + schema + `prune_terminals;
	DROP TABLE IF EXISTS ` + schema + `prune_receipts;
	DROP TABLE IF EXISTS ` + schema + `prune_batch;
	DROP TABLE IF EXISTS ` + schema + `prune_plan;`
}

// The journal tail, not a projection, a stale heartbeat or a launch record,
// determines termination. Save its sequence so writers can cheaply verify the
// immutable prefix. A failed launch has no journal and uses sequence zero.
const collectTerminals = `
	INSERT INTO prune_terminals(run,seq,ended,project,pipeline)
	SELECT e.run,last.seq,json_extract(CAST(last.body AS TEXT),'$.at'),p.project,p.pipeline
	FROM events e INDEXED BY starts
	CROSS JOIN events last ON last.run=e.run AND last.seq=(SELECT max(seq) FROM events WHERE run=e.run)
	LEFT JOIN pipeline_runs p ON p.run=e.run
	WHERE e.seq=1 AND e.run>?1 AND e.run<=?2
	AND CASE WHEN json_valid(CAST(last.body AS TEXT)) THEN
		json_extract(CAST(last.body AS TEXT),'$.kind') IN ('finished','canceled')
		AND json_type(CAST(last.body AS TEXT),'$.at')='integer'
		AND json_extract(CAST(last.body AS TEXT),'$.at')>0 END
	UNION ALL
	SELECT f.run,0,f.ended,p.project,p.pipeline FROM launch_failures f
	LEFT JOIN pipeline_runs p ON p.run=f.run
	WHERE f.run>?1 AND f.run<=?2 AND f.ended>0
	AND NOT EXISTS (SELECT 1 FROM events WHERE run=f.run)`

// Only inspect remote results for runs with leases. Join in delivery order
// with an indexed lookup per result, not a journal scan per attempt. As in
// engine.Result.Acknowledgeable, a lost or replaced attempt is not evidence.
const collectReceipts = `
	INSERT INTO prune_receipts(token)
	SELECT l.token FROM prune_plan p
	CROSS JOIN events e ON e.run=p.run
	CROSS JOIN json_each(CAST(e.body AS TEXT),'$.results') r
	CROSS JOIN leases l ON l.run=p.run AND l.invocation=json_extract(r.value,'$.invocation')
		AND l.attempt=json_extract(r.value,'$.attempt')
	WHERE p.run>?1 AND p.run<=?2 AND EXISTS (SELECT 1 FROM leases WHERE run=p.run)
	AND l.attempt>0 AND coalesce(json_extract(r.value,'$.failure.kind'),'') NOT IN ('indeterminate','interrupted')`

// Both planning and commit use the same guards. Coordinator tables may be
// absent, and the analytics worker creates its projection lazily.
type historyTables struct {
	inbox, leases, deliveries, stats, children, attempts bool
}

func (t *historyTables) load(ctx context.Context, q queryRower, pg bool) error {
	query := `SELECT
		EXISTS(SELECT 1 FROM sqlite_schema WHERE name='submissions'),
		EXISTS(SELECT 1 FROM sqlite_schema WHERE name='leases'),
		EXISTS(SELECT 1 FROM sqlite_schema WHERE name='trigger_deliveries'),
		EXISTS(SELECT 1 FROM sqlite_schema WHERE name='execution_stats'),
		EXISTS(SELECT 1 FROM sqlite_schema WHERE name='child_runs'),
		EXISTS(SELECT 1 FROM sqlite_schema WHERE name='run_attempts')`
	if pg {
		query = `SELECT to_regclass('submissions') IS NOT NULL, to_regclass('leases') IS NOT NULL,
			to_regclass('trigger_deliveries') IS NOT NULL, to_regclass('execution_stats') IS NOT NULL,
			to_regclass('child_runs') IS NOT NULL, to_regclass('run_attempts') IS NOT NULL`
	}
	return q.QueryRowContext(ctx, query).
		Scan(&t.inbox, &t.leases, &t.deliveries, &t.stats, &t.children, &t.attempts)
}

func (t historyTables) eligible() string {
	// Match runs.Service's five-second heartbeat grace. A terminal run
	// normally retains its final activity row indefinitely.
	guard := `NOT EXISTS (SELECT 1 FROM run_pins WHERE run=p.run)
		AND NOT EXISTS (SELECT 1 FROM activity WHERE run=p.run AND at>=CAST(?3 AS BIGINT)-5000000)
		AND NOT EXISTS (SELECT 1 FROM wakeups WHERE run=p.run)
		AND NOT EXISTS (SELECT 1 FROM signals WHERE run=p.run AND closed=0)`
	if t.inbox {
		guard += ` AND NOT EXISTS (SELECT 1 FROM submissions WHERE run=p.run)`
	}
	if t.attempts {
		// A paused or interrupted rerun can still reach a recorded branch.
		// Once terminal it owns independent checkpoints and artifact roots.
		guard += ` AND NOT EXISTS (SELECT 1 FROM run_attempts a WHERE a.source=p.run
			AND NOT EXISTS (SELECT 1 FROM launch_failures WHERE run=a.run)
			AND NOT EXISTS (SELECT 1 FROM event_headers h WHERE h.run=a.run
				AND h.seq=(SELECT max(seq) FROM events WHERE run=a.run) AND h.kind IN ('finished','canceled')))`
	}
	if t.deliveries {
		guard += ` AND NOT EXISTS (SELECT 1 FROM trigger_deliveries WHERE status='pending' AND dedupe='run:'||p.run)
			AND NOT EXISTS (SELECT 1 FROM trigger_deliveries WHERE status='pending' AND run<>'' AND run=p.run)
			AND NOT EXISTS (SELECT 1 FROM signals s JOIN source_events e ON e.receipt=s.id
				WHERE s.run=p.run AND s.id IS NOT NULL AND e.remaining>0)`
	}
	if t.leases {
		guard += ` AND NOT EXISTS (SELECT 1 FROM leases l LEFT JOIN renewals r USING(generation)
			WHERE l.run=p.run AND (l.expires<0 OR l.expires>=?3 OR r.expires>=?3
			OR NOT EXISTS (SELECT 1 FROM prune_receipts WHERE token=l.token)))`
	}
	return guard
}

func historyPage(pg bool) string {
	hint := " INDEXED BY starts"
	if pg {
		hint = ""
	}
	return `SELECT coalesce(max(run),'') FROM (
	SELECT run FROM events` + hint + ` WHERE seq=1 AND run>?1
	UNION ALL SELECT run FROM launch_failures WHERE run>?1 ORDER BY 1 LIMIT 1024) AS page`
}

const planPage = `SELECT coalesce(max(run),'') FROM (
	SELECT run FROM prune_plan WHERE run>?1 ORDER BY run LIMIT 512) AS page`

// Bound both run count and journal work per writer. A single oversized
// journal still commits atomically, in its own transaction. CROSS JOIN
// preserves SQLite's loop order; PostgreSQL takes the key from WHERE.
const writePage = `WITH page AS MATERIALIZED (
		SELECT run FROM prune_plan WHERE run>?1 ORDER BY run LIMIT 128
	), budget AS (
		SELECT p.run,sum(t.seq) OVER w AS events,row_number() OVER w AS n
		FROM page p CROSS JOIN prune_terminals t WHERE t.run=p.run
		WINDOW w AS (ORDER BY p.run)
	)
	SELECT coalesce(max(run),'') FROM budget WHERE events<=4096 OR n=1`

func historyPages(ctx context.Context, db queryRower, bounds string, visit func(after, last string) error) error {
	var after, last string
	for {
		if err := db.QueryRowContext(ctx, bounds, after).Scan(&last); err != nil || last == "" {
			return err
		}
		if err := visit(after, last); err != nil {
			return err
		}
		after = last
	}
}

// planHistory creates the per-connection input to both reporting and pruning.
// Only TEMP writes occur here. Page the main database by indexed run keys so
// even a long scan releases its WAL snapshot regularly.
func planHistory(ctx context.Context, db *sql.DB, p Policy, now time.Time) (err error) {
	pg := postgres.IsDB(db)
	scratch := historyScratch(pg)
	defer func() {
		if err != nil {
			db.ExecContext(context.WithoutCancel(ctx), scratch)
		}
	}()
	schema := `
		CREATE TEMP TABLE prune_terminals(run TEXT PRIMARY KEY,seq INTEGER,ended INTEGER,project TEXT,pipeline TEXT) WITHOUT ROWID;
		CREATE TEMP TABLE prune_receipts(token TEXT PRIMARY KEY) WITHOUT ROWID;
		CREATE TEMP TABLE prune_plan(run TEXT PRIMARY KEY,whole BOOLEAN,logs BOOLEAN,previews BOOLEAN,root TEXT) WITHOUT ROWID;`
	if pg {
		schema = postgres.DDL(schema)
	}
	if _, err := db.ExecContext(ctx, scratch+schema); err != nil {
		return err
	}
	return readPlan(ctx, db, func(q planner) error {
		return fillHistoryPlan(ctx, q, p, now, pg)
	})
}

func fillHistoryPlan(ctx context.Context, db planner, p Policy, now time.Time, pg bool) error {
	var tables historyTables
	if err := tables.load(ctx, db, pg); err != nil {
		return err
	}
	terminals, receipts := collectTerminals, collectReceipts
	if pg {
		terminals, receipts = postgresTerminals, postgresReceipts
	}
	err := historyPages(ctx, db, historyPage(pg), func(after, last string) error {
		_, err := db.ExecContext(ctx, terminals, after, last)
		return err
	})
	if err != nil {
		return err
	}

	// Rank top-level runs before excluding protected rows. Child fan-out must
	// not displace unrelated launches from keepLast.
	var trees bool
	if tables.children {
		if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM child_runs)`).Scan(&trees); err != nil {
			return err
		}
	}
	roots := ""
	if trees {
		roots = ` WHERE run NOT IN (SELECT child FROM child_runs)`
	}
	rank := "1"
	if p.Runs > 0 && p.KeepLast > 0 {
		rank = `row_number() OVER (PARTITION BY project,pipeline ORDER BY ended DESC,run DESC)`
	}
	cutoff := func(d time.Duration) int64 {
		if d <= 0 {
			return 0
		}
		return now.Add(-d).UnixMicro()
	}
	_, err = db.ExecContext(ctx, `WITH ranked AS (SELECT run,ended,`+rank+` AS n FROM prune_terminals`+roots+`),
		flags AS (SELECT run,ended,ended<?1 AND n>?2 AS whole FROM ranked)
		INSERT INTO prune_plan SELECT run,whole,whole OR ended<?3,whole OR ended<?4,NULL
		FROM flags WHERE whole OR ended<?3 OR ended<?4`,
		cutoff(p.Runs), p.KeepLast, cutoff(p.Logs), cutoff(p.Previews))
	if err != nil {
		return err
	}
	if trees {
		if _, err := db.ExecContext(ctx, treeRoots); err != nil {
			return err
		}
		if _, err := db.ExecContext(ctx, expandTrees, cutoff(p.Runs), cutoff(p.Logs), cutoff(p.Previews)); err != nil {
			return err
		}
		if p.Logs > 0 || p.Previews > 0 {
			if _, err := db.ExecContext(ctx, skipEmptyTrees); err != nil {
				return err
			}
		}
	}

	// An indeterminate result can precede a later terminal event (e.g. a
	// caught step failure). Check it outside the writer, never during apply.
	safeOutcome := `NOT EXISTS (SELECT 1 FROM events e WHERE e.run=p.run
		AND instr(e.body,'"indeterminate"') AND (
			json_extract(CAST(e.body AS TEXT),'$.issue.kind')='indeterminate'
			OR EXISTS (SELECT 1 FROM json_each(CAST(e.body AS TEXT),'$.results')
				WHERE json_extract(value,'$.failure.kind')='indeterminate')))`
	if pg {
		safeOutcome = postgresSafeOutcome
	}
	filter := `DELETE FROM prune_plan AS p WHERE run>?1 AND run<=?2 AND NOT (
		(root IS NOT NULL OR whole OR logs AND EXISTS(SELECT 1 FROM logs WHERE run=p.run)
		 OR previews AND EXISTS(SELECT 1 FROM previews WHERE run=p.run))
		AND ` + tables.eligible() + ` AND ` + safeOutcome + `)`
	err = historyPages(ctx, db, planPage, func(after, last string) error {
		if tables.leases {
			if _, err := db.ExecContext(ctx, receipts, after, last); err != nil {
				return err
			}
		}
		_, err := db.ExecContext(ctx, filter, after, last, now.UnixMicro())
		return err
	})
	if err != nil || !trees {
		return err
	}
	_, err = db.ExecContext(ctx, excludePartialTrees("prune_plan"))
	return err
}

// PruneHistory reports committed row counts (including completed batches on
// error). Whole runs are indivisible: tombstones, receipts and all dependent
// rows move together, so cancellation never leaves a partial journal.
func PruneHistory(ctx context.Context, db *sql.DB, p Policy, now time.Time, apply bool) (Pruned, error) {
	var total Pruned
	if p.Runs <= 0 && p.Logs <= 0 && p.Previews <= 0 {
		return total, nil
	}
	if err := planHistory(ctx, db, p, now); err != nil {
		return total, err
	}
	pg := postgres.IsDB(db)
	defer db.ExecContext(context.WithoutCancel(ctx), historyScratch(pg))
	bounds := planPage
	var trees bool
	if apply {
		bounds = writePage
		if _, err := db.ExecContext(ctx, `CREATE TEMP TABLE prune_batch AS SELECT * FROM prune_plan LIMIT 0`); err != nil {
			return total, err
		}
		if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM prune_plan WHERE root IS NOT NULL)`).Scan(&trees); err != nil {
			return total, err
		}
		if trees {
			bounds = treeWritePage
			if _, err := db.ExecContext(ctx, `CREATE INDEX prune_roots ON prune_plan((coalesce(root,run)));
				CREATE UNIQUE INDEX prune_members ON prune_batch(run)`); err != nil {
				return total, err
			}
		}
	}
	err := historyPages(ctx, db, bounds, func(after, last string) error {
		var n Pruned
		var err error
		if apply {
			// SQLite's busy handler retries on a timer. An immediate
			// reacquire can starve the journal even with short batches.
			if !pg && after != "" {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(2 * time.Millisecond):
				}
			}
			n, err = pruneBatch(ctx, db, after, last, now, trees)
		} else {
			err = db.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE whole),
				coalesce(sum(CASE WHEN logs THEN (SELECT count(*) FROM logs WHERE run=p.run) END),0),
				coalesce(sum(CASE WHEN previews THEN (SELECT count(*) FROM previews WHERE run=p.run) END),0)
				FROM prune_plan p WHERE run>? AND run<=?`, after, last).Scan(&n.Runs, &n.Logs, &n.Previews)
		}
		if err != nil {
			return err
		}
		total.Runs += n.Runs
		total.Logs += n.Logs
		total.Previews += n.Previews
		return nil
	})
	return total, err
}

func pruneBatch(ctx context.Context, db *sql.DB, after, last string, now time.Time, trees bool) (Pruned, error) {
	var n Pruned
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return n, err
	}
	defer tx.Rollback()
	pg := postgres.IsDB(db)
	var tables historyTables
	if err := tables.load(ctx, tx, pg); err != nil {
		return n, err
	}
	key := "p.run"
	if trees {
		key = "coalesce(p.root,p.run)"
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM prune_batch`); err != nil {
		return n, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO prune_batch SELECT p.* FROM prune_plan p CROSS JOIN prune_terminals t
		WHERE t.run=p.run AND `+key+`>?1 AND `+key+`<=?2 AND CASE t.seq
			WHEN -1 THEN NOT EXISTS (SELECT 1 FROM events WHERE run=p.run)
				AND NOT EXISTS (SELECT 1 FROM launch_failures WHERE run=p.run)
			WHEN 0 THEN EXISTS(SELECT 1 FROM launch_failures WHERE run=p.run AND ended=t.ended)
			ELSE t.seq=(SELECT max(seq) FROM events WHERE run=p.run) END
		AND `+tables.eligible(), after, last, now.UnixMicro())
	if err != nil {
		return n, err
	}
	if trees {
		if _, err := tx.ExecContext(ctx, excludePartialTrees("prune_batch")); err != nil {
			return n, err
		}
	}
	const whole = `SELECT run FROM prune_batch WHERE whole`
	for _, step := range []struct {
		query string
		count *int64
	}{
		{`DELETE FROM logs WHERE run IN (SELECT run FROM prune_batch WHERE logs)`, &n.Logs},
		{`DELETE FROM previews WHERE run IN (SELECT run FROM prune_batch WHERE previews)`, &n.Previews},
		{`INSERT INTO retired_runs(run) ` + whole, &n.Runs},
	} {
		res, err := tx.ExecContext(ctx, step.query)
		if err != nil {
			return n, err
		}
		if *step.count, err = res.RowsAffected(); err != nil {
			return n, err
		}
	}
	if n.Runs > 0 {
		if trees {
			if _, err := tx.ExecContext(ctx, `DELETE FROM child_runs WHERE parent IN (`+whole+`)`); err != nil {
				return n, err
			}
		}
		remove := []string{"activity", "signals", "run_endings", "pipeline_runs", "launch_failures", "checkpoints", "run_objects", "events"}
		if tables.attempts {
			remove = append(remove, "run_attempts", "step_inputs")
		}
		if tables.stats {
			remove = append(remove, "execution_stats")
		}
		if tables.leases {
			if _, err := tx.ExecContext(ctx, `INSERT INTO retired_receipts(token,agent)
				SELECT token,agent FROM leases WHERE run IN (`+whole+`)`); err != nil {
				return n, err
			}
			remove = append(remove, "leases")
		}
		for _, table := range remove {
			if _, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE run IN (`+whole+`)`); err != nil {
				return n, err
			}
		}
	}
	return n, tx.Commit()
}
