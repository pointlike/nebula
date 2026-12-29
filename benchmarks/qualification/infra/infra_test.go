package infra

import (
	"context"
	"database/sql"
	"os"
	"testing"
	"time"

	"nebula/internal/artifact"
)

func TestProvision(t *testing.T) {
	mode := os.Getenv("NEBULA_TEST_QUALIFICATION_INFRA")
	if mode != "1" && mode != "restore" {
		t.Skip("set NEBULA_TEST_QUALIFICATION_INFRA=1 for cached Docker images, or restore to also test the standby and restore")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
	defer cancel()
	t.Run("single", func(t *testing.T) { probe(t, ctx, false) })
	if mode == "restore" {
		t.Run("replicated", func(t *testing.T) { probe(t, ctx, true) })
	}
}

func probe(t *testing.T, ctx context.Context, replicated bool) {
	b, err := Start(ctx, t.TempDir(), replicated)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := b.Close(); err != nil {
			t.Error(err)
		}
	}()
	cfg := artifact.S3Config{
		Endpoint: b.Endpoint, Bucket: b.Bucket, AccessKey: b.AccessKey, SecretKey: b.SecretKey,
	}
	s, err := artifact.OpenS3(t.TempDir(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	const owner = "0123456789abcdef0123456789abcdef"
	if err := s.BindRemote(ctx, owner, true); err != nil {
		t.Fatal(err)
	}
	cfg.SecretKey = "wrong"
	other, err := artifact.OpenS3(t.TempDir(), cfg)
	if err != nil || other.BindRemote(ctx, owner, false) == nil {
		t.Fatal("expected S3 to reject the wrong secret")
	}
	if !replicated {
		return
	}
	db, err := sql.Open("postgres", b.Postgres)
	if err != nil {
		t.Fatal("open database")
	}
	defer db.Close()
	db.SetMaxIdleConns(0)
	if _, err := db.ExecContext(ctx, `CREATE TABLE probe AS SELECT oid FROM pg_database WHERE datname=current_database()`); err != nil {
		t.Fatal("create checkpoint witness")
	}
	if err := b.Restore(ctx); err != nil {
		t.Fatal(err)
	}
	var fresh bool
	if err := db.QueryRowContext(ctx, `SELECT probe.oid <> d.oid FROM probe, pg_database d WHERE d.datname=current_database()`).Scan(&fresh); err != nil || !fresh {
		t.Fatal("expected the checkpoint in a new database")
	}
	if err := s.BindRemote(ctx, owner, false); err != nil {
		t.Fatal(err)
	}
}
