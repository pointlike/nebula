package trigger

// Configurations and project code are immutable and shared across deliveries.
// The hot indexes contain only active timers and outstanding work, respectively.
const schema = `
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
CREATE TABLE IF NOT EXISTS trigger_deliveries (
	id TEXT NOT NULL UNIQUE, trigger_id TEXT NOT NULL, version INTEGER NOT NULL,
	project TEXT NOT NULL, config TEXT NOT NULL, revision TEXT NOT NULL,
	received INTEGER NOT NULL, scheduled INTEGER NOT NULL DEFAULT 0,
	dedupe TEXT NOT NULL, duplicates INTEGER NOT NULL DEFAULT 0,
	status TEXT NOT NULL DEFAULT 'pending', payload BLOB,
	run TEXT NOT NULL DEFAULT '', error TEXT NOT NULL DEFAULT '',
	UNIQUE(trigger_id,dedupe)
);
CREATE INDEX IF NOT EXISTS trigger_pending ON trigger_deliveries(received) WHERE status='pending';
CREATE INDEX IF NOT EXISTS trigger_recent ON trigger_deliveries(trigger_id,received DESC);
CREATE INDEX IF NOT EXISTS trigger_expiry ON trigger_deliveries(received) WHERE status<>'pending';
CREATE INDEX IF NOT EXISTS delivery_config ON trigger_deliveries(config);

-- Match and pin downstream requests in the terminal event's own transaction.
-- A crash, pause, edit or republish after this point cannot change the match.
CREATE TRIGGER IF NOT EXISTS trigger_completion AFTER INSERT ON run_endings BEGIN
	INSERT INTO trigger_deliveries(id,trigger_id,version,project,config,revision,received,dedupe,payload)
	SELECT 'evt_'||lower(hex(randomblob(16))),t.id,t.version,t.project,t.config,
		coalesce(nullif(t.revision,''),p.current),NEW.ended,'run:'||r.run,
		CAST(json_object('run',json_object('id',r.run,'project',r.project,'pipeline',r.pipeline,
			'revision',r.revision,'status',NEW.status)) AS BLOB)
	FROM pipeline_runs r JOIN triggers t ON t.project=r.project AND t.source=r.pipeline
	JOIN pipelines p ON p.project=t.project AND p.pipeline=t.pipeline
	WHERE r.run=NEW.run AND t.paused=0 AND t.source<>'';
END;
CREATE TRIGGER IF NOT EXISTS trigger_failed_start AFTER INSERT ON launch_failures BEGIN
	INSERT INTO run_endings(run,status,ended) VALUES(NEW.run,'failed',NEW.ended);
END;`
