package history

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"

	"nebula/internal/engine"
)

// Hold the writer while queuing a known group, in order, without timers.
func queueAppend(ctx context.Context, db *SQLite, id string, version int, e engine.Event) <-chan error {
	done := make(chan error, 1)
	go func() { done <- db.Append(ctx, id, version, e) }()
	synctest.Wait()
	return done
}

func TestAppendGroupIsolatesFailures(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		db := statsDB(t, filepath.Join(t.TempDir(), "history.db"))
		for _, id := range []string{"good", "broken", "stopped"} {
			record(t, db, id, engine.Event{Kind: engine.Started})
		}
		_, err := db.db.Exec(`INSERT INTO activity VALUES('stopped',1,'[]',1);
			CREATE TRIGGER broken AFTER INSERT ON previews WHEN NEW.run='broken'
			BEGIN SELECT RAISE(FAIL,'preview failed'); END`)
		if err != nil {
			t.Fatal(err)
		}
		e := engine.Event{Kind: engine.Completed, Results: []engine.Result{{Invocation: 1, Attempt: 1, Output: []byte(`true`)}}}
		db.appends.TryLock()
		good := queueAppend(ctx, db, "good", 1, e)
		broken := queueAppend(ctx, db, "broken", 1, e)
		stopped := queueAppend(ctx, db, "stopped", 1, engine.Event{Kind: engine.Waiting})
		conflict := queueAppend(ctx, db, "good", 1, e)
		db.appends.Unlock()

		if err := <-good; err != nil {
			t.Fatal(err)
		}
		if err := <-broken; err == nil || !strings.Contains(err.Error(), "preview failed") {
			t.Fatalf("preview error: %v", err)
		}
		if err := <-stopped; err != engine.ErrCanceled {
			t.Fatalf("cancel fence: %v", err)
		}
		if err := <-conflict; err != engine.ErrConflict {
			t.Fatalf("duplicate completion: %v", err)
		}
		events, err := db.Load(ctx, "good")
		if err != nil || len(events) != 2 || len(events[1].Results) != 1 || string(events[1].Results[0].Output) != "true" {
			t.Fatalf("winning checkpoint: %+v, %v", events, err)
		}
		var leaked int
		err = db.db.QueryRow(`SELECT (SELECT count(*) FROM events WHERE seq=2 AND run!='good')
			+ (SELECT count(*) FROM checkpoints WHERE run!='good')
			+ (SELECT count(*) FROM previews WHERE run!='good') + (SELECT count(*) FROM wakeups)`).Scan(&leaked)
		if err != nil || leaked != 0 {
			t.Fatalf("partial appends: %d rows, %v", leaked, err)
		}
	})
}

func TestAppendGroupCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		db := statsDB(t, filepath.Join(t.TempDir(), "history.db"))
		conn, err := db.db.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		e := engine.Event{Kind: engine.Started}
		db.appends.TryLock()
		queued, cancel := context.WithCancel(ctx)
		dropped := queueAppend(queued, db, "queued", 0, e)
		cancel()
		if err := <-dropped; !errors.Is(err, context.Canceled) {
			t.Fatalf("queued cancellation: %v", err)
		}
		leader, stop := context.WithCancel(ctx)
		first := queueAppend(leader, db, "leader", 0, e)
		other := queueAppend(ctx, db, "other", 0, e)
		db.appends.Unlock()
		synctest.Wait() // Group claimed, but still waiting for the connection.
		stop()
		if err := conn.Close(); err != nil {
			t.Fatal(err)
		}
		if err := <-first; !errors.Is(err, context.Canceled) {
			t.Fatalf("leader cancellation: %v", err)
		}
		if err := <-other; err != nil {
			t.Fatal(err)
		}
		var run string
		if err := db.db.QueryRow(`SELECT group_concat(run) FROM events`).Scan(&run); err != nil || run != "other" {
			t.Fatalf("committed %q: %v", run, err)
		}
	})
}

func TestAppendGroupTransactionFailure(t *testing.T) {
	for name, setup := range map[string]string{
		"rollback": `CREATE TRIGGER abort AFTER INSERT ON events WHEN NEW.run='bad'
			BEGIN SELECT RAISE(ROLLBACK,'abort group'); END`,
		"commit": `PRAGMA foreign_keys=ON;
			CREATE TABLE parent(run TEXT PRIMARY KEY);
			CREATE TABLE child(run TEXT REFERENCES parent DEFERRABLE INITIALLY DEFERRED);
			CREATE TRIGGER orphan AFTER INSERT ON events WHEN NEW.run='bad'
			BEGIN INSERT INTO child VALUES(NEW.run); END`,
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx := t.Context()
				db := statsDB(t, filepath.Join(t.TempDir(), "history.db"))
				if _, err := db.db.Exec(setup); err != nil {
					t.Fatal(err)
				}
				db.appends.TryLock()
				start := engine.Event{Kind: engine.Started}
				before := queueAppend(ctx, db, "before", 0, start)
				bad := queueAppend(ctx, db, "bad", 0, start)
				// Exhaust the payload budget so the next caller leads a fresh group.
				large := engine.Event{Kind: engine.Started, Definition: strings.Repeat("x", 1<<20)}
				after := queueAppend(ctx, db, "after", 0, large)
				next := queueAppend(ctx, db, "next", 0, start)
				db.appends.Unlock()
				for i, result := range []<-chan error{before, bad, after} {
					if err := <-result; err == nil {
						t.Errorf("acknowledged append %d despite transaction failure", i)
					}
				}
				if err := <-next; err != nil {
					t.Fatal(err)
				}
				var run string
				if err := db.db.QueryRow(`SELECT group_concat(run) FROM events`).Scan(&run); err != nil || run != "next" {
					t.Fatalf("committed %q: %v", run, err)
				}
			})
		})
	}
}
