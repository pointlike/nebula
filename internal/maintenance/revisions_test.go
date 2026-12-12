package maintenance

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"nebula/internal/catalog"
	"nebula/internal/history"
	"nebula/internal/orchestration"
	"nebula/internal/project"
)

func revisionDB(t *testing.T) *sql.DB {
	t.Helper()
	path := filepath.Join(t.TempDir(), "history.db")
	journal, err := history.Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { journal.Close() })
	db, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func TestPreparedLaunchCannotOutliveRevision(t *testing.T) {
	ctx := t.Context()
	db := revisionDB(t)
	c, err := catalog.Open(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	publish := func(output string) string {
		t.Helper()
		mod := `import {pipeline} from "@nebula/sdk";export default pipeline("demo",async()=>` + output + `)`
		digests, err := c.Publish(ctx, project.Project{Name: "p", Pipelines: map[string]orchestration.Snapshot{
			"job": {Entry: "job.ts", Sources: map[string]string{"job.ts": mod}},
		}}, "published")
		if err != nil {
			t.Fatal(err)
		}
		return digests["job"]
	}
	old := publish("1")
	publish("2")
	plan, err := c.Prepare(ctx, "p", "job", catalog.Parameters{Revision: old}, true, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, "INSERT INTO execution_pins VALUES('p','job',?)", old); err != nil {
		t.Fatal(err)
	}
	for _, apply := range []bool{false, true} {
		n, _, err := pruneRevisions(ctx, db, Policy{Revisions: time.Hour}, time.Now().Add(2*time.Hour), apply)
		if err != nil || n.Revisions != 0 {
			t.Fatalf("delegated revision eligible: %+v %v", n, err)
		}
	}
	if _, err := db.ExecContext(ctx, "DELETE FROM execution_pins"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := pruneRevisions(ctx, db, Policy{Revisions: time.Hour}, time.Now().Add(2*time.Hour), true); err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := plan.Record(ctx, tx, "late"); !errors.Is(err, catalog.ErrConflict) {
		t.Fatalf("record after prune: %v", err)
	}
}

func TestVerifyRetainedRevisions(t *testing.T) {
	ctx := t.Context()
	_, db, path := historyDB(t)
	c, err := catalog.Open(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Publish(ctx, project.Project{Name: "p", Pipelines: map[string]orchestration.Snapshot{
		"job": {Entry: "job.ts", Sources: map[string]string{
			"job.ts": `import {pipeline} from "@nebula/sdk";export default pipeline("job",()=>null)`,
		}},
	}}, "published")
	if err != nil {
		t.Fatal(err)
	}
	if err := Check(ctx, path, "", true); err != nil {
		t.Fatal(err)
	}
	revisionSQL(t, db, `UPDATE bundles SET code=X'00'`)
	if err := Check(ctx, path, "", true); err == nil {
		t.Fatal("accepted altered pipeline source")
	}
	revisionSQL(t, db, `DELETE FROM bundles; DELETE FROM pipeline_revisions`)
	if err := Check(ctx, path, "", true); err == nil {
		t.Fatal("accepted missing current revision")
	}
}

func revisionSQL(t *testing.T, db *sql.DB, query string) {
	t.Helper()
	if _, err := db.ExecContext(t.Context(), query); err != nil {
		t.Fatal(err)
	}
}

func TestRevisionRetention(t *testing.T) {
	ctx := t.Context()
	db := revisionDB(t)
	now := time.UnixMicro(100).Add(time.Hour)
	p := Policy{Revisions: time.Hour, KeepLast: 500}
	check := func(rule Policy, apply bool, want Pruned, bytes int64) {
		t.Helper()
		got, size, err := pruneRevisions(ctx, db, rule, now, apply)
		if err != nil || got != want || size != bytes {
			t.Fatalf("apply=%v: got %+v, %d bytes, %v; want %+v, %d bytes", apply, got, size, err, want, bytes)
		}
	}
	check(p, true, Pruned{}, 0) // standalone history
	if _, err := catalog.Open(ctx, db); err != nil {
		t.Fatal(err)
	}

	// The trigger has moved to b since receipt. The old config, not the
	// trigger's current target, protects a's membership in "pending".
	revisionSQL(t, db, `
		INSERT INTO pipelines(project,pipeline,current,state) VALUES
			('p','a','current','archived'), ('p','b','pending','active'), ('p','c','current','active');
		INSERT INTO pipeline_revisions VALUES
			('p','a','current',1,''), ('p','a','cutoff',100,''), ('p','a','run',1,''),
			('p','a','paused',1,''), ('p','a','pending',1,''), ('p','a','schedule',1,''),
			('p','a','payload',1,''), ('p','a','source',1,''), ('p','a','spent',1,''),
			('p','b','pending',1,''), ('p','c','current',1,''), ('p','c','pending',1,''),
			('p','c','run',1,''), ('p','c','paused',1,'');
		INSERT INTO bundles SELECT DISTINCT digest,X'00FF',X'7B7D','job.ts' FROM pipeline_revisions;
		INSERT INTO pipeline_runs VALUES ('saved','p','a','run',X'');
		INSERT INTO trigger_configs VALUES
			('old','{"pipeline":"a"}',''), ('new','{"pipeline":"b"}',''),
			('subscription','{"pipeline":"a","revision":"paused"}','');
		INSERT INTO triggers VALUES
			('t','p','changed','code',2,0,0,'new','b','',''),
			('s','p','sub','code',1,1,0,'subscription','a','paused','');
		INSERT INTO source_subscriptions VALUES ('s','feed','ready',1);
		INSERT INTO trigger_deliveries(id,trigger_id,version,project,config,revision,received,dedupe,status,scheduled,payload) VALUES
			('d1','t',1,'p','old','pending',1,'1','pending',0,NULL),
			('d2','t',1,'p','old','schedule',1,'2','filtered',1,NULL),
			('d3','t',1,'p','old','payload',1,'3','submitted',0,X'00'),
			('d4','t',1,'p','old','source',1,'source:4','filtered',0,NULL),
			('d5','t',1,'p','old','spent',1,'source:5','filtered',0,NULL);
		INSERT INTO source_routes VALUES ('d4','4','t',1),('d5','5','t',0);
		PRAGMA query_only=ON`)
	check(Policy{}, true, Pruned{}, 0)
	want := Pruned{Revisions: 4, Bundles: 1}
	check(p, false, want, 4)
	revisionSQL(t, db, `PRAGMA query_only=OFF`)
	check(p, true, want, 4)
	check(p, true, Pruned{}, 0)
	var retained string
	if err := db.QueryRowContext(ctx, `SELECT group_concat(r.pipeline||':'||r.digest,',' ORDER BY r.pipeline,r.digest)
		FROM pipeline_revisions r JOIN bundles USING(digest)`).Scan(&retained); err != nil {
		t.Fatal(err)
	}
	if retained != "a:current,a:cutoff,a:paused,a:payload,a:pending,a:run,a:schedule,a:source,b:pending,c:current" {
		t.Fatalf("retained memberships: %s", retained)
	}
}

func TestRevisionBundleSpansBatches(t *testing.T) {
	ctx := t.Context()
	db := revisionDB(t)
	if _, err := catalog.Open(ctx, db); err != nil {
		t.Fatal(err)
	}
	revisionSQL(t, db, `
		WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<150)
		INSERT INTO pipelines(project,pipeline,current) SELECT 'p'||i,'job','latest' FROM n;
		INSERT INTO pipeline_revisions SELECT project,pipeline,current,1,'' FROM pipelines;
		INSERT INTO pipeline_revisions SELECT project,pipeline,'old',1,'' FROM pipelines;
		INSERT INTO bundles VALUES ('old',zeroblob(234),zeroblob(5),'job.ts'), ('latest',X'',X'','job.ts')`)
	for _, apply := range []bool{false, true} {
		n, size, err := pruneRevisions(ctx, db, Policy{Revisions: time.Hour}, time.Now(), apply)
		if err != nil || n != (Pruned{Revisions: 150, Bundles: 1}) || size != 239 {
			t.Fatalf("apply=%v: %+v, %d bytes, %v", apply, n, size, err)
		}
	}
}

func TestRevisionDeletionRechecksCandidates(t *testing.T) {
	ctx := t.Context()
	db := revisionDB(t)
	if _, err := catalog.Open(ctx, db); err != nil {
		t.Fatal(err)
	}
	revisionSQL(t, db, `
		INSERT INTO pipelines(project,pipeline,current) VALUES ('p','a','start');
		INSERT INTO pipeline_revisions VALUES
			('p','a','start',1,''),('p','a','launched',1,''),('p','a','promoted',1,''),
			('p','a','shared',1,''),('p','a','new',1,''),('p','a','unused',1,'');
		INSERT INTO bundles SELECT digest,X'AB',X'CD','job.ts' FROM pipeline_revisions`)
	batch := []revisionKey{
		{"p", "a", "launched"}, {"p", "a", "promoted"}, {"p", "a", "shared"},
		{"p", "a", "new"}, {"p", "a", "unused"},
	}
	// Model changes committed between discovery and the writer transaction.
	revisionSQL(t, db, `
		INSERT INTO pipeline_runs VALUES ('r','p','a','launched',X'');
		UPDATE pipelines SET current='promoted' WHERE pipeline='a';
		INSERT INTO pipelines(project,pipeline,current) VALUES ('q','b','shared');
		INSERT INTO pipeline_revisions VALUES ('q','b','shared',101,'');
		UPDATE pipeline_revisions SET created=101 WHERE digest='new';
		CREATE TRIGGER fail_delete BEFORE DELETE ON bundles BEGIN SELECT raise(ABORT,'busy'); END`)
	if _, _, err := deleteRevisions(ctx, db, 100, batch); err == nil {
		t.Fatal("expected failure deleting bundle")
	}
	revisionSQL(t, db, `DROP TRIGGER fail_delete`)
	n, size, err := deleteRevisions(ctx, db, 100, batch)
	if err != nil || n != (Pruned{Revisions: 2, Bundles: 1}) || size != 2 {
		t.Fatalf("retry after rollback: %+v, %d bytes, %v", n, size, err)
	}
}
