package cluster

import (
	"context"

	"nebula/internal/artifact"
)

// LeaderActive checks the current PostgreSQL term on the primary's clock
// without taking the writer fence or reading replica and election history.
func (l *Ledger) LeaderActive(ctx context.Context, epoch int64) (bool, error) {
	var active bool
	err := l.readers.QueryRowContext(ctx, `SELECT epoch=? AND expires>clock_timestamp()
		FROM nebula_leader WHERE singleton`, epoch).Scan(&active)
	return active, err
}

// CheckRemote reads just the S3 ownership marker. Never claim a missing one.
func (l *Ledger) CheckRemote(ctx context.Context, store *artifact.Store) error {
	var id string
	if err := l.readers.QueryRowContext(ctx, `SELECT id FROM storage_identity WHERE singleton=1`).Scan(&id); err != nil {
		return err
	}
	return store.BindRemote(ctx, id, false)
}
