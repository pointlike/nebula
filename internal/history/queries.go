package history

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"modernc.org/sqlite"

	"nebula/internal/engine"
	"nebula/internal/runs"
)

// SQLite's single writer connection observes external commits through
// data_version. PostgreSQL publishes a transactional change marker. Analytics
// writes must not wake idle dashboards or restart sweeps.
func (s *Store) Revision(ctx context.Context) (int64, error) {
	var version int64
	query := `SELECT data_version + total_changes() FROM pragma_data_version`
	if s.pg {
		query = `SELECT version FROM history_revision`
	} else if s.analytics {
		query = `PRAGMA data_version`
	}
	err := s.db.QueryRowContext(ctx, query).Scan(&version)
	return version, err
}

// Guard invalid JSON so a broken journal can't prevent indexing other runs.
const started = `CASE WHEN json_valid(CAST(body AS TEXT))
	THEN json_extract(CAST(body AS TEXT),'$.at') END`

const pageSchema = `
CREATE INDEX IF NOT EXISTS run_time ON events(` + started + `,run) WHERE seq=1;
CREATE INDEX IF NOT EXISTS launch_time ON launch_failures(accepted,run);
CREATE INDEX IF NOT EXISTS pipeline_scope ON pipeline_runs(project,pipeline);`

func init() {
	// SQLite's built-in lower() is ASCII-only. Match the List fallback even
	// for Unicode step names and literal searches containing % or _.
	sqlite.MustRegisterDeterministicScalarFunction("nebula_lower", 1,
		func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
			s, _ := args[0].(string)
			return strings.ToLower(s), nil
		})
}

// Uncorrelated IN sets are built once per scan with two parameters even for
// large ACLs. Keep both arms so project-only grants also walk the time index
// instead of sorting every run in the granted projects.
func (s *Store) scopeSQL(scope *runs.Scope) (string, []any) {
	if scope == nil {
		return "", nil
	}
	if len(scope.Projects) == 0 && len(scope.Pipelines) == 0 {
		return ` AND FALSE`, nil
	}
	const catalog = ` AND project<>'' AND pipeline<>''`
	if scope.AllCatalog() {
		return catalog, nil
	}
	projects, _ := json.Marshal(scope.Projects)
	pipelines, _ := json.Marshal(scope.Pipelines)
	grants := ` AND (project IN (SELECT value FROM json_each(:projects))
		OR project||'/'||pipeline IN (SELECT value FROM json_each(:pipelines)))`
	if s.pg {
		// A nil Go slice encodes as JSON null, not an array.
		grants = ` AND (project IN (SELECT json_array_elements_text(CAST(nullif(:projects,'null') AS json)))
			OR project||'/'||pipeline IN (SELECT json_array_elements_text(CAST(nullif(:pipelines,'null') AS json))))`
	}
	return catalog + grants, []any{sql.Named("projects", string(projects)), sql.Named("pipelines", string(pipelines))}
}

// Apply identical grants and identity filters to starts and rejected launches.
// Counts can traverse just the partial start index, without decoding events.
func (s *Store) runScope(q runs.PageQuery, deliveries bool) (starts, failures string, args []any) {
	filter, args := s.scopeSQL(q.Scope)
	if q.Project != "" {
		filter += ` AND project=:project`
		args = append(args, sql.Named("project", q.Project))
	}
	if q.Pipeline != "" {
		filter += ` AND pipeline=:pipeline`
		args = append(args, sql.Named("pipeline", q.Pipeline))
	}
	if q.ID != "" {
		filter += ` AND run=:id`
		args = append(args, sql.Named("id", q.ID))
	} else if q.ForPipeline() {
		filter += catalogLaunchSQL("pipeline_runs.run")
	}
	starts = ` FROM events`
	failures = ` FROM launch_failures JOIN pipeline_runs USING(run)`
	if !s.pg && q.History && q.Project == "" && q.Pipeline == "" {
		// In SQLite, drive broad scans from sparse rejections instead of
		// probing launch_failures once for every successful launch.
		failures = ` FROM launch_failures CROSS JOIN pipeline_runs USING(run)`
	}
	if q.Scope != nil || q.Project != "" || q.Pipeline != "" || q.Revision != "" {
		starts += ` JOIN pipeline_runs USING(run)`
	}
	// Narrow the ordered keys before looking up journal headers or logs.
	if q.Revision != "" && s.revisionInSQL(q.Revision) {
		if s.pg {
			filter += ` AND starts_with(lower(revision COLLATE "C"),:revision)`
		} else {
			filter += ` AND instr(nebula_lower(revision),:revision)=1`
		}
		args = append(args, sql.Named("revision", strings.ToLower(q.Revision)))
	}
	if q.Source != "" {
		label, join := runSourceSQL(deliveries)
		matching := ` JOIN (SELECT a.run FROM run_access a` + join + ` WHERE ` + label + `=:source) origins USING(run)`
		starts += matching
		failures += matching
		args = append(args, sql.Named("source", q.Source))
	}
	starts += ` WHERE seq=1` + filter
	failures += ` WHERE TRUE` + filter
	if q.Since != 0 {
		starts += ` AND ` + s.startTimeSQL() + `>=:since`
		failures += ` AND accepted>=:since`
		args = append(args, sql.Named("since", q.Since))
	}
	return starts, failures, args
}

