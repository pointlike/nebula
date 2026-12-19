package cluster

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"path/filepath"
	"time"

	"nebula/internal/access"
	"nebula/internal/catalog"
	"nebula/internal/engine"
	"nebula/internal/groupcommit"
	"nebula/internal/postgres"
)

// The journal remains authoritative. This small, private index binds opaque
// tokens to their durable attempt identities for acknowledgement recovery.
type Ledger struct {
	db              *sql.DB
	readers         *sql.DB
	Catalog         *catalog.Store
	Access          *access.Service
	OnLaunchFailure func(string)

	inserts groupcommit.Writer[leaseInsert]
}

func openLedgerDB(path string, readOnly bool) (*sql.DB, error) {
	if postgres.IsPath(path) {
		return postgres.DB(path, readOnly)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	uri := url.URL{Scheme: "file", Path: filepath.ToSlash(abs)}
	if readOnly {
		return sql.Open("sqlite", uri.String()+"?mode=ro&_pragma=busy_timeout(5000)")
	}
	// All ledger transactions write. Claim the writer before reading so
	// concurrent journal commits cannot invalidate a read-then-write snapshot.
	return sql.Open("sqlite", uri.String()+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(FULL)&_txlock=immediate")
}

func OpenLedger(ctx context.Context, path string) (*Ledger, error) {
	db, err := openLedgerDB(path, false)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	schema := `CREATE TABLE IF NOT EXISTS leases(
  token TEXT PRIMARY KEY, generation TEXT NOT NULL, expires INTEGER NOT NULL, agent TEXT NOT NULL, run TEXT NOT NULL,
  invocation INTEGER NOT NULL, attempt INTEGER NOT NULL,
  input_digest TEXT NOT NULL DEFAULT '', upload INTEGER NOT NULL DEFAULT 0 CHECK(upload IN (0,1)),
  UNIQUE(run,invocation,attempt)
 ) WITHOUT ROWID;
 CREATE TABLE IF NOT EXISTS retired_receipts(token TEXT PRIMARY KEY,agent TEXT NOT NULL) WITHOUT ROWID;
 CREATE TABLE IF NOT EXISTS renewals(generation TEXT PRIMARY KEY,expires INTEGER NOT NULL) WITHOUT ROWID;
 CREATE TABLE IF NOT EXISTS holds(kind TEXT NOT NULL,name TEXT NOT NULL, PRIMARY KEY(kind,name)) WITHOUT ROWID;
 CREATE TABLE IF NOT EXISTS fleet_agents(name TEXT PRIMARY KEY,changed INTEGER NOT NULL,info BLOB NOT NULL) WITHOUT ROWID;
 CREATE TABLE IF NOT EXISTS fleet_rollout(id INTEGER PRIMARY KEY CHECK(id=1),data BLOB NOT NULL);
 CREATE TABLE IF NOT EXISTS run_policies(
  run TEXT PRIMARY KEY REFERENCES run_access(run) ON DELETE CASCADE, policy BLOB NOT NULL
 ) WITHOUT ROWID;
 CREATE TABLE IF NOT EXISTS run_configurations(
  run TEXT PRIMARY KEY REFERENCES run_access(run) ON DELETE CASCADE, configuration BLOB NOT NULL
 ) WITHOUT ROWID;
 CREATE TABLE IF NOT EXISTS submissions(
  run TEXT PRIMARY KEY, profile TEXT NOT NULL, payload BLOB NOT NULL, priority TEXT NOT NULL,
  created INTEGER NOT NULL
 ) WITHOUT ROWID;`
	if postgres.IsDB(db) {
		schema = postgres.DDL(schema)
	} else {
		// SQLite maintenance connections don't enable foreign keys.
		schema += `CREATE TRIGGER IF NOT EXISTS retire_run_policy AFTER DELETE ON run_access
			BEGIN DELETE FROM run_policies WHERE run=OLD.run; END;
			CREATE TRIGGER IF NOT EXISTS retire_run_configuration AFTER DELETE ON run_access
			BEGIN DELETE FROM run_configurations WHERE run=OLD.run; END;`
	}
	_, err = db.ExecContext(ctx, schema)
	if err != nil {
		db.Close()
		return nil, err
	}
	pipelines, err := catalog.Open(ctx, db)
	if err != nil {
		db.Close()
		return nil, err
	}
	// Browsing history and checking credentials must not queue behind
	// (or occupy) the single lease writer.
	readers, err := openLedgerDB(path, true)
	if err != nil {
		db.Close()
		return nil, err
	}
	readers.SetMaxOpenConns(2)
	pipelines.Triggers.SetReaders(readers)
	auth, err := access.Open(ctx, db, readers)
	if err != nil {
		readers.Close()
		db.Close()
		return nil, err
	}
	return &Ledger{
		db: db, readers: readers, Catalog: pipelines, Access: auth,
		inserts: groupcommit.New[leaseInsert](128),
	}, nil
}
func (l *Ledger) Close() error { return errors.Join(l.readers.Close(), l.db.Close()) }

// Management shares the coordinator's term-fenced databases. Readers must
// not consume the single writer needed for leases and admission.
func (l *Ledger) AdminDB() *sql.DB     { return l.db }
func (l *Ledger) AdminReader() *sql.DB { return l.readers }

// A successor can have a different wall clock. Store PostgreSQL deadlines
// in the primary's time domain, just like leadership itself.
const pgNow = `(extract(epoch FROM statement_timestamp())*1000000)::bigint`

func insertLease(pg bool) string {
	const insert = `INSERT INTO leases(token,generation,expires,agent,run,invocation,attempt,input_digest,upload)
		SELECT ?1,?2,`
	const args = `?3,?4,?5,?6,?7,?8,?9 WHERE NOT EXISTS (SELECT 1 FROM retired_runs WHERE run=?5)
		AND NOT EXISTS (SELECT 1 FROM retired_receipts WHERE token=?1)`
	if pg {
		return insert + pgNow + `+` + args
	}
	return insert + args
}

func deadlineArg(pg bool) int64 {
	if pg {
		return lease.Microseconds()
	}
	return time.Now().Add(lease).UnixMicro()
}

type leaseInsert struct {
	ctx                        context.Context
	id, generation, agent, run string
	invocation                 engine.ID
	attempt                    int
	inputDigest                string
	upload                     bool
}

func (r *leaseInsert) args(pg bool) []any {
	return []any{r.id, r.generation, deadlineArg(pg), r.agent, r.run, r.invocation, max(1, r.attempt), r.inputDigest, r.upload}
}

func (r *leaseInsert) write(db *sql.DB) error {
	pg := postgres.IsDB(db)
	return leaseInserted(db.ExecContext(r.ctx, insertLease(pg), r.args(pg)...))
}

func leaseInserted(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n != 1 {
		return errors.New("lease was not inserted")
	}
	return err
}

func (l *Ledger) authorize(ctx context.Context, id, generation string, a engine.Assignment) error {
	return l.authorizeGrant(ctx, id, generation, a, grantArchives(a.Handler, a.Input))
}

// Persist the exact grant that the hub installs on start. Command previews
// are optional, and neither private inputs nor upload state belong here.
func (l *Ledger) authorizeGrant(ctx context.Context, id, generation string, a engine.Assignment, grant archiveGrant) error {
	r := leaseInsert{
		ctx: ctx, id: id, generation: generation,
		agent: a.Agent, run: a.Run, invocation: a.Invocation, attempt: a.Attempt,
		inputDigest: grant.input, upload: grant.upload,
	}
	var err error
	if l.inserts.TryLock() {
		defer l.inserts.Unlock()
		err = r.write(l.db)
	} else {
		err = l.inserts.Join(ctx, r, len(id)+len(generation)+len(a.Agent)+len(a.Run)+len(r.inputDigest), l.commitLeases)
	}
	if err != nil {
		return err
	}
	// Cancellation during a shared commit must not release a start.
	return ctx.Err()
}

func (l *Ledger) commitLeases(group []*groupcommit.Request[leaseInsert]) error {
	if len(group) == 1 {
		return group[0].Value.write(l.db)
	}
	// No individual cancellation can interrupt another attempt's insert.
	tx, err := l.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	pg := postgres.IsDB(l.db)
	stmt, err := tx.Prepare(insertLease(pg))
	if err != nil {
		return err
	}
	for _, r := range group {
		if r.Err = r.Value.ctx.Err(); r.Err != nil {
			continue
		}
		if r.Err = leaseInserted(stmt.Exec(r.Value.args(pg)...)); r.Err != nil {
			// A rejected row need not fail its neighbors. Fall back only
			// after a confirmed rollback, never after a commit error.
			if tx.Rollback() != nil {
				return r.Err
			}
			for _, other := range group {
				if other.Err == nil {
					other.Err = other.Value.write(l.db)
				}
			}
			return nil
		}
	}
	return tx.Commit()
}

func (l *Ledger) acknowledged(ctx context.Context, agent, token string, h engine.History) bool {
	if h == nil {
		return false
	}
	// Pruning can also win between the lease lookup and the journal read.
	retired := func() bool {
		return l.db.QueryRowContext(ctx, `SELECT 1 FROM retired_receipts WHERE agent=? AND token=?`, agent, token).Scan(new(int)) == nil
	}
	var run string
	var id engine.ID
	var attempt int
	if err := l.db.QueryRowContext(ctx, `SELECT run,invocation,attempt FROM leases WHERE agent=? AND token=?`, agent, token).Scan(&run, &id, &attempt); err != nil {
		return errors.Is(err, sql.ErrNoRows) && retired()
	}
	events, err := h.Load(ctx, run)
	if err != nil || len(events) == 0 {
		return retired()
	}
	for _, e := range events {
		for _, r := range e.Results {
			if r.Invocation == id && r.Attempt == attempt {
				// A scheduled replacement is not evidence for the old token.
				return r.Acknowledgeable()
			}
		}
	}
	return false
}

// A submit is accepted only once. Interrupted orchestration can reconstruct
// its exact source closure and input without trusting grants from the client.
func (l *Ledger) Submit(ctx context.Context, run, profile string, data []byte, priority string, launch *catalog.Launch) error {
	return l.SubmitAs(ctx, run, profile, data, priority, launch, access.Run{Actor: access.Admin, RunAs: access.Admin, Origin: "internal"}, nil)
}

func (l *Ledger) SubmitAs(ctx context.Context, run, profile string, data []byte, priority string, launch *catalog.Launch, who access.Run, rerun *engine.Rerun) error {
	return l.Admit(ctx, Admission{ID: run, Profile: profile, Data: data, Priority: priority, Launch: launch, Who: who, Rerun: rerun})
}

// Admission is a coordinator decision, never a client wire format.
type Admission struct {
	ID, Profile, Priority, Parent string
	Data                          []byte
	Launch                        *catalog.Launch
	Who                           access.Run
	Rerun                         *engine.Rerun
	Configuration                 *catalog.Configuration
}

func (l *Ledger) Admit(ctx context.Context, a Admission) error {
	run, profile, parent, rerun := a.ID, a.Profile, a.Parent, a.Rerun
	if engine.IsChildID(run) != (parent != "") {
		return errors.New("child run IDs are reserved")
	}
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO submissions(run,profile,payload,priority,created)
 SELECT ?1,?2,?3,?4,?5 WHERE NOT EXISTS (SELECT 1 FROM events WHERE run=?1)
 AND NOT EXISTS (SELECT 1 FROM pipeline_runs WHERE run=?1)
 AND NOT EXISTS (SELECT 1 FROM retired_runs WHERE run=?1)`, run, profile, a.Data, a.Priority, time.Now().UnixMicro())
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errors.New("run ID already exists")
	}
	if rerun != nil {
		// Pin the source before acknowledging admission. Retention could have
		// retired it since planning, and a crash can precede Started.
		diagnostic := 0
		if rerun.Only {
			diagnostic = 1
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO run_attempts(run,root,source,diagnostic)
			SELECT ?1,?2,?3,?4 WHERE EXISTS (SELECT 1 FROM events WHERE run=?3 AND seq=1)`,
			run, rerun.Root, rerun.Source, diagnostic)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return engine.ErrConflict
		}
	}
	if parent != "" {
		if err := recordChild(ctx, tx, parent, run, profile, a.Who); err != nil {
			return err
		}
	} else if a.Launch != nil {
		if err := a.Launch.Record(ctx, tx, run); err != nil {
			return err
		}
	}
	if err := a.Who.Record(ctx, tx, run); err != nil {
		return err
	}
	if a.Configuration != nil {
		data, err := json.Marshal(a.Configuration)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO run_configurations(run,configuration) VALUES(?,?)`, run, data); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (l *Ledger) Configuration(ctx context.Context, id string) (catalog.Configuration, error) {
	var data []byte
	var cfg catalog.Configuration
	err := l.readers.QueryRowContext(ctx, `SELECT configuration FROM run_configurations WHERE run=?`, id).Scan(&data)
	if err == nil {
		err = json.Unmarshal(data, &cfg)
	}
	return cfg, err
}
func (l *Ledger) Priority(ctx context.Context, id, priority string) error {
	_, err := l.db.ExecContext(ctx, `UPDATE submissions SET priority=? WHERE run=?`, priority, id)
	return err
}

// RecordPolicy saves the root's resolved defaults before its first dispatch.
// On restart the VM can rediscover them, but cannot replace the original.
func (l *Ledger) RecordPolicy(ctx context.Context, id string, policy engine.RunPolicy) error {
	data, err := json.Marshal(policy)
	if err != nil {
		return err
	}
	_, err = l.db.ExecContext(ctx, `INSERT OR IGNORE INTO run_policies(run,policy) VALUES(?,?)`, id, data)
	return err
}

func (l *Ledger) RunPolicy(ctx context.Context, id string) (*engine.RunPolicy, error) {
	var data []byte
	err := l.readers.QueryRowContext(ctx, `SELECT policy FROM run_policies WHERE run=?`, id).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		// The launch already contains all non-default scheduling settings.
		return &engine.RunPolicy{}, nil
	}
	if err != nil {
		return nil, err
	}
	var policy engine.RunPolicy
	if err := json.Unmarshal(data, &policy); err != nil {
		return nil, err
	}
	return &policy, nil
}

func (l *Ledger) Forget(ctx context.Context, id string) error {
	_, err := l.db.ExecContext(ctx, "DELETE FROM submissions WHERE run=?", id)
	return err
}

// A timeout or initialization error can precede the first engine commit.
// Retire the submission and expose the failure in the same transaction.
func (l *Ledger) Fail(ctx context.Context, id string, cause error) error {
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	message := "Pipeline initialization failed. See the coordinator log."
	if errors.Is(cause, context.DeadlineExceeded) {
		message = "Execution timed out before the pipeline started."
	} else if errors.Is(cause, context.Canceled) {
		message = "Execution was canceled before the pipeline started."
	}
	insert, err := tx.ExecContext(ctx, `INSERT INTO launch_failures(run,accepted,ended,message)
		SELECT run,created,?,? FROM submissions JOIN pipeline_runs USING(run)
		WHERE run=? AND NOT EXISTS (SELECT 1 FROM events WHERE run=?)`, time.Now().UnixMicro(), message, id, id)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM submissions WHERE run=?", id); err != nil {
		return err
	}
	// A raw submission that never started has no retained launch failure.
	// Discard its provisional access and source pin together.
	for _, table := range []string{"run_access", "run_attempts"} {
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE run=?1 AND NOT EXISTS (SELECT 1 FROM pipeline_runs WHERE run=?1)
		 AND NOT EXISTS (SELECT 1 FROM events WHERE run=?1)`, id); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if n, _ := insert.RowsAffected(); n > 0 && l.OnLaunchFailure != nil {
		l.OnLaunchFailure(id)
	}
	return nil
}

