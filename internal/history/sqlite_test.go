package history_test

import (
	"errors"
	"path/filepath"
	"testing"

	"nebula/internal/engine"
	"nebula/internal/history"
)

func TestConcurrentWritersClaimDispatchOnce(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "runs.db")
	open := func() *history.Store {
		db, err := history.Open(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		return db
	}
	a, b := open(), open()
	if err := a.Append(ctx, "run", 1, engine.Event{Kind: engine.Dispatched}); !errors.Is(err, engine.ErrConflict) {
		t.Fatalf("missing journal accepted a later version: %v", err)
	}
	if err := a.Append(ctx, "run", 0, engine.Event{Kind: engine.Started}); err != nil {
		t.Fatal(err)
	}
	if err := b.Append(ctx, "run", 0, engine.Event{Kind: engine.Started}); !errors.Is(err, engine.ErrConflict) {
		t.Fatalf("duplicate start: %v", err)
	}
	start := make(chan struct{})
	outcomes := make(chan error, 2)
	for _, writer := range []*history.Store{a, b} {
		go func() {
			<-start
			outcomes <- writer.Append(ctx, "run", 1, engine.Event{Kind: engine.Dispatched})
		}()
	}
	close(start)
	x, y := <-outcomes, <-outcomes
	if x != nil {
		x, y = y, x
	}
	if x != nil || !errors.Is(y, engine.ErrConflict) {
		t.Fatalf("expected one winner and one conflict, got %v and %v", x, y)
	}
	if err := b.Append(ctx, "run", 3, engine.Event{Kind: engine.Finished}); !errors.Is(err, engine.ErrConflict) {
		t.Fatalf("history must not contain gaps: %v", err)
	}
}
