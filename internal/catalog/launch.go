package catalog

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"nebula/internal/orchestration"
	"nebula/internal/trigger"
)

// Parameters are retained privately to reproduce a launch after its inbox
// entry has been retired. They never appear in dashboard summary streams.
type Parameters struct {
	Revision  string          `json:"revision"`
	Input     json.RawMessage `json:"input,omitempty"`
	Queue     string          `json:"queue,omitempty"`
	Priority  string          `json:"priority,omitempty"`
	Jobs      int             `json:"jobs,omitempty"`
	TimeoutMs int64           `json:"timeoutMs,omitempty"`
	Previews  bool            `json:"previews,omitempty"`
}

func (p Parameters) OverridesExecution() bool {
	return p.Queue != "" || p.Priority != "" || p.Jobs != 0 || p.TimeoutMs != 0 || p.Previews
}

type Launch struct {
	Program      orchestration.Snapshot
	Delivery     *trigger.Work
	project, key string
	version      int64
	params       Parameters
}

func (l *Launch) Scope() string    { return l.project + "/" + l.key }
func (l *Launch) Revision() string { return l.params.Revision }

func (s *Store) Parameters(ctx context.Context, project, key, run string) (Parameters, error) {
	var data []byte
	err := s.db.QueryRowContext(ctx, `SELECT parameters FROM pipeline_runs WHERE run=? AND project=? AND pipeline=?
		AND NOT EXISTS (SELECT 1 FROM child_runs WHERE child=pipeline_runs.run)`, run, project, key).Scan(&data)
	var p Parameters
	if err == nil {
		err = json.Unmarshal(data, &p)
	}
	return p, err
}

// Resolve the current pointer and its defaults in the same read as the
// selected revision. A digest alone is never permission to use a bundle.
func (s *Store) resolve(ctx context.Context, project, key, revision string) (Settings, orchestration.Snapshot, Revision, error) {
	var cfg Settings
	var program orchestration.Snapshot
	var r Revision
	var code, meta []byte
	err := s.db.QueryRowContext(ctx, `SELECT p.version,p.state,p.queue,p.priority,p.allow_run,p.current,
		b.digest,b.code,b.metadata FROM pipelines p
		JOIN pipeline_revisions r ON r.project=p.project AND r.pipeline=p.pipeline
		AND r.digest=coalesce(nullif(?,''),p.current)
		JOIN bundles b ON r.digest=b.digest WHERE p.project=? AND p.pipeline=?`,
		revision, project, key).Scan(&cfg.Version, &cfg.State, &cfg.Queue, &cfg.Priority, &cfg.AllowRun, &cfg.Current,
		&r.Digest, &code, &meta)
	if err == nil && digest(code, meta) != r.Digest {
		err = errors.New("corrupt pipeline revision")
	}
	if err == nil {
		err = json.Unmarshal(code, &program)
	}
	if err == nil {
		err = json.Unmarshal(meta, &r.Metadata)
	}
	return cfg, program, r, err
}

func (s *Store) Sources(ctx context.Context, project, key, revision string) (map[string]string, error) {
	_, program, _, err := s.resolve(ctx, project, key, revision)
	return program.Sources, err
}

func (s *Store) Prepare(ctx context.Context, project, key string, params Parameters, admin bool, timeout time.Duration) (*Launch, error) {
	return s.prepare(ctx, project, key, params, admin, false, timeout)
}

// PrepareGranted uses an explicit launch grant instead of the shared runner
// switch. Only the current revision and operator defaults may be used.
func (s *Store) PrepareGranted(ctx context.Context, project, key string, params Parameters, timeout time.Duration) (*Launch, error) {
	return s.prepare(ctx, project, key, params, false, true, timeout)
}

func (s *Store) prepare(ctx context.Context, project, key string, params Parameters, admin, granted bool, timeout time.Duration) (*Launch, error) {
	cfg, program, r, err := s.resolve(ctx, project, key, params.Revision)
	if err != nil {
		return nil, err
	}
	if cfg.State != "active" {
		return nil, ErrDisabled
	}
	if !admin && (!granted && !cfg.AllowRun || r.Digest != cfg.Current || params.OverridesExecution()) {
		return nil, ErrForbidden
	}
	if params.Jobs < 0 || params.Jobs > orchestration.MaxJobs || params.TimeoutMs < 0 || params.TimeoutMs > int64((1<<63-1)/time.Millisecond) {
		return nil, errors.New("invalid parallelism or timeout")
	}
	params.Input, err = r.Metadata.Validate(params.Input)
	if err != nil {
		return nil, err
	}
	params.Revision = r.Digest
	params.Queue = cmp.Or(params.Queue, cfg.Queue, r.Metadata.Queue, "default")
	params.Priority = cmp.Or(params.Priority, cfg.Priority, r.Metadata.Priority, "normal")
	params.Jobs = cmp.Or(params.Jobs, r.Metadata.Jobs)
	params.TimeoutMs = cmp.Or(params.TimeoutMs, r.Metadata.TimeoutMs)
	program.Queue, program.Priority = params.Queue, params.Priority
	program.Input, program.Jobs, program.Previews = string(params.Input), params.Jobs, params.Previews
	program.Timeout = timeout
	if params.TimeoutMs > 0 {
		program.Timeout = min(timeout, time.Duration(params.TimeoutMs)*time.Millisecond)
	}
	params.TimeoutMs = program.Timeout.Milliseconds()
	return &Launch{Program: program, project: project, key: key, version: cfg.Version, params: params}, nil
}

// Record must commit atomically with the coordinator inbox. A concurrent
// disable, revocation, publish or revision prune invalidates a prepared plan.
func (l *Launch) Record(ctx context.Context, tx *sql.Tx, id string) error {
	// Marshal would compact the RawMessage and HTML-escape strings. Append
	// the already validated input verbatim: the journal pins its exact bytes.
	params := l.params
	params.Input = nil
	data, err := json.Marshal(params)
	if err != nil {
		return err
	}
	data = append(data[:len(data)-1], `,"input":`...)
	data = append(data, l.params.Input...)
	data = append(data, '}')
	res, err := tx.ExecContext(ctx, `INSERT INTO pipeline_runs(run,project,pipeline,revision,parameters)
		SELECT ?,project,pipeline,?,? FROM pipelines
		WHERE project=? AND pipeline=? AND version=? AND state='active'
		AND EXISTS (SELECT 1 FROM pipeline_revisions WHERE project=?4 AND pipeline=?5 AND digest=?2)
		AND NOT EXISTS (SELECT 1 FROM retired_runs WHERE run=?1)`,
		id, l.params.Revision, data, l.project, l.key, l.version)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return ErrConflict
	}
	if l.Delivery != nil {
		return l.Delivery.Finish(ctx, tx, "submitted", id, "")
	}
	return nil
}
