package history

import (
	"errors"
	"path/filepath"
	"testing"

	"nebula/internal/engine"
)

func TestChildCascadeAcrossWaitsAndOwners(t *testing.T) {
	for _, action := range []string{"waiting", "active", "canceled", "failed"} {
		t.Run(action, func(t *testing.T) {
			ctx := t.Context()
			path := filepath.Join(t.TempDir(), "history.db")
			db := statsDB(t, path)
			// A running branch can itself own a suspended child. Cancel
			// through it immediately, even before its first heartbeat.
			live, ready := childRequest("root", 1), childRequest("root", 2)
			asleep := childRequest(live.ID, 1)
			unstarted := childRequest(asleep.ID, 1)
			record(t, db, "root", engine.Event{Kind: engine.Started, At: 1},
				engine.Event{Kind: engine.Dispatched, Children: []engine.ChildRequest{live, ready}})
			record(t, db, live.ID, childStart(live),
				engine.Event{Kind: engine.Ready, Children: []engine.ChildRequest{asleep}})
			record(t, db, asleep.ID, childStart(asleep),
				engine.Event{Kind: engine.Ready, Children: []engine.ChildRequest{unstarted},
					Signals: []engine.SignalWait{{Invocation: 2, Name: "release", Key: "k", Deadline: engine.ChildWake}}},
				childWait())
			record(t, db, ready.ID, childStart(ready), engine.Event{Kind: engine.Finished, At: 40,
				ChildOutput: []byte("true"), OutputHash: hash([]byte("true"))})
			if action == "active" {
				if _, err := db.Heartbeat(ctx, "root", nil); err != nil {
					t.Fatal(err)
				}
			}
			if action == "waiting" {
				if err := db.Append(ctx, "root", 2, childWait()); err != nil {
					t.Fatal(err)
				}
			}
			notify := map[string]int{}
			db.OnWaitingCanceled = func(id string, started, ended int64, seq int) {
				notify[id]++
				if seq != 4 || started <= 0 || ended < started {
					t.Errorf("invalid cancellation notification: %s %d %d %d", id, started, ended, seq)
				}
			}
			cancel := func() error {
				switch action {
				case "failed":
					return db.Append(ctx, "root", 2, engine.Event{Kind: engine.Finished, At: 50, Failure: "failed"})
				case "canceled":
					return db.Append(ctx, "root", 2, engine.Event{Kind: engine.Canceled, At: 50})
				default:
					ok, err := db.RequestCancel(ctx, "root", 0)
					if err == nil && !ok {
						t.Fatal("cancellation refused")
					}
					return err
				}
			}
			// A failure in a grandchild must roll back even the original
			// cancellation and its after-commit notifications.
			if _, err := db.db.Exec(`CREATE TRIGGER broken BEFORE DELETE ON wakeups WHEN OLD.run<>'root'
				BEGIN SELECT RAISE(FAIL,'no space'); END`); err != nil {
				t.Fatal(err)
			}
			if err := cancel(); err == nil || len(notify) != 0 {
				t.Fatalf("partial cascade: %v %v", err, notify)
			}
			if got, err := db.ChildResults(ctx, "root"); err != nil || len(got) != 1 {
				t.Fatalf("outcome lost on rollback: %+v %v", got, err)
			}
			if _, err := db.db.Exec(`DROP TRIGGER broken`); err != nil {
				t.Fatal(err)
			}
			if err := cancel(); err != nil {
				t.Fatal(err)
			}
			if notify[asleep.ID] != 1 || (notify["root"] == 1) != (action == "waiting") {
				t.Fatalf("wrong direct cancellation notifications: %v", notify)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			db = statsDB(t, path)
			if w, err := db.NextWake(ctx, ""); err != nil || w.ID != "" {
				t.Fatalf("left a wake: %+v %v", w, err)
			}
			if events, err := db.Load(ctx, asleep.ID); err != nil || len(events) != 4 || events[3].Kind != engine.Canceled {
				t.Fatalf("waiting descendant: %+v %v", events, err)
			}
			if err := db.Append(ctx, unstarted.ID, 0, childStart(unstarted)); !errors.Is(err, engine.ErrConflict) {
				t.Fatal("started a canceled descendant:", err)
			}
			if requested, err := db.Heartbeat(ctx, live.ID, nil); err != nil || !requested {
				t.Fatalf("running descendant: %t %v", requested, err)
			}
			for _, e := range []engine.Event{
				childWait(),
				{Kind: engine.Ready, Children: []engine.ChildRequest{childRequest(live.ID, 2)}},
				{Kind: engine.Dispatched, Attempts: []engine.Attempt{{Invocation: 2, Number: 1}}},
			} {
				if err := db.Append(ctx, live.ID, 2, e); !errors.Is(err, engine.ErrCanceled) {
					t.Fatalf("accepted %s after cancellation: %v", e.Kind, err)
				}
			}
			if err := db.Append(ctx, live.ID, 2, engine.Event{Kind: engine.Canceled, At: 60}); err != nil {
				t.Fatal(err)
			}
			if action == "active" {
				if err := db.Append(ctx, "root", 2, engine.Event{Kind: engine.Canceled, At: 70}); err != nil {
					t.Fatal(err)
				}
			}
			var clean bool
			err := db.db.QueryRow(`SELECT count(*)=4 AND min(ended)>0 AND min(delivered)=1
				AND count(input)+count(output)+count(failure)=0 AND sum(status='passed')=1 AND sum(status='canceled')=3
				AND NOT EXISTS(SELECT 1 FROM signals WHERE closed=0) FROM child_runs`).Scan(&clean)
			if err != nil || !clean {
				t.Fatalf("incorrect terminal state or leaked private data: %v", err)
			}
		})
	}
}
