package history

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"strings"

	"nebula/internal/artifact"
	"nebula/internal/engine"
)

const objectSchema = `
CREATE TABLE IF NOT EXISTS storage_identity (
	singleton INTEGER PRIMARY KEY CHECK(singleton=1), id TEXT NOT NULL, object_epoch INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS run_objects (
	run TEXT NOT NULL, digest TEXT NOT NULL, PRIMARY KEY(run,digest)
) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS run_exports (
	run TEXT NOT NULL, digest TEXT NOT NULL, size INTEGER NOT NULL, PRIMARY KEY(run,digest)
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS object_runs ON run_objects(digest,run);
CREATE INDEX IF NOT EXISTS export_runs ON run_exports(digest,run);`

// GC roots may occur anywhere in user input. Download rights come only
// from committed outputs of the built-in tree-producing handlers.
func exports(e engine.Event) []artifact.Ref {
	if e.Kind == engine.ChildCompleted {
		// A child with a built-in's name is not that trusted handler.
		return nil
	}
	var out []artifact.Ref
	for _, r := range e.Results {
		switch r.Handler {
		case "exec", "snapshot", "workspace.snapshot":
			var ref artifact.Ref
			if r.Error == "" && json.Unmarshal(r.Output, &ref) == nil && ref.Kind == "tree" && ref.Digest != "" {
				out = append(out, ref)
			}
		}
	}
	return out
}

func (s *Store) Exports(ctx context.Context, id, after string) ([]artifact.Ref, error) {
	rows, err := s.readers.QueryContext(ctx, "SELECT digest,size FROM run_exports WHERE run=? AND digest>? ORDER BY digest LIMIT 100", id, after)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []artifact.Ref{}
	for rows.Next() {
		ref := artifact.Ref{Kind: "tree"}
		if err := rows.Scan(&ref.Digest, &ref.Size); err != nil {
			return nil, err
		}
		out = append(out, ref)
	}
	return out, rows.Err()
}

func (s *Store) HasExport(ctx context.Context, id, digest string) bool {
	return s.readers.QueryRowContext(ctx, `SELECT 1 FROM run_exports WHERE run=? AND digest=?`, id, digest).Scan(new(int)) == nil
}

// ChildArtifacts finds references in a returned value backed by an actual
// export in that subtree. JSON alone proves neither provenance nor size.
func (s *Store) ChildArtifacts(ctx context.Context, child string, output json.RawMessage) ([]artifact.Ref, error) {
	var digests []string
	artifact.Digests(output, func(d string) { digests = append(digests, d) })
	if len(digests) == 0 {
		return nil, nil
	}
	data, err := json.Marshal(digests)
	if err != nil {
		return nil, err
	}
	digestsSQL := `SELECT value FROM json_each(?)`
	if s.pg {
		digestsSQL = `SELECT json_array_elements_text(CAST(? AS json))`
	}
	rows, err := s.readers.QueryContext(ctx, `WITH RECURSIVE tree(id) AS (
		SELECT CAST(? AS TEXT) UNION SELECT c.child FROM tree JOIN child_runs c ON c.parent=tree.id
	)
	SELECT DISTINCT e.digest,e.size FROM tree CROSS JOIN run_exports e
	WHERE e.run=tree.id AND e.digest IN (`+digestsSQL+`)`, child, string(data))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var refs []artifact.Ref
	for rows.Next() {
		ref := artifact.Ref{Kind: "tree"}
		if err := rows.Scan(&ref.Digest, &ref.Size); err != nil {
			return nil, err
		}
		refs = append(refs, ref)
	}
	return refs, rows.Err()
}

// Extract references before taking the writer. Private inputs need no preview
// to keep an artifact alive, even across a suspension before its first use.
func objectRefs(e engine.Event) []string {
	var refs []string
	add := func(d string) { refs = append(refs, d) }
	artifact.Digests(e.Input, add)
	artifact.Digests(e.ChildOutput, add)
	for _, c := range e.Children {
		artifact.Digests(c.Input, add)
	}
	for _, a := range e.StepCommands() {
		artifact.Digests(a.Input, add)
	}
	for _, r := range e.Results {
		artifact.Digests(r.Output, add)
	}
	return refs
}

func recordObjects(ctx context.Context, tx *sql.Tx, id string, refs []string) error {
	for batch := range slices.Chunk(refs, 128) {
		args := make([]any, 1, len(batch)+1)
		args[0] = id
		for _, d := range batch {
			args = append(args, d)
		}
		query := `INSERT OR IGNORE INTO run_objects VALUES(?1,?)` + strings.Repeat(",(?1,?)", len(batch)-1)
		if _, err := tx.ExecContext(ctx, query, args...); err != nil {
			return err
		}
	}
	return nil
}
