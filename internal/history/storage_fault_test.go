package history

import (
	"bytes"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"nebula/internal/engine"
)

func TestAppendGroupSQLiteFull(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		path := filepath.Join(t.TempDir(), "history.db")
		db := statsDB(t, path)
		start := engine.Event{Kind: engine.Started, At: 1}
		m := Signal{"wait", "approve", "build", "receipt", []byte(`true`)}
		record(t, db, m.Run, start,
			engine.Event{Kind: engine.Ready, At: 2,
				Changes: engine.Changes{Invocations: []engine.Invocation{{ID: 1, Kind: "signal", Name: m.Name}}},
				Signals: []engine.SignalWait{{Invocation: 1, Name: m.Name, Key: m.Key, Deadline: 100}}},
			engine.Event{Kind: engine.Waiting, At: 3, WakeAt: 100, ResumeData: []byte("resume")})
		signalAt(t, db, m, 4, nil)
		receipt := nextSignal(t, db, m.Run, 5, 1)
		claim := engine.Event{Kind: engine.Signaled, At: 5, Signal: &receipt}

		record(t, db, "build", start, engine.Event{Kind: engine.Dispatched, At: 2,
			Changes: engine.Changes{Invocations: []engine.Invocation{
				{ID: 1, Kind: "step", Name: "snapshot"}, {ID: 2, Kind: "step", Name: "report"},
			}},
			Attempts: []engine.Attempt{{Invocation: 1, Number: 1}, {Invocation: 2, Number: 1}}})
		digest := "sha256:" + strings.Repeat("a", 64)
		ref := []byte(`{"kind":"tree","digest":"` + digest + `","size":12}`)
		report := []byte(`"` + strings.Repeat("x", 32<<10) + `"`)
		done := engine.Event{Kind: engine.Completed, At: 6, Results: []engine.Result{
			{Invocation: 1, Attempt: 1, Handler: "snapshot", Output: ref},
			{Invocation: 2, Attempt: 1, Output: report},
		}}

		// SQLite clamps the limit to this connection's current page count.
		// The receipt fits, but the result checkpoint needs overflow pages.
		if _, err := db.db.Exec(`PRAGMA max_page_count=1`); err != nil {
			t.Fatal(err)
		}
		db.appends.TryLock()
		first := queueAppend(ctx, db, m.Run, 3, claim)
		second := queueAppend(ctx, db, "build", 2, done)
		db.appends.Unlock()
		for i, result := range []<-chan error{first, second} {
			err := <-result
			var sqlErr *sqlite.Error
			if !errors.As(err, &sqlErr) || sqlErr.Code() != sqlite3.SQLITE_FULL {
				t.Fatalf("append %d: want SQLITE_FULL, got %v", i, err)
			}
		}

		var integrity string
		if err := db.db.QueryRow(`PRAGMA integrity_check`).Scan(&integrity); err != nil || integrity != "ok" {
			t.Fatalf("after SQLITE_FULL: %s, %v", integrity, err)
		}
		var leaked bool
		err := db.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM checkpoints) OR EXISTS(SELECT 1 FROM previews)
			OR EXISTS(SELECT 1 FROM run_objects) OR EXISTS(SELECT 1 FROM run_exports)
			OR EXISTS(SELECT 1 FROM activity)`).Scan(&leaked)
		if err != nil || leaked {
			t.Fatalf("partial group: leaked=%v, err=%v", leaked, err)
		}

		// Reopen without the connection-local limit and retry both versions.
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		db = statsDB(t, path)
		w, err := db.NextWake(ctx, "")
		if err != nil || w.ID != m.Run || w.Version != 3 || w.Ready != 4 || string(w.Metadata) != "resume" {
			t.Fatalf("lost wake: %+v, %v", w, err)
		}
		if r := nextSignal(t, db, m.Run, 5, 1); r.ReceivedAt != 4 || !bytes.Equal(r.Data, m.Data) {
			t.Fatal("lost committed receipt")
		}
		if err := db.Append(ctx, m.Run, w.Version, claim); err != nil {
			t.Fatal(err)
		}
		if err := db.Append(ctx, "build", 2, done); err != nil {
			t.Fatal(err)
		}
		nextSignal(t, db, m.Run, 5, 0)
		if w, err := db.NextWake(ctx, ""); err != nil || w.ID != "" {
			t.Fatalf("stale wake after retry: %+v, %v", w, err)
		}
		events, err := db.Load(ctx, m.Run)
		if err != nil || len(events) != 4 || events[3].Signal == nil || !bytes.Equal(events[3].Signal.Data, m.Data) {
			t.Fatalf("missing signal checkpoint after retry: %v", err)
		}
		events, err = db.Load(ctx, "build")
		if err != nil || len(events) != 3 || len(events[2].Results) != 2 ||
			!bytes.Equal(events[2].Results[0].Output, ref) || !bytes.Equal(events[2].Results[1].Output, report) ||
			!db.HasExport(ctx, "build", digest) {
			t.Fatalf("missing checkpoint or export after retry: %v", err)
		}
	})
}
