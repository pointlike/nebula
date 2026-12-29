package postgres

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"net"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

// Use a private schema, even when other packages share the test database.
func testDSN(t testing.TB) string {
	t.Helper()
	dsn := os.Getenv("NEBULA_TEST_POSTGRES")
	if dsn == "" {
		t.Skip("set NEBULA_TEST_POSTGRES to run PostgreSQL integration tests")
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	schema := "driver_" + strings.ToLower(rand.Text())
	if _, err := db.ExecContext(t.Context(), `CREATE SCHEMA `+schema); err != nil {
		db.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		defer db.Close()
		if _, err := db.Exec(`DROP SCHEMA ` + schema + ` CASCADE`); err != nil {
			t.Error(err)
		}
	})
	if u, err := url.Parse(dsn); err == nil && (u.Scheme == "postgres" || u.Scheme == "postgresql") {
		q := u.Query()
		q.Set("search_path", schema)
		u.RawQuery = q.Encode()
		return u.String()
	}
	return dsn + " search_path=" + schema
}

func replica(t testing.TB, dsn, name string) *Cluster {
	t.Helper()
	c, err := Open(t.Context(), dsn, name)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func elect(t testing.TB, c *Cluster) *Lease {
	t.Helper()
	l, err := c.Acquire(t.Context())
	if err != nil || l == nil {
		t.Fatalf("acquire: lease %v, error %v", l, err)
	}
	t.Cleanup(func() { l.Release(context.Background()) })
	return l
}

func pool(t testing.TB, l *Lease, ro bool) *sql.DB {
	t.Helper()
	db, err := DB(l.Path, ro)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if !IsDB(db) || db.Stats().OpenConnections != 0 {
		t.Fatal("expected a lazy store pool")
	}
	return db
}

func exec(t testing.TB, db *sql.DB, q string, args ...any) {
	t.Helper()
	if _, err := db.ExecContext(t.Context(), q, args...); err != nil {
		t.Fatal(err)
	}
}

func TestElection(t *testing.T) {
	dsn := testDSN(t)
	ctx := t.Context()
	a, b := replica(t, dsn, "alpha"), replica(t, dsn, "beta")
	s, err := a.Status(ctx)
	if err != nil || s.Epoch != 0 || s.Leader != "" || len(s.History) != 0 || len(s.Replicas) != 2 {
		t.Fatalf("before acquisition: %+v, %v", s, err)
	}
	start := make(chan struct{})
	won := make(chan *Lease, 2)
	for _, c := range []*Cluster{a, b} {
		go func() {
			<-start
			l, err := c.Acquire(ctx)
			if err != nil {
				t.Error(err)
			}
			won <- l
		}()
	}
	close(start)
	l, other := <-won, <-won
	if (l == nil) == (other == nil) {
		t.Fatal("expected exactly one winner")
	}
	if l == nil {
		l = other
	}
	if err := l.Renew(ctx); err != nil {
		t.Fatal(err)
	}
	s, err = b.Status(ctx)
	if err != nil || s.Leader != l.term.cluster.replica || s.Epoch != l.Epoch ||
		len(s.History) != 1 || s.History[0].Leader != s.Leader || s.History[0].Epoch != l.Epoch ||
		s.Expires <= s.History[0].At || s.Replicas[0].ID != "alpha" || s.Replicas[0].LastSeen <= 0 {
		t.Fatalf("after acquisition: %+v, %v", s, err)
	}
	db := pool(t, l, false)
	exec(t, db, `CREATE TABLE changes (v bigint)`)
	stmt, err := db.PrepareContext(ctx, `INSERT INTO changes VALUES(?)`)
	if err != nil {
		t.Fatal(err)
	}
	defer stmt.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT INTO changes VALUES(1)`); err != nil {
		t.Fatal(err)
	}
	// Local retirement precedes even a failed server-side release.
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := l.Release(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("release: %v", err)
	}
	if _, err := tx.Exec(`INSERT INTO changes VALUES(2)`); !errors.Is(err, errLost) {
		t.Fatalf("retired tx: %v", err)
	}
	if err := tx.Commit(); !errors.Is(err, errLost) {
		t.Fatalf("retired commit: %v", err)
	}
	if !IsPath(l.Path) || strings.Contains(l.Path, dsn) || IsDB(a.db) {
		t.Fatal("unexpected path or driver")
	}
	if _, err := DB(l.Path, false); !errors.Is(err, errLost) {
		t.Fatalf("retired key: %v", err)
	}
	if _, err := stmt.Exec(3); !errors.Is(err, errLost) {
		t.Fatalf("retired prepared write: %v", err)
	}
	if err := l.Release(ctx); err != nil {
		t.Fatal(err)
	}
	next := elect(t, l.term.cluster)
	if l.Path == next.Path || next.Epoch <= l.Epoch {
		t.Fatal("same-process re-election reused an authority token")
	}
	if _, err := db.Exec(`INSERT INTO changes VALUES(4)`); !errors.Is(err, errLost) {
		t.Fatalf("old connection: %v", err)
	}
	if err := l.Release(ctx); err != nil {
		t.Fatal(err)
	}
	if err := next.Renew(ctx); err != nil {
		t.Fatalf("old release affected new term: %v", err)
	}
	exec(t, a.db, `UPDATE nebula_leader SET version=999`)
	if bad, err := Open(ctx, dsn, "gamma"); err == nil || !Error(err) {
		t.Fatalf("incompatible schema accepted: %v, %v", bad, err)
	}
}

func TestFence(t *testing.T) {
	dsn := testDSN(t)
	ctx := t.Context()
	a, b := replica(t, dsn, "same"), replica(t, dsn, "same")
	l := elect(t, a)
	db, other := pool(t, l, false), pool(t, l, false)
	exec(t, db, `CREATE TABLE changes (v bigint)`)
	stmt, err := other.PrepareContext(ctx, `INSERT INTO changes VALUES(?) RETURNING v`)
	if err != nil {
		t.Fatal(err)
	}
	defer stmt.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT INTO changes VALUES(1)`); err != nil {
		t.Fatal(err)
	}
	// A second pool must serialize even when the stores are different.
	wait, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	if _, err := other.ExecContext(wait, `INSERT INTO changes VALUES(2)`); err == nil || wait.Err() == nil {
		t.Fatalf("second writer did not wait for the first: %v", err)
	}
	if err := l.Renew(ctx); err != nil {
		t.Fatal(err)
	}
	// Expire on the server while the process still believes it is leader.
	exec(t, a.db, `UPDATE nebula_leader SET expires='epoch'`)
	probe, stop := context.WithTimeout(ctx, time.Second)
	defer stop()
	if lease, err := b.Acquire(probe); err != nil || lease != nil {
		t.Fatalf("standby must not block or win during a transaction: %v %v", lease, err)
	}
	if err := tx.Commit(); !errors.Is(err, errLost) {
		t.Fatalf("expired commit: %v", err)
	}
	next := elect(t, b)
	if next.Epoch <= l.Epoch {
		t.Fatal("non-monotonic epoch")
	}
	var v int
	if _, err := db.Exec(`INSERT INTO changes VALUES(3)`); !errors.Is(err, errLost) {
		t.Fatalf("stale autocommit: %v", err)
	}
	if err := db.QueryRow(`WITH w AS (INSERT INTO changes VALUES(4) RETURNING v) SELECT v FROM w`).Scan(&v); !errors.Is(err, errLost) {
		t.Fatalf("stale Query: %v", err)
	}
	if err := stmt.QueryRow(5).Scan(&v); !errors.Is(err, errLost) {
		t.Fatalf("stale prepared Query: %v", err)
	}
	if _, err := stmt.Exec(6); !errors.Is(err, errLost) {
		t.Fatalf("stale prepared Exec: %v", err)
	}
	if err := l.Renew(ctx); !errors.Is(err, errLost) {
		t.Fatalf("renewal resurrected stale term: %v", err)
	}
	fresh := pool(t, next, false)
	if err := fresh.QueryRow(`INSERT INTO changes VALUES(7) RETURNING v`).Scan(&v); err != nil || v != 7 {
		t.Fatalf("new writer: %d %v", v, err)
	}
	if err := fresh.QueryRow(`SELECT COUNT(*) FROM changes`).Scan(&v); err != nil || v != 1 {
		t.Fatalf("unexpected writes: count %d %v", v, err)
	}
}

