package postgres

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"nebula/internal/release"
)

const (
	schemaVersion = release.StorageEpoch
	// Scope the transaction lock to the coordination table, so independent
	// schemas on one server don't contend. Reserve key zero for bootstrap.
	writerKey = `1313161813, 'nebula_leader'::regclass::oid::int`
	ttl       = `interval '5 seconds'`
	heartbeat = `INSERT INTO nebula_replicas(replica, seen) VALUES ($1, clock_timestamp())
		ON CONFLICT (replica) DO UPDATE SET seen = excluded.seen`
)

func (c *Cluster) initialize(ctx context.Context) error {
	tx, err := c.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(1313161813, 0)`); err != nil {
		return err
	}
	var fresh bool
	if err := tx.QueryRowContext(ctx, `SELECT to_regclass('nebula_leader') IS NULL`).Scan(&fresh); err != nil {
		return err
	}
	if fresh {
		if _, err := tx.ExecContext(ctx, `
			CREATE TABLE nebula_leader (
				singleton boolean PRIMARY KEY CHECK(singleton), version integer NOT NULL,
				epoch bigint NOT NULL, owner text NOT NULL, replica text NOT NULL, expires timestamptz NOT NULL,
				sweeping boolean NOT NULL DEFAULT false
			);
			CREATE TABLE nebula_leadership (
				epoch bigint PRIMARY KEY, replica text NOT NULL, acquired timestamptz NOT NULL
			);
			CREATE TABLE nebula_replicas (replica text PRIMARY KEY, seen timestamptz NOT NULL);
			INSERT INTO nebula_leader VALUES (true, 1, 0, '', '', 'epoch')`); err != nil {
			return err
		}
	}
	var version int
	if err := tx.QueryRowContext(ctx, `SELECT version FROM nebula_leader WHERE singleton`).Scan(&version); err != nil {
		return err
	}
	if version != schemaVersion {
		return fmt.Errorf("postgres: unsupported schema version %d (want %d)", version, schemaVersion)
	}
	if _, err := tx.ExecContext(ctx, heartbeat, c.replica); err != nil {
		return err
	}
	return tx.Commit()
}

// ErrSweepInterrupted distinguishes an abandoned maintenance interlock
// from an ordinary standby. Only an operator may clear it after recovery.
var ErrSweepInterrupted = errors.New("postgres: an interrupted S3 sweep blocks election; see deploy/README.md for recovery")

// Acquire tries once and returns (nil, nil) on standby. Never queue a
// promotion behind an admitted writer, even after its lease has expired.
func (c *Cluster) Acquire(ctx context.Context) (*Lease, error) {
	owner := rand.Text()
	var epoch sql.NullInt64
	var interrupted bool
	err := c.db.QueryRowContext(ctx, `WITH presence AS (`+heartbeat+`),
		won AS (
			UPDATE nebula_leader SET epoch=epoch+1, replica=$1, owner=$2, expires=clock_timestamp()+`+ttl+`
			WHERE singleton AND version=$3 AND NOT sweeping AND expires<=clock_timestamp()
				AND pg_try_advisory_xact_lock(`+writerKey+`)
			RETURNING epoch, replica
		), recorded AS (
			INSERT INTO nebula_leadership SELECT epoch,replica,clock_timestamp() FROM won RETURNING epoch
		)
		SELECT (SELECT epoch FROM recorded), sweeping AND expires<=clock_timestamp()
		FROM nebula_leader WHERE singleton`,
		c.replica, owner, schemaVersion).Scan(&epoch, &interrupted)
	if err != nil {
		return nil, failure(err)
	}
	if epoch.Valid {
		return c.register(epoch.Int64, owner)
	}
	if interrupted {
		return nil, ErrSweepInterrupted
	}
	return nil, nil
}

// Renew cannot resurrect an expired lease. Heartbeats don't take the writer
// lock, so a slow but healthy transaction need not cause a failover.
func (l *Lease) Renew(ctx context.Context) error {
	t := l.term
	if t.retired.Load() {
		return errLost
	}
	res, err := t.cluster.db.ExecContext(ctx, `WITH presence AS (`+heartbeat+`)
		UPDATE nebula_leader SET expires=clock_timestamp()+`+ttl+`
		WHERE singleton AND owner=$2 AND epoch=$3 AND version=$4 AND expires>clock_timestamp()`,
		t.cluster.replica, t.owner, t.epoch, schemaVersion)
	if err := check(res, err); err != nil {
		t.retire()
		return err
	}
	return nil
}

// Release retires local pools even if the server is unreachable. The server
// side expiry is serialized with writers and conditional on this exact term.
func (l *Lease) Release(ctx context.Context) error {
	t := l.term
	t.retire()
	tx, err := t.cluster.db.BeginTx(ctx, nil)
	if err != nil {
		return failure(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(`+writerKey+`)`); err != nil {
		return failure(err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE nebula_leader SET expires=clock_timestamp(), owner='', replica=''
		WHERE singleton AND owner=$1 AND epoch=$2`, t.owner, t.epoch); err != nil {
		return failure(err)
	}
	return failure(tx.Commit())
}

func check(res sql.Result, err error) error {
	if err != nil {
		return failure(err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return failure(err)
	}
	if n != 1 {
		return errLost
	}
	return nil
}

// Status contains no authority tokens. Timestamps are Unix microseconds.
type Status struct {
	Leader   string       `json:"leader"`
	Epoch    int64        `json:"epoch"`
	Expires  int64        `json:"expires"`
	History  []Leadership `json:"history"`
	Replicas []Replica    `json:"replicas"`
}

type Leadership struct {
	Leader string `json:"leader"`
	Epoch  int64  `json:"epoch"`
	At     int64  `json:"at"`
}

type Replica struct {
	ID       string `json:"id"`
	LastSeen int64  `json:"lastSeen"`
}

func (c *Cluster) Status(ctx context.Context) (Status, error) {
	var s Status
	var history, replicas []byte
	err := c.db.QueryRowContext(ctx, `SELECT
		CASE WHEN expires>clock_timestamp() THEN replica ELSE '' END, epoch,
		(extract(epoch FROM expires)*1000000)::bigint,
		(SELECT coalesce(json_agg(h),'[]') FROM (
			SELECT epoch, replica AS leader, (extract(epoch FROM acquired)*1000000)::bigint AS at
			FROM nebula_leadership ORDER BY epoch DESC LIMIT 16) h),
		(SELECT coalesce(json_agg(r),'[]') FROM (
			SELECT replica AS id, (extract(epoch FROM seen)*1000000)::bigint AS "lastSeen"
			FROM nebula_replicas WHERE seen>clock_timestamp()-interval '15 seconds' ORDER BY replica) r)
		FROM nebula_leader WHERE singleton`).Scan(&s.Leader, &s.Epoch, &s.Expires, &history, &replicas)
	if err == nil {
		err = json.Unmarshal(history, &s.History)
	}
	if err == nil {
		err = json.Unmarshal(replicas, &s.Replicas)
	}
	return s, failure(err)
}
