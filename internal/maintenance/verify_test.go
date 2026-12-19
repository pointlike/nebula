package maintenance

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nebula/internal/engine"
	"nebula/internal/history"
)

func TestCheckRecoveryDamage(t *testing.T) {
	for name, damage := range map[string]string{
		"gap":         `DELETE FROM events WHERE seq=2`,
		"order":       `UPDATE events SET body='{"kind":"private-secret"}' WHERE seq=1`,
		"checkpoint":  `UPDATE checkpoints SET value='private-secret'`,
		"missing":     `DELETE FROM checkpoints`,
		"input":       `UPDATE step_inputs SET value='private-secret'`,
		"absentInput": `DELETE FROM step_inputs`,
		"extraInput":  `INSERT INTO step_inputs VALUES('orphan',1,'private-secret')`,
		"orphan":      `INSERT INTO checkpoints VALUES('orphan',1,'private-secret')`,
		"empty":       `INSERT INTO checkpoints VALUES('job',1,zeroblob(0))`,
		"signal":      `UPDATE signals SET data='"private-secret"'`,
		"missingWake": `DELETE FROM wakeups`,
	} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			path, _, file, _ := backupFixture(t)
			db, err := Open(ctx, path)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if _, err := db.Exec(damage); err != nil {
				t.Fatal(err)
			}
			if err := Check(ctx, path, "", false); err != nil {
				t.Fatalf("quick doctor: %v", err)
			}
			if err := Check(ctx, path, "", true); err == nil || strings.Contains(err.Error(), "secret") {
				t.Fatalf("missing or unredacted verification error: %v", err)
			}
			if err := Backup(ctx, path, "", file); err == nil {
				t.Fatal("backed up damaged journal")
			}
			if _, err := os.Lstat(file); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("left damaged backup", err)
			}
		})
	}
}

func TestCheckObjectContentAndReferences(t *testing.T) {
	ctx := t.Context()
	path, store, file, ref := backupFixture(t)
	obj := filepath.Join(store, "sha256", strings.TrimPrefix(ref.Digest, "sha256:")+".tar")
	if err := os.WriteFile(obj, make([]byte, ref.Size), 0600); err != nil {
		t.Fatal(err)
	}
	if err := Check(ctx, path, store, true); err == nil {
		t.Fatal("accepted wrong content of correct size")
	}
	if err := Backup(ctx, path, store, file); err == nil {
		t.Fatal("backed up corrupt object")
	}
	if err := os.Remove(obj); err != nil {
		t.Fatal(err)
	}
	if err := Check(ctx, path, store, true); err == nil {
		t.Fatal("accepted missing referenced object")
	}
	if err := Check(ctx, path, "", true); err != nil {
		t.Fatalf("checking database only: %v", err)
	}
}

func TestCompactReclaimsSpaceAndPreservesOpenHistory(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "history.db")
	live, err := history.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer live.Close()
	if err := live.Append(ctx, "run", 0, engine.Event{Kind: engine.Started}); err != nil {
		t.Fatal(err)
	}
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO logs(run,body) VALUES('run',zeroblob(1048576));
		DELETE FROM logs; PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := Compact(ctx, path); err != nil {
		t.Fatal(err)
	}
	if after, err := os.Stat(path); err != nil || after.Size() >= before.Size() {
		t.Fatal("did not reclaim unused pages", err)
	}
	if wal, err := os.Stat(path + "-wal"); !errors.Is(err, os.ErrNotExist) && (err != nil || wal.Size() != 0) {
		t.Fatal("did not truncate WAL", err)
	}
	if err := live.Append(ctx, "run", 1, engine.Event{Kind: engine.Finished, Failure: "private"}); err != nil {
		t.Fatal(err)
	}
	if err := Check(ctx, path, "", true); err != nil {
		t.Fatal(err)
	}
}
