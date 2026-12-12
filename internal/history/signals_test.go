package history

import (
	"bytes"
	"errors"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"nebula/internal/engine"
	"nebula/internal/runs"
)

func signalAt(t *testing.T, db *SQLite, m Signal, now int64, want error) {
	t.Helper()
	tx, err := db.db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if dup, err := EnqueueSignal(t.Context(), tx, m, now); dup || !errors.Is(err, want) {
		t.Fatalf("enqueue %s at %d: duplicate=%v, err=%v, want %v", m.ID, now, dup, err, want)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func nextSignal(t *testing.T, db *SQLite, run string, through int64, want engine.ID) engine.SignalResolution {
	t.Helper()
	r, err := db.NextSignal(t.Context(), run, through)
	if err != nil || r.Invocation != want {
		t.Fatalf("through %d: invocation %d, err=%v, want %d", through, r.Invocation, err, want)
	}
	return r
}

func TestSignalEarlyReceiptRestartAndPrivateReplay(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "history.db")
	db := statsDB(t, path)
	m := Signal{"run", "decision", "build", "msg-1", []byte(" { \"decision\": \"secret <&>\" }\n")}
	signalAt(t, db, m, 10, runs.ErrNotFound)
	record(t, db, m.Run, engine.Event{Kind: engine.Started, At: 10})
	signalAt(t, db, m, 20, nil)
	nextSignal(t, db, m.Run, 200, 0) // No registration yet.
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db = statsDB(t, path)
	reg := engine.Event{Kind: engine.Ready, At: 30,
		Changes: engine.Changes{Invocations: []engine.Invocation{{ID: 1, Name: m.Name, Kind: "signal"}}},
		Signals: []engine.SignalWait{{Invocation: 1, Name: m.Name, Key: m.Key, Deadline: 100}}}
	if err := db.Append(ctx, m.Run, 1, reg); err != nil {
		t.Fatal(err)
	}
	nextSignal(t, db, m.Run, 29, 0)
	if err := db.Append(ctx, m.Run, 2, engine.Event{Kind: engine.Waiting, At: 31,
		WakeAt: 100, ResumeKey: "profile", ResumeData: []byte("snapshot")}); err != nil {
		t.Fatal(err)
	}
	// Offline until after the deadline: an accepted receipt still wins.
	r := nextSignal(t, db, m.Run, 200, 1)
	if !bytes.Equal(r.Data, m.Data) || r.ReceivedAt != 20 || r.Digest != hash(m.Data) {
		t.Fatal("lost original receipt")
	}
	e := engine.Event{Kind: engine.Signaled, At: 200, Signal: &r}
	if _, err := db.db.Exec(`CREATE TRIGGER broken BEFORE INSERT ON checkpoints BEGIN SELECT RAISE(FAIL,'no space'); END`); err != nil {
		t.Fatal(err)
	}
	if err := db.Append(ctx, m.Run, 3, e); err == nil {
		t.Fatal("expected checkpoint failure")
	}
	if _, err := db.db.Exec(`DROP TRIGGER broken`); err != nil {
		t.Fatal(err)
	}
	nextSignal(t, db, m.Run, 200, 1)
	if w, err := db.NextWake(ctx, "profile"); err != nil || w.Version != 3 || w.Ready != 30 || string(w.Metadata) != "snapshot" {
		t.Fatalf("lost early wake: %+v %v", w, err)
	}
	if err := db.Append(ctx, m.Run, 3, e); err != nil {
		t.Fatal(err)
	}
	if err := db.Append(ctx, m.Run, 4, e); !errors.Is(err, engine.ErrConflict) {
		t.Fatalf("consumed twice: %v", err)
	}
	if w, err := db.NextWake(ctx, "profile"); err != nil || w.ID != "" {
		t.Fatalf("left a wake: %+v %v", w, err)
	}
	if a, err := db.Activity(ctx, m.Run); err != nil || a.At != e.At {
		t.Fatalf("missing resumed heartbeat: %+v %v", a, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db = statsDB(t, path)
	events, err := db.Load(ctx, m.Run)
	if err != nil || len(events) != 4 || !bytes.Equal(events[3].Signal.Data, m.Data) || events[2].WakeAt != 100 {
		t.Fatalf("failed to restore receipt: %v", err)
	}
	var leaked bool
	if err := db.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM events WHERE instr(body,'secret')>0)
		OR EXISTS(SELECT 1 FROM previews) OR EXISTS(SELECT 1 FROM signals WHERE data IS NOT NULL)`).Scan(&leaked); err != nil || leaked {
		t.Fatalf("payload outside private checkpoint: %v", err)
	}
	for _, corrupt := range []string{`UPDATE checkpoints SET value='null'`, `DELETE FROM checkpoints`} {
		if _, err := db.db.Exec(corrupt); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Load(ctx, m.Run); err == nil {
			t.Fatal("accepted a damaged checkpoint")
		}
		visible, err := db.InspectEvents(ctx, m.Run, true)
		if err != nil || visible[3].Signal.Data != nil || visible[3].Signal.Digest != r.Digest {
			t.Fatalf("inspection read private data: %v", err)
		}
		if _, err := engine.Inspect(visible); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSignalResolutionOrderingAndFences(t *testing.T) {
	testSignalResolutionOrderingAndFences(t, filepath.Join(t.TempDir(), "history.db"))
}

func testSignalResolutionOrderingAndFences(t *testing.T, path string) {
	ctx := t.Context()
	db := statsDB(t, path)
	record(t, db, "run", engine.Event{Kind: engine.Started, At: 1},
		engine.Event{Kind: engine.Dispatched, At: 10, Signals: []engine.SignalWait{
			{Invocation: 2, Name: "n", Key: "two", Deadline: 100},
			{Invocation: 3, Name: "n", Key: "three", Deadline: 100},
			{Invocation: 1, Name: "n", Key: "one", Deadline: 200},
		}})
	claim := func(version int, at int64, r engine.SignalResolution, want error) {
		t.Helper()
		if err := db.Append(ctx, "run", version, engine.Event{Kind: engine.Signaled, At: at, Signal: &r}); !errors.Is(err, want) {
			t.Fatalf("claim %d at %d: %v, want %v", r.Invocation, at, err, want)
		}
	}
	msg := func(key string) Signal { return Signal{"run", "n", key, key, []byte(`true`)} }
	// Model an in-flight writer: the read saw a timeout but the writer
	// accepted a timely receipt before Append acquired the lock.
	stale := nextSignal(t, db, "run", 100, 2)
	signalAt(t, db, msg("two"), 99, nil)
	claim(2, 100, stale, engine.ErrSignalChanged)
	two := nextSignal(t, db, "run", 100, 2)
	signalAt(t, db, msg("one"), 99, nil)
	claim(2, 100, two, engine.ErrSignalChanged) // Same time, lower invocation wins.
	nextSignal(t, db, "run", 98, 0)
	one := nextSignal(t, db, "run", 99, 1)
	claim(2, 98, one, engine.ErrConflict)
	forged := one
	forged.Data = []byte(`false`)
	forged.Digest = hash(forged.Data)
	claim(2, 99, forged, engine.ErrConflict)
	claim(2, 99, one, nil)
	claim(3, 100, two, nil)
	signalAt(t, db, msg("three"), 100, ErrSignalClosed)
	nextSignal(t, db, "run", 99, 0)
	timeout := nextSignal(t, db, "run", 100, 3)
	if timeout.Data != nil || timeout.ReceivedAt != 0 || timeout.Digest != "" {
		t.Fatal("non-empty timeout")
	}
	claim(4, 100, timeout, nil)
	signalAt(t, db, msg("three"), 90, ErrSignalClosed)
	nextSignal(t, db, "run", 300, 0)
	if _, err := db.Load(ctx, "run"); err != nil {
		t.Fatal(err)
	}
	// Reusing a closed key rolls back the entire registration batch.
	err := db.Append(ctx, "run", 5, engine.Event{Kind: engine.Ready, At: 101, Signals: []engine.SignalWait{
		{Invocation: 4, Name: "n", Key: "new", Deadline: 200},
		{Invocation: 5, Name: "n", Key: "three", Deadline: 200},
	}})
	if !errors.Is(err, ErrSignalClosed) {
		t.Fatal("reused a timed-out wait:", err)
	}
	nextSignal(t, db, "run", 300, 0)
}

func TestSignalCommitsBetweenPollAndSuspension(t *testing.T) {
	testSignalCommitsBetweenPollAndSuspension(t, filepath.Join(t.TempDir(), "history.db"))
}

func testSignalCommitsBetweenPollAndSuspension(t *testing.T, path string) {
	ctx := t.Context()
	db := statsDB(t, path)
	timer := engine.Timer{Invocation: 1, Deadline: 50}
	m := Signal{"run", "n", "key", "first", []byte(`true`)}
	record(t, db, m.Run, engine.Event{Kind: engine.Started, At: 1},
		engine.Event{Kind: engine.Ready, At: 10, Timers: []engine.Timer{timer},
			Signals: []engine.SignalWait{{Invocation: 2, Name: "n", Key: "key", Deadline: 100}}})
	nextSignal(t, db, m.Run, 20, 0)
	signalAt(t, db, m, 30, nil)
	m.ID = "second"
	signalAt(t, db, m, 31, ErrSignalClosed)
	if err := db.Append(ctx, m.Run, 2, engine.Event{Kind: engine.Waiting, At: 40,
		WakeAt: timer.Deadline, ResumeData: []byte("snapshot")}); err != nil {
		t.Fatal(err)
	}
	if w, err := db.NextWake(ctx, ""); err != nil || w.Ready != 30 {
		t.Fatalf("missed receipt at suspension: %+v %v", w, err)
	}
	stale := engine.Event{Kind: engine.Fired, At: 60, Timers: []engine.Timer{timer}}
	if err := db.Append(ctx, m.Run, 3, stale); !errors.Is(err, engine.ErrSignalChanged) {
		t.Fatal("timer overtook a committed receipt:", err)
	}
	if err := db.Append(ctx, m.Run, 2, stale); err != engine.ErrConflict {
		t.Fatal("lost ownership must not retry:", err)
	}
	if err := db.Append(ctx, m.Run, 3, engine.Event{Kind: engine.Canceled, At: 60}); err != nil {
		t.Fatal(err)
	}
	nextSignal(t, db, m.Run, 200, 0)
}

func TestSignalWakeAndConcurrentRetry(t *testing.T) {
	testSignalWakeAndConcurrentRetry(t, filepath.Join(t.TempDir(), "history.db"))
}

func testSignalWakeAndConcurrentRetry(t *testing.T, path string) {
	ctx := t.Context()
	a, b := statsDB(t, path), statsDB(t, path)
	now := time.Now()
	deadline := now.Add(time.Hour).UnixMicro()
	m := Signal{"run", "ready", "job", "id", []byte(`null`)}
	record(t, a, m.Run, engine.Event{Kind: engine.Started, At: now.UnixMicro()},
		engine.Event{Kind: engine.Ready, At: now.UnixMicro(), Signals: []engine.SignalWait{
			{Invocation: 1, Name: m.Name, Key: m.Key, Deadline: deadline}}},
		engine.Event{Kind: engine.Waiting, WakeAt: deadline, ResumeData: []byte("bundle")})
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if dup, err := EnqueueSignal(ctx, tx, m, now.UnixMicro()); err != nil || dup {
		t.Fatal("source route:", dup, err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	early := Signal{m.Run, m.Name, "later", "other", []byte(`{}`)}
	if _, err := a.SendSignal(ctx, early); err != nil {
		t.Fatal(err)
	}
	w, err := a.NextWake(ctx, "")
	if err != nil || w.Ready != deadline || w.Metadata != nil {
		t.Fatalf("premature wake: %+v, %v", w, err)
	}
	dups := make(chan bool, 2)
	for _, db := range []*SQLite{a, b} {
		go func() {
			dup, err := db.SendSignal(ctx, m)
			if err != nil {
				t.Error(err)
			}
			dups <- dup
		}()
	}
	if <-dups == <-dups {
		t.Fatal("expected exactly one duplicate")
	}
	if err := a.Snooze(ctx, w, now.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	r := nextSignal(t, b, m.Run, deadline, 1)
	if due, err := b.NextWake(ctx, ""); err != nil || due.Ready != r.ReceivedAt || string(due.Metadata) != "bundle" {
		t.Fatalf("signal lost to stale snooze: %+v %v", due, err)
	}
	if canceled, err := a.RequestCancel(ctx, m.Run, 0); err != nil || !canceled {
		t.Fatalf("waiting cancel: %v, %v", canceled, err)
	}
	if err := b.Append(ctx, m.Run, w.Version, engine.Event{Kind: engine.Signaled, At: deadline, Signal: &r}); !errors.Is(err, engine.ErrConflict) {
		t.Fatal("claimed a canceled run:", err)
	}
	if w, err := b.NextWake(ctx, ""); err != nil || w.ID != "" {
		t.Fatalf("left wake after cancel: %+v %v", w, err)
	}
	nextSignal(t, b, m.Run, deadline, 0)
	var pending int
	if err := b.db.QueryRow(`SELECT count(*) FROM signals WHERE closed=0 OR data IS NOT NULL`).Scan(&pending); err != nil || pending != 0 {
		t.Fatalf("%d pending after cancel: %v", pending, err)
	}
	for _, message := range []Signal{m, early} {
		if dup, err := b.SendSignal(ctx, message); err != nil || !dup {
			t.Fatalf("retry after close: %v %v", dup, err)
		}
	}
	changed := m
	changed.Data = []byte("null ")
	if _, err := b.SendSignal(ctx, changed); !errors.Is(err, ErrSignalConflict) {
		t.Fatal(err)
	}
	changed = m
	changed.Key = "other"
	if _, err := b.SendSignal(ctx, changed); !errors.Is(err, ErrSignalConflict) {
		t.Fatal(err)
	}
	changed.ID = "fresh"
	if _, err := b.SendSignal(ctx, changed); !errors.Is(err, ErrSignalClosed) {
		t.Fatal(err)
	}
}

func TestSignalValidationAndLifetimeLimits(t *testing.T) {
	ctx := t.Context()
	db := statsDB(t, filepath.Join(t.TempDir(), "history.db"))
	for _, m := range []Signal{
		{"", "n", "key", "id", []byte(`1`)},
		{"run", "_bad", "key", "id", []byte(`1`)},
		{"run", strings.Repeat("x", 101), "key", "id", []byte(`1`)},
		{"run", "n", strings.Repeat("é", 129), "id", []byte(`1`)},
		{"run", "n", "\xff", "id", []byte(`1`)},
		{"run", "n", "key", "bad\x00", []byte(`1`)},
		{"run", "n", "key", " \t", []byte(`1`)},
		{"run", "n", "key", "id", []byte(`{`)},
		{"run", "n", "key", "id", []byte("\"\xff\"")},
	} {
		if _, err := db.SendSignal(ctx, m); !errors.Is(err, ErrSignalInvalid) {
			t.Fatalf("invalid message: %v", err)
		}
	}
	full := []byte(`"` + strings.Repeat("a", (64<<10)-2) + `"`)
	if err := ValidateSignal(Signal{"run", "n", "k", "id", append(full, ' ')}); !errors.Is(err, ErrSignalLimit) {
		t.Fatal("accepted oversized message:", err)
	}
	for _, tc := range []struct {
		run   string
		data  []byte
		count int
	}{{"bytes", full, 16}, {"count", []byte(`1`), 256}} {
		record(t, db, tc.run, engine.Event{Kind: engine.Started, At: 1},
			engine.Event{Kind: engine.Ready, At: 2, Signals: []engine.SignalWait{
				{Invocation: 1, Name: "n", Key: "0", Deadline: 10}}})
		m := Signal{tc.run, "n", "0", "0", tc.data}
		signalAt(t, db, m, 3, nil)
		r := nextSignal(t, db, tc.run, 4, 1)
		if err := db.Append(ctx, tc.run, 2, engine.Event{Kind: engine.Signaled, At: 4, Signal: &r}); err != nil {
			t.Fatal(err)
		}
		for i := 1; i < tc.count; i++ {
			k := strconv.Itoa(i)
			signalAt(t, db, Signal{tc.run, "n", k, k, tc.data}, 5, nil)
		}
		signalAt(t, db, Signal{tc.run, "n", "extra", "extra", []byte(`1`)}, 5, ErrSignalLimit)
		if dup, err := db.SendSignal(ctx, m); err != nil || !dup {
			t.Fatalf("retry at quota: %v %v", dup, err)
		}
		if err := db.Append(ctx, tc.run, 3, engine.Event{Kind: engine.Finished, At: 6}); err != nil {
			t.Fatal(err)
		}
	}
	var pending int
	if err := db.db.QueryRow(`SELECT count(*) FROM signals WHERE closed=0 OR data IS NOT NULL`).Scan(&pending); err != nil || pending != 0 {
		t.Fatalf("%d pending after finish: %v", pending, err)
	}
}