// Catalog digests are hex. For other prefixes PostgreSQL's lower depends
// on the locale, so let Collect handle them in bounded batches like search.
func (s *Store) revisionInSQL(prefix string) bool {
	return !s.pg || strings.Trim(prefix, "0123456789abcdefABCDEF") == ""
}

func (s *Store) startTimeSQL() string {
	if s.pg {
		return postgresStarted
	}
	return started
}

func (s *Store) pageSQL(q runs.PageQuery, deliveries bool) (string, []any) {
	starts, failures, args := s.runScope(q, deliveries)
	if q.Status != "" {
		// Eliminate known nonmatches before looking up journal headers.
		// Catalog roots publish their outcome in the terminal commit.
		// Missing outcomes (including legacy runs) still use the journal.
		starts += ` AND NOT EXISTS (SELECT 1 FROM run_endings WHERE run=events.run AND status<>:outcome)`
		args = append(args, sql.Named("outcome", q.Status))
		if q.Status != "failed" {
			failures += ` AND FALSE` // A rejected launch is always failed.
		}
	}
	key, at := "run", s.startTimeSQL()
	if s.pg {
		// Match the byte order used by Go cursors, independent of the cluster's locale.
		key = `run COLLATE "C"`
	}
	starts = `SELECT run, ` + at + ` AS started, CAST(NULL AS BIGINT) AS ended` + starts
	failures = `SELECT run,accepted AS started,ended` + failures
	if c := q.Before; c != nil {
		if s.pg {
			starts += ` AND (` + at + `,` + key + `)<(:at,:before)`
		} else {
			// SQLite can't seek a tuple beginning with an expression. Split it
			// into two seeks. IN (SELECT ...) keeps the tied range in index
			// order; equality makes SQLite sort every remaining tie.
			starts += ` AND started IN (SELECT :at) AND run<:before
				UNION ALL ` + starts + ` AND started<:at`
		}
		failures += ` AND (accepted,` + key + `)<(:at,:before)`
		args = append(args, sql.Named("at", c.StartedAt), sql.Named("before", c.ID))
	}

	// Usually limit keys before looking up the root, last event, activity
	// or logs. Search and status need some of these, so limit matches instead.
	where, args := s.summarySQL(q, args)
	keys, matches := ` LIMIT :limit`, ``
	if where != "" {
		keys, matches = ``, ` LIMIT :limit`
		if !s.pg && (q.Project == "" || q.Search == "") {
			// Preserve the ordered merge across the summary joins. Without
			// a LIMIT SQLite discards the inner ORDER BY and sorts every
			// match, even for the first page of a common status. Project
			// searches use pipeline_scope and need a sort anyway; leave
			// that until after the text filter has narrowed the results.
			keys = ` LIMIT -1`
		}
		where = ` WHERE TRUE` + where
	}
	order := ` ORDER BY started DESC,` + key + ` DESC`
	merged := starts + ` UNION ALL ` + failures
	if s.pg {
		// Seek each time index before merging. Only ordering and cursors
		// use C collation; joins must still match each table's primary key.
		merged = `SELECT * FROM ((` + starts + order + keys + `) UNION ALL (` + failures + order + keys + `)) merged`
	}
	source, joins := `''`, ``
	if q.Source != "" {
		source = `:source` // Already classified and constrained in both arms.
	} else if q.ForPipeline() {
		source, joins = runSourceSQL(deliveries)
		joins = ` LEFT JOIN run_access a ON a.run=first.run` + joins
	}
	// The catalog also builds live launch strips from the global feed.
	// Only check the selected rows, and skip this lookup for launch pages.
	diagnostic := `FALSE`
	if !q.ForPipeline() || q.ID != "" {
		diagnostic = `EXISTS (SELECT 1 FROM run_attempts WHERE run=first.run AND diagnostic=1)`
	}
	// Fetch the small suspension event by primary key only for waiting runs.
	// This replaces the wake_at extraction and works with existing SQLite
	// event_headers views, without parsing another field on large deliveries.
	return `WITH first AS (` + merged + order + keys + `), summaries AS (
		SELECT first.run,
			CASE WHEN first.ended IS NOT NULL THEN p.pipeline ELSE coalesce(root.root_name, '') END AS name,
			first.started, coalesce(last.seq,0) AS version,
			CASE WHEN first.ended IS NOT NULL THEN 'finished' ELSE last.kind END AS kind,
			coalesce(first.ended,last.event_at) AS event_at,
			first.ended IS NOT NULL OR last.failed AS failed,
			coalesce(act.at, 0) AS heartbeat, coalesce(act.cancel, 0) AS cancel,
			CASE WHEN last.kind='waiting' THEN
				(SELECT body FROM events WHERE run=first.run AND seq=last.seq) END AS suspension,
			coalesce((SELECT max(seq) FROM logs WHERE run = first.run AND first.ended IS NULL), 0) AS log_cursor,
			coalesce(p.project,'') AS project, coalesce(p.pipeline,'') AS pipeline, coalesce(p.revision,'') AS revision,
			` + source + ` AS source, ` + diagnostic + ` AS diagnostic
		FROM first
		LEFT JOIN event_headers root ON root.run = first.run AND root.seq = 2
		LEFT JOIN event_headers last ON last.run = first.run AND last.seq =
			(SELECT max(seq) FROM events WHERE run = first.run)
		LEFT JOIN activity act ON act.run = first.run
		LEFT JOIN pipeline_runs p ON p.run = first.run` + joins + `)
		SELECT * FROM summaries` + where + order + matches, args
}

