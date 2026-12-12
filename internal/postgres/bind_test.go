package postgres

import (
	"context"
	"database/sql/driver"
	"reflect"
	"strings"
	"testing"
)

func TestBind(t *testing.T) {
	q, err := compile(`SELECT ?3, :id::bigint, ?3, ?, ?1, :id, '?', "?", $$ ? :x $$, $tag$:x$tag$ /* ? /* ? */ */ -- ?`)
	if err != nil {
		t.Fatal(err)
	}
	want := `SELECT $1, $2::bigint, $1, $3, $4, $2, '?', "?", $$ ? :x $$, $tag$:x$tag$ /* ? /* ? */ */ -- ?`
	if q.sql != want {
		t.Fatalf("got %s, want %s", q.sql, want)
	}
	args := named([]driver.Value{"first", "unused", "third", false, "last"})
	args[3].Name = "id"
	if got, err := q.bind(args); err != nil || !reflect.DeepEqual(got, named([]driver.Value{"third", int64(0), "last", "first"})) {
		t.Fatalf("arguments: %v, %v", got, err)
	}
	if _, err := q.bind(args[:3]); err == nil {
		t.Fatal("missing argument accepted")
	}
	q, err = compile(" -- ?\n insert OR ignore INTO foo VALUES(?) ; -- trailing")
	if err != nil || q.sql != " -- ?\n INSERT INTO foo VALUES($1) ON CONFLICT DO NOTHING ; -- trailing" {
		t.Fatalf("insert: %s %v", q.sql, err)
	}
	if _, err := compile("SELECT 1; ROLLBACK; INSERT INTO foo VALUES(1)"); err == nil {
		t.Fatal("ROLLBACK not blocked")
	}
}

func TestDDL(t *testing.T) {
	input := `CREATE TABLE t(id integer PRIMARY KEY AUTOINCREMENT, n INTEGER, data BLOB, label TEXT DEFAULT 'INTEGER BLOB') WITHOUT ROWID;`
	want := `CREATE TABLE t(id BIGSERIAL PRIMARY KEY, n BIGINT, data BYTEA, label TEXT DEFAULT 'INTEGER BLOB') ;`
	if got := DDL(input); got != want {
		t.Fatalf("DDL: %s", got)
	}
}

func TestRedaction(t *testing.T) {
	const secret = "secret-123"
	_, err := Open(context.Background(), "postgres://user:"+secret+"@%zz", "a")
	if !Error(err) || strings.Contains(err.Error(), secret) {
		t.Fatalf("expected a redacted connection error: %v", err)
	}
}
