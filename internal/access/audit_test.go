package access

import (
	"database/sql"
	"testing"
	"time"

	"nebula/internal/pgtest"

	_ "modernc.org/sqlite"
)

func TestAuditRetentionAndPaging(t *testing.T) {
	ctx := t.Context()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	s := Service{db: db, readers: db}
	// More than one deletion batch. Insert a late old event out of order
	// to ensure the expiry boundary uses timestamps, not the page cursor.
	_, err = db.ExecContext(ctx, auditSchema+`
		WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<603)
		INSERT INTO access_audit(at,actor,action,target,result)
			SELECT i,'user:alice','launch','app/build','accepted' FROM n;
		INSERT INTO access_audit(at,actor,action,target,result) VALUES
			(800,'user:bob','launch','app/build','denied'),
			(100,'user:alice','launch','app/build','accepted')`)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Expire(ctx, time.UnixMicro(503)); err != nil {
		t.Fatal(err)
	}
	first, err := s.Events(ctx, AuditFilter{Query: "ALICE"})
	if err != nil || len(first) != 100 || first[0].At != 603 || first[99].At != 504 {
		t.Fatal(first, err)
	}
	if err := s.Audit(ctx, "user:alice", "launch", "app/build", "accepted"); err != nil {
		t.Fatal(err)
	}
	last, err := s.Events(ctx, AuditFilter{Before: first[99].ID, Query: "alice"})
	if err != nil || len(last) != 1 || last[0].At != 503 {
		t.Fatal(last, err)
	}
	denied, err := s.Events(ctx, AuditFilter{Query: "denied"})
	if err != nil || len(denied) != 1 || denied[0].Actor != "user:bob" {
		t.Fatal(denied, err)
	}
}

func TestAuditFilters(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) { testAuditFilters(t, ":memory:") })
	t.Run("postgres", func(t *testing.T) { testAuditFilters(t, pgtest.Path(t)) })
}

func testAuditFilters(t *testing.T, path string) {
	s := accountService(t, path)
	ctx := t.Context()
	_, err := s.db.ExecContext(ctx, `INSERT INTO access_audit(at,actor,action,target,result) VALUES
		(9, 'user:alice','launch','app/10%_','denied'),
		(10,'user:alice','launch','app/10%_','denied'),
		(11,'user:alice','launch','app/10%_','denied'),
		(10,'user:alice','launch','app/100','denied'),
		(10,'user:alice','launch','app/10%_','ok'),
		(10,'user:alice','publish','app/10%_','denied'),
		(10,'user:bob','launch','app/10%_','denied')`)
	if err != nil {
		t.Fatal(err)
	}
	f := AuditFilter{From: 10, To: 11, Query: "APP", Actor: "ALICE", Action: "UNCH", Target: "%_", Result: "DENI"}
	events, err := s.Events(ctx, f)
	if err != nil || len(events) != 1 || events[0].At != 10 || events[0].Target != "app/10%_" {
		t.Fatal(events, err)
	}
	f.Before = events[0].ID
	if prev, err := s.Events(ctx, f); err != nil || len(prev) != 0 {
		t.Fatal(prev, err)
	}
}
