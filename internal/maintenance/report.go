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

func databaseReport(ctx context.Context, db *sql.DB, path string, p Policy, now time.Time) (Report, error) {
	pg := postgres.IsDB(db)
	planned := p.Runs > 0 || p.Logs > 0 || p.Previews > 0
	if planned {
		if err := planHistory(ctx, db, p, now); err != nil {
			return Report{}, err
		}
		defer db.ExecContext(context.WithoutCancel(ctx), historyScratch(pg))
	}

	// ReadOnly makes this a deferred WAL snapshot even on a connection whose
	// write transactions normally use BEGIN IMMEDIATE.
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Report{}, err
	}
	defer tx.Rollback()

	// Coordinator and analytics tables need not exist in a standalone journal.
	present := make(map[string]bool)
	for _, table := range []string{"run_pins", "submissions", "child_runs", "execution_stats", "system_samples",
		"bundles", "trigger_programs", "trigger_configs", "trigger_deliveries", "source_events"} {
		ok, err := tableExists(ctx, tx, pg, table)
		if err != nil {
			return Report{}, err
		}
		present[table] = ok
	}

	var r Report
	var mapped bool
	if pg {
		err = tx.QueryRowContext(ctx, `SELECT pg_database_size(current_database()), EXISTS(SELECT 1 FROM pipeline_runs)`).
			Scan(&r.DatabaseBytes, &mapped)
		r.Notes = append(r.Notes, "PostgreSQL size includes the entire database. WAL and reusable space are not measured.")
	} else {
		err = tx.QueryRowContext(ctx, `SELECT page_size * freelist_count, EXISTS(SELECT 1 FROM pipeline_runs)
			FROM pragma_page_size, pragma_freelist_count`).Scan(&r.FreeBytes, &mapped)
	}
	if err != nil {
		return Report{}, err
	}
	if present["run_pins"] {
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM run_pins`).Scan(&r.Pins); err != nil {
			return Report{}, err
		}
	}
	if planned {
		var anyEligible bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM prune_plan)`).Scan(&anyEligible); err != nil {
			return Report{}, err
		}
		if !anyEligible {
			p = Policy{} // Skip all plan lookups.
		}
	}
	if err := reportPayloads(ctx, tx, &r, p, mapped, pg, present); err != nil {
		return Report{}, err
	}
	if pg {
		return r, nil
	}

	file, err := regular(path)
	if err != nil {
		return Report{}, err
	}
	r.DatabaseBytes = file.Size()
	if wal, err := regular(path + "-wal"); err == nil {
		r.WALBytes = wal.Size()
	} else if !errors.Is(err, os.ErrNotExist) {
		return Report{}, err
	}
	return r, nil
}

// Count stored payloads, not keys, indexes or SQLite record headers. Scan
// each source once, driven by its own rows: a sparse log or checkpoint table
// should cost nothing for the many runs without an entry.
func reportPayloads(ctx context.Context, tx *sql.Tx, r *Report, p Policy, mapped, pg bool, present map[string]bool) error {
	const (
		history = iota
		checkpoints
		logs
		previews
		telemetry
		revisions
		automation
	)
	r.Categories = []Category{
		history:     {Name: "Run history"},
		checkpoints: {Name: "Checkpoints"},
		logs:        {Name: "Logs"},
		previews:    {Name: "Previews"},
		telemetry:   {Name: "Telemetry"},
		revisions:   {Name: "Revisions"},
		automation:  {Name: "Automation"},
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
		{history, "events", "body", whole},
		{history, "launch_failures", "message", whole},
		{history, "pipeline_runs", "parameters", whole},
		{history, "activity", "progress", whole},
		{history, "wakeups", "metadata", ""},
		{history, "signals", "data", whole},
		{checkpoints, "checkpoints", "value", whole},
		{logs, "logs", "body", logFlag},
		{previews, "previews", "value", previewFlag},
	}
	if present["submissions"] {
		sources = append(sources, runPayload{history, "submissions", "payload", ""})
	}
	if present["child_runs"] {
		sources = append(sources, runPayload{checkpoints, "child_runs", "", whole})
	}
	if present["execution_stats"] {
		sources = append(sources, runPayload{telemetry, "execution_stats", "value", whole})
	}
	if err := reportRuns(ctx, tx, r, sources, mapped, pg); err != nil {
		return err
	}

	// Shared payloads have no single run owner. A system sample has three
	// integer fields and eleven gauges, each eight logical bytes.
	for _, src := range []struct {
		category int
		table    string
		size     string
	}{
		{telemetry, "system_samples", "count(*)*14*8"},
		{revisions, "bundles", "sum(octet_length(code)+octet_length(metadata))"},
		{automation, "trigger_programs", "sum(octet_length(code))"},
		{automation, "trigger_configs", "sum(octet_length(spec))"},
		{automation, "trigger_deliveries", "sum(octet_length(payload))"},
		{automation, "source_events", "sum(octet_length(payload))"},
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

func reportRuns(ctx context.Context, tx *sql.Tx, r *Report, sources []runPayload, mapped, pg bool) error {
	parts := make([]string, len(sources))
	for i, src := range sources {
		parts[i] = src.subtotal(mapped, pg)
	}

	// Reuse the compact per-source subtotals for both views. The limit
	// applies only to the ranking, never to the category totals.
	rows, err := tx.QueryContext(ctx, `WITH usage(category,project,pipeline,runs,bytes,reclaimable) AS MATERIALIZED (
		`+strings.Join(parts, "\nUNION ALL\n")+`
	)
	SELECT category,'','',0,coalesce(sum(bytes),0),coalesce(sum(reclaimable),0) FROM usage GROUP BY category
	UNION ALL
	SELECT -1,project,pipeline,runs,bytes,0 FROM (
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
		var reclaimable int64
		if err := rows.Scan(&category, &pipe.Project, &pipe.Pipeline, &pipe.Runs, &pipe.Bytes, &reclaimable); err != nil {
			return err
		}
		if category == -1 {
			r.Pipelines = append(r.Pipelines, pipe)
		} else {
			r.Categories[category].Bytes = pipe.Bytes
			r.Categories[category].Reclaimable = reclaimable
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
	join, reclaim, limit := "", "0", ""
	if s.flag != "" {
		join = " LEFT JOIN prune_plan AS plan USING(run)"
		reclaim = "sum(size) FILTER (WHERE plan." + s.flag + ")"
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
	return `SELECT ` + strconv.Itoa(s.category) + `,` + scope + `,` + runs + `,sum(size),` + reclaim + `
		FROM (` + source + `) AS payload` + join + group
}
