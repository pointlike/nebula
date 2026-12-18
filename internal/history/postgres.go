package history

import (
	"context"
	"database/sql"
	"strings"

	"nebula/internal/groupcommit"
	"nebula/internal/postgres"
	"nebula/internal/runs"
)

func openPostgres(ctx context.Context, path string) (*Store, error) {
	db, err := postgres.DB(path, false)
	if err != nil {
		return nil, err
	}
	if _, err := db.ExecContext(ctx, postgresSchema()); err != nil {
		db.Close()
		return nil, err
	}
	readers, err := postgres.DB(path, true)
	if err != nil {
		db.Close()
		return nil, err
	}
	return &Store{
		db: db, readers: readers, path: path, pg: true,
		appends: groupcommit.New[appendRequest](64),
	}, nil
}

// The journal stays bytea. Only the indexed start time and the projection
// sweep tolerate malformed JSON, so one bad run cannot block other histories.
const postgresStarted = `CAST(history_event(body)->>'at' AS BIGINT)`

const postgresJournal = `
CREATE TABLE IF NOT EXISTS logs (
	seq BIGSERIAL PRIMARY KEY, run TEXT NOT NULL, body BYTEA NOT NULL
);
CREATE INDEX IF NOT EXISTS run_logs ON logs(run, seq);
INSERT INTO storage_identity(singleton,id) VALUES(1,replace(gen_random_uuid()::text,'-',''))
	ON CONFLICT DO NOTHING;

CREATE OR REPLACE FUNCTION retire_access() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
	DELETE FROM run_access WHERE run=NEW.run;
	DELETE FROM run_exports WHERE run=NEW.run;
	RETURN NULL;
END; $$;
CREATE OR REPLACE TRIGGER retire_access AFTER INSERT ON retired_runs
	FOR EACH ROW EXECUTE FUNCTION retire_access();

CREATE OR REPLACE VIEW event_headers AS
	SELECT run, seq, event->>'kind' AS kind,
		CAST(event->>'at' AS BIGINT) AS event_at,
		event#>>'{invocations,0,name}' AS root_name,
		event->'failure' IS NOT NULL AS failed,
		CAST(event->>'wakeAt' AS BIGINT) AS wake_at
	FROM (SELECT run, seq, CAST(convert_from(body,'UTF8') AS json) AS event FROM events) e;

CREATE OR REPLACE FUNCTION history_event(body BYTEA) RETURNS json
LANGUAGE plpgsql IMMUTABLE STRICT AS $$
BEGIN
	RETURN CAST(convert_from(body,'UTF8') AS json);
EXCEPTION WHEN data_exception THEN
	RETURN NULL;
END; $$;
CREATE INDEX IF NOT EXISTS run_time ON events((` + postgresStarted + `),run COLLATE "C") WHERE seq=1;
CREATE INDEX IF NOT EXISTS launch_time ON launch_failures(accepted,run COLLATE "C");
CREATE INDEX IF NOT EXISTS pipeline_scope ON pipeline_runs(project,pipeline);

CREATE TABLE IF NOT EXISTS history_revision (
	singleton BOOLEAN PRIMARY KEY CHECK(singleton), version BIGINT NOT NULL
);
INSERT INTO history_revision VALUES(TRUE,0) ON CONFLICT DO NOTHING;
CREATE OR REPLACE FUNCTION history_changed() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
	UPDATE history_revision SET version=txid_current() WHERE version<>txid_current();
	RETURN NULL;
END; $$;`

func postgresSchema() string {
	const signals = signalColumns + `
	ready INTEGER GENERATED ALWAYS AS (CASE WHEN received<deadline THEN greatest(registered,received) ELSE deadline END) STORED` + signalIndexes
	var ddl strings.Builder
	ddl.WriteString(postgres.DDL(journalSchema + signals + childSchema + objectSchema + runSchema))
	ddl.WriteString(postgresJournal)
	// Publish a change only on commit, once per transaction, including
	// concurrent adapters and retirement. Analytics writes stay invisible.
	for _, table := range []string{"events", "pipeline_runs", "launch_failures", "activity", "logs", "signals", "child_runs", "retired_runs"} {
		ddl.WriteString(`
CREATE OR REPLACE TRIGGER history_changed AFTER INSERT OR UPDATE OR DELETE ON ` + table + `
	FOR EACH ROW EXECUTE FUNCTION history_changed();`)
	}
	return ddl.String()
}

// Collect handles Unicode search (independent of database locale) and tracks
// heartbeat expiry even for rows excluded by an interrupted-status filter.
// Fetch bounded keyset pages in one snapshot: closing lib/pq rows early
// would still drain the entire history before returning the connection.
func (s *Store) scanFiltered(ctx context.Context, q runs.PageQuery, deliveries bool, visit func(runs.Summary) bool) error {
	tx, err := s.readers.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	const batch = 256
	q.Search, q.Status, q.Limit = "", "", batch-1 // pageSQL asks for one extra row.
	for {
		query, args := s.pageSQL(q, deliveries)
		rows, err := tx.QueryContext(ctx, query, args...)
		if err != nil {
			return err
		}
		var next *runs.Cursor
		var n int
		err = scanSummaries(rows, func(run runs.Summary) bool {
			if !visit(run) {
				return false
			}
			n++
			if n == batch {
				next = &runs.Cursor{StartedAt: run.StartedAt, ID: run.ID}
			}
			return true
		})
		if err != nil || next == nil {
			return err
		}
		q.Before = next
	}
}
