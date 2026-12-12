package history

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Wake is a candidate, not an ownership lease. The scheduler checks the
// exact waiting version and atomically claims it with a firing or signal.
type Wake struct {
	ID       string
	Version  int
	Ready    int64
	Metadata []byte
}

// NextWake uses an indexed deadline lookup. Avoid loading large resume
// payloads just to decide how long the service may sleep.
func (s *SQLite) NextWake(ctx context.Context, profile string) (Wake, error) {
	var wake Wake
	err := s.readDB().QueryRowContext(ctx, `SELECT run,seq,ready,CASE WHEN ready<=? THEN metadata END
		FROM wakeups WHERE profile=? AND metadata IS NOT NULL ORDER BY ready LIMIT 1`, time.Now().UnixMicro(), profile).
		Scan(&wake.ID, &wake.Version, &wake.Ready, &wake.Metadata)
	if errors.Is(err, sql.ErrNoRows) {
		return Wake{}, nil
	}
	return wake, err
}

// Snooze updates only the service's next check, never the recorded timer.
// A signal may have advanced the same waiting version since NextWake.
func (s *SQLite) Snooze(ctx context.Context, wake Wake, until time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE wakeups SET ready=? WHERE run=? AND seq=? AND ready=?`,
		until.UnixMicro(), wake.ID, wake.Version, wake.Ready)
	return err
}
