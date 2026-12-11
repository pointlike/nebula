package engine_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"nebula/internal/engine"
	"nebula/internal/history"
)

func waitFor(turn *engine.Turn, key string, timeout int64) {
	id := engine.ID(len(turn.Invocations) + 1)
	turn.Invocations = append(turn.Invocations, engine.Invocation{ID: id, Kind: "signal", Name: "release.ok"})
	turn.Commands = append(turn.Commands, engine.Command{ID: id,
		Input: json.RawMessage(fmt.Sprintf(`{"key":%q,"timeoutMs":%d}`, key, timeout))})
}

type readSignal func(context.Context, string, int64) (engine.SignalResolution, error)

func (read readSignal) NextSignal(ctx context.Context, run string, through int64) (engine.SignalResolution, error) {
	return read(ctx, run, through)
}

// Expose the journal alone: a completed replay must not need a live inbox.
type signalPrefix []engine.Event

func (p signalPrefix) Load(context.Context, string) ([]engine.Event, error) { return p, nil }
func (signalPrefix) Append(context.Context, string, int, engine.Event) error {
	return errors.New("unexpected append during replay")
}

func TestSignalCommitAndRecovery(t *testing.T) {
	ctx := t.Context()
	db := journal(t)
	run := engine.Run{ID: "job", Definition: "test", History: db}
	var turn engine.Turn
	waitFor(&turn, "r1", 60_000)
	beforeCommit := func(results []engine.Result) (engine.Turn, error) {
		if results != nil {
			t.Fatal("delivered a signal before Append succeeded")
		}
		return turn, nil
	}
	var waiting *engine.WaitingError
	if _, err := run.Execute(ctx, beforeCommit); !errors.As(err, &waiting) {
		t.Fatal(err)
	}
	prefix := load(t, db)
	run.Resume, run.ExpectedVersion = true, len(prefix)
	if _, err := run.Execute(ctx, beforeCommit); !errors.As(err, &waiting) || len(load(t, db)) != len(prefix) {
		t.Fatalf("early resume rewrote the wait: %v", err)
	}
	const data = `{"private": 9007199254740993}`
	if _, err := db.SendSignal(ctx, history.Signal{Run: "job", ID: "s1", Name: "release.ok", Key: "r1", Data: json.RawMessage(data)}); err != nil {
		t.Fatal(err)
	}
	run.Signals = db
	for _, store := range []fault{{History: db, before: engine.Signaled}, {History: db, after: engine.Signaled}} {
		run.History = store
		if _, err := run.Execute(ctx, beforeCommit); !errors.Is(err, diskError) {
			t.Fatalf("missed crash boundary: %v", err)
		}
	}
	run.ExpectedVersion, run.History, run.Signals = 0, db, nil
	out, err := run.Execute(ctx, once(turn))
	if err != nil || string(out) != `{"status":"received","data":`+data+`}` {
		t.Fatalf("recovered %s, error %v", out, err)
	}
	events := load(t, db)
	i := len(prefix)
	if len(events) != i+2 || events[i].Kind != engine.Signaled || len(events[i].Results) != 0 || string(events[i].Signal.Data) != data {
		t.Fatalf("unexpected signal history: %+v", events)
	}
	public, err := db.InspectEvents(ctx, "job", true)
	if err != nil || public[i].Signal.Data != nil {
		t.Fatalf("private checkpoint exposed: %v", err)
	}
	trace, err := engine.Inspect(public)
	if err != nil {
		t.Fatal(err)
	}
	n := trace.Nodes[0]
	if n.SignalKey != "r1" || n.SignalStatus != "received" || n.Status != "passed" || n.Deadline != waiting.WakeAt ||
		n.StartedAt != events[1].At || n.EndedAt != events[i].At || n.DurationUs != n.EndedAt-n.StartedAt {
		t.Fatalf("signal timing/status: %+v", n)
	}
	if b, err := json.Marshal([]any{events, trace}); err != nil || strings.Contains(string(b), "private") {
		t.Fatalf("leaked signal in JSON: %s (%v)", b, err)
	}
	run.History = signalPrefix(events)
	if got, err := run.Execute(ctx, once(turn)); err != nil || string(got) != string(out) {
		t.Fatalf("terminal replay: %s %v", got, err)
	}
	for _, input := range []string{`{"key":"changed","timeoutMs":60000}`, `{"key":"r1","timeoutMs":60001}`} {
		changed := turn
		changed.Commands = []engine.Command{{ID: 1, Input: json.RawMessage(input)}}
		if _, err := run.Execute(ctx, once(changed)); !errors.Is(err, engine.ErrDiverged) {
			t.Fatalf("changed wait %s: %v", input, err)
		}
	}
	for name, damage := range map[string]func(*engine.Event){
		"missing checkpoint": func(e *engine.Event) { e.Signal.Data = nil },
		"bad digest":         func(e *engine.Event) { e.Signal.Data = json.RawMessage(`null`) },
		"late":               func(e *engine.Event) { e.At, e.Signal.ReceivedAt = n.Deadline, n.Deadline },
		"wrong wait":         func(e *engine.Event) { e.Signal.Invocation++ },
		"early timeout":      func(e *engine.Event) { e.Signal = &engine.SignalResolution{Invocation: 1} },
		"timeout payload":    func(e *engine.Event) { e.At, e.Signal.ReceivedAt = n.Deadline, 0 },
		"extra result":       func(e *engine.Event) { e.Results = []engine.Result{{Invocation: 1}} },
	} {
		damaged := slices.Clone(events)
		r := *events[i].Signal
		damaged[i].Signal = &r
		damage(&damaged[i])
		run.History = signalPrefix(damaged)
		if _, err := run.Execute(ctx, beforeCommit); err == nil {
			t.Errorf("accepted %s", name)
		}
	}
}

