// Package catalog manages immutable pipeline definitions and mutable launch
// defaults. A catalog launch still goes through ordinary coordinator admission.
package catalog

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync/atomic"
	"time"

	"nebula/internal/orchestration"
	"nebula/internal/postgres"
	"nebula/internal/project"
	"nebula/internal/trigger"
)

var (
	ErrConflict  = errors.New("pipeline changed; refresh and try again")
	ErrDisabled  = errors.New("pipeline is disabled or archived")
	ErrForbidden = errors.New("launch not permitted")
)

type Store struct {
	db       *sql.DB
	version  atomic.Uint64
	Triggers *trigger.Store
}

func Open(ctx context.Context, db *sql.DB) (*Store, error) {
	schema := `CREATE TABLE IF NOT EXISTS bundles (
		digest TEXT PRIMARY KEY, code BLOB NOT NULL, metadata BLOB NOT NULL, entry TEXT NOT NULL
	) WITHOUT ROWID;
	CREATE TABLE IF NOT EXISTS pipeline_revisions (
		project TEXT NOT NULL, pipeline TEXT NOT NULL, digest TEXT NOT NULL, created INTEGER NOT NULL,
		source TEXT NOT NULL, PRIMARY KEY(project,pipeline,digest)
	) WITHOUT ROWID;
	CREATE TABLE IF NOT EXISTS execution_pins (
		project TEXT NOT NULL, pipeline TEXT NOT NULL, revision TEXT NOT NULL,
		PRIMARY KEY(project,pipeline)
	) WITHOUT ROWID;
	CREATE TABLE IF NOT EXISTS pipelines (
		project TEXT NOT NULL, pipeline TEXT NOT NULL, current TEXT NOT NULL,
		state TEXT NOT NULL DEFAULT 'active', queue TEXT NOT NULL DEFAULT '',
		priority TEXT NOT NULL DEFAULT '', allow_run INTEGER NOT NULL DEFAULT 0,
		version INTEGER NOT NULL DEFAULT 1, PRIMARY KEY(project,pipeline)
	) WITHOUT ROWID;
	CREATE INDEX IF NOT EXISTS shared_launch ON pipelines(project,pipeline) WHERE allow_run=1`
	if postgres.IsDB(db) {
		schema = postgres.DDL(schema)
	}
	if _, err := db.ExecContext(ctx, schema); err != nil {
		return nil, err
	}
	triggers, err := trigger.Open(ctx, db)
	if err != nil {
		return nil, err
	}
	return &Store{db: db, Triggers: triggers}, nil
}

func (s *Store) Version() uint64 { return s.version.Load() }

