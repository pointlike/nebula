package postgres

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
)

// Keep the lib/pq optional interfaces used by database/sql. Never expose
// pq's legacy Exec or Query methods on a guarded connection.
type pqConn interface {
	driver.Conn
	driver.ConnBeginTx
	driver.ConnPrepareContext
	driver.ExecerContext
	driver.QueryerContext
	driver.Pinger
	driver.SessionResetter
	driver.Validator
}

type conn struct {
	pqConn
	*connector
	inTx bool
}

func (d *connector) Connect(ctx context.Context) (driver.Conn, error) {
	if d.term.retired.Load() {
		return nil, errLost
	}
	raw, err := d.term.cluster.source.Connect(ctx)
	if err != nil {
		return nil, failure(err)
	}
	return &conn{pqConn: raw.(pqConn), connector: d}, nil
}

func (c *conn) Ping(ctx context.Context) error {
	if c.term.retired.Load() {
		return errLost
	}
	return failure(c.pqConn.Ping(ctx))
}

func (c *conn) Begin() (driver.Tx, error) {
	return c.BeginTx(context.Background(), driver.TxOptions{})
}

func (c *conn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	if c.term.retired.Load() {
		return nil, errLost
	}
	opts.ReadOnly = opts.ReadOnly || c.readOnly
	if opts.ReadOnly {
		if opts.Isolation == 0 {
			opts.Isolation = driver.IsolationLevel(sql.LevelRepeatableRead)
		}
	} else {
		// The guard must see a fresh snapshot AFTER waiting for the lock.
		if opts.Isolation != 0 && opts.Isolation != driver.IsolationLevel(sql.LevelReadCommitted) {
			return nil, errors.New("postgres: writer requires read committed isolation")
		}
		opts.Isolation = driver.IsolationLevel(sql.LevelReadCommitted)
	}
	raw, err := c.pqConn.BeginTx(ctx, opts)
	if err != nil {
		return nil, failure(err)
	}
	if !opts.ReadOnly {
		_, err = c.pqConn.ExecContext(ctx, `SELECT pg_advisory_xact_lock(`+writerKey+`)`, nil)
		if err == nil {
			err = c.guard(ctx)
		}
		if err != nil {
			raw.Rollback()
			return nil, failure(err)
		}
	}
	c.inTx = true
	return &transaction{raw, c, ctx, opts.ReadOnly}, nil
}