func TestOverdueSignalsAndTimers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		db := journal(t)
		run := scheduled(t, db, "local")
		var turn engine.Turn
		waitFor(&turn, "after", 4000)
		waitFor(&turn, "timeout", 1000)
		waitFor(&turn, "before", 7000)
		for _, delay := range []string{"2000", "5000"} {
			id := engine.ID(len(turn.Invocations) + 1)
			turn.Invocations = append(turn.Invocations, engine.Invocation{ID: id, Kind: "timer", Name: "sleep"})
			turn.Commands = append(turn.Commands, engine.Command{ID: id, Input: json.RawMessage(delay)})
		}
		start := time.Now()
		var waiting *engine.WaitingError
		if _, err := run.Execute(ctx, once(turn)); !errors.As(err, &waiting) || waiting.WakeAt != start.Add(time.Second).UnixMicro() {
			t.Fatalf("expected earliest signal deadline: %v", err)
		}
		send := func(key string, at time.Duration) {
			time.Sleep(time.Until(start.Add(at)))
			_, err := db.SendSignal(ctx, history.Signal{Run: "job", Name: "release.ok", Key: key, ID: key, Data: json.RawMessage(`true`)})
			if err != nil {
				t.Fatal(err)
			}
		}
		send("before", 500*time.Millisecond)
		send("after", 3*time.Second)
		time.Sleep(5 * time.Second)
		run.Resume = true
		for range 2 {
			var ids []engine.ID
			advance := once(turn)
			_, err := run.Execute(ctx, func(results []engine.Result) (engine.Turn, error) {
				for _, result := range results {
					ids = append(ids, result.Invocation)
					if result.Invocation == 2 && string(result.Output) != `{"status":"timeout"}` {
						t.Fatalf("timeout: %s", result.Output)
					}
				}
				return advance(results)
			})
			if err != nil || !slices.Equal(ids, []engine.ID{3, 2, 4, 1, 5}) {
				t.Fatalf("overdue order: %v (%v)", ids, err)
			}
			run.Signals = readSignal(func(context.Context, string, int64) (engine.SignalResolution, error) {
				t.Fatal("read inbox on replay")
				return engine.SignalResolution{}, nil
			})
		}
		events := load(t, db)
		trace, _ := engine.Inspect(events)
		if events[1].Kind != engine.Ready || len(events[1].Attempts) != 0 || trace.Nodes[1].SignalStatus != "timeout" {
			t.Fatalf("bad wait-only registration: %+v", events[1])
		}
	})
}

