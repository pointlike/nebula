package history

import (
	"context"
	"strings"
	"time"

	"nebula/internal/insights"
	"nebula/internal/postgres"
)

// One coordinator owns sampling. Each row accumulates gauges directly from
// raw samples, so restarts, irregular intervals and missed ticks don't give
// sparse buckets the same weight as a full one. REAL avoids integer overflow
// when adding byte counts over a day.
var resolutions = [...]struct{ width, keep time.Duration }{
	{5 * time.Second, 6 * time.Hour},
	{time.Minute, 7 * 24 * time.Hour},
	{time.Hour, 90 * 24 * time.Hour},
	{24 * time.Hour, 365 * 24 * time.Hour},
}

func (s *Store) InitSamples(ctx context.Context) error {
	schema := `CREATE TABLE IF NOT EXISTS system_samples(
		width INTEGER NOT NULL, at INTEGER NOT NULL, n INTEGER NOT NULL,
		ready REAL, running REAL, agents REAL, heap REAL, goroutines REAL,
		pending REAL, bytes REAL, cpu REAL, reserved_cpu REAL, memory REAL, reserved_memory REAL,
		PRIMARY KEY(width,at)
	) WITHOUT ROWID`
	if s.pg {
		// PostgreSQL REAL is only 32 bits. NUMERIC also rounds half up like SQLite.
		schema = postgres.DDL(strings.ReplaceAll(schema, "REAL", "NUMERIC"))
	}
	_, err := s.db.ExecContext(ctx, schema)
	return err
}

func (s *Store) Sample(ctx context.Context, p insights.Sample) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, tier := range resolutions {
		width := tier.width.Microseconds()
		_, err := tx.ExecContext(ctx, `INSERT INTO system_samples AS sample VALUES(?,?,1,?,?,?,?,?,?,?,?,?,?,?)
			ON CONFLICT(width,at) DO UPDATE SET n=sample.n+1,
			ready=sample.ready+excluded.ready,running=sample.running+excluded.running,agents=sample.agents+excluded.agents,
			heap=sample.heap+excluded.heap,goroutines=sample.goroutines+excluded.goroutines,
			pending=sample.pending+excluded.pending,bytes=sample.bytes+excluded.bytes,
			cpu=sample.cpu+excluded.cpu,reserved_cpu=sample.reserved_cpu+excluded.reserved_cpu,
			memory=sample.memory+excluded.memory,reserved_memory=sample.reserved_memory+excluded.reserved_memory`,
			width, p.At/width*width, p.Ready, p.Running, p.Agents, p.HeapBytes, p.Goroutines,
			p.PendingEvents, p.PendingBytes, p.CPUMilli, p.ReservedCPUMilli, p.MemoryBytes, p.ReservedMemory)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM system_samples WHERE width=? AND at<?`,
			width, p.At-tier.keep.Microseconds()); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Samples chooses one resolution for the whole window and coalesces points
// for plotting. Return the actual grouping interval for gap detection and
// zooming. A partially overlapping first bucket includes older samples.
func (s *Store) Samples(ctx context.Context, from, to int64) ([]insights.Sample, int64, error) {
	tier := resolutions[len(resolutions)-1]
	for _, r := range resolutions {
		if time.Since(time.UnixMicro(from)) <= r.keep {
			tier = r
			break
		}
	}
	width := tier.width.Microseconds()
	step := max(1, (to-from+240*width-1)/(240*width)) * width
	rows, err := s.readDB().QueryContext(ctx, `SELECT min(at),
		cast(round(sum(ready)/sum(n)) AS BIGINT),cast(round(sum(running)/sum(n)) AS BIGINT),
		cast(round(sum(agents)/sum(n)) AS BIGINT),cast(round(sum(heap)/sum(n)) AS BIGINT),
		cast(round(sum(goroutines)/sum(n)) AS BIGINT),cast(round(sum(pending)/sum(n)) AS BIGINT),
		cast(round(sum(bytes)/sum(n)) AS BIGINT),cast(round(sum(cpu)/sum(n)) AS BIGINT),
		cast(round(sum(reserved_cpu)/sum(n)) AS BIGINT),cast(round(sum(memory)/sum(n)) AS BIGINT),
		cast(round(sum(reserved_memory)/sum(n)) AS BIGINT)
		FROM system_samples WHERE width=? AND at>=? AND at<? GROUP BY at/? ORDER BY 1`,
		width, from/width*width, to, step)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	points := []insights.Sample{}
	for rows.Next() {
		var p insights.Sample
		err := rows.Scan(&p.At, &p.Ready, &p.Running, &p.Agents, &p.HeapBytes, &p.Goroutines,
			&p.PendingEvents, &p.PendingBytes, &p.CPUMilli, &p.ReservedCPUMilli, &p.MemoryBytes, &p.ReservedMemory)
		if err != nil {
			return nil, 0, err
		}
		points = append(points, p)
	}
	return points, step, rows.Err()
}

// Backlog reads durable counters even after a coordinator restart. Never
// enumerate event payloads, subscription configurations or pending runs.
func (s *Store) Backlog(ctx context.Context) (pending, bytes, oldest, waiting int64, err error) {
	err = s.readDB().QueryRowContext(ctx, `SELECT coalesce(sum(pending),0),coalesce(sum(pending_bytes),0),
		coalesce((SELECT min(received) FROM trigger_deliveries WHERE status='pending'),0),
		(SELECT count(*) FROM wakeups) FROM event_sources`).Scan(&pending, &bytes, &oldest, &waiting)
	return
}
