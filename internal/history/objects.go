package history

import (
	"context"
	"database/sql"
	"slices"
	"strings"

	"nebula/internal/artifact"
	"nebula/internal/engine"
)

const objectSchema = `
CREATE TABLE IF NOT EXISTS storage_identity (
	singleton INTEGER PRIMARY KEY CHECK(singleton=1), id TEXT NOT NULL, object_epoch INTEGER NOT NULL DEFAULT 0
);
INSERT OR IGNORE INTO storage_identity(singleton,id) VALUES(1, lower(hex(randomblob(16))));
CREATE TABLE IF NOT EXISTS run_objects (
	run TEXT NOT NULL, digest TEXT NOT NULL, PRIMARY KEY(run,digest)
) WITHOUT ROWID;`

// Extract references before taking the writer. Private inputs need no preview
// to keep an artifact alive, even across a suspension before its first use.
func objectRefs(e engine.Event) []string {
	var refs []string
	add := func(d string) { refs = append(refs, d) }
	artifact.Digests(e.Input, add)
	for _, a := range e.Attempts {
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