type Saved struct {
	ID, Priority, Kind string
	Data               []byte
}

func (l *Ledger) eventKind() string {
	if postgres.IsDB(l.db) {
		return `convert_from(body,'UTF8')::json->>'kind'`
	}
	return `json_extract(CAST(body AS TEXT),'$.kind')`
}

// Interrupted reads a single retained submission. Re-check the operator's
// observed prefix under coordinator admission; never claim a durable timer.
func (l *Ledger) Interrupted(ctx context.Context, profile, id string, version int) (Saved, error) {
	s := Saved{ID: id}
	err := l.db.QueryRowContext(ctx, `SELECT payload,priority,`+l.eventKind()+`
		FROM submissions JOIN events USING(run)
		WHERE run=?1 AND profile=?2 AND seq=?3 AND seq=(SELECT max(seq) FROM events WHERE run=?1)`,
		id, profile, version).Scan(&s.Data, &s.Priority, &s.Kind)
	if errors.Is(err, sql.ErrNoRows) || s.Kind == engine.Waiting || s.Kind == engine.Canceled || s.Kind == engine.Finished {
		return Saved{}, engine.ErrConflict
	}
	return s, err
}

// Pending is the small startup index. Fetch the pinned program only once
// there is capacity to run it; interrupted submissions can outnumber slots.
type Pending struct{ ID, Kind string }

