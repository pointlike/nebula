// Package trigger records durable requests to launch catalog pipelines. The
// scheduler and execution engine never need to know what generated a request.
package trigger

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"nebula/internal/orchestration"
	"nebula/internal/postgres"
	"nebula/internal/project"
	"nebula/internal/schedule"
)

var (
	ErrConflict = errors.New("trigger changed or paused; refresh and try again")
	ErrOwner    = errors.New("edit code-defined triggers in nebula.ts")
	envName     = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z_0-9]{0,127}$`)
)

type Store struct {
	db, readers           *sql.DB
	schedules, deliveries chan struct{}
	normalizers           chan struct{}
}

func Open(ctx context.Context, db *sql.DB) (*Store, error) {
	if _, err := db.ExecContext(ctx, schema(postgres.IsDB(db))); err != nil {
		return nil, err
	}
	return &Store{db: db, readers: db, schedules: make(chan struct{}, 1), deliveries: make(chan struct{}, 1),
		normalizers: make(chan struct{}, min(16, max(2, runtime.GOMAXPROCS(0))))}, nil
}

// SetReaders lets the ledger share its read-only pool before serving requests.
// In particular, history searches must not occupy the single admission writer.
func (s *Store) SetReaders(readers *sql.DB) { s.readers = readers }

func (s *Store) Schedules() <-chan struct{}  { return s.schedules }
func (s *Store) Deliveries() <-chan struct{} { return s.deliveries }
func notify(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}
func (s *Store) Wake()    { notify(s.deliveries) }
func (s *Store) Changed() { notify(s.schedules); s.Wake() }

type Trigger struct {
	orchestration.TriggerSpec
	Project string `json:"project"`
	ID      string `json:"id,omitempty"`
	Version int64  `json:"version,omitempty"`
	Paused  bool   `json:"paused"`
	Owner   string `json:"owner,omitempty"`
	NextAt  int64  `json:"nextAt,omitempty"`
	config  string
}

func id(prefix string) string { return prefix + strings.ToLower(rand.Text()) }
func hash(b []byte) string    { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

func (t *Trigger) validate() (*schedule.Schedule, error) {
	if !project.ValidID(t.Name) || !project.ValidID(t.Project) || !project.ValidID(t.Pipeline) {
		return nil, errors.New("invalid project, pipeline or trigger name")
	}
	if len(t.Input) > 1<<20 {
		return nil, errors.New("trigger input exceeds 1 MiB")
	}
	timer := t.Kind == "cron" || t.Kind == "interval"
	git := t.Kind == "github" || t.Kind == "gitlab"
	subscription := t.Kind == "subscription"
	if !timer && (t.Cron != "" || t.Every != "" || t.Timezone != "" || t.Limit != 0 || t.Missed != "") ||
		!git && (t.Repository != "" || len(t.Branches)+len(t.Tags) != 0) ||
		t.Kind != "completion" && t.Source != "" || !git && !subscription && t.Kind != "completion" && t.Event != "" ||
		!subscription && t.Stream != "" ||
		!git && t.Kind != "webhook" && (t.SecretEnv != "" || t.Authentication != "") {
		return nil, errors.New("unexpected fields for trigger kind")
	}
	if git || t.Kind == "webhook" {
		if !envName.MatchString(t.SecretEnv) {
			return nil, errors.New("expected a secret environment variable name")
		}
	}
	switch t.Kind {
	case "subscription":
		if t.Owner != "code" || !project.ValidID(t.Stream) || !project.ValidID(t.Event) {
			return nil, errors.New("expected a code-defined source subscription with a valid event type")
		}
	case "cron", "interval":
		if (t.Kind == "cron") != (t.Cron != "") || t.Dynamic {
			return nil, errors.New("invalid schedule configuration")
		}
		if t.Missed == "" {
			t.Missed = "latest"
		}
		if t.Missed != "latest" && t.Missed != "all" && t.Missed != "skip" {
			return nil, errors.New("invalid missed execution policy")
		}
		if t.Limit == 0 {
			t.Limit = 10
		}
		if t.Limit < 1 || t.Limit > 100 {
			return nil, errors.New("catch-up limit must be 1–100")
		}
		return schedule.Parse(t.Cron, t.Every, t.Timezone)
	case "github", "gitlab":
		auth := "hmac"
		if t.Kind == "gitlab" {
			auth = "token"
		}
		if t.Authentication != "" && t.Authentication != auth {
			return nil, errors.New("invalid Git provider authentication")
		}
		t.Authentication = auth
		if t.Event != "push" && t.Event != "tag" && t.Event != "pull_request" {
			return nil, errors.New("invalid Git event")
		}
		if t.Event == "tag" && len(t.Branches) != 0 || t.Event != "tag" && len(t.Tags) != 0 {
			return nil, errors.New("invalid filters for Git event")
		}
		if len(t.Branches)+len(t.Tags) > 100 {
			return nil, errors.New("too many Git filters")
		}
		for _, patterns := range [][]string{t.Branches, t.Tags} {
			for _, p := range patterns {
				if p == "" || len(p) > 256 {
					return nil, errors.New("invalid Git pattern")
				}
			}
		}
	case "webhook":
		if t.Authentication != "bearer" && t.Authentication != "hmac" {
			return nil, errors.New("expected bearer or hmac authentication")
		}
	case "completion":
		if !project.ValidID(t.Source) || t.Event != "success" && t.Event != "completed" {
			return nil, errors.New("invalid completion configuration")
		}
	default:
		return nil, errors.New("unknown trigger kind")
	}
	return nil, nil
}

const selection = `SELECT t.project,t.id,t.version,t.paused,t.owner,t.next_at,t.config,c.spec
 FROM triggers t JOIN trigger_configs c ON t.config=c.hash `

func scan(row interface{ Scan(...any) error }) (Trigger, error) {
	var t Trigger
	var spec []byte
	err := row.Scan(&t.Project, &t.ID, &t.Version, &t.Paused, &t.Owner, &t.NextAt, &t.config, &spec)
	if err == nil {
		err = json.Unmarshal(spec, &t.TriggerSpec)
	}
	return t, err
}

func (s *Store) Get(ctx context.Context, id string) (Trigger, error) {
	return scan(s.db.QueryRowContext(ctx, selection+"WHERE t.id=?", id))
}

func (s *Store) List(ctx context.Context) ([]Trigger, error) {
	return s.list(ctx, "ORDER BY t.project,t.name")
}

func (s *Store) list(ctx context.Context, suffix string, args ...any) ([]Trigger, error) {
	rows, err := s.readers.QueryContext(ctx, selection+suffix, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Trigger{}
	for rows.Next() {
		t, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// All edits, including pause/resume, are versioned. A trigger's endpoint
// survives changes to the configuration; individual deliveries keep their pin.
func (s *Store) Edit(ctx context.Context, t Trigger, action string) (Trigger, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Trigger{}, err
	}
	defer tx.Rollback()
	var prev Trigger
	if t.ID != "" {
		prev, err = scan(tx.QueryRowContext(ctx, selection+"WHERE t.id=?", t.ID))
		if err != nil {
			return Trigger{}, err
		}
		if t.Version != prev.Version {
			return Trigger{}, ErrConflict
		}
	}
	switch action {
	case "save":
		if t.Dynamic || t.Owner != "" || t.NextAt != 0 || prev.Owner == "code" {
			return Trigger{}, ErrOwner
		}
		if t.Project != prev.Project && prev.ID != "" || t.ID == "" && t.Version != 0 {
			return Trigger{}, ErrConflict
		}
		t.Owner = "dashboard"
		err = save(ctx, tx, &t, prev, "", time.Now())
		if err == nil && t.Kind == "completion" {
			err = checkCycles(ctx, tx, t.Project)
		}
	case "pause", "resume":
		t = prev
		t.Paused = action == "pause"
		if t.Paused != prev.Paused {
			// Pause is independent of publication. In particular it must not
			// rewrite a code trigger's pinned callback or require valid inputs.
			t.NextAt = 0
			if !t.Paused && (t.Cron != "" || t.Every != "") {
				timer, parseErr := schedule.Parse(t.Cron, t.Every, t.Timezone)
				if parseErr != nil {
					return Trigger{}, parseErr
				}
				t.NextAt = timer.Next(time.Now()).UnixMicro()
			}
			t.Version++
			_, err = tx.ExecContext(ctx, `UPDATE triggers SET version=?,paused=?,next_at=? WHERE id=?`, t.Version, t.Paused, t.NextAt, t.ID)
		}
	case "delete":
		if prev.Owner != "dashboard" {
			return Trigger{}, ErrOwner
		}
		err = remove(ctx, tx, t.ID)
	default:
		return Trigger{}, errors.New("unknown trigger action")
	}
	if err != nil {
		return Trigger{}, err
	}
	if err = tx.Commit(); err == nil {
		s.Changed()
	}
	return t, err
}

func remove(ctx context.Context, tx *sql.Tx, id string) error {
	if _, err := tx.ExecContext(ctx, `UPDATE trigger_deliveries SET status='invalid',error='Trigger removed',payload=NULL WHERE trigger_id=? AND status='pending'`, id); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM triggers WHERE id=?`, id)
	return err
}

