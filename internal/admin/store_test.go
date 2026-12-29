package admin_test

import (
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"testing"

	_ "modernc.org/sqlite"

	"nebula/internal/admin"
	"nebula/internal/pgtest"
	"nebula/internal/postgres"
)

func TestRejectedSeedRollsBack(t *testing.T) {
	ctx := t.Context()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "admin.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	seed := admin.Config{Queues: map[string]admin.Queue{"default": {Weight: 1}}}
	rejected := errors.New("incompatible deployment")
	if _, _, err := admin.OpenChecked(ctx, db, seed, func(admin.Config) error { return rejected }); !errors.Is(err, rejected) {
		t.Fatalf("seed check: %v", err)
	}
	if managed, err := admin.ManagedSQLite(ctx, db); err != nil || managed {
		t.Fatalf("rejected seed created managed history: %t, %v", managed, err)
	}
}

func TestPersistence(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) { testStore(t, filepath.Join(t.TempDir(), "admin.db")) })
	t.Run("postgres", func(t *testing.T) { testStore(t, pgtest.Path(t)) })
}

func testStore(t *testing.T, path string) {
	ctx := t.Context()
	open := func(seed admin.Config) (*sql.DB, admin.State) {
		t.Helper()
		var db *sql.DB
		var err error
		if postgres.IsPath(path) {
			db, err = postgres.DB(path, false)
		} else {
			db, err = sql.Open("sqlite", path)
		}
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		db.SetMaxOpenConns(1)
		s, err := admin.Open(ctx, db, seed)
		if err != nil {
			t.Fatal(err)
		}
		return db, s
	}
	seed := admin.Config{
		Queues:    map[string]admin.Queue{"default": {Weight: 1}},
		Pools:     map[string]admin.Pool{"general": {}},
		Settings:  &admin.Settings{MaxRuns: 10, PreemptForCritical: new(false)},
		Retention: &admin.Retention{Logs: "30d"},
	}
	db, s := open(seed)
	const name = "ops.ts"
	pools := make(map[string]admin.Pool)
	for i := range 130 { // Exercise multiple history insert batches.
		pools[fmt.Sprintf("pool%d", i)] = admin.Pool{}
	}
	p, next, err := admin.Build(s, admin.Request{Owner: name, Config: admin.Config{
		Pools:    pools,
		Queues:   map[string]admin.Queue{"ci": {Weight: 3}},
		Projects: map[string]admin.Project{"shop": {DefaultQueue: "ci"}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	write := func(commit bool) error {
		t.Helper()
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if err := admin.Save(ctx, tx, p, next, "user:op"); err != nil {
			return err
		}
		if commit {
			return tx.Commit()
		}
		return nil
	}
	if err := write(false); err != nil {
		t.Fatal(err)
	}
	if history, err := admin.History(ctx, db, ""); err != nil || len(history) != 0 {
		t.Fatalf("rolled back history visible: %v %v", history, err)
	}
	if err := write(true); err != nil {
		t.Fatal(err)
	}
	if err := write(true); !errors.Is(err, admin.ErrConflict) {
		t.Errorf("stale transaction: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, restarted := open(admin.Config{})
	if !reflect.DeepEqual(restarted, next) || restarted.ID == "" || restarted.Owners["queues/ci"] != name {
		t.Fatalf("lost revision or identity on restart: %+v", restarted)
	}
	history, err := admin.History(ctx, db, "")
	if err != nil || len(history) != 1 {
		t.Fatalf("history: %v %v", history, err)
	}
	entry := history[0]
	if entry.Version != next.Version || entry.Actor != "user:op" || entry.Owner != name || entry.At == 0 ||
		!reflect.DeepEqual(entry.Changes, p.Changes) {
		t.Fatalf("audit record: %+v", entry)
	}
	// The key index must reach a resource older than the global page.
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for weight := 4; weight <= 54; weight++ {
		p, next, err = admin.Build(next, admin.Request{Owner: name, Config: admin.Config{
			Queues: map[string]admin.Queue{"ci": {Weight: weight}},
		}})
		if err != nil {
			t.Fatal(err)
		}
		if err := admin.Save(ctx, tx, p, next, "user:op"); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if page, err := admin.History(ctx, db, ""); err != nil || len(page) != 50 || page[0].Version != next.Version || page[49].Version != next.Version-49 {
		t.Fatalf("history page: %d entries, %v", len(page), err)
	}
	filtered, err := admin.History(ctx, db, "projects/shop")
	if err != nil || len(filtered) != 1 || filtered[0].Version != entry.Version || len(filtered[0].Changes) != 1 ||
		filtered[0].Changes[0].Key != "projects/shop" {
		t.Fatalf("history filter: %+v %v", filtered, err)
	}
}

func TestPlanBoundToInstallation(t *testing.T) {
	create := func() admin.State {
		db, err := sql.Open("sqlite", ":memory:")
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		s, err := admin.Open(t.Context(), db, admin.Config{Queues: map[string]admin.Queue{"default": {Weight: 1}}})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	a, b := create(), create()
	p, _, err := admin.Build(a, admin.Request{Config: admin.Config{Pools: map[string]admin.Pool{"ci": {}}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Verify(b, p); !errors.Is(err, admin.ErrConflict) {
		t.Fatalf("cross-installation plan: %v", err)
	}
}
