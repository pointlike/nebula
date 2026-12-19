package maintenance

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"nebula/internal/artifact"
	"nebula/internal/postgres"
)

type Service struct {
	Path, Artifacts string
	Retention       Settings
	Remote          *artifact.Store // Only supplied by offline PostgreSQL maintenance.
}

func (s Service) Inspect(ctx context.Context) (Report, error) {
	p, err := s.Retention.Policy()
	if err != nil {
		return Report{}, err
	}
	plan, err := s.inspect(ctx, p)
	return plan.Report, err
}

type Plan struct {
	Report  Report  `json:"report"`
	Summary Summary `json:"summary"`
}

var ErrInvalidRetention = errors.New("invalid retention policy")

// Plan previews a complete replacement policy on a copy of the service.
// The byte estimates and row counts share one cutoff and candidate set.
func (s Service) Plan(ctx context.Context, settings Settings) (Plan, error) {
	s.Retention = settings
	p, err := s.prunePolicy()
	if err != nil {
		return Plan{}, fmt.Errorf("%w: %w", ErrInvalidRetention, err)
	}
	return s.inspect(ctx, p)
}

func (s Service) inspect(ctx context.Context, p Policy) (Plan, error) {
	// A history plan needs session-local temporary tables. With no plan the
	// report can use a reader throughout, including schema discovery.
	db, err := open(ctx, s.Path, s.Remote == nil && p.Runs == 0 && p.Logs == 0 && p.Previews == 0)
	if err != nil {
		return Plan{}, err
	}
	defer db.Close()
	now := time.Now()
	plan, err := databasePlan(ctx, db, s.Path, p, now)
	if err != nil {
		return Plan{}, err
	}
	r := &plan.Report
	r.Retention = s.Retention
	if p.Revisions > 0 {
		n, size, err := pruneRevisions(ctx, db, p, now, false)
		if err != nil {
			return Plan{}, err
		}
		plan.Summary.Revisions, plan.Summary.Bundles = n.Revisions, n.Bundles
		r.Categories[categoryRevisions].Reclaimable = size
	}
	rows, notes, err := s.objects(ctx, db, p, now, false)
	r.Notes = append(r.Notes, notes...)
	r.Categories = append(r.Categories, rows...)
	if p.UnusedArtifacts > 0 {
		plan.Summary.Files, plan.Summary.Notes = rows, notes
	}
	return plan, err
}

type Summary struct {
	Pruned
	Applied bool       `json:"applied"`
	Files   []Category `json:"files,omitempty"`
	Notes   []string   `json:"notes,omitempty"`
}

func (s Service) prunePolicy() (Policy, error) {
	p, err := s.Retention.Policy()
	if p.UnusedArtifacts > 0 && postgres.IsPath(s.Path) && s.Remote == nil {
		return Policy{}, errors.New("retention.unusedArtifacts requires offline --s3-config with PostgreSQL")
	}
	return p, err
}

// Collect dependencies first. The same set is eligible for a preview and
// an apply; artifacts and bundles released by this pass wait for the next.
func (s Service) Prune(ctx context.Context, apply bool) (Summary, error) {
	result := Summary{Applied: apply}
	p, err := s.prunePolicy()
	if err != nil {
		return result, err
	}
	db, err := Open(ctx, s.Path)
	if err != nil {
		return result, err
	}
	defer db.Close()
	now := time.Now()
	if p.UnusedArtifacts > 0 {
		result.Files, result.Notes, err = s.objects(ctx, db, p, now, apply)
		if err != nil {
			return result, err
		}
	}
	if p.Revisions > 0 {
		result.Pruned, _, err = pruneRevisions(ctx, db, p, now, apply)
		if err != nil {
			return result, err
		}
	}
	if p.Runs > 0 || p.Logs > 0 || p.Previews > 0 {
		h, err := PruneHistory(ctx, db, p, now, apply)
		result.Runs, result.Logs, result.Previews = h.Runs, h.Logs, h.Previews
		return result, err
	}
	return result, nil
}

var errRootsChanged = errors.New("database changed during object collection")

func (s Service) objects(ctx context.Context, db *sql.DB, p Policy, now time.Time, apply bool) ([]Category, []string, error) {
	if postgres.IsDB(db) {
		if s.Remote != nil {
			row, err := s.remoteObjects(ctx, db, p, now, apply)
			return []Category{row}, nil, err
		}
		return nil, []string{"Shared objects and local caches excluded. Supply --s3-config offline to include S3."}, nil
	}
	if s.Artifacts == "" {
		return nil, []string{"Artifact files excluded. Supply --artifacts DIR to include them."}, nil
	}
	var rows []Category
	var notes []string
	// A blocking flock cannot honor a report's context deadline. Defer the
	// file estimate if a collector already holds the directory exclusively.
	mode := trySharedStore
	if apply {
		mode = exclusiveStore
	}
	err := withStoreLock(s.Artifacts, mode, func() error {
		var cutoff time.Time
		if p.UnusedArtifacts > 0 {
			base := filepath.Join(s.Artifacts, "sha256")
			info, err := os.Lstat(base)
			if err != nil || !info.IsDir() {
				return errors.New("expected a real sha256 directory")
			}
			owner, err := marker(base)
			if err != nil {
				return err
			}
			id, err := ownerID(ctx, db, s.Path, s.Artifacts)
			if err != nil {
				return err
			}
			if owner != id {
				notes = append(notes, "File collection skipped: this store is shared or has no matching owner.")
			} else if safe, err := s.mark(ctx, db, apply); err != nil {
				return err
			} else if !safe {
				notes = append(notes, "File collection deferred: coordinator submissions may have outstanding agent receipts.")
			} else {
				cutoff = now.Add(-p.UnusedArtifacts)
			}
		}
		if apply && cutoff.IsZero() {
			return nil
		}
		var err error
		rows, err = sweepObjects(ctx, db, s.Artifacts, cutoff, apply)
		return err
	})
	if errors.Is(err, errStoreBusy) || errors.Is(err, errRootsChanged) {
		return rows, append(notes, "File collection deferred: "+err.Error()+"."), nil
	}
	return rows, notes, err
}

