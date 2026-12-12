package access

import (
	"database/sql"
	"testing"
	"time"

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
	first, err := s.Events(ctx, 0, "ALICE")
	if err != nil || len(first) != 100 || first[0].At != 603 || first[99].At != 504 {
		t.Fatal(first, err)
	}
	if err := s.Audit(ctx, "user:alice", "launch", "app/build", "accepted"); err != nil {
		t.Fatal(err)
	}
	last, err := s.Events(ctx, first[99].ID, "alice")
	if err != nil || len(last) != 1 || last[0].At != 503 {
		t.Fatal(last, err)
	}
	denied, err := s.Events(ctx, 0, "denied")
	if err != nil || len(denied) != 1 || denied[0].Actor != "user:bob" {
		t.Fatal(denied, err)
	}
}
