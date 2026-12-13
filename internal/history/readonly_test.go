package history

import (
	"bytes"
	"path/filepath"
	"testing"

	"nebula/internal/engine"
)

func TestReadOnlyUsesOneSnapshot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "runs.db")
	db := statsDB(t, path)
	input := []byte(`{"v":1}`)
	record(t, db, "run",
		engine.Event{Kind: engine.Started, Definition: hash(input)},
		engine.Event{Kind: engine.Waiting, WakeAt: 100, ResumeData: []byte(`{"input":"{\"v\":1}"}`)},
	)
	events, err := LoadReadOnly(t.Context(), path, "run", func(definition string) string {
		// A concurrent wake removes its metadata after the journal read.
		if _, err := db.db.Exec(`DELETE FROM wakeups WHERE run='run'`); err != nil {
			t.Fatal(err)
		}
		return definition
	})
	if err != nil || len(events) != 2 || !bytes.Equal(events[0].Input, input) {
		t.Fatalf("mixed journal and input snapshots: %v", err)
	}
	events, err = LoadReadOnly(t.Context(), path, "run", func(s string) string { return s })
	if err != nil || len(events) != 2 || events[0].Input != nil {
		t.Fatalf("new read did not see the commit: %v", err)
	}
}
