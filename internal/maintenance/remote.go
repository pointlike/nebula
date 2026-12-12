package maintenance

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"nebula/internal/artifact"
)

// RegisterRemote is called at coordinator startup before the first upload.
func RegisterRemote(ctx context.Context, path string, store *artifact.Store) error {
	db, err := open(ctx, path, true)
	if err != nil {
		return err
	}
	defer db.Close()
	return bindRemote(ctx, db, store, true)
}

func bindRemote(ctx context.Context, db *sql.DB, store *artifact.Store, create bool) error {
	var id string
	if err := db.QueryRowContext(ctx, `SELECT id FROM storage_identity WHERE singleton=1`).Scan(&id); err != nil {
		return err
	}
	return store.BindRemote(ctx, id, create)
}

// Materialize a complete inventory before any deletion. Batch inserts and
// keep the inventory in PostgreSQL so memory is bounded by the page size.
func (s Service) inventory(ctx context.Context, db *sql.DB, verify bool) error {
	var namespace string
	if err := db.QueryRowContext(ctx, `SELECT namespace FROM archive_binding WHERE singleton`).Scan(&namespace); err != nil {
		return err
	}
	if namespace != s.Remote.Namespace() {
		return errors.New("S3 location differs from the journal's registered archive")
	}
	if err := bindRemote(ctx, db, s.Remote, false); err != nil {
		return err
	}
	if _, err := db.ExecContext(ctx, `CREATE TEMP TABLE remote_objects (
		digest TEXT PRIMARY KEY, size BIGINT NOT NULL, modified TIMESTAMPTZ NOT NULL, etag TEXT NOT NULL)`); err != nil {
		return err
	}
	batch := make([]artifact.RemoteObject, 0, objectBatch)
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		data, err := json.Marshal(batch)
		if err != nil {
			return err
		}
		_, err = db.ExecContext(ctx, `INSERT INTO pg_temp.remote_objects
			SELECT * FROM json_to_recordset(?::json) AS o("Digest" text,"Size" bigint,"Modified" timestamptz,"ETag" text)`, string(data))
		batch = batch[:0]
		return err
	}
	err := s.Remote.WalkRemote(ctx, func(obj artifact.RemoteObject) error {
		if verify {
			ref := artifact.Ref{Kind: "tree", Digest: obj.Digest, Size: obj.Size}
			if err := s.Remote.Verify(ctx, ref); err != nil {
				return fmt.Errorf("%s: %w", obj.Digest, err)
			}
		}
		batch = append(batch, obj)
		if len(batch) == cap(batch) {
			return flush()
		}
		return nil
	})
	if err != nil {
		return err
	}
	return flush()
}

// VerifyRemote also detects missing exports. An arbitrary digest in user
// input is a conservative retention root, not proof of an existing object.
func (s Service) VerifyRemote(ctx context.Context) error {
	db, err := Open(ctx, s.Path)
	if err != nil {
		return err
	}
	defer db.Close()
	if err := s.inventory(ctx, db, true); err != nil {
		return err
	}
	var missing string
	err = db.QueryRowContext(ctx, `SELECT digest FROM run_exports e WHERE NOT EXISTS (
		SELECT 1 FROM pg_temp.remote_objects o WHERE o.digest=e.digest AND o.size=e.size) LIMIT 1`).Scan(&missing)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return fmt.Errorf("missing or inconsistent S3 export %s", missing)
}

func (s Service) remoteObjects(ctx context.Context, db *sql.DB, p Policy, now time.Time, apply bool) (Category, error) {
	row := Category{Name: "S3 artifacts"}
	if err := s.inventory(ctx, db, false); err != nil {
		return row, err
	}
	if err := db.QueryRowContext(ctx, `SELECT coalesce(sum(size),0) FROM pg_temp.remote_objects`).Scan(&row.Bytes); err != nil || p.UnusedArtifacts == 0 {
		return row, err
	}
	ok, err := s.mark(ctx, db, false)
	if err != nil {
		return row, err
	}
	if !ok {
		return row, errors.New("reconcile outstanding submissions before S3 collection")
	}
	cutoff := now.Add(-p.UnusedArtifacts)
	const candidates = ` FROM pg_temp.remote_objects o WHERE modified < ? AND NOT EXISTS (
		SELECT 1 FROM pg_temp.live_objects l WHERE l.digest=o.digest)`
	var count int64
	if err := db.QueryRowContext(ctx, `SELECT coalesce(sum(size),0),count(*)`+candidates, cutoff).Scan(&row.Reclaimable, &count); err != nil || !apply || count == 0 {
		return row, err
	}
	// If a paused collector lost its lease between checking and deleting,
	// another writer could reuse the very same content (and ETag). Persist
	// the interlock through crashes and ambiguous DELETEs. Only release it
	// after the endpoint has acknowledged every deletion.
	if _, err := db.ExecContext(ctx, `UPDATE nebula_leader SET sweeping=true WHERE singleton`); err != nil {
		return row, err
	}
	after := ""
	for {
		page, err := db.QueryContext(ctx, `SELECT digest,etag`+candidates+` AND digest>? ORDER BY digest LIMIT 128`, cutoff, after)
		if err != nil {
			return row, err
		}
		var batch []artifact.RemoteObject
		for page.Next() {
			var obj artifact.RemoteObject
			if err := page.Scan(&obj.Digest, &obj.ETag); err != nil {
				page.Close()
				return row, err
			}
			batch = append(batch, obj)
		}
		if err := page.Err(); err != nil {
			return row, err
		}
		if len(batch) == 0 {
			break
		}
		for _, obj := range batch {
			if err := s.Remote.DeleteRemote(ctx, obj); err != nil {
				return row, fmt.Errorf("S3 cleanup interrupted; election remains fenced: %w", err)
			}
			after = obj.Digest
		}
	}
	_, err = db.ExecContext(ctx, `UPDATE nebula_leader SET sweeping=false WHERE singleton`)
	return row, err
}