func (s *Store) Current(ctx context.Context, project, pipeline string) (revision, state string, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT current,state FROM pipelines WHERE project=? AND pipeline=?`, project, pipeline).
		Scan(&revision, &state)
	return
}

type Settings struct {
	Version  int64  `json:"version"`
	State    string `json:"state"`
	Queue    string `json:"queue"`
	Priority string `json:"priority"`
	AllowRun bool   `json:"allowRun"`
	Current  string `json:"current"`
}

type Revision struct {
	Digest   string                 `json:"digest"`
	Created  int64                  `json:"created"`
	Source   string                 `json:"source"`
	Entry    string                 `json:"entry"`
	Metadata orchestration.Metadata `json:"metadata"`
}

type Pipeline struct {
	Project  string `json:"project"`
	Pipeline string `json:"pipeline"`
	Settings
	Revision
}

type bundle struct {
	key, digest, entry string
	code, metadata     []byte
}

func digest(code, meta []byte) string {
	h := sha256.New()
	h.Write(code)
	h.Write([]byte{0})
	h.Write(meta)
	return fmt.Sprintf("%x", h.Sum(nil))
}

// VerifyRevisions checks a maintenance snapshot without opening a catalog
// (which would create missing tables) or evaluating pipeline code.
func VerifyRevisions(ctx context.Context, tx *sql.Tx) error {
	var missing bool
	err := tx.QueryRowContext(ctx, `WITH pins(project,pipeline,digest) AS (
		SELECT project,pipeline,current FROM pipelines
		UNION ALL SELECT project,pipeline,revision FROM pipeline_runs
		UNION ALL SELECT project,pipeline,revision FROM execution_pins
		UNION ALL SELECT project,pipeline,revision FROM triggers WHERE revision<>''
	)
	SELECT EXISTS(SELECT 1 FROM pins p WHERE NOT EXISTS (
		SELECT 1 FROM pipeline_revisions r WHERE (r.project,r.pipeline,r.digest)=(p.project,p.pipeline,p.digest)))
	OR EXISTS(SELECT 1 FROM pipeline_revisions r WHERE NOT EXISTS (
		SELECT 1 FROM bundles b WHERE b.digest=r.digest))`).Scan(&missing)
	if err != nil {
		return err
	}
	if missing {
		return errors.New("missing pinned pipeline revision or bundle")
	}
	rows, err := tx.QueryContext(ctx, `SELECT digest,code,metadata FROM bundles`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var code, meta sql.RawBytes
		if err := rows.Scan(&id, &code, &meta); err != nil {
			return err
		}
		if digest(code, meta) != id {
			return errors.New("corrupt pipeline revision")
		}
	}
	return rows.Err()
}

func (s *Store) Publish(ctx context.Context, p project.Project, source string) (map[string]string, error) {
	publication, err := PreparePublication(ctx, p)
	if err != nil {
		return nil, err
	}
	return s.CommitPublication(ctx, publication, source)
}

type Publication struct {
	project string
	sources []orchestration.SourceSpec
	specs   []orchestration.TriggerSpec
	config  []byte
	batch   []bundle
}

// Compile user code before taking either the policy fence or the database write
// lock. The prepared publication owns its data, including the target names.
func PreparePublication(ctx context.Context, p project.Project) (*Publication, error) {
	if !project.ValidID(p.Name) || len(p.Pipelines) == 0 || len(p.Pipelines) > project.MaxPipelines {
		return nil, fmt.Errorf("expected a valid project name and 1–%d pipeline entries", project.MaxPipelines)
	}
	sources, specs, err := p.Definitions(ctx)
	if err != nil {
		return nil, err
	}
	var config []byte
	if p.Config != nil {
		config, err = json.Marshal(p.Config)
		if err != nil {
			return nil, err
		}
	}
	var batch []bundle
	for _, key := range slices.Sorted(maps.Keys(p.Pipelines)) {
		program := p.Pipelines[key]
		if !project.ValidID(key) || program.Jobs != 0 || program.Timeout != 0 || program.Input != "" || program.Queue != "" || program.Priority != "" || program.Previews {
			return nil, fmt.Errorf("invalid pipeline definition %q", key)
		}
		meta, err := program.Pin(ctx)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", key, err)
		}
		code, err := json.Marshal(program)
		if err != nil {
			return nil, err
		}
		data, err := json.Marshal(meta)
		if err != nil {
			return nil, err
		}
		id := digest(code, data)
		batch = append(batch, bundle{key, id, program.Entry, code, data})
	}
	return &Publication{p.Name, sources, specs, config, batch}, nil
}

func (s *Store) CommitPublication(ctx context.Context, p *Publication, source string) (map[string]string, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	now := time.Now().UnixMicro()
	changed := false
	refs := make(map[string]string, len(p.batch))
	for _, b := range p.batch {
		refs[b.key] = b.digest
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO bundles(digest,code,metadata,entry) VALUES(?,?,?,?)`, b.digest, b.code, b.metadata, b.entry); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO pipeline_revisions(project,pipeline,digest,created,source)
			VALUES(?,?,?,?,?)`, p.project, b.key, b.digest, now, source); err != nil {
			return nil, err
		}
		// Republish never re-enables a pipeline or overwrites operator defaults.
		res, err := tx.ExecContext(ctx, `INSERT INTO pipelines(project,pipeline,current) VALUES(?,?,?)
			ON CONFLICT(project,pipeline) DO UPDATE SET current=excluded.current,version=pipelines.version+1
			WHERE pipelines.current<>excluded.current`, p.project, b.key, b.digest)
		if err != nil {
			return nil, err
		}
		if n, _ := res.RowsAffected(); n != 0 {
			changed = true
		}
	}
	if p.config != nil {
		if err := trigger.Reconcile(ctx, tx, p.project, p.sources, p.specs, p.config, time.UnixMicro(now)); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	if p.config != nil {
		s.Triggers.Changed()
	}
	if changed {
		s.version.Add(1)
	}
	return refs, nil
}

// QueueInUse checks the current active revisions without loading their code
// or retaining a catalog-wide list. The caller can repeat the check in the
// transaction that archives the queues, serialized with catalog changes.
func QueueInUse(ctx context.Context, db interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, queues map[string]bool) (scope, queue string, err error) {
	if len(queues) == 0 {
		return "", "", nil
	}
	rows, err := db.QueryContext(ctx, `SELECT p.project,p.pipeline,p.queue,b.metadata FROM pipelines p
		JOIN bundles b ON b.digest=p.current WHERE p.state='active'`)
	if err != nil {
		return "", "", err
	}
	defer rows.Close()
	for rows.Next() {
		var project, pipeline string
		var data []byte
		if err := rows.Scan(&project, &pipeline, &queue, &data); err != nil {
			return "", "", err
		}
		if queue == "" {
			var metadata struct{ Queue string }
			if err := json.Unmarshal(data, &metadata); err != nil {
				return "", "", err
			}
			queue = metadata.Queue
		}
		if queues[queue] {
			return project + "/" + pipeline, queue, nil
		}
	}
	return "", "", rows.Err()
}

func (s *Store) List(ctx context.Context) ([]Pipeline, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT p.project,p.pipeline,p.version,p.state,p.queue,p.priority,p.allow_run,
		p.current,r.created,r.source,b.entry,b.metadata FROM pipelines p
		JOIN pipeline_revisions r ON r.project=p.project AND r.pipeline=p.pipeline AND r.digest=p.current
		JOIN bundles b ON b.digest=p.current ORDER BY p.project,p.pipeline`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Pipeline{}
	for rows.Next() {
		var p Pipeline
		var meta []byte
		if err := rows.Scan(&p.Project, &p.Pipeline, &p.Version, &p.State, &p.Queue, &p.Priority, &p.AllowRun,
			&p.Current, &p.Created, &p.Source, &p.Entry, &meta); err != nil {
			return nil, err
		}
		p.Digest = p.Current
		if err := json.Unmarshal(meta, &p.Metadata); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) Revisions(ctx context.Context, project, key string) ([]Revision, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT r.digest,r.created,r.source,b.entry,b.metadata
		FROM pipeline_revisions r JOIN bundles b USING(digest)
		WHERE project=? AND pipeline=? ORDER BY created DESC,digest`, project, key)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Revision
	for rows.Next() {
		var r Revision
		var meta []byte
		if err := rows.Scan(&r.Digest, &r.Created, &r.Source, &r.Entry, &meta); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(meta, &r.Metadata); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, sql.ErrNoRows
	}
	return out, nil
}

// Versions protect both settings and promotion from stale browser tabs.
func (s *Store) Update(ctx context.Context, project, key string, cfg Settings) error {
	return s.update(ctx, project, key, cfg, true)
}

// Maintain changes operational defaults only. Promotion and granting access
// to the shared runner remain administrator actions.
func (s *Store) Maintain(ctx context.Context, project, key string, cfg Settings) error {
	return s.update(ctx, project, key, cfg, false)
}

func (s *Store) update(ctx context.Context, project, key string, cfg Settings, admin bool) error {
	switch cfg.State {
	case "active", "disabled", "archived":
	default:
		return errors.New("invalid pipeline state")
	}
	result, err := s.db.ExecContext(ctx, `UPDATE pipelines SET state=?,queue=?,priority=?,allow_run=CASE WHEN ?9=1 THEN ?4 ELSE allow_run END,current=?5,version=version+1
		WHERE project=?6 AND pipeline=?7 AND version=?8 AND (?9=1 OR current=?5) AND EXISTS
		(SELECT 1 FROM pipeline_revisions r WHERE r.project=pipelines.project AND r.pipeline=pipelines.pipeline AND r.digest=?5)`,
		cfg.State, cfg.Queue, cfg.Priority, cfg.AllowRun, cfg.Current, project, key, cfg.Version, admin)
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n != 1 {
		return ErrConflict
	}
	s.version.Add(1)
	return nil
}