func TestStore(t *testing.T) {
	ctx := t.Context()
	l := elect(t, replica(t, testDSN(t), "alpha"))
	db, reader := pool(t, l, false), pool(t, l, true)
	exec(t, db, DDL(`CREATE TABLE payload (
		id INTEGER PRIMARY KEY AUTOINCREMENT, flag INTEGER, body BLOB UNIQUE
	); CREATE TABLE foo (k TEXT PRIMARY KEY) WITHOUT ROWID;`))
	stmt, err := db.PrepareContext(ctx, `INSERT OR IGNORE INTO payload(flag, body) VALUES(?2, :data) RETURNING id;`)
	if err != nil {
		t.Fatal(err)
	}
	defer stmt.Close()
	data := []byte{0, '\\', 255}
	var id int
	if err := stmt.QueryRow(99, true, sql.Named("data", data)).Scan(&id); err != nil || id != 1 {
		t.Fatalf("prepared insert: id %d, %v", id, err)
	}
	if err := stmt.QueryRow(99, false, sql.Named("data", data)).Scan(&id); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("conflict: %v", err)
	}
	var flag bool
	var body []byte
	err = reader.QueryRow(`SELECT flag, body FROM payload WHERE id=?1 AND ?1=:id::bigint AND :id=?`,
		1, sql.Named("id", 1), 1).Scan(&flag, &body)
	if err != nil || !flag || !bytes.Equal(body, data) {
		t.Fatalf("read: %v %x %v", flag, body, err)
	}
	exec(t, reader, `SELECT set_config('default_transaction_read_only', 'off', false)`)
	if _, err := reader.Exec(`DELETE FROM payload`); !Error(err) {
		t.Fatalf("read-only Exec: %v", err)
	}
	tx, err := reader.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := tx.QueryRow(`DELETE FROM payload RETURNING id`).Scan(&id); !Error(err) {
		t.Fatalf("read-only tx: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO foo VALUES('x'); /* comment */ COMMIT; DELETE FROM payload`); err == nil {
		t.Fatal("transaction control in batch accepted")
	}
	if err := db.QueryRow(`SELECT count(*) FROM foo`).Scan(&id); err != nil || id != 0 {
		t.Fatalf("partial batch: %d %v", id, err)
	}
}

