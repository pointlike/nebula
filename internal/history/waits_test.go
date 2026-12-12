package history

import (
	"path/filepath"
	"strconv"
	"testing"

	"nebula/internal/engine"
)

func TestWaitsActiveSignalWindow(t *testing.T) {
	testWaitsActiveSignalWindow(t, filepath.Join(t.TempDir(), "runs.db"))
}

func testWaitsActiveSignalWindow(t *testing.T, path string) {
	db := statsDB(t, path)
	const id = "release/42"
	var signals []engine.SignalWait
	for i := 1; i <= 10; i++ {
		signals = append(signals, engine.SignalWait{
			Invocation: engine.ID(i), Name: "check", Key: strconv.Itoa(i), Deadline: int64(100 + i),
		})
	}
	record(t, db, id, engine.Event{Kind: engine.Started, At: 1},
		engine.Event{Kind: engine.Ready, At: 2, Signals: signals},
		engine.Event{Kind: engine.Signaled, At: 101, Signal: &engine.SignalResolution{Invocation: 1}},
		engine.Event{Kind: engine.Waiting, At: 101, WakeAt: 102})
	// An unrelated early message and a closed slot are not active waits.
	// A receipt on the last invocation moves it ahead of all timeouts.
	signalAt(t, db, Signal{id, "check", "other", "unused", []byte("null")}, 101, nil)
	signalAt(t, db, Signal{id, "check", "10", "arrived", []byte("true")}, 101, nil)
	record(t, db, "active", engine.Event{Kind: engine.Started, At: 1},
		engine.Event{Kind: engine.Authorized, Authorizations: []engine.Authorization{{Invocation: 3, Number: 2, Agent: "worker"}}})
	states, err := db.Waits(t.Context(), map[string]string{id: engine.Waiting, "active": "interrupted"})
	if err != nil {
		t.Fatal(err)
	}
	if d := states["active"].Indeterminate; d == nil || *d != (Dispatch{Invocation: 3, Attempt: 2, Agent: "worker"}) {
		t.Fatalf("missing dispatch: %+v", d)
	}
	w := states[id]
	if w.WakeAt != 102 || !w.MoreSignals || len(w.Signals) != 8 || w.Signals[0].ReceivedAt != 101 ||
		w.Signals[0].Key != "10" || w.Signals[1].Key != "2" || w.Signals[7].Key != "8" {
		t.Fatalf("unexpected signal window: %+v", w)
	}
}
