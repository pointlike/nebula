package trigger

const postgresDeliveryID = `'evt_'||replace(gen_random_uuid()::text,'-','')`

const postgresTriggers = `
CREATE INDEX IF NOT EXISTS trigger_pending ON trigger_deliveries(received,rowid) WHERE status='pending';
CREATE INDEX IF NOT EXISTS trigger_recent ON trigger_deliveries(trigger_id,received DESC,rowid DESC);
CREATE INDEX IF NOT EXISTS completion_from ON trigger_deliveries(dedupe,run) WHERE status='submitted' AND dedupe LIKE 'run:%';
CREATE INDEX IF NOT EXISTS completion_to ON trigger_deliveries(run,dedupe) WHERE status='submitted' AND dedupe LIKE 'run:%';

CREATE OR REPLACE FUNCTION settle_source_route() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN` + settleRoute + `
	RETURN NULL;
END; $$;
CREATE OR REPLACE TRIGGER settle_source_route AFTER UPDATE OF status ON trigger_deliveries
FOR EACH ROW WHEN (OLD.status='pending' AND NEW.status<>'pending' AND OLD.dedupe LIKE 'source:%')
EXECUTE FUNCTION settle_source_route();

CREATE OR REPLACE FUNCTION settle_source_event() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN` + settleEvent + `
	RETURN NULL;
END; $$;
CREATE OR REPLACE TRIGGER settle_source_event AFTER UPDATE OF remaining ON source_events
FOR EACH ROW WHEN (NEW.remaining=0) EXECUTE FUNCTION settle_source_event();

CREATE OR REPLACE FUNCTION expire_source_route() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
	DELETE FROM source_routes WHERE delivery=OLD.id;
	RETURN NULL;
END; $$;
CREATE OR REPLACE TRIGGER expire_source_route AFTER DELETE ON trigger_deliveries
FOR EACH ROW WHEN (OLD.dedupe LIKE 'source:%') EXECUTE FUNCTION expire_source_route();

CREATE OR REPLACE FUNCTION trigger_completion() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
	INSERT INTO trigger_deliveries(id,trigger_id,version,project,config,revision,received,dedupe,payload)
	SELECT ` + postgresDeliveryID + `,t.id,t.version,t.project,t.config,
		coalesce(nullif(t.revision,''),p.current),NEW.ended,'run:'||r.run,
		convert_to(json_build_object('run',json_build_object('id',r.run,'project',r.project,'pipeline',r.pipeline,
			'revision',r.revision,'status',NEW.status))::text,'UTF8')` + completions + `
	RETURN NULL;
END; $$;
CREATE OR REPLACE TRIGGER trigger_completion AFTER INSERT ON run_endings
FOR EACH ROW EXECUTE FUNCTION trigger_completion();

CREATE OR REPLACE FUNCTION trigger_failed_start() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
	INSERT INTO run_endings(run,status,ended)
	SELECT NEW.run,'failed',NEW.ended WHERE NOT EXISTS (SELECT 1 FROM child_runs WHERE child=NEW.run)
		AND NOT EXISTS (SELECT 1 FROM run_attempts WHERE run=NEW.run AND diagnostic=1);
	RETURN NULL;
END; $$;
CREATE OR REPLACE TRIGGER trigger_failed_start AFTER INSERT ON launch_failures
FOR EACH ROW EXECUTE FUNCTION trigger_failed_start();`