func (s *Store) summarySQL(q runs.PageQuery, args []any) (string, []any) {
	limit := -1
	if q.Limit > 0 {
		limit = q.Limit + 1
	}
	var where string
	switch q.Status {
	case "":
	case "passed":
		where = ` AND kind='finished' AND NOT failed`
	case "failed":
		where = ` AND kind='finished' AND failed`
	case "waiting", "canceled":
		where = ` AND kind=:status`
		args = append(args, sql.Named("status", q.Status))
	case "active":
		where = ` AND (kind='waiting' OR (kind NOT IN ('finished','canceled') AND (started>=:cutoff OR heartbeat>=:cutoff)))`
		args = append(args, sql.Named("cutoff", runs.InterruptionCutoff()))
	case "running", "interrupted":
		where = ` AND kind NOT IN ('finished','canceled','waiting')`
		if q.Status == "running" {
			where += ` AND (started>=:cutoff OR heartbeat>=:cutoff)`
			args = append(args, sql.Named("cutoff", runs.InterruptionCutoff()))
		} else {
			// Collect also needs live rows to schedule RefreshAt, even when
			// no runs are interrupted yet. It stops at limit+1 matches.
			limit = -1
		}
	default:
		where = ` AND FALSE`
	}
	if search := strings.ToLower(strings.TrimSpace(q.Search)); search != "" {
		text := `run||' '||name||' '||project||'/'||pipeline`
		if q.ForPipeline() {
			text += `||' '||revision||' '||source`
		}
		where += ` AND instr(nebula_lower(` + text + `),:search)>0`
		args = append(args, sql.Named("search", search))
	}
	if s.pg && limit < 0 {
		return where, append(args, sql.Named("limit", nil))
	}
	return where, append(args, sql.Named("limit", limit))
}

