// Package maintenance operates on a Nebula instance independently of the
// scheduler. Nothing here participates in dispatch or replay.
package maintenance

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"nebula/internal/postgres"
)

// Settings is the public JSON shape. An omitted duration disables that rule.
type Settings struct {
	Runs            string `json:"runs,omitempty"`
	Logs            string `json:"logs,omitempty"`
	Previews        string `json:"previews,omitempty"`
	Revisions       string `json:"revisions,omitempty"`
	UnusedArtifacts string `json:"unusedArtifacts,omitempty"`
	KeepLast        int    `json:"keepLast,omitempty"`
}

func (s Settings) Enabled() bool {
	return s.Runs != "" || s.Logs != "" || s.Previews != "" || s.Revisions != "" || s.UnusedArtifacts != ""
}

type Policy struct {
	Runs, Logs, Previews, Revisions, UnusedArtifacts time.Duration
	KeepLast                                         int
}

func (s Settings) Policy() (Policy, error) {
	if s.KeepLast < 0 {
		return Policy{}, errors.New("retention.keepLast cannot be negative")
	}
	p := Policy{KeepLast: s.KeepLast}
	for _, field := range []struct {
		name, value string
		out         *time.Duration
	}{
		{"runs", s.Runs, &p.Runs}, {"logs", s.Logs, &p.Logs},
		{"previews", s.Previews, &p.Previews}, {"revisions", s.Revisions, &p.Revisions},
		{"unusedArtifacts", s.UnusedArtifacts, &p.UnusedArtifacts},
	} {
		if field.value == "" {
			continue
		}
		value := field.value
		if days, ok := strings.CutSuffix(value, "d"); ok {
			n, err := strconv.ParseUint(days, 10, 32)
			if err != nil {
				return Policy{}, fmt.Errorf("retention.%s: expected whole days", field.name)
			}
			value = fmt.Sprintf("%dh", n*24)
		}
		d, err := time.ParseDuration(value)
		if err != nil || d < time.Second {
			return Policy{}, fmt.Errorf("retention.%s: expected a duration of at least 1s, e.g. 24h or 30d", field.name)
		}
		*field.out = d
	}
	return p, nil
}

type Pruned struct {
	Runs      int64 `json:"runs"`
	Logs      int64 `json:"logs"`
	Previews  int64 `json:"previews"`
	Revisions int64 `json:"revisions"`
	Bundles   int64 `json:"bundles"`
}

type Category struct {
	Name        string `json:"name"`
	Bytes       int64  `json:"bytes"`
	Reclaimable int64  `json:"reclaimable"`
}

type Pipeline struct {
	Project  string `json:"project"`
	Pipeline string `json:"pipeline"`
	Runs     int64  `json:"runs"`
	Bytes    int64  `json:"bytes"`
}

type Report struct {
	Engine        string     `json:"engine"`
	DatabaseBytes int64      `json:"databaseBytes"`
	WALBytes      int64      `json:"walBytes"`
	FreeBytes     int64      `json:"freeBytes"`
	Runs          int64      `json:"runs"`
	Categories    []Category `json:"categories"`
	Pipelines     []Pipeline `json:"pipelines"`
	Pins          int64      `json:"pins"`
	PinnedRuns    []string   `json:"pinnedRuns,omitempty"`
	Retention     Settings   `json:"retention"`
	Notes         []string   `json:"notes,omitempty"`
}

type queryRower interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

type planner interface {
	queryRower
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

// Keep candidate scans off the coordinator writer. SQLite releases its WAL
// snapshot after each statement. PostgreSQL allows writes to existing temp
// tables in a read-only transaction; commit keeps the session-local plan.
func readPlan(ctx context.Context, db *sql.DB, scan func(planner) error) error {
	if !postgres.IsDB(db) {
		return scan(db)
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := scan(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func hasTable(ctx context.Context, db *sql.DB, name string) (bool, error) {
	return tableExists(ctx, db, postgres.IsDB(db), name)
}

func tableExists(ctx context.Context, db queryRower, pg bool, name string) (bool, error) {
	query := `SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name=?)`
	if pg {
		query = `SELECT to_regclass(?) IS NOT NULL`
	}
	var ok bool
	err := db.QueryRowContext(ctx, query, name).Scan(&ok)
	return ok, err
}

// Open never creates a database. Keep temporary plans on one connection
// separate from the journal writer; large sorts may spill to disk.
func Open(ctx context.Context, path string) (*sql.DB, error) {
	return open(ctx, path, false)
}

func open(ctx context.Context, path string, readOnly bool) (*sql.DB, error) {
	var db *sql.DB
	var err error
	if postgres.IsPath(path) {
		db, err = postgres.DB(path, readOnly)
		path = "PostgreSQL"
	} else {
		db, err = openSQLite(path)
	}
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	ok, err := hasTable(ctx, db, "storage_identity")
	if err != nil || !ok {
		db.Close()
		if err == nil {
			err = errors.New("expected a Nebula history database")
		}
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	return db, nil
}

func openSQLite(path string) (*sql.DB, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	file := url.URL{Scheme: "file", Path: filepath.ToSlash(abs)}
	return sql.Open("sqlite", file.String()+"?mode=rw&_pragma=busy_timeout(5000)&_pragma=synchronous(FULL)&_pragma=temp_store(FILE)&_txlock=immediate")
}
