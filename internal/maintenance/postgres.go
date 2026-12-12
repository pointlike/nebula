package maintenance

// Keep the journal as BYTEA. Decode only the last event per run, and only
// look at earlier bodies for remote receipts and uncertain outcomes. As on
// SQLite, a launch failure is a separate terminal only without a journal.
const postgresTerminals = `
	INSERT INTO prune_terminals(run,seq,ended,project,pipeline)
	SELECT e.run,tail.seq,(tail.event->>'at')::bigint,p.project,p.pipeline
	FROM events e
	JOIN LATERAL (
		SELECT seq,history_event(body) AS event
		FROM events WHERE run=e.run ORDER BY seq DESC LIMIT 1
	) tail ON true
	LEFT JOIN pipeline_runs p ON p.run=e.run
	WHERE e.seq=1 AND e.run>?1 AND e.run<=?2
	AND tail.event->>'kind' IN ('finished','canceled')
	AND (tail.event->'at')::text ~ '^[1-9][0-9]*$'
	UNION ALL
	SELECT f.run,0,f.ended,p.project,p.pipeline FROM launch_failures f
	LEFT JOIN pipeline_runs p ON p.run=f.run
	WHERE f.run>?1 AND f.run<=?2 AND f.ended>0
	AND NOT EXISTS (SELECT 1 FROM events WHERE run=f.run)`

// Match the exact numeric invocation and attempt, never a string, a
// replacement attempt, or an interruption without a committed outcome.
const postgresReceipts = `
	INSERT INTO prune_receipts(token)
	SELECT l.token FROM prune_plan p
	JOIN events e ON e.run=p.run
	CROSS JOIN LATERAL json_array_elements(convert_from(e.body,'UTF8')::json->'results') AS r(result)
	JOIN leases l ON l.run=p.run AND l.invocation::text=(r.result->'invocation')::text
		AND l.attempt::text=(r.result->'attempt')::text
	WHERE p.run>?1 AND p.run<=?2 AND l.attempt>0
	AND coalesce(r.result->'failure'->>'kind','') NOT IN ('indeterminate','interrupted')`

const postgresSafeOutcome = `NOT EXISTS (SELECT 1 FROM events e WHERE e.run=p.run
	AND position('"indeterminate"'::bytea IN e.body)>0 AND (
		convert_from(e.body,'UTF8')::json->'issue'->>'kind'='indeterminate'
		OR EXISTS (SELECT 1 FROM json_array_elements(convert_from(e.body,'UTF8')::json->'results') AS r(result)
			WHERE r.result->'failure'->>'kind'='indeterminate')))`
