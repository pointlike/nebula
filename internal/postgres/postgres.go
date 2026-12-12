// Package postgres coordinates one Nebula writer across replicas and opens
// database/sql pools scoped to one term of leadership.
package postgres

import (
	"context"
	"crypto/rand"
	"database/sql"
	"database/sql/driver"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lib/pq"
)

// Cluster owns a small control pool independent of the domain stores.
type Cluster struct {
	db      *sql.DB
	source  *pq.Connector
	replica string

	mu     sync.Mutex
	closed bool
	active *term
}

// Lease identifies a single successful acquisition. Path is an opaque,
// process-local store key, never a connection string.
type Lease struct {
	Epoch int64
	Path  string
	term  *term
}

// Neither modifying a Lease's public fields nor reacquiring on the same
// Cluster can change the authority of an existing pool.
type term struct {
	cluster *Cluster
	epoch   int64
	owner   string
	path    string
	retired atomic.Bool
}

const pathPrefix = "nebula-postgres:"

var (
	paths     sync.Map // path -> *term
	errLost   = errors.New("postgres: leadership lost")
	errConfig = errors.New("postgres: invalid connection configuration")
)

// IsPath also recognizes retired keys, so they never fall back to local files.
func IsPath(path string) bool { return strings.HasPrefix(path, pathPrefix) }

// DB opens a lazy, independently closeable pool for a store. Readers always
// use read-only transactions; writers serialize across all stores.
func DB(path string, readOnly bool) (*sql.DB, error) {
	v, ok := paths.Load(path)
	if !ok || v.(*term).retired.Load() {
		return nil, errLost
	}
	db := sql.OpenDB(&connector{term: v.(*term), readOnly: readOnly})
	db.SetMaxOpenConns(1)
	if readOnly {
		db.SetMaxOpenConns(2)
	}
	return db, nil
}

func IsDB(db *sql.DB) bool {
	if db == nil {
		return false
	}
	_, ok := db.Driver().(storeDriver)
	return ok
}

type storeDriver struct{}

func (storeDriver) Open(string) (driver.Conn, error) { return nil, errConfig }

type connector struct {
	term     *term
	readOnly bool
}

func (*connector) Driver() driver.Driver { return storeDriver{} }

// Error reports a PostgreSQL storage or leadership failure through wrapping.
func Error(err error) bool {
	var pg *pq.Error
	var db *storageError
	return errors.As(err, &pg) || errors.As(err, &db) || errors.Is(err, errLost) ||
		errors.Is(err, errConfig) || errors.Is(err, driver.ErrBadConn)
}

type storageError struct{ error }

func (e *storageError) Unwrap() error { return e.error }

func failure(err error) error {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return &storageError{err}
}

// Open checks the coordination schema and registers this replica. It does
// not acquire leadership. Parse errors may contain the entire URL.
func Open(ctx context.Context, dsn, replica string) (*Cluster, error) {
	if strings.TrimSpace(replica) == "" || strings.ContainsRune(replica, 0) {
		return nil, errors.New("postgres: missing or invalid replica name")
	}
	if strings.TrimSpace(dsn) == "" {
		return nil, errConfig
	}
	cfg, err := pq.NewConfig(dsn)
	if err != nil {
		return nil, errConfig
	}
	if cfg.ConnectTimeout <= 0 || cfg.ConnectTimeout > 5*time.Second {
		cfg.ConnectTimeout = 5 * time.Second
	}
	cfg.Runtime["lock_timeout"] = "4s"
	cfg.Runtime["statement_timeout"] = "30s"
	// A paused or partitioned writer can leave an advisory lock behind.
	// Reap it within one term so a healthy standby can still take over.
	cfg.Runtime["idle_in_transaction_session_timeout"] = "5s"
	cfg.Runtime["standard_conforming_strings"] = "on"
	cfg.BinaryParameters = true
	source, err := pq.NewConnectorConfig(cfg)
	if err != nil {
		return nil, errConfig
	}
	source.Dialer(dialer{idle: 35 * time.Second})
	cfg = cfg.Clone()
	cfg.Runtime["statement_timeout"] = "4s"
	control, err := pq.NewConnectorConfig(cfg)
	if err != nil {
		return nil, errConfig
	}
	control.Dialer(dialer{idle: 5 * time.Second})
	c := &Cluster{db: sql.OpenDB(control), source: source, replica: replica}
	c.db.SetMaxOpenConns(3)
	if err := c.initialize(ctx); err != nil {
		c.db.Close()
		return nil, failure(err)
	}
	return c, nil
}

func (c *Cluster) Close() error {
	c.mu.Lock()
	c.closed = true
	if c.active != nil {
		c.active.retire()
	}
	c.mu.Unlock()
	return c.db.Close()
}

func (t *term) retire() {
	t.retired.Store(true)
	paths.Delete(t.path)
}

func (c *Cluster) register(epoch int64, owner string) (*Lease, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.active != nil && c.active.epoch >= epoch {
		return nil, errLost
	}
	if c.active != nil {
		c.active.retire()
	}
	t := &term{cluster: c, epoch: epoch, owner: owner, path: pathPrefix + rand.Text()}
	c.active = t
	paths.Store(t.path, t)
	return &Lease{Epoch: epoch, Path: t.path, term: t}, nil
}
