package history

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"nebula/internal/engine"
)

func TestCheckpointsAreAtomicAndIndependentOfPreviews(t *testing.T) {
	ctx := t.Context()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	const output = `{ "value": "private <&>" }`
	event := engine.Event{Kind: engine.Completed, Results: []engine.Result{{Invocation: 1, Attempt: 1, Output: json.RawMessage(output)}}}
	// Inject a failure after the version has been claimed.
	if _, err := store.db.Exec(`CREATE TRIGGER broken BEFORE INSERT ON checkpoints BEGIN SELECT RAISE(FAIL,'no space'); END`); err != nil {
		t.Fatal(err)
	}
	if err := store.Append(ctx, "test", 0, event); err == nil {
		t.Fatal("expected write failure")
	}
	if _, err := store.db.Exec(`DROP TRIGGER broken`); err != nil {
		t.Fatal(err)
	}
	if err := store.Append(ctx, "test", 0, event); err != nil {
		t.Fatalf("version was not rolled back: %v", err)
	}
	if err := store.Append(ctx, "test", 0, event); !errors.Is(err, engine.ErrConflict) {
		t.Fatalf("expected conflict: %v", err)
	}
	var body string
	if err := store.db.QueryRow(`SELECT body FROM events WHERE run='test'`).Scan(&body); err != nil || strings.Contains(body, "private") {
		t.Fatalf("journal: %q, %v", body, err)
	}
	if _, err := store.db.Exec(`DELETE FROM previews`); err != nil {
		t.Fatal(err)
	}
	events, err := store.Load(ctx, "test")
	if err != nil || string(events[0].Results[0].Output) != output {
		t.Fatalf("recovered %+v, %v", events, err)
	}
	if _, err := store.db.Exec(`UPDATE checkpoints SET value='null'`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Load(ctx, "test"); err == nil {
		t.Fatal("accepted a corrupted checkpoint")
	}
	if _, err := store.InspectEvents(ctx, "test", true); err != nil {
		t.Fatalf("inspection read private data: %v", err)
	}

	// The actual error may equal the public placeholder. Still require
	// the checkpoint row, rather than hashing the placeholder on recovery.
	failure := engine.Event{Kind: engine.Completed, Private: true, Results: []engine.Result{{Invocation: 1, Attempt: 1, Error: "step failed"}}}
	if err := store.Append(ctx, "failed", 0, failure); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec(`DELETE FROM checkpoints WHERE run='failed'`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Load(ctx, "failed"); err == nil {
		t.Fatal("accepted a missing failure checkpoint")
	}
}

func TestMixedDeliveryKeepsErrorsOutOfTheJournal(t *testing.T) {
	testMixedDeliveryKeepsErrorsOutOfTheJournal(t, filepath.Join(t.TempDir(), "history.db"))
}

func testMixedDeliveryKeepsErrorsOutOfTheJournal(t *testing.T, path string) {
	ctx := t.Context()
	store, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	const output = "{ \"value\": \"<&>\" }\n"
	const message = "private: failed\n\x00"
	large := strings.Repeat("x", engine.PreviewLimit+1)
	e := engine.Event{Kind: engine.Finished, Failure: message, Results: []engine.Result{
		{Invocation: 4, Attempt: 1, Error: message},
		{Invocation: 3, Attempt: 1, Error: large},
		{Invocation: 2, Attempt: 1, Output: json.RawMessage(output)},
	}}
	if err := store.Append(ctx, "run", 0, e); err != nil {
		t.Fatal(err)
	}
	check := func(events []engine.Event, err error, wantError, wantLarge, wantOutput string) {
		t.Helper()
		if err != nil || len(events) != 1 || len(events[0].Results) != 3 {
			t.Fatalf("delivery: %d events, %v", len(events), err)
		}
		got := events[0]
		if got.Failure != wantError || got.Results[0].Error != wantError || got.Results[1].Error != wantLarge ||
			string(got.Results[2].Output) != wantOutput {
			t.Fatal("wrong error, large error or output in delivery")
		}
	}
	raw, err := store.InspectEvents(ctx, "run", false)
	if err != nil || raw[0].Failure != "pipeline failed" || raw[0].Results[0].Error != "step failed" || len(raw[0].Results[2].Output) != 0 {
		t.Fatalf("unredacted journal: %v", err)
	}
	visible, err := store.InspectEvents(ctx, "run", true)
	check(visible, err, message, "step failed", output)
	window, err := store.InspectWindowEvents(ctx, "run", 1, 1)
	if err != nil || window[0].Failure != message || window[0].Results[0].Error != "step failed" || string(window[0].Results[2].Output) != output {
		t.Fatalf("expected terminal diagnostic and only invocation 2's preview: %+v, %v", window, err)
	}
	if _, err := store.db.Exec(`DELETE FROM previews`); err != nil {
		t.Fatal(err)
	}
	replayed, err := store.Load(ctx, "run")
	check(replayed, err, message, large, output)
	if _, err := store.db.Exec(`UPDATE checkpoints SET value=substr(value,1,length(value)-1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Load(ctx, "run"); err == nil {
		t.Fatal("accepted a truncated terminal diagnostic")
	}
}

func TestPreviewWindowAcrossBatches(t *testing.T) {
	testPreviewWindowAcrossBatches(t, filepath.Join(t.TempDir(), "history.db"))
}

func testPreviewWindowAcrossBatches(t *testing.T, path string) {
	ctx := t.Context()
	store, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	attempt := func(id engine.ID, input string) engine.Attempt {
		return engine.Attempt{Invocation: id, Number: 1, Input: json.RawMessage(input), InputHash: hash([]byte(input))}
	}
	// Commands and deliveries can arrive in different orders.
	for i, e := range []engine.Event{
		{Kind: engine.Started},
		{Kind: engine.Dispatched, Attempts: []engine.Attempt{attempt(2, "2"), attempt(1, "1")},
			Changes: engine.Changes{Invocations: []engine.Invocation{
				{ID: 1, Kind: "step", Name: "one"}, {ID: 2, Kind: "step", Name: "two"}, {ID: 3, Kind: "step", Name: "three"},
			}}},
		{Kind: engine.Dispatched, Attempts: []engine.Attempt{attempt(3, "3")}},
		{Kind: engine.Completed, Results: []engine.Result{{Invocation: 3, Attempt: 1, Output: json.RawMessage("30")}}},
		{Kind: engine.Completed, Results: []engine.Result{
			{Invocation: 1, Attempt: 1, Output: json.RawMessage("10")},
			{Invocation: 2, Attempt: 1, Output: json.RawMessage("20")},
		}},
		{Kind: engine.Finished, Failure: "terminal diagnostic"},
	} {
		if err := store.Append(ctx, "run", i, e); err != nil {
			t.Fatal(err)
		}
	}
	for offset, want := range []struct{ input, output string }{
		{"1", "10"}, {"2", "20"}, {"3", "30"}, {"", ""},
	} {
		events, err := store.InspectWindowEvents(ctx, "run", offset, 1)
		if err != nil || len(events) != 6 || events[5].Failure != "terminal diagnostic" {
			t.Fatalf("offset %d: missing terminal diagnostic: %v", offset, err)
		}
		var input, output string
		for i := range events {
			for _, a := range events[i].Attempts {
				input += string(a.Input)
			}
			for _, r := range events[i].Results {
				output += string(r.Output)
			}
		}
		if input != want.input || output != want.output {
			t.Errorf("offset %d: input %q, output %q", offset, input, output)
		}
	}
	// Swapped, syntactically valid previews must still match each digest.
	swapped, err := json.Marshal(previews{Inputs: [][]byte{[]byte("1"), []byte("2")}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE previews SET value=? WHERE run='run' AND seq=2`, swapped); err != nil {
		t.Fatal(err)
	}
	events, err := store.InspectWindowEvents(ctx, "run", 0, 1)
	if err != nil || len(events) != 6 || events[1].Attempts[1].Input != nil || string(events[4].Results[0].Output) != "10" {
		t.Fatalf("mismatched input or lost output: %v", err)
	}
}
