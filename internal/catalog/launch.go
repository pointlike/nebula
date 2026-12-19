package catalog

import (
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
	Program        orchestration.Snapshot
	Delivery       *trigger.Work
	FromRun        bool // A launch of the latest revision with retained parameters.
	project, key   string
	settings       Settings
	metadata       orchestration.Metadata
	request        Parameters
	requestTimeout time.Duration
	raw            bool
}

func (l *Launch) Scope() string    { return l.project + "/" + l.key }
func (l *Launch) Revision() string { return l.request.Revision }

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
func (s *Store) resolve(ctx context.Context, project, key, revision string, loadCode bool) (Settings, orchestration.Snapshot, Revision, error) {
	var cfg Settings
	var program orchestration.Snapshot
	var r Revision
	var code, meta []byte
	codeColumn := "NULL"
	if loadCode {
		codeColumn = "b.code"
	}
	err := s.db.QueryRowContext(ctx, `SELECT p.version,p.state,p.queue,p.priority,p.allow_run,p.current,
		b.digest,`+codeColumn+`,b.metadata FROM pipelines p
		JOIN pipeline_revisions r ON r.project=p.project AND r.pipeline=p.pipeline
		AND r.digest=coalesce(nullif(?,''),p.current)
		JOIN bundles b ON r.digest=b.digest WHERE p.project=? AND p.pipeline=?`,
		revision, project, key).Scan(&cfg.Version, &cfg.State, &cfg.Queue, &cfg.Priority, &cfg.AllowRun, &cfg.Current,
		&r.Digest, &code, &meta)
	if loadCode && err == nil && digest(code, meta) != r.Digest {
		err = errors.New("corrupt pipeline revision")
	}
	if loadCode && err == nil {
		err = json.Unmarshal(code, &program)
	}
	if err == nil {
		err = json.Unmarshal(meta, &r.Metadata)
	}
	return cfg, program, r, err
}

func (s *Store) Sources(ctx context.Context, project, key, revision string) (map[string]string, error) {
	_, program, _, err := s.resolve(ctx, project, key, revision, true)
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

// Preview reads only metadata. It neither evaluates code nor requires inputs.
func (s *Store) Preview(ctx context.Context, project, key string, params Parameters) (*Launch, error) {
	return s.plan(ctx, project, key, params, true, false, false)
}

func (s *Store) prepare(ctx context.Context, project, key string, params Parameters, admin, granted bool, timeout time.Duration) (*Launch, error) {
	l, err := s.plan(ctx, project, key, params, admin, granted, true)
	if err != nil {
		return nil, err
	}
	l.Resolve(nil, timeout, "launch override")
	return l, nil
}

func (s *Store) plan(ctx context.Context, project, key string, params Parameters, admin, granted, execute bool) (*Launch, error) {
	cfg, program, r, err := s.resolve(ctx, project, key, params.Revision, execute)
	if err != nil {
		return nil, err
	}
	if execute && cfg.State != "active" {
		return nil, ErrDisabled
	}
	if !admin && (!granted && !cfg.AllowRun || r.Digest != cfg.Current || params.OverridesExecution()) {
		return nil, ErrForbidden
	}
	if params.Jobs < 0 || params.Jobs > orchestration.MaxJobs || params.TimeoutMs < 0 || params.TimeoutMs > int64((1<<63-1)/time.Millisecond) {
		return nil, errors.New("invalid parallelism or timeout")
	}
	if execute {
		params.Input, err = r.Metadata.Validate(params.Input)
		if err != nil {
			return nil, err
		}
	}
	params.Revision = r.Digest
	program.Input, program.Previews = string(params.Input), params.Previews
	return &Launch{Program: program, project: project, key: key, settings: cfg, metadata: r.Metadata, request: params,
		requestTimeout: time.Duration(params.TimeoutMs) * time.Millisecond}, nil
}

// Record must commit atomically with the coordinator inbox. A concurrent
// disable, revocation, publish or revision prune invalidates a prepared plan.
func (l *Launch) Record(ctx context.Context, tx *sql.Tx, id string) error {
	// Marshal would compact the RawMessage and HTML-escape strings. Append
	// the already validated input verbatim: the journal pins its exact bytes.
	params := l.request
	params.Queue, params.Priority = l.Program.Queue, l.Program.Priority
	params.Jobs, params.TimeoutMs = l.Program.Jobs, l.Program.Timeout.Milliseconds()
	params.Input = nil
	data, err := json.Marshal(params)
	if err != nil {
		return err
	}
	data = append(data[:len(data)-1], `,"input":`...)
	data = append(data, l.request.Input...)
	data = append(data, '}')
	res, err := tx.ExecContext(ctx, `INSERT INTO pipeline_runs(run,project,pipeline,revision,parameters)
		SELECT ?,project,pipeline,?,? FROM pipelines
		WHERE project=? AND pipeline=? AND version=? AND state='active'
		AND EXISTS (SELECT 1 FROM pipeline_revisions WHERE project=?4 AND pipeline=?5 AND digest=?2)
		AND NOT EXISTS (SELECT 1 FROM retired_runs WHERE run=?1)`,
		id, l.request.Revision, data, l.project, l.key, l.settings.Version)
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