func (c *conn) guard(ctx context.Context) error {
	if c.term.retired.Load() {
		return errLost
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	err := check(c.pqConn.ExecContext(ctx, `SELECT 1 FROM nebula_leader
		WHERE singleton AND owner=$1 AND epoch=$2 AND version=$3 AND expires>clock_timestamp()`,
		[]driver.NamedValue{{Value: c.term.owner}, {Value: c.term.epoch}, {Value: int64(schemaVersion)}}))
	if c.term.retired.Load() {
		return errLost
	}
	return err
}

type transaction struct {
	raw      driver.Tx
	conn     *conn
	ctx      context.Context
	readOnly bool
}

func (tx *transaction) Rollback() error {
	tx.conn.inTx = false
	return failure(tx.raw.Rollback())
}

func (tx *transaction) Commit() error {
	if !tx.readOnly {
		if err := tx.conn.guard(tx.ctx); err != nil {
			tx.Rollback()
			return err
		}
	}
	tx.conn.inTx = false
	err := tx.raw.Commit()
	// An ambiguous COMMIT must never make database/sql replay an implicit
	// transaction. pq marks the underlying connection invalid on disconnect.
	if errors.Is(err, driver.ErrBadConn) {
		return failure(errors.New("postgres: connection lost during commit"))
	}
	return failure(err)
}

// Even Query can write (RETURNING, modifying CTEs, functions). Always hold
// the writer fence through completion, including the lifetime of result rows.
func (c *conn) implicit(ctx context.Context) (driver.Tx, error) {
	if c.term.retired.Load() {
		return nil, errLost
	}
	// Readers also get explicit READ ONLY transactions: a mutable session
	// default cannot guarantee the restriction on a reused connection.
	if c.inTx {
		return nil, nil
	}
	return c.BeginTx(ctx, driver.TxOptions{})
}

func (c *conn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	q, err := compile(query)
	if err != nil {
		return nil, err
	}
	return c.exec(ctx, q, args, nil)
}

func (c *conn) exec(ctx context.Context, q plan, args []driver.NamedValue, stmt driver.StmtExecContext) (driver.Result, error) {
	args, err := q.bind(args)
	if err != nil {
		return nil, err
	}
	tx, err := c.implicit(ctx)
	if err != nil {
		return nil, err
	}
	var result driver.Result
	if stmt != nil {
		result, err = stmt.ExecContext(ctx, args)
	} else {
		result, err = c.pqConn.ExecContext(ctx, q.sql, args)
	}
	if tx != nil {
		if err != nil {
			tx.Rollback()
		} else {
			err = tx.Commit()
		}
	}
	return result, failure(err)
}

func (c *conn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	q, err := compile(query)
	if err != nil {
		return nil, err
	}
	return c.query(ctx, q, args, nil)
}

func (c *conn) query(ctx context.Context, q plan, args []driver.NamedValue, stmt driver.StmtQueryContext) (driver.Rows, error) {
	args, err := q.bind(args)
	if err != nil {
		return nil, err
	}
	tx, err := c.implicit(ctx)
	if err != nil {
		return nil, err
	}
	var r driver.Rows
	if stmt != nil {
		r, err = stmt.QueryContext(ctx, args)
	} else {
		r, err = c.pqConn.QueryContext(ctx, q.sql, args)
	}
	if err != nil {
		if tx != nil {
			tx.Rollback()
		}
		return nil, failure(err)
	}
	if tx == nil {
		return r, nil
	}
	return &rows{pqRows: r.(pqRows), tx: tx}, nil
}

type pqRows interface {
	driver.RowsNextResultSet
	driver.RowsColumnTypeDatabaseTypeName
	driver.RowsColumnTypeLength
	driver.RowsColumnTypePrecisionScale
	driver.RowsColumnTypeScanType
}

type rows struct {
	pqRows
	tx     driver.Tx
	failed bool
}

func (r *rows) Next(dest []driver.Value) error {
	err := r.pqRows.Next(dest)
	if err != nil && err != io.EOF {
		r.failed = true
		return failure(err)
	}
	return err
}

func (r *rows) Close() error {
	err := r.pqRows.Close()
	if err != nil || r.failed {
		r.tx.Rollback()
		return failure(err)
	}
	return r.tx.Commit()
}

type pqStmt interface {
	driver.Stmt
	driver.StmtExecContext
	driver.StmtQueryContext
}

type statement struct {
	pqStmt
	c *conn
	q plan
}

func (c *conn) Prepare(query string) (driver.Stmt, error) {
	return c.PrepareContext(context.Background(), query)
}

func (c *conn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	if c.term.retired.Load() {
		return nil, errLost
	}
	q, err := compile(query)
	if err != nil {
		return nil, err
	}
	raw, err := c.pqConn.PrepareContext(ctx, q.sql)
	if err != nil {
		return nil, failure(err)
	}
	return &statement{raw.(pqStmt), c, q}, nil
}

// SQLite allows sparse and unused arguments; bind validates the ones used.
func (*statement) NumInput() int { return -1 }

func (s *statement) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	return s.c.exec(ctx, s.q, args, s.pqStmt)
}

func (s *statement) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	return s.c.query(ctx, s.q, args, s.pqStmt)
}

func (s *statement) Exec(args []driver.Value) (driver.Result, error) {
	return s.ExecContext(context.Background(), named(args))
}

func (s *statement) Query(args []driver.Value) (driver.Rows, error) {
	return s.QueryContext(context.Background(), named(args))
}

func named(args []driver.Value) []driver.NamedValue {
	v := make([]driver.NamedValue, len(args))
	for i, a := range args {
		v[i] = driver.NamedValue{Ordinal: i + 1, Value: a}
	}
	return v
}
