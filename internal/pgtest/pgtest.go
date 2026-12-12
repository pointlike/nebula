// Package pgtest isolates real PostgreSQL integration tests from each other.
package pgtest

import (
	"context"
	"crypto/rand"
	"database/sql"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"nebula/internal/postgres"
)

// DSN scopes every connection, including those in subprocesses, to a
// dedicated schema. Never run cleanup through a term that may have retired.
func DSN(t testing.TB) string {
	t.Helper()
	dsn := os.Getenv("NEBULA_TEST_POSTGRES")
	if dsn == "" {
		t.Skip("set NEBULA_TEST_POSTGRES to run PostgreSQL integration tests")
	}
	schema := "nebula_" + strings.ToLower(rand.Text())
	if u, err := url.Parse(dsn); err == nil && (u.Scheme == "postgres" || u.Scheme == "postgresql") {
		q := u.Query()
		q.Set("search_path", schema)
		q.Set("connect_timeout", "5")
		u.RawQuery = q.Encode()
		dsn = u.String()
	} else {
		dsn += " search_path=" + schema + " connect_timeout=5"
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.ExecContext(t.Context(), "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := db.ExecContext(ctx, "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Error(err)
		}
	})
	return dsn
}

func Path(t testing.TB) string {
	t.Helper()
	ctx := t.Context()
	cl, err := postgres.Open(ctx, DSN(t), "test")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cl.Close() })
	lease, err := cl.Acquire(ctx)
	if err != nil || lease == nil {
		t.Fatalf("acquire lease: %v", err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := lease.Renew(ctx); err != nil {
					if ctx.Err() == nil {
						t.Error(err)
					}
					return
				}
			}
		}
	}()
	t.Cleanup(func() {
		<-done
		if err := lease.Release(context.WithoutCancel(ctx)); err != nil {
			t.Error(err)
		}
	})
	return lease.Path
}