func TestSignalWakesAlongsideWorkerAndTimer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		db := journal(t)
		run := engine.Run{ID: "job", Definition: "test", History: db, Parallelism: 1}
		turn := batch(1)
		waitFor(&turn, "gate", 2000)
		turn.Invocations = append(turn.Invocations, engine.Invocation{ID: 3, Kind: "timer", Name: "sleep"})
		turn.Commands = append(turn.Commands, engine.Command{ID: 3, Input: json.RawMessage(`200`)})
		gate := make(chan struct{})
		run.Steps = engine.Registry{"echo": engine.Step(func(ctx context.Context, i int) (int, error) {
			time.Sleep(450 * time.Millisecond)
			_, err := db.SendSignal(ctx, history.Signal{Run: "job", Name: "release.ok", Key: "gate", ID: "s1", Data: json.RawMessage(`null`)})
			if err != nil {
				return 0, err
			}
			select {
			case <-gate:
				time.Sleep(time.Second)
				return i, nil
			case <-ctx.Done():
				return 0, ctx.Err()
			}
		})}
		var reads []int64
		run.Signals = readSignal(func(ctx context.Context, run string, through int64) (engine.SignalResolution, error) {
			reads = append(reads, through)
			return db.NextSignal(ctx, run, through)
		})
		var ids []engine.ID
		advance := once(turn)
		start := time.Now()
		out, err := run.Execute(ctx, func(results []engine.Result) (engine.Turn, error) {
			for _, result := range results {
				ids = append(ids, result.Invocation)
				if result.Invocation == 2 {
					if string(result.Output) != `{"status":"received","data":null}` || time.Since(start) > 550*time.Millisecond {
						t.Fatalf("delayed or wrong signal: %s after %s", result.Output, time.Since(start))
					}
					close(gate)
				}
			}
			return advance(results)
		})
		if err != nil || string(out) != "0" || !slices.Equal(ids, []engine.ID{3, 2, 1}) || len(reads) > 6 {
			t.Fatalf("out=%s err=%v ids=%v reads=%v", out, err, ids, reads)
		}
	})
}

// Model a WAL reader that cannot see an in-flight receipt until the
// timeout/timer append takes the writer lock. The sibling must stay live.
func TestSignalReselectsWithoutRepeatingWork(t *testing.T) {
	for _, kind := range []string{engine.Signaled, engine.Fired} {
		t.Run(kind, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				db := journal(t)
				run := engine.Run{ID: "job", Definition: "test", History: db, Parallelism: 1}
				turn := batch(1)
				if kind == engine.Signaled {
					waitFor(&turn, "key", 100)
				} else {
					waitFor(&turn, "key", 1000)
					turn.Invocations = append(turn.Invocations, engine.Invocation{ID: 3, Kind: "timer", Name: "sleep"})
					turn.Commands = append(turn.Commands, engine.Command{ID: 3, Input: json.RawMessage(`100`)})
				}
				var starts atomic.Int32
				gate := make(chan struct{})
				run.Steps = engine.Registry{"echo": engine.Step(func(ctx context.Context, i int) (int, error) {
					starts.Add(1)
					select {
					case <-gate:
						return i, nil
					case <-ctx.Done():
						return 0, ctx.Err()
					}
				})}
				deadline := time.Now().Add(100 * time.Millisecond).UnixMicro()
				sent, stale := false, false
				run.Signals = readSignal(func(ctx context.Context, id string, through int64) (engine.SignalResolution, error) {
					if !sent {
						sent = true
						if _, err := db.SendSignal(ctx, history.Signal{Run: id, Name: "release.ok", Key: "key", ID: "s", Data: []byte(`true`)}); err != nil {
							t.Fatal(err)
						}
					}
					if stale {
						return db.NextSignal(ctx, id, through)
					}
					if through >= deadline {
						stale = true
						if kind == engine.Signaled {
							return engine.SignalResolution{Invocation: 2}, nil
						}
					}
					return engine.SignalResolution{}, nil
				})
				advance := once(turn)
				var ids []engine.ID
				_, err := run.Execute(ctx, func(results []engine.Result) (engine.Turn, error) {
					for _, r := range results {
						ids = append(ids, r.Invocation)
						if r.Invocation == 2 {
							if string(r.Output) != `{"status":"received","data":true}` {
								t.Fatal(string(r.Output))
							}
							close(gate)
						}
					}
					return advance(results)
				})
				if err != nil || !stale || starts.Load() != 1 || len(ids) != len(turn.Commands) || ids[0] != 2 {
					t.Fatalf("deliveries=%v, starts=%d, stale=%t: %v", ids, starts.Load(), stale, err)
				}
				run.Resume, run.Steps, run.Signals = true, nil, nil
				if _, err := run.Execute(ctx, once(turn)); err != nil {
					t.Fatal(err)
				}
			})
		})
	}
}