// Keep the scans and their invalidation triggers together. A catalog can
// exist without a lease ledger. Sleeping submissions already have a wakeup;
// all other submissions defer collection until receipts are reconciled.
var objectRoots = []struct{ table, scan string }{
	{"run_objects", ""}, // copied in bulk
	{"submissions", ""}, // checked before scanning
	{"wakeups", "SELECT metadata FROM wakeups WHERE metadata IS NOT NULL"},
	{"launch_failures", "SELECT parameters FROM launch_failures JOIN pipeline_runs USING(run)"},
	{"bundles", "SELECT code FROM bundles UNION ALL SELECT metadata FROM bundles"},
	{"trigger_programs", "SELECT code FROM trigger_programs"},
	{"trigger_configs", "SELECT spec FROM trigger_configs"},
	{"trigger_deliveries", "SELECT payload FROM trigger_deliveries WHERE payload IS NOT NULL"},
	{"source_events", "SELECT payload FROM source_events WHERE payload IS NOT NULL"},
}

// Use a disk-backed set rather than loading every checkpoint into Go.
func (s Service) mark(ctx context.Context, db *sql.DB, apply bool) (bool, error) {
	if apply {
		if err := guardObjects(ctx, db); err != nil {
			return false, err
		}
	}
	coordinator, err := hasTable(ctx, db, "submissions")
	if err != nil {
		return false, err
	}
	if coordinator {
		var pending bool
		err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM submissions s
			WHERE NOT EXISTS (SELECT 1 FROM wakeups w WHERE w.run=s.run))`).Scan(&pending)
		if err != nil || pending {
			return false, err
		}
	}
	ddl := `CREATE TEMP TABLE live_objects(digest TEXT PRIMARY KEY) WITHOUT ROWID;
		INSERT OR IGNORE INTO live_objects SELECT digest FROM run_objects`
	if postgres.IsDB(db) {
		ddl = `CREATE TEMP TABLE live_objects(digest TEXT PRIMARY KEY);
			INSERT INTO live_objects SELECT digest FROM run_objects UNION SELECT digest FROM run_exports`
	}
	_, err = db.ExecContext(ctx, ddl)
	if err != nil {
		return false, err
	}
	reader, err := open(ctx, s.Path, postgres.IsDB(db))
	if err != nil {
		return false, err
	}
	defer reader.Close()
	for _, root := range objectRoots {
		if root.scan == "" {
			continue
		}
		exists, err := hasTable(ctx, reader, root.table)
		if err != nil {
			return false, err
		}
		if !exists {
			continue
		}
		if err := markPayloads(ctx, db, reader, root.scan); err != nil {
			return false, err
		}
	}
	return true, nil
}

// Install invalidation only on stores that actually collect objects. The
// marked payloads are immutable or cleared on consumption. Their insertion
// is the only way to add a root. Checking SQLite's global data_version would
// repeatedly abort a large sweep on unrelated telemetry and heartbeat writes.
func guardObjects(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, root := range objectRoots {
		table := root.table
		ok, err := tableExists(ctx, tx, false, table)
		if err != nil {
			return err
		}
		if ok {
			if _, err := tx.ExecContext(ctx, `CREATE TRIGGER IF NOT EXISTS mark_`+table+` AFTER INSERT ON `+table+`
				BEGIN UPDATE storage_identity SET object_epoch=object_epoch+1; END`); err != nil {
				return err
			}
		}
	}
	// A standalone database can acquire coordinator tables during a sweep.
	if _, err := tx.ExecContext(ctx, `CREATE TEMP TABLE sweep_epoch AS
		SELECT object_epoch AS version,schema_version AS schema_id FROM storage_identity,pragma_schema_version`); err != nil {
		return err
	}
	return tx.Commit()
}

func markPayloads(ctx context.Context, db, reader *sql.DB, query string) error {
	rows, err := reader.QueryContext(ctx, query)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var data sql.RawBytes
		if err := rows.Scan(&data); err != nil {
			return err
		}
		artifact.Digests(data, func(d string) {
			if err == nil {
				_, err = db.ExecContext(ctx, `INSERT OR IGNORE INTO live_objects VALUES (?)`, d)
			}
		})
		if err != nil {
			return err
		}
	}
	return rows.Err()
}

// The directory lock excludes producers; a signal or a newly published
// project can still introduce a reference. Recheck under the SQLite writer
// for just one unlink. A new root invalidates the remaining plan.
func removeObject(ctx context.Context, db *sql.DB, digest string, remove func() error) (bool, error) {
	// Cancellation must not release the writer in the middle of the unlink.
	tx, err := db.BeginTx(context.WithoutCancel(ctx), nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var safe bool
	err = tx.QueryRowContext(ctx, `SELECT version=object_epoch AND schema_id=schema_version AND NOT EXISTS
		(SELECT 1 FROM live_objects WHERE digest=?) FROM sweep_epoch, storage_identity, pragma_schema_version`, digest).Scan(&safe)
	if err != nil {
		return false, err
	}
	if !safe {
		return false, errRootsChanged
	}
	if err := remove(); err != nil {
		return false, err
	}
	return true, nil
}