func (l *Ledger) Submission(ctx context.Context, profile, id string) (Saved, error) {
	s := Saved{ID: id}
	err := l.readers.QueryRowContext(ctx, `SELECT payload,priority FROM submissions WHERE run=? AND profile=?`, id, profile).Scan(&s.Data, &s.Priority)
	return s, err
}

func (l *Ledger) Saved(ctx context.Context, profile string) ([]Pending, error) {
	if postgres.IsDB(l.db) {
		// In HA one leader must reconcile *all* outstanding reservations.
		// A mismatched cache namespace or changed grant cannot silently
		// exclude another replica's active work from capacity accounting.
		var mismatch bool
		if err := l.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM submissions WHERE profile<>?)`, profile).Scan(&mismatch); err != nil {
			return nil, err
		}
		if mismatch {
			return nil, errors.New("replica grants or artifact namespace differ from outstanding submissions")
		}
	}
	// Sleepers stay in the inbox for crash recovery after a firing, but
	// thousands of their pinned bundles need not be read on startup.
	// A child may have been canceled or rejected before Started, just
	// before the owner could remove its submission. Only cleanup is due.
	rows, err := l.db.QueryContext(ctx, `SELECT run,
		coalesce((SELECT `+l.eventKind()+` FROM events e
			WHERE e.run=s.run ORDER BY seq DESC LIMIT 1),
			(SELECT CASE status WHEN 'canceled' THEN 'canceled' ELSE 'finished' END
				FROM child_runs WHERE child=s.run AND ended<>0),'')
		FROM submissions s WHERE profile=? AND NOT EXISTS
		(SELECT 1 FROM wakeups w WHERE w.run=s.run) ORDER BY created,run`, profile)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Pending
	for rows.Next() {
		var s Pending
		if err := rows.Scan(&s.ID, &s.Kind); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func (l *Ledger) renew(ctx context.Context, generation string) error {
	pg := postgres.IsDB(l.db)
	expires := `?`
	if pg {
		expires = pgNow + `+?`
	}
	_, err := l.db.ExecContext(ctx, `INSERT INTO renewals(generation,expires) VALUES(?,`+expires+`)
 ON CONFLICT(generation) DO UPDATE SET expires=excluded.expires`, generation, deadlineArg(pg))
	return err
}

// A rejected receipt must never age into permission to repeat the effect.
// Fence just this token, even if its generation keeps renewing other leases.
func (l *Ledger) invalidate(ctx context.Context, token string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), heartbeat)
	defer cancel()
	_, err := l.db.ExecContext(ctx, `UPDATE leases SET expires=-1 WHERE token=?`, token)
	return err
}

func (l *Ledger) lookup(ctx context.Context, run string, n engine.Node) (string, time.Time, error) {
	var id, agent string
	var expires, observed int64
	clock := `0`
	if postgres.IsDB(l.db) {
		clock = pgNow
	}
	err := l.db.QueryRowContext(ctx, `SELECT token,agent,`+clock+`,
 CASE WHEN l.expires<0 OR r.expires IS NULL OR l.expires>=r.expires THEN l.expires ELSE r.expires END
 FROM leases l LEFT JOIN renewals r USING(generation)
 WHERE run=? AND invocation=? AND attempt=?`, run, n.ID, n.Attempts).Scan(&id, &agent, &observed, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return "", time.Time{}, nil
	}
	if err != nil {
		return "", time.Time{}, err
	}
	if expires < 0 || agent != n.Agent || !validToken(id) {
		return "", time.Time{}, engine.ErrIndeterminate
	}
	if observed != 0 {
		return id, time.Now().Add(time.UnixMicro(expires).Sub(time.UnixMicro(observed))), nil
	}
	return id, time.UnixMicro(expires), nil
}

func (l *Ledger) Hold(ctx context.Context, kind, id string, active bool) error {
	query := "DELETE FROM holds WHERE kind=? AND name=?"
	if active {
		query = "INSERT OR IGNORE INTO holds(kind,name) VALUES(?,?)"
	}
	_, err := l.db.ExecContext(ctx, query, kind, id)
	return err
}

// Load holds before accepting agents or publishing any ready work.
func (h *Hub) RestoreHolds(ctx context.Context) error {
	if err := h.restoreFleet(ctx); err != nil {
		return err
	}
	rows, err := h.Ledger.db.QueryContext(ctx, "SELECT kind,name FROM holds")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var kind, id string
		if err := rows.Scan(&kind, &id); err != nil {
			return err
		}
		if kind == "queue" {
			// Stale configuration entries may name a removed queue.
			h.Scheduler.Pause(id, true)
		} else if kind == "agent" || kind == "maintenance" || kind == "quarantine" {
			h.setHold(id, kind, true)
		}
	}
	if _, ok := h.holds["local"]; ok {
		h.applyGate("local")
	}
	return rows.Err()
}
