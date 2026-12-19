package maintenance

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strconv"
	"strings"
	"time"

	"nebula/internal/postgres"
)

func databasePlan(ctx context.Context, db *sql.DB, path string, p Policy, now time.Time) (Plan, error) {
	pg := postgres.IsDB(db)
	planned := p.Runs > 0 || p.Logs > 0 || p.Previews > 0
	if planned {
		if err := planHistory(ctx, db, p, now); err != nil {
			return Plan{}, err
		}
		defer db.ExecContext(context.WithoutCancel(ctx), historyScratch(pg))
	}

	// ReadOnly makes this a deferred WAL snapshot even on a connection whose
	// write transactions normally use BEGIN IMMEDIATE.
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Plan{}, err
	}
	defer tx.Rollback()

	// Coordinator and analytics tables need not exist in a standalone journal.
	present := make(map[string]bool)
	for _, table := range []string{"run_pins", "submissions", "child_runs", "step_inputs", "run_policies", "run_configurations", "execution_stats", "system_samples",
		"bundles", "trigger_programs", "trigger_configs", "trigger_deliveries", "source_events"} {
		ok, err := tableExists(ctx, tx, pg, table)
		if err != nil {
			return Plan{}, err
		}
		present[table] = ok
	}

	var plan Plan
	r := &plan.Report
	var mapped bool
	if pg {
		r.Engine = "postgres"
		err = tx.QueryRowContext(ctx, `SELECT pg_database_size(current_database()), EXISTS(SELECT 1 FROM pipeline_runs)`).
			Scan(&r.DatabaseBytes, &mapped)
		r.Notes = append(r.Notes, "PostgreSQL size includes the entire database. WAL and reusable space are not measured.")
	} else {
		r.Engine = "sqlite"
		err = tx.QueryRowContext(ctx, `SELECT page_size * freelist_count, EXISTS(SELECT 1 FROM pipeline_runs)
			FROM pragma_page_size, pragma_freelist_count`).Scan(&r.FreeBytes, &mapped)
	}
	if err != nil {
		return Plan{}, err
	}
	if present["run_pins"] {
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM run_pins`).Scan(&r.Pins); err != nil {
			return Plan{}, err
		}
		if r.Pins > 0 {
			// Like the pipeline ranking, bound the drill-down independently of
			// the total. The run_pins primary key supplies this order.
			rows, err := tx.QueryContext(ctx, `SELECT run FROM run_pins ORDER BY run LIMIT 100`)
			if err != nil {
				return Plan{}, err
			}
			defer rows.Close()
			for rows.Next() {
				var id string
				if err := rows.Scan(&id); err != nil {
					return Plan{}, err
				}
				r.PinnedRuns = append(r.PinnedRuns, id)
			}
			if err := rows.Err(); err != nil {
				return Plan{}, err
			}
		}
	}
	if planned {
		// Count whole runs from the plan itself: closed child reservations
		// can be retired even if they never wrote a journal.
		var candidates int64
		if err := tx.QueryRowContext(ctx, `SELECT count(*), count(*) FILTER (WHERE whole) FROM prune_plan`).
			Scan(&candidates, &plan.Summary.Runs); err != nil {
			return Plan{}, err
		}
		if candidates == 0 {
			p = Policy{} // Skip all plan lookups.
		}
	}
	if err := reportPayloads(ctx, tx, &plan, p, mapped, pg, present); err != nil {
		return Plan{}, err
	}
	if pg {
		return plan, nil
	}

	file, err := regular(path)
	if err != nil {
		return Plan{}, err
	}
	r.DatabaseBytes = file.Size()
	if wal, err := regular(path + "-wal"); err == nil {
		r.WALBytes = wal.Size()
	} else if !errors.Is(err, os.ErrNotExist) {
		return Plan{}, err
	}
	return plan, nil
}

const (
	categoryHistory = iota
	categoryCheckpoints
	categoryLogs
	categoryPreviews
	categoryTelemetry
	categoryRevisions
	categoryAutomation
)

// Count stored payloads, not keys, indexes or SQLite record headers. Scan
// each source once, driven by its own rows: a sparse log or checkpoint table
// should cost nothing for the many runs without an entry.
func reportPayloads(ctx context.Context, tx *sql.Tx, plan *Plan, p Policy, mapped, pg bool, present map[string]bool) error {
	r := &plan.Report
	r.Categories = []Category{
		categoryHistory:     {Name: "Run history"},
		categoryCheckpoints: {Name: "Checkpoints"},
		categoryLogs:        {Name: "Logs"},
		categoryPreviews:    {Name: "Previews"},
		categoryTelemetry:   {Name: "Telemetry"},
		categoryRevisions:   {Name: "Revisions"},
		categoryAutomation:  {Name: "Automation"},
	}
	r.Pipelines = []Pipeline{}

	var whole, logFlag, previewFlag string
	if p.Runs > 0 {
		whole = "whole"
	}
	if p.Runs > 0 || p.Logs > 0 {
		logFlag = "logs"
	}
	if p.Runs > 0 || p.Previews > 0 {
		previewFlag = "previews"
	}
	sources := []runPayload{
		{categoryHistory, "events", "body", whole},
		{categoryHistory, "launch_failures", "message", whole},
		{categoryHistory, "pipeline_runs", "parameters", whole},
		{categoryHistory, "activity", "progress", whole},
		{categoryHistory, "wakeups", "metadata", ""},
		{categoryHistory, "signals", "data", whole},
		{categoryCheckpoints, "checkpoints", "value", whole},
		{categoryLogs, "logs", "body", logFlag},
		{categoryPreviews, "previews", "value", previewFlag},
	}
	if present["submissions"] {
		sources = append(sources, runPayload{categoryHistory, "submissions", "payload", ""})
	}
	if present["run_policies"] {
		sources = append(sources, runPayload{categoryHistory, "run_policies", "policy", whole})
	}
	if present["run_configurations"] {
		sources = append(sources, runPayload{categoryHistory, "run_configurations", "configuration", whole})
	}
	if present["child_runs"] {
		sources = append(sources, runPayload{categoryCheckpoints, "child_runs", "", whole})
	}
	if present["step_inputs"] {
		sources = append(sources, runPayload{categoryCheckpoints, "step_inputs", "value", whole})
	}
	if present["execution_stats"] {
		sources = append(sources, runPayload{categoryTelemetry, "execution_stats", "value", whole})
	}
	if err := reportRuns(ctx, tx, plan, sources, mapped, pg); err != nil {
		return err
	}

	// Shared payloads have no single run owner. A system sample has three
	// integer fields and eleven gauges, each eight logical bytes.
	for _, src := range []struct {
		category int
		table    string
		size     string
	}{
		{categoryTelemetry, "system_samples", "count(*)*14*8"},
		{categoryRevisions, "bundles", "sum(octet_length(code)+octet_length(metadata))"},
		{categoryAutomation, "trigger_programs", "sum(octet_length(code))"},
		{categoryAutomation, "trigger_configs", "sum(octet_length(spec))"},
		{categoryAutomation, "trigger_deliveries", "sum(octet_length(payload))"},
		{categoryAutomation, "source_events", "sum(octet_length(payload))"},
	} {
		if !present[src.table] {
			continue
		}
		var size int64
		if err := tx.QueryRowContext(ctx, `SELECT coalesce(`+src.size+`,0) FROM `+src.table).Scan(&size); err != nil {
			return err
		}
		r.Categories[src.category].Bytes += size
	}
	return nil
}

func reportRuns(ctx context.Context, tx *sql.Tx, plan *Plan, sources []runPayload, mapped, pg bool) error {
	r := &plan.Report
	parts := make([]string, len(sources))
	for i, src := range sources {
		parts[i] = src.subtotal(mapped, pg)
	}

	// Reuse the compact per-source subtotals for both views. The limit
	// applies only to the ranking, never to the category totals.
	rows, err := tx.QueryContext(ctx, `WITH usage(category,project,pipeline,runs,bytes,reclaimable,eligible) AS MATERIALIZED (
		`+strings.Join(parts, "\nUNION ALL\n")+`
	)
	SELECT category,'','',sum(runs),coalesce(sum(bytes),0),coalesce(sum(reclaimable),0),sum(eligible) FROM usage GROUP BY category
	UNION ALL
	SELECT -1,project,pipeline,runs,bytes,0,0 FROM (
		SELECT project,pipeline,sum(runs) AS runs,coalesce(sum(bytes),0) AS bytes
		FROM usage GROUP BY project,pipeline ORDER BY bytes DESC,project,pipeline LIMIT 100
	) AS ranking`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var category int
		var pipe Pipeline
		var reclaimable, eligible int64
		if err := rows.Scan(&category, &pipe.Project, &pipe.Pipeline, &pipe.Runs, &pipe.Bytes, &reclaimable, &eligible); err != nil {
			return err
		}
		if category == -1 {
			r.Pipelines = append(r.Pipelines, pipe)
			continue
		}
		r.Categories[category].Bytes = pipe.Bytes
		r.Categories[category].Reclaimable = reclaimable
		switch category {
		case categoryHistory:
			r.Runs = pipe.Runs
		case categoryLogs:
			plan.Summary.Logs = eligible
		case categoryPreviews:
			plan.Summary.Previews = eligible
		}
	}
	return rows.Err()
}

type runPayload struct {
	category            int
	table, column, flag string
}

func (s runPayload) subtotal(mapped, pg bool) string {
	keys, scope, group := "run", "'',''", " HAVING count(*)>0"
	join, reclaim, eligible, limit := "", "0", "0", ""
	if s.flag != "" {
		join = " LEFT JOIN prune_plan AS plan USING(run)"
		filter := " FILTER (WHERE plan." + s.flag + ")"
		reclaim = "sum(size)" + filter
		if s.category == categoryLogs || s.category == categoryPreviews {
			eligible = "count(*)" + filter
		}
	}
	// With no catalog runs, skip both the identity lookup and sorting
	// the entire journal into a single standalone group.
	if mapped {
		scope = "coalesce(project,''),coalesce(pipeline,'')"
		group = " GROUP BY project,pipeline"
		if s.table == "pipeline_runs" {
			keys += ",project,pipeline"
		} else {
			join += " LEFT JOIN pipeline_runs USING(run)"
		}
		// Prevent flattening into the outer GROUP BY: evaluate octet_length
		// on the stored column, never sort the blob itself.
		if !pg {
			limit = " LIMIT -1"
		}
	}

	// Reduce events in primary-key order before looking up each run.
	// Rejected launches have no first event and count as a run themselves.
	size, runs, reduce := "octet_length("+s.column+")", "0", ""
	switch s.table {
	case "events":
		runs = "sum(starts)"
		start := "seq=1"
		if pg {
			start = "CAST(seq=1 AS INTEGER)"
		}
		if join == "" {
			keys += "," + start + " AS starts"
		} else {
			keys += ",sum(" + start + ") AS starts"
			size, reduce = "sum("+size+")", " GROUP BY run"
		}
	case "launch_failures":
		runs = "count(*)"
	case "child_runs":
		// The parent owns one private payload until it consumes the outcome.
		keys = "parent AS run"
		size = "coalesce(octet_length(input),octet_length(output),octet_length(failure))"
		reduce = " WHERE delivered=0"
	}
	source := "SELECT " + keys + "," + size + " AS size FROM " + s.table + reduce + limit
	return `SELECT ` + strconv.Itoa(s.category) + `,` + scope + `,` + runs + `,sum(size),` + reclaim + `,` + eligible + `
		FROM (` + source + `) AS payload` + join + group
}
