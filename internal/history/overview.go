package history

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"time"

	"nebula/internal/engine"
	"nebula/internal/runs"
)

func (s *Store) overviewScope(scope *runs.Scope, project string) (string, []any) {
	where, args := s.scopeSQL(scope)
	if project != "" {
		where += ` AND project=:project`
		args = append(args, sql.Named("project", project))
	}
	return where, args
}

// OpenRuns uses the coordinator inbox, which retains suspended runs even if
// thousands of newer runs have finished. Read by key in bounded batches and
// release the reader before sampling the scheduler. No commands or log bodies
// are needed. A terminal commit may precede removal from the inbox.
func (s *Store) OpenRuns(ctx context.Context, scope *runs.Scope, project string, visit func([]runs.Summary)) error {
	where, args := s.overviewScope(scope, project)
	at := started
	if s.pg {
		at = postgresStarted
	}
	const batch = 256
	query := `SELECT s.run, coalesce(p.project,''), coalesce(p.pipeline,''), first.began,
		coalesce(a.at,0), last.kind, CASE WHEN last.kind='waiting' THEN
			(SELECT body FROM events WHERE run=s.run AND seq=last.seq) END
		FROM submissions s
		JOIN (SELECT run,` + at + ` AS began FROM events WHERE seq=1) first ON first.run=s.run
		LEFT JOIN pipeline_runs p ON p.run=s.run
		LEFT JOIN activity a ON a.run=s.run
		JOIN event_headers last ON last.run=s.run AND last.seq=(SELECT max(seq) FROM events WHERE run=s.run)
		WHERE s.run>:after AND last.kind NOT IN ('finished','canceled')` + where + `
		ORDER BY s.run LIMIT :limit`
	cutoff := runs.InterruptionCutoff()
	var after string
	for {
		rows, err := s.readers.QueryContext(ctx, query, append(args, sql.Named("after", after), sql.Named("limit", batch))...)
		if err != nil {
			return err
		}
		var list []runs.Summary
		var hint sql.RawBytes
		for rows.Next() {
			var r runs.Summary
			var kind string
			if err := rows.Scan(&r.ID, &r.Project, &r.Pipeline, &r.StartedAt, &r.Heartbeat, &kind, &hint); err != nil {
				rows.Close()
				return err
			}
			switch {
			case kind == engine.Waiting:
				r.Status = "waiting"
				if err := readWait(&r, hint); err != nil {
					rows.Close()
					return err
				}
			case max(r.StartedAt, r.Heartbeat) < cutoff:
				r.Status = "interrupted"
			default:
				r.Status = "running"
			}
			list = append(list, r)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if len(list) != 0 {
			after = list[len(list)-1].ID
			visit(list)
		}
		if len(list) < batch {
			return nil
		}
	}
}

// RunLabel is the safe subset of origin and step metadata used in the list.
// No delivery IDs, signal keys, command output or failure messages.
type RunLabel struct {
	Source     string `json:"source,omitempty"`
	Signal     string `json:"signal,omitempty"`
	Passed     int    `json:"passed,omitempty"`
	Failed     int    `json:"failed,omitempty"`
	FailedStep string `json:"failedStep,omitempty"`
}

// Classify in SQL so neither the result nor the search text needs raw origins
// or delivery keys. A missing or expired delivery leaves the generic trigger.
func runSourceSQL(deliveries bool) (label, join string) {
	label = `CASE
		WHEN a.origin='catalog' THEN 'manual'
		WHEN a.origin='submission' THEN 'submission'
		WHEN substr(a.origin,1,6)='child:' THEN 'child'`
	if deliveries {
		label += `
		WHEN substr(d.dedupe,1,5)='time:' THEN 'schedule'
		WHEN substr(d.dedupe,1,4)='run:' THEN 'pipeline'`
		join = ` LEFT JOIN trigger_deliveries d ON d.id=substr(a.origin,9) AND d.run=a.run`
	}
	return label + `
		WHEN substr(a.origin,1,8)='trigger:' THEN 'trigger'
		ELSE '' END`, join
}

// RunLabels looks up a bounded set of already authorized runs, including
// attention links outside the current page. Deliveries may expire before runs.
func (s *Store) RunLabels(ctx context.Context, visible []runs.Summary) (map[string]RunLabel, error) {
	if len(visible) == 0 {
		return nil, nil
	}
	ids := make([]string, len(visible))
	var completed bool
	for i, r := range visible {
		ids[i] = r.ID
		completed = completed || r.EndedAt != 0
	}
	data, _ := json.Marshal(ids)
	keys := `SELECT value FROM json_each(?)`
	if s.pg {
		keys = `SELECT json_array_elements_text(CAST(? AS json))`
	}
	source, join := runSourceSQL(true)
	rows, err := s.readers.QueryContext(ctx, `SELECT a.run, `+source+`,
		coalesce((SELECT name FROM signals WHERE run=a.run AND closed=0 AND received IS NULL
			AND invocation IS NOT NULL ORDER BY ready,invocation LIMIT 1),'')
		FROM run_access a`+join+`
		WHERE a.run IN (`+keys+`)`, string(data))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	labels := make(map[string]RunLabel, len(ids))
	for rows.Next() {
		var id string
		var label RunLabel
		if err := rows.Scan(&id, &label.Source, &label.Signal); err != nil {
			return nil, err
		}
		labels[id] = label
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if completed {
		s.stepLabels(ctx, keys, string(data), labels)
	}
	return labels, nil
}

// The Insights projection is optional and can lag or be rebuilt. Omit step
// hints if unavailable; never reconstruct execution graphs on the read path.
func (s *Store) stepLabels(ctx context.Context, keys, ids string, labels map[string]RunLabel) {
	rows, err := s.readers.QueryContext(ctx, `SELECT run,value FROM execution_stats
		WHERE run IN (`+keys+`) AND length(value)<=1048576`, ids)
	if err != nil {
		return
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var raw sql.RawBytes
		var v struct {
			Steps map[string]struct{ Passed, Failed int }
		}
		if rows.Scan(&id, &raw) != nil || json.Unmarshal(raw, &v) != nil {
			continue
		}
		label := labels[id]
		for path, step := range v.Steps {
			label.Passed += step.Passed
			label.Failed += step.Failed
			if step.Failed > 0 {
				name := path[strings.LastIndexByte(path, '/')+1:]
				label.FailedStep = strings.ReplaceAll(strings.ReplaceAll(name, "~1", "/"), "~0", "~")
			}
		}
		if label.Failed != 1 {
			label.FailedStep = ""
		}
		labels[id] = label
	}
}

type OutcomeBucket struct {
	Passed   int `json:"passed"`
	Failed   int `json:"failed"`
	Canceled int `json:"canceled"`
}

// Outcomes counts top-level pipeline runs by their actual completion time,
// including failed launches. It doesn't load step projections or wait for
// the asynchronous Insights backfill.
func (s *Store) Outcomes(ctx context.Context, scope *runs.Scope, project string, from, to int64, buckets int) ([]OutcomeBucket, error) {
	where, args := s.overviewScope(scope, project)
	width := (to - from + int64(buckets) - 1) / int64(buckets)
	rows, err := s.readers.QueryContext(ctx, `SELECT (ended-:start)/CAST(:width AS BIGINT) AS bucket,
		count(*) FILTER (WHERE status='passed'), count(*) FILTER (WHERE status='failed'),
		count(*) FILTER (WHERE status='canceled')
		FROM run_endings JOIN pipeline_runs USING(run)
		WHERE status IN ('passed','failed','canceled') AND ended>=:start AND ended<:end`+where+`
		GROUP BY 1`, append(args, sql.Named("start", from), sql.Named("width", width), sql.Named("end", to))...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]OutcomeBucket, buckets)
	for rows.Next() {
		var index int
		var v OutcomeBucket
		if err := rows.Scan(&index, &v.Passed, &v.Failed, &v.Canceled); err != nil {
			return nil, err
		}
		result[index] = v
	}
	return result, rows.Err()
}

func (s *Store) RecentFailures(ctx context.Context, scope *runs.Scope, project string, now time.Time) ([]runs.Summary, error) {
	where, args := s.overviewScope(scope, project)
	rows, err := s.readers.QueryContext(ctx, `SELECT run,project,pipeline,ended
		FROM run_endings JOIN pipeline_runs USING(run)
		WHERE status='failed' AND ended>=:since AND ended<=:now`+where+`
		ORDER BY ended DESC,run DESC LIMIT 3`, append(args, sql.Named("since", now.Add(-24*time.Hour).UnixMicro()),
		sql.Named("now", now.UnixMicro()))...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []runs.Summary
	for rows.Next() {
		r := runs.Summary{Status: "failed"}
		if err := rows.Scan(&r.ID, &r.Project, &r.Pipeline, &r.EndedAt); err != nil {
			return nil, err
		}
		list = append(list, r)
	}
	return list, rows.Err()
}
