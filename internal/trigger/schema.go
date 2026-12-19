package trigger

import "nebula/internal/postgres"

// Configurations and project code are immutable and shared across deliveries.
// The hot indexes contain only active timers and outstanding work, respectively.
func schema(pg bool) string {
	// SQLite's implicit rowid breaks ties for simultaneous deliveries. Use
	// a persistent sequence on PostgreSQL, including for multi-row fan-out.
	rowID := ""
	if pg {
		rowID = "rowid BIGSERIAL PRIMARY KEY,"
	}
	tables := `
CREATE TABLE IF NOT EXISTS trigger_programs (
	hash TEXT PRIMARY KEY, code BLOB NOT NULL
) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS trigger_configs (
	hash TEXT PRIMARY KEY, spec BLOB NOT NULL, program TEXT NOT NULL
) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS triggers (
	id TEXT PRIMARY KEY, project TEXT NOT NULL, name TEXT NOT NULL, owner TEXT NOT NULL,
	version INTEGER NOT NULL, paused INTEGER NOT NULL, next_at INTEGER NOT NULL,
	config TEXT NOT NULL, pipeline TEXT NOT NULL, revision TEXT NOT NULL, source TEXT NOT NULL,
	UNIQUE(project,name)
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS trigger_due ON triggers(next_at) WHERE next_at>0;
CREATE INDEX IF NOT EXISTS trigger_source ON triggers(project,source) WHERE source<>'';
CREATE INDEX IF NOT EXISTS trigger_config ON triggers(config);
CREATE TABLE IF NOT EXISTS trigger_deliveries (` + rowID + `
	id TEXT NOT NULL UNIQUE, trigger_id TEXT NOT NULL, version INTEGER NOT NULL,
	project TEXT NOT NULL, config TEXT NOT NULL, revision TEXT NOT NULL,
	received INTEGER NOT NULL, scheduled INTEGER NOT NULL DEFAULT 0,
	dedupe TEXT NOT NULL, duplicates INTEGER NOT NULL DEFAULT 0,
	status TEXT NOT NULL DEFAULT 'pending', payload BLOB,
	run TEXT NOT NULL DEFAULT '', error TEXT NOT NULL DEFAULT '',
	UNIQUE(trigger_id,dedupe)
);
CREATE INDEX IF NOT EXISTS pending_completion ON trigger_deliveries(dedupe) WHERE status='pending';
CREATE INDEX IF NOT EXISTS pending_run ON trigger_deliveries(run) WHERE status='pending' AND run<>'';
CREATE INDEX IF NOT EXISTS trigger_expiry ON trigger_deliveries(received) WHERE status<>'pending';
CREATE INDEX IF NOT EXISTS delivery_config ON trigger_deliveries(config);
CREATE INDEX IF NOT EXISTS delivery_activity ON trigger_deliveries(received DESC,id,status);

-- A source has a stable address across publications. Its immutable definition
-- shares the configuration and compiled project storage used by triggers.
CREATE TABLE IF NOT EXISTS event_sources (
	id TEXT PRIMARY KEY, project TEXT NOT NULL, name TEXT NOT NULL, config TEXT NOT NULL,
	version INTEGER NOT NULL, paused INTEGER NOT NULL DEFAULT 0,
	pending INTEGER NOT NULL DEFAULT 0, pending_bytes INTEGER NOT NULL DEFAULT 0,
	last_received INTEGER NOT NULL DEFAULT 0, UNIQUE(project,name)
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS source_config ON event_sources(config);
CREATE TABLE IF NOT EXISTS source_subscriptions (
	trigger_id TEXT PRIMARY KEY, source_id TEXT NOT NULL, event TEXT NOT NULL, retain INTEGER NOT NULL
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS source_event_type ON source_subscriptions(source_id,event);
CREATE TABLE IF NOT EXISTS source_events (
	receipt TEXT PRIMARY KEY, source_id TEXT NOT NULL, event_id TEXT NOT NULL, digest TEXT NOT NULL,
	config TEXT NOT NULL, version INTEGER NOT NULL, received INTEGER NOT NULL,
	type TEXT NOT NULL, duplicates INTEGER NOT NULL DEFAULT 0, remaining INTEGER NOT NULL,
	retain INTEGER NOT NULL, bytes INTEGER NOT NULL, payload BLOB,
	UNIQUE(source_id,event_id)
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS source_recent ON source_events(source_id,received DESC);
CREATE INDEX IF NOT EXISTS event_config ON source_events(config);
CREATE INDEX IF NOT EXISTS event_activity ON source_events(received DESC,receipt);
CREATE INDEX IF NOT EXISTS event_expiry ON source_events(received) WHERE remaining=0;
CREATE TABLE IF NOT EXISTS source_routes (
	delivery TEXT PRIMARY KEY, receipt TEXT NOT NULL, trigger_id TEXT NOT NULL, retain INTEGER NOT NULL
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS route_receipt ON source_routes(receipt);`
	if pg {
		return postgres.DDL(tables) + postgresTriggers
	}
	return tables + sqliteTriggers
}