func save(ctx context.Context, tx *sql.Tx, t *Trigger, prev Trigger, program string, now time.Time) error {
	timer, err := t.validate()
	if err != nil {
		return err
	}
	var data []byte
	if err = tx.QueryRowContext(ctx, `SELECT b.metadata FROM pipelines p JOIN pipeline_revisions r USING(project,pipeline)
		JOIN bundles b USING(digest) WHERE p.project=? AND p.pipeline=? AND r.digest=coalesce(nullif(?,''),p.current)`,
		t.Project, t.Pipeline, t.Revision).Scan(&data); err != nil {
		return err
	}
	// A predicate can accompany a static input. Check that input against
	// the selected revision even when filtering will require a VM.
	if len(t.Input) != 0 || !t.Dynamic && t.Kind != "webhook" && t.Kind != "subscription" {
		var m orchestration.Metadata
		if err = json.Unmarshal(data, &m); err != nil {
			return err
		}
		if _, err = m.Validate(t.Input); err != nil {
			return err
		}
	}
	if t.Kind == "completion" {
		if err = tx.QueryRowContext(ctx, `SELECT 1 FROM pipelines WHERE project=? AND pipeline=?`, t.Project, t.Source).Scan(new(int)); err != nil {
			return err
		}
	}
	if !t.Dynamic {
		program = ""
	}
	t.config, err = putConfig(ctx, tx, t.TriggerSpec, program)
	if err != nil {
		return err
	}
	if t.config == prev.config && t.Paused == prev.Paused {
		*t = prev
		return nil
	}
	t.NextAt = 0
	if timer != nil && !t.Paused {
		if prev.NextAt > 0 && prev.Cron == t.Cron && prev.Timezone == t.Timezone && prev.Every == t.Every {
			t.NextAt = prev.NextAt
		} else {
			next := timer.Next(now)
			if next.IsZero() {
				return errors.New("schedule has no future occurrence")
			}
			t.NextAt = next.UnixMicro()
		}
	}
	if t.ID == "" {
		t.ID = id("tr_")
	}
	if t.Name != prev.Name {
		var taken bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM triggers WHERE project=? AND name=?)`, t.Project, t.Name).Scan(&taken); err != nil {
			return err
		}
		if taken {
			return errors.New("trigger name already exists in this project")
		}
	}
	t.Version++
	_, err = tx.ExecContext(ctx, `INSERT INTO triggers(id,project,name,owner,version,paused,next_at,config,pipeline,revision,source)
		VALUES(?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET
		name=excluded.name,version=excluded.version,paused=excluded.paused,next_at=excluded.next_at,
		config=excluded.config,pipeline=excluded.pipeline,revision=excluded.revision,source=excluded.source`,
		t.ID, t.Project, t.Name, t.Owner, t.Version, t.Paused, t.NextAt, t.config, t.Pipeline, t.Revision, t.Source)
	return err
}

// Reconcile is part of the publication transaction. A plain manifest or a
// single-entry publish does not own (and cannot delete) code-defined triggers.
func Reconcile(ctx context.Context, tx *sql.Tx, project string, sources []orchestration.SourceSpec, specs []orchestration.TriggerSpec, config []byte, now time.Time) error {
	rows, err := tx.QueryContext(ctx, selection+"WHERE t.project=? AND t.owner='code'", project)
	if err != nil {
		return err
	}
	old := map[string]Trigger{}
	for rows.Next() {
		t, err := scan(rows)
		if err != nil {
			rows.Close()
			return err
		}
		old[t.Name] = t
	}
	if err = rows.Err(); err != nil {
		return err
	}
	rows.Close()
	var program string
	if slices.ContainsFunc(specs, func(t orchestration.TriggerSpec) bool { return t.Dynamic }) ||
		slices.ContainsFunc(sources, func(s orchestration.SourceSpec) bool { return s.Dynamic }) {
		program = hash(config)
		if _, err = tx.ExecContext(ctx, `INSERT OR IGNORE INTO trigger_programs(hash,code) VALUES(?,?)`, program, config); err != nil {
			return err
		}
	}
	streams, err := reconcileSources(ctx, tx, project, sources, program)
	if err != nil {
		return err
	}
	for _, spec := range specs {
		prev := old[spec.Name]
		delete(old, spec.Name)
		t := Trigger{TriggerSpec: spec, Project: project, Owner: "code", ID: prev.ID, Version: prev.Version, Paused: prev.Paused}
		if err = save(ctx, tx, &t, prev, program, now); err != nil {
			return fmt.Errorf("trigger %q: %w", spec.Name, err)
		}
		if t.Kind == "subscription" {
			source, ok := streams[t.Stream]
			if !ok || !source.accepts(t.Event) {
				return fmt.Errorf("trigger %q: unknown source or event type", t.Name)
			}
			if _, err = tx.ExecContext(ctx, `INSERT INTO source_subscriptions(trigger_id,source_id,event,retain) VALUES(?,?,?,?)`,
				t.ID, source.ID, t.Event, t.KeepPayload); err != nil {
				return err
			}
		}
	}
	for _, t := range old {
		if err = remove(ctx, tx, t.ID); err != nil {
			return err
		}
	}
	return checkCycles(ctx, tx, project)
}

func putConfig(ctx context.Context, tx *sql.Tx, definition any, program string) (string, error) {
	spec, err := json.Marshal(definition)
	if err != nil {
		return "", err
	}
	key := hash(append(spec, program...))
	_, err = tx.ExecContext(ctx, `INSERT OR IGNORE INTO trigger_configs(hash,spec,program) VALUES(?,?,?)`, key, spec, program)
	return key, err
}

// CheckDefinition runs publication's source, schedule and cycle checks without
// a database. The project VM validates static input against unpinned targets.
func CheckDefinition(def orchestration.ProjectDefinition) error {
	for _, spec := range def.Sources {
		if err := (Source{SourceSpec: spec}).validate(); err != nil {
			return fmt.Errorf("source %q: %w", spec.Name, err)
		}
	}
	edges := map[string][]string{}
	for _, spec := range def.Triggers {
		t := Trigger{TriggerSpec: spec, Project: def.Name, Owner: "code"}
		if _, err := t.validate(); err != nil {
			return fmt.Errorf("trigger %q: %w", spec.Name, err)
		}
		if t.Kind == "completion" {
			edges[t.Source] = append(edges[t.Source], t.Pipeline)
		}
	}
	return validateEdges(edges)
}

// Include paused edges so that a later resume cannot create an infinite chain.
func checkCycles(ctx context.Context, tx *sql.Tx, project string) error {
	rows, err := tx.QueryContext(ctx, `SELECT source,pipeline FROM triggers WHERE project=? AND source<>''`, project)
	if err != nil {
		return err
	}
	defer rows.Close()
	edges := map[string][]string{}
	for rows.Next() {
		var from, to string
		if err = rows.Scan(&from, &to); err != nil {
			return err
		}
		edges[from] = append(edges[from], to)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	return validateEdges(edges)
}

func validateEdges(edges map[string][]string) error {
	visiting := map[string]bool{}
	var cycle func(string) bool
	cycle = func(key string) bool {
		if v, ok := visiting[key]; ok {
			return v
		}
		visiting[key] = true
		for _, next := range edges[key] {
			if cycle(next) {
				return true
			}
		}
		visiting[key] = false
		return false
	}
	for key := range edges {
		if cycle(key) {
			return errors.New("completion triggers cannot form a cycle")
		}
	}
	return nil
}