func (s *Store) List(ctx context.Context) ([]runs.Summary, error) {
	list := []runs.Summary{}
	err := s.scanRuns(ctx, runs.PageQuery{}, func(run runs.Summary) bool {
		list = append(list, run)
		return true
	})
	if err != nil {
		return nil, err
	}
	return list, nil
}

func (s *Store) Page(ctx context.Context, q runs.PageQuery) (runs.Page, error) {
	return q.Collect(func(visit func(runs.Summary) bool) error {
		return s.scanRuns(ctx, q, visit)
	})
}

func (s *Store) scanRuns(ctx context.Context, q runs.PageQuery, visit func(runs.Summary) bool) error {
	var deliveries bool
	if q.ForPipeline() || q.Source != "" {
		// The coordinator owns this optional table; a standalone journal
		// still has run_access. Check once per scan, outside any batch loop.
		check := `SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE name='trigger_deliveries')`
		if s.pg {
			check = `SELECT to_regclass('trigger_deliveries') IS NOT NULL`
		}
		if err := s.readers.QueryRowContext(ctx, check).Scan(&deliveries); err != nil {
			return err
		}
	}
	if s.pg && (strings.TrimSpace(q.Search) != "" || !s.revisionInSQL(q.Revision) || q.Status == "interrupted") {
		return s.scanFiltered(ctx, q, deliveries, visit)
	}
	query, args := s.pageSQL(q, deliveries)
	rows, err := s.readers.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	return scanSummaries(rows, visit)
}

func scanSummaries(rows *sql.Rows, visit func(runs.Summary) bool) error {
	defer rows.Close()
	var run runs.Summary
	var kind string
	var at int64
	var failed bool
	var suspension sql.RawBytes
	for rows.Next() {
		run = runs.Summary{}
		if err := rows.Scan(&run.ID, &run.Name, &run.StartedAt, &run.Version, &kind,
			&at, &failed, &run.Heartbeat, &run.Canceling, &suspension, &run.LogCursor,
			&run.Project, &run.Pipeline, &run.Revision, &run.Source, &run.Diagnostic); err != nil {
			return err
		}
		switch kind {
		case engine.Waiting:
			if err := readWait(&run, suspension); err != nil {
				return err
			}
			run.Status, run.Heartbeat, run.Canceling = engine.Waiting, 0, false
		case "finished", "canceled":
			run.EndedAt, run.Heartbeat, run.Canceling = at, 0, false
			run.Status = "passed"
			if kind == "canceled" {
				run.Status = "canceled"
			} else if failed {
				run.Status = "failed"
			}
		default:
			run.Status = "running"
		}
		if !visit(run) {
			break
		}
	}
	return rows.Err()
}

func readWait(run *runs.Summary, suspension []byte) error {
	var wait struct {
		WakeAt     int64  `json:"wakeAt"`
		WaitReason string `json:"waitReason"`
	}
	if err := json.Unmarshal(suspension, &wait); err != nil {
		return err
	}
	run.WakeAt = wait.WakeAt
	// Don't forward arbitrary journal text as a public reason.
	switch wait.WaitReason {
	case engine.WaitReasonSignal, engine.WaitReasonSleep, engine.WaitReasonRetry, engine.WaitReasonChild:
		run.Reason = wait.WaitReason
	}
	return nil
}

// A rejected launch never entered the engine. Expose its status for
// inspection without manufacturing any replayable journal decisions.
func (s *Store) LaunchFailure(ctx context.Context, id string) (runs.Detail, error) {
	var d runs.Detail
	err := s.readDB().QueryRowContext(ctx, `SELECT accepted,ended,message FROM launch_failures WHERE run=?`, id).
		Scan(&d.StartedAt, &d.EndedAt, &d.Error)
	if errors.Is(err, sql.ErrNoRows) {
		return d, runs.ErrNotFound
	}
	d.Status = "failed"
	d.DurationUs = d.EndedAt - d.StartedAt
	return d, err
}