func TestSignalValidation(t *testing.T) {
	var valid engine.Turn
	waitFor(&valid, "x", 0)
	if _, err := (engine.Run{}).Execute(t.Context(), once(valid)); err == nil || !strings.Contains(err.Error(), "named") {
		t.Fatalf("unnamed signal: %v", err)
	}
	db := journal(t)
	for i, tc := range []struct{ name, input, want string }{
		{".bad", string(valid.Commands[0].Input), "name"},
		{strings.Repeat("a", 101), string(valid.Commands[0].Input), "name"},
		{"ok", `{"timeoutMs":0}`, "key"},
		{"ok", `{"key":"  \t","timeoutMs":1}`, "key"},
		{"ok", `{"key":"a\u0000b","timeoutMs":1}`, "key"},
		{"ok", `{"key":"` + strings.Repeat("é", 129) + `","timeoutMs":1}`, "key"},
		{"ok", `{"key":"x"}`, "timeoutMs"},
		{"ok", `{"key":"x","timeoutMs":null}`, "timeoutMs"},
		{"ok", `{"key":"x","timeoutMs":-1}`, "timeoutMs"},
		{"ok", `{"key":"x","timeoutMs":0.5}`, "timeoutMs"},
		{"ok", `{"key":"x","timeoutMs":3153600000001}`, "timeoutMs"},
	} {
		run := engine.Run{ID: fmt.Sprint(i), Definition: "test", History: db}
		turn := engine.Turn{Changes: engine.Changes{Invocations: []engine.Invocation{{ID: 1, Kind: "signal", Name: tc.name}}},
			Commands: []engine.Command{{ID: 1, Input: json.RawMessage(tc.input)}}}
		if _, err := run.Execute(t.Context(), once(turn)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("wait %s %s: %v", tc.name, tc.input, err)
		}
	}
}

func TestDuplicateSignalFailsRun(t *testing.T) {
	for _, sequential := range []bool{false, true} {
		db := journal(t)
		run := engine.Run{ID: "job", Definition: "test", History: db}
		var turn engine.Turn
		waitFor(&turn, "r1", 0)
		waitFor(&turn, "r1", 1000)
		advance := func(results []engine.Result) (engine.Turn, error) {
			if !sequential {
				return turn, nil
			}
			i := len(results)
			return engine.Turn{Changes: engine.Changes{Invocations: turn.Invocations[i : i+1]}, Commands: turn.Commands[i : i+1]}, nil
		}
		for range 2 {
			_, err := run.Execute(t.Context(), advance)
			if err == nil || !strings.Contains(err.Error(), "duplicate signal wait") {
				t.Fatalf("sequential=%t, replay=%t: %v", sequential, run.Resume, err)
			}
			run.Resume = true
		}
		events := load(t, db)
		if events[len(events)-1].Kind != engine.Finished || (!sequential && len(events) != 2) {
			t.Fatalf("partially dispatched duplicate: %+v", events)
		}
	}
}