func TestReturningKeepsFenceUntilClose(t *testing.T) {
	dsn := testDSN(t)
	a, b := replica(t, dsn, "a"), replica(t, dsn, "b")
	l := elect(t, a)
	db := pool(t, l, false)
	exec(t, db, `CREATE TABLE changes (v bigint)`)
	rows, err := db.Query(`INSERT INTO changes VALUES (1), (2) RETURNING v`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if !rows.Next() {
		t.Fatal("expected a row", rows.Err())
	}
	exec(t, a.db, `UPDATE nebula_leader SET expires='epoch'`)
	if other, err := b.Acquire(t.Context()); err != nil || other != nil {
		t.Fatalf("premature promotion: %v %v", other, err)
	}
	if err := rows.Close(); !errors.Is(err, errLost) {
		t.Fatalf("stale autocommit close: %v", err)
	}
	next := elect(t, b)
	var count int
	if err := pool(t, next, true).QueryRow(`SELECT COUNT(*) FROM changes`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("stale rows persisted: %d %v", count, err)
	}
}

// Disconnect only the lazy writer pool. Leave control traffic and every
// other session alone, even when sharing an external integration database.
type cutWriter struct {
	dialer
	first chan net.Conn
}

func (d cutWriter) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	c, err := d.dialer.DialContext(ctx, network, addr)
	if err == nil {
		select {
		case d.first <- c:
		default:
		}
	}
	return c, err
}

func TestWriterDisconnect(t *testing.T) {
	ctx := t.Context()
	c := replica(t, testDSN(t), "writer")
	cut := cutWriter{dialer{idle: 5 * time.Second}, make(chan net.Conn, 1)}
	c.source.Dialer(cut)
	db := pool(t, elect(t, c), false)
	exec(t, db, `CREATE TABLE receipts (id integer PRIMARY KEY)`)
	exec(t, db, `INSERT INTO receipts VALUES (1)`)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO receipts VALUES (2)`); err != nil {
		t.Fatal(err)
	}
	select {
	case conn := <-cut.first:
		if err := conn.Close(); err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatal("writer never connected")
	}
	if err := tx.Commit(); !Error(err) {
		t.Fatalf("lost connection at commit: %v", err)
	}
	// Reconnect through the same pool. Only the acknowledged insert survived;
	// retrying the interrupted transaction must not collide with a stale row.
	exec(t, db, `INSERT INTO receipts VALUES (2)`)
	var count int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM receipts`).Scan(&count); err != nil || count != 2 {
		t.Fatalf("recovered receipts: count=%d, error=%v", count, err)
	}
}

func TestStalledSocket(t *testing.T) {
	c, remote := net.Pipe()
	defer c.Close()
	defer remote.Close()
	s := socket{Conn: c, idle: 20 * time.Millisecond}
	if err := s.SetDeadline(time.Time{}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Read(make([]byte, 1)); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("stalled read: %v", err)
	}
}

func BenchmarkStore(b *testing.B) {
	l := elect(b, replica(b, testDSN(b), "benchmark"))
	db := pool(b, l, false)
	exec(b, db, `CREATE TABLE writes (v bigint)`)
	b.ReportAllocs()
	for b.Loop() {
		if _, err := db.Exec(`INSERT INTO writes VALUES (?)`, 1); err != nil {
			b.Fatal(err)
		}
	}
}