// Completion, filtering and removal all settle through the same status write.
// Charge one pending event regardless of fan-out and release its payload only
// when the last consumer finishes. Keep the receipt and digest for retries.
const settleRoute = `
	UPDATE source_events SET remaining=remaining-1,
		payload=CASE WHEN remaining>1 OR retain=1 THEN payload END
		WHERE receipt=(SELECT receipt FROM source_routes WHERE delivery=NEW.id);`
const settleEvent = `
	UPDATE event_sources SET pending=pending-1,pending_bytes=pending_bytes-NEW.bytes WHERE id=NEW.source_id;`

// Match and pin downstream requests in the terminal event's own transaction.
// A crash, pause, edit or republish after this point cannot change the match.
const completions = `
	FROM pipeline_runs r JOIN triggers t ON t.project=r.project AND t.source=r.pipeline
	JOIN pipelines p ON p.project=t.project AND p.pipeline=t.pipeline
	WHERE r.run=NEW.run AND t.paused=0 AND t.source<>'';`

const sqliteTriggers = `
CREATE INDEX IF NOT EXISTS trigger_pending ON trigger_deliveries(received) WHERE status='pending';
CREATE INDEX IF NOT EXISTS trigger_recent ON trigger_deliveries(trigger_id,received DESC);
CREATE INDEX IF NOT EXISTS completion_from ON trigger_deliveries(dedupe,run) WHERE status='submitted' AND dedupe GLOB 'run:*';
CREATE INDEX IF NOT EXISTS completion_to ON trigger_deliveries(run,dedupe) WHERE status='submitted' AND dedupe GLOB 'run:*';

CREATE TRIGGER IF NOT EXISTS settle_source_route AFTER UPDATE OF status ON trigger_deliveries
WHEN OLD.status='pending' AND NEW.status<>'pending' AND OLD.dedupe GLOB 'source:*' BEGIN` + settleRoute + `
END;
CREATE TRIGGER IF NOT EXISTS settle_source_event AFTER UPDATE OF remaining ON source_events
WHEN NEW.remaining=0 BEGIN` + settleEvent + `
END;
CREATE TRIGGER IF NOT EXISTS expire_source_route AFTER DELETE ON trigger_deliveries
WHEN OLD.dedupe GLOB 'source:*' BEGIN
	DELETE FROM source_routes WHERE delivery=OLD.id;
END;

CREATE TRIGGER IF NOT EXISTS trigger_completion AFTER INSERT ON run_endings BEGIN
	INSERT INTO trigger_deliveries(id,trigger_id,version,project,config,revision,received,dedupe,payload)
	SELECT 'evt_'||lower(hex(randomblob(16))),t.id,t.version,t.project,t.config,
		coalesce(nullif(t.revision,''),p.current),NEW.ended,'run:'||r.run,
		CAST(json_object('run',json_object('id',r.run,'project',r.project,'pipeline',r.pipeline,
			'revision',r.revision,'status',NEW.status)) AS BLOB)` + completions + `
END;
-- Replace the original trigger on existing databases as well.
SAVEPOINT upgrade_failed_start;
DROP TRIGGER IF EXISTS trigger_failed_start;
CREATE TRIGGER IF NOT EXISTS trigger_failed_start_v2 AFTER INSERT ON launch_failures
WHEN NOT EXISTS (SELECT 1 FROM child_runs WHERE child=NEW.run)
	AND NOT EXISTS (SELECT 1 FROM run_attempts WHERE run=NEW.run AND diagnostic=1) BEGIN
	INSERT INTO run_endings(run,status,ended) VALUES(NEW.run,'failed',NEW.ended);
END;
RELEASE upgrade_failed_start;`