func TestEarlySignalAndCanceledSuspension(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		db := journal(t)
		run := engine.Run{ID: "job", Definition: "test", History: db}
		var turn engine.Turn
		waitFor(&turn, "r1", 0)
		waitFor(&turn, "r1", 10_000)
		turn.Invocations[1].Name = "other"
		var waiting *engine.WaitingError
		_, err := run.Execute(ctx, func(results []engine.Result) (engine.Turn, error) {
			if results == nil {
				_, err := db.SendSignal(ctx, history.Signal{Run: "job", Name: "release.ok", Key: "r1", ID: "s1", Data: json.RawMessage(`42`)})
				if err != nil {
					t.Fatal(err)
				}
				time.Sleep(time.Second)
				return turn, nil
			}
			if len(results) != 1 || results[0].Invocation != 1 || string(results[0].Output) != `{"status":"received","data":42}` {
				t.Fatalf("early receipt: %+v", results)
			}
			return engine.Turn{}, nil
		})
		if !errors.As(err, &waiting) || waiting.WakeAt != time.Now().Add(10*time.Second).UnixMicro() {
			t.Fatalf("remaining deadline: %v", err)
		}
		time.Sleep(2 * time.Second)
		if ok, err := db.RequestCancel(ctx, run.ID, 0); err != nil || !ok {
			t.Fatalf("cancel: %v, %v", ok, err)
		}
		trace, _ := engine.Inspect(load(t, db))
		n := trace.Nodes[1]
		if n.Status != engine.Canceled || n.Deadline != waiting.WakeAt || n.EndedAt != trace.EndedAt || n.DurationUs != 2_000_000 {
			t.Fatalf("canceled wait lost deadline or elapsed time: %+v", n)
		}
	})
}

func TestSignalReadFailureDrainsWorkers(t *testing.T) {
	for _, canceled := range []bool{false, true} {
		ctx, cancel := context.WithCancel(t.Context())
		db := journal(t)
		turn := batch(1)
		waitFor(&turn, "r1", 30_000)
		run := engine.Run{ID: "job", Definition: "test", History: db}
		run.Steps = engine.Registry{"echo": engine.Step(func(ctx context.Context, i int) (int, error) {
			<-ctx.Done()
			return 0, ctx.Err()
		})}
		run.Signals = readSignal(func(context.Context, string, int64) (engine.SignalResolution, error) {
			if canceled {
				cancel()
			}
			return engine.SignalResolution{}, diskError
		})
		_, err := run.Execute(ctx, once(turn))
		cancel()
		last, status, cause := engine.Finished, "blocked", diskError
		if canceled {
			last, status, cause = engine.Canceled, engine.Canceled, context.Canceled
		}
		events := load(t, db)
		trace, _ := engine.Inspect(events)
		end := events[len(events)-1]
		n := trace.Nodes[1]
		if !errors.Is(err, cause) || end.Kind != last || len(end.Results) != 1 || n.Status != status ||
			n.SignalStatus != "" || n.Deadline != events[1].At+30_000_000 ||
			n.EndedAt != end.At || n.DurationUs != end.At-events[1].At {
			t.Fatalf("canceled=%t: %v, trace=%+v", canceled, err, trace)
		}
		run.Resume, run.Signals, run.Steps = true, nil, nil
		_, err = run.Execute(t.Context(), once(turn))
		if canceled && !errors.Is(err, engine.ErrCanceled) || !canceled && (err == nil || err.Error() != diskError.Error()) {
			t.Fatalf("replayed read failure: %v", err)
		}
	}
}