func (s *Store) Heartbeat(ctx context.Context, id string, progress []runs.Progress) (bool, error) {
	body, err := json.Marshal(progress)
	if err != nil {
		return false, err
	}
	var cancel bool
	err = s.db.QueryRowContext(ctx, `INSERT INTO activity(run, at, progress)
		SELECT ?1,?2,?3 WHERE NOT EXISTS (SELECT 1 FROM retired_runs WHERE run=?1)
		ON CONFLICT(run) DO UPDATE SET at=excluded.at, progress=excluded.progress
		RETURNING cancel`, id, time.Now().UnixMicro(), body).Scan(&cancel)
	if errors.Is(err, sql.ErrNoRows) {
		return false, engine.ErrConflict
	}
	return cancel, err
}

func (s *Store) Activity(ctx context.Context, id string) (runs.Activity, error) {
	var a runs.Activity
	var body []byte
	err := s.readDB().QueryRowContext(ctx, `SELECT at, progress FROM activity WHERE run = ?`, id).Scan(&a.At, &body)
	if errors.Is(err, sql.ErrNoRows) {
		return a, nil
	}
	if err == nil {
		err = json.Unmarshal(body, &a.Progress)
	}
	return a, err
}

func (s *Store) CancelRequested(ctx context.Context, id string) (bool, error) {
	var cancel bool
	err := s.readDB().QueryRowContext(ctx, `SELECT cancel FROM activity WHERE run = ?`, id).Scan(&cancel)
	return cancel, err
}

func (s *Store) AppendLogs(ctx context.Context, id string, logs []runs.Log) error {
	body, err := json.Marshal(logs)
	if err != nil {
		return err
	}
	return appended(s.db.ExecContext(ctx, `INSERT INTO logs(run, body)
		SELECT ?1,?2 WHERE NOT EXISTS (SELECT 1 FROM retired_runs WHERE run=?1)`, id, body))
}

func (s *Store) Logs(ctx context.Context, id string, after int64) (runs.LogPage, error) {
	page := runs.LogPage{Cursor: after, Logs: []runs.Log{}}
	rows, err := s.readers.QueryContext(ctx, `SELECT seq, body FROM logs WHERE run=? AND seq>? ORDER BY seq`, id, after)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	for rows.Next() {
		var data sql.RawBytes
		var batch []runs.Log
		if err := rows.Scan(&page.Cursor, &data); err != nil {
			return page, err
		}
		if err := json.Unmarshal(data, &batch); err != nil {
			return page, err
		}
		page.Logs = append(page.Logs, batch...)
	}
	return page, rows.Err()
}

// AttemptOutput is a bounded tail, not a second full log reader. Journal
// batches can interleave steps and retries. Bound unrelated work too, and
// indicate when the complete log viewer may have earlier output.
func (s *Store) AttemptOutput(ctx context.Context, id string, invocation, attempt int) (runs.Output, error) {
	const maxBatches, maxWrites, maxBytes = 128, 512, 16 << 10
	var out runs.Output
	rows, err := s.readers.QueryContext(ctx, `SELECT body FROM logs WHERE run=? ORDER BY seq DESC LIMIT ?`, id, maxBatches+1)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	remaining := maxBytes
	for n := 0; rows.Next(); n++ {
		if n == maxBatches {
			out.Truncated = true
			break
		}
		var data sql.RawBytes
		var batch []runs.Log
		if err := rows.Scan(&data); err != nil {
			return out, err
		}
		if err := json.Unmarshal(data, &batch); err != nil {
			return out, err
		}
		for _, line := range slices.Backward(batch) {
			if int(line.ID) != invocation || max(1, line.Attempt) != attempt {
				continue
			}
			if len(out.Logs) == maxWrites || remaining == 0 {
				out.Truncated = true
				break
			}
			if len(line.Text) > remaining {
				line.Text = line.Text[len(line.Text)-remaining:]
				for len(line.Text) > 0 && !utf8.RuneStart(line.Text[0]) {
					line.Text = line.Text[1:]
				}
				out.Truncated = true
			}
			out.Logs = append(out.Logs, line)
			remaining -= len(line.Text)
		}
		if out.Truncated {
			break
		}
	}
	slices.Reverse(out.Logs)
	return out, rows.Err()
}
