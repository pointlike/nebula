package engine_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"nebula/internal/engine"
	"nebula/internal/history"
	"nebula/internal/scheduler"
)

func scheduled(t *testing.T, db engine.History, agent string) engine.Run {
	t.Helper()
	s := scheduler.New(scheduler.Config{})
	if err := s.Register(scheduler.Agent{ID: agent, MaxConcurrent: 1, Handlers: []string{"echo"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Begin("job", scheduler.Policy{}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.End("job") })
	return engine.Run{
		Scheduler: s, ID: "job", History: db, Definition: "test", Private: true,
		Steps: engine.Registry{"echo": func(_ context.Context, input json.RawMessage) (engine.Result, error) {
			return engine.Result{Output: input}, nil
		}},
	}
}

func journal(t *testing.T) *history.SQLite {
	t.Helper()
	db, err := history.Open(t.Context(), filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func load(t *testing.T, db engine.History) []engine.Event {
	t.Helper()
	events, err := db.Load(t.Context(), "job")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := engine.Inspect(events); err != nil {
		t.Fatal(err)
	}
	return events
}

type fault struct {
	engine.History
	before, after string
}

type refuseAuthorization struct{ engine.History }

func (h refuseAuthorization) Append(ctx context.Context, id string, version int, e engine.Event) error {
	if e.Kind == engine.Authorized {
		return scheduler.ErrAccess
	}
	return h.History.Append(ctx, id, version, e)
}

func TestRevocationAfterOfferBeforeCommit(t *testing.T) {
	db := journal(t)
	run := scheduled(t, refuseAuthorization{db}, "remote")
	var offers, starts, releases atomic.Int32
	run.Offer = func(context.Context, engine.Assignment) (engine.Reservation, error) {
		offers.Add(1)
		return engine.Reservation{Start: func(context.Context, json.RawMessage) (engine.Result, error) {
			starts.Add(1)
			return engine.Result{}, nil
		}, Release: func() { releases.Add(1) }}, nil
	}
	for range 2 {
		_, err := run.Execute(t.Context(), once(batch(1)))
		if err == nil || !strings.Contains(err.Error(), "agent access denied") {
			t.Fatal(err)
		}
		run.Resume, run.History = true, db
	}
	events := load(t, db)
	if len(events) != 3 || events[2].Kind != engine.Finished || events[2].Issue.Kind != "agent_access" ||
		offers.Load() != 1 || releases.Load() != 1 || starts.Load() != 0 || len(run.Scheduler.Snapshot().Active) != 0 {
		t.Fatalf("refused authorization leaked or replayed: %v, offers %d, starts %d, releases %d", events, offers.Load(), starts.Load(), releases.Load())
	}
}

func TestRecoveryRepeatRespectsRevokedScope(t *testing.T) {
	turn := batch(1)
	turn.Commands[0].Recovery = "repeat"
	run := interruptedBatch(t, turn, "local")
	run.Scheduler.SetScope(run.ID, &scheduler.Scope{})
	var calls atomic.Int32
	run.Steps["echo"] = engine.Step(func(context.Context, int) (int, error) {
		calls.Add(1)
		return 1, nil
	})
	for range 2 {
		_, err := run.Execute(t.Context(), once(turn))
		if err == nil || !strings.Contains(err.Error(), "agent access denied") || calls.Load() != 0 {
			t.Fatalf("recovery escaped revocation: %v, starts %d", err, calls.Load())
		}
	}
	events := load(t, run.History)
	for _, e := range events[3:] {
		if len(e.Authorizations) != 0 {
			t.Fatalf("new authorization after revocation: %+v", e)
		}
	}
}

func TestExportProvenanceIgnoresUntrustedReferences(t *testing.T) {
	db := journal(t)
	run := scheduled(t, db, "local")
	digest := "sha256:" + strings.Repeat("a", 64)
	turn := batch(1)
	turn.Invocations[0].Handler = "echo"
	turn.Invocations[0].Name = "snapshot"
	turn.Commands[0].Input = json.RawMessage(`{"kind":"tree","size":42,"digest":"` + digest + `"}`)
	run.Steps["echo"] = func(_ context.Context, data json.RawMessage) (engine.Result, error) {
		return engine.Result{Handler: "exec", Output: data}, nil
	}
	for range 2 {
		if _, err := run.Execute(t.Context(), once(turn)); err != nil {
			t.Fatal(err)
		}
		refs, err := db.Exports(t.Context(), run.ID, "")
		if err != nil || len(refs) != 0 || db.HasExport(t.Context(), run.ID, digest) {
			t.Fatalf("untrusted export: %+v %v", refs, err)
		}
		run.Resume = true
	}
}

func (f fault) Append(ctx context.Context, id string, version int, e engine.Event) error {
	if e.Kind == f.before {
		return diskError
	}
	if err := f.History.Append(ctx, id, version, e); err != nil {
		return err
	}
	if e.Kind == f.after {
		return diskError
	}
	return nil
}

func TestAdmissionCrashBoundaries(t *testing.T) {
	for _, test := range []struct {
		name, before, after string
		wantStarts          int32
		ambiguous           bool
	}{
		{"reserved", engine.Authorized, "", 0, false},
		{"authorized", "", engine.Authorized, 0, true},
		{"executed", engine.Completed, "", 1, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			db := journal(t)
			run := scheduled(t, fault{db, test.before, test.after}, "remote")
			turn := batch(1)
			turn.Commands[0].Options = &scheduler.Options{Resources: scheduler.Resources{CPUMillis: 250}}
			var started, released, acks atomic.Int32
			run.Offer = func(_ context.Context, a engine.Assignment) (engine.Reservation, error) {
				if a.Invocation != 1 || a.Handler != "echo" || a.Attempt != 1 || a.Options.Resources.CPUMillis != 250 {
					t.Errorf("incorrect assignment: %+v", a)
				}
				return engine.Reservation{
					Start: func(ctx context.Context, b json.RawMessage) (engine.Result, error) {
						events, err := db.Load(ctx, a.Run)
						if err != nil || events[len(events)-1].Kind != engine.Authorized {
							t.Errorf("unfenced execution: %v, %v", events, err)
						}
						started.Add(1)
						return engine.Result{Output: b}, nil
					},
					Release: func() { released.Add(1) },
					Committed: func() {
						if events := load(t, db); events[len(events)-1].Kind != engine.Completed {
							t.Error("ack before durable completion")
						}
						acks.Add(1)
					},
				}, nil
			}
			if _, err := run.Execute(t.Context(), once(turn)); !errors.Is(err, diskError) {
				t.Fatalf("fault not reached: %v", err)
			}
			if started.Load() != test.wantStarts || released.Load() != 1 || acks.Load() != 0 || len(run.Scheduler.Snapshot().Active) != 0 {
				t.Fatalf("starts %d releases %d acks %d", started.Load(), released.Load(), acks.Load())
			}
			run.History, run.Resume = db, true
			turn.Commands[0].Options.Resources.CPUMillis++
			if _, err := run.Execute(t.Context(), once(turn)); !errors.Is(err, engine.ErrDiverged) {
				t.Fatalf("policy changed in replay: %v", err)
			}
			turn.Commands[0].Options.Resources.CPUMillis--
			out, err := run.Execute(t.Context(), once(turn))
			if test.ambiguous {
				if !errors.Is(err, engine.ErrIndeterminate) || released.Load() != 1 {
					t.Fatalf("replayed authorized attempt: %v", err)
				}
				return
			}
			if err != nil || string(out) != "0" || started.Load() != 1 || released.Load() != 2 || acks.Load() != 1 {
				t.Fatalf("recovery: %s %v, starts %d releases %d acks %d", out, err, started.Load(), released.Load(), acks.Load())
			}
			tr, err := engine.Inspect(load(t, db))
			if err != nil || tr.Nodes[0].Agent != "remote" || tr.Nodes[0].AuthorizedAt < tr.Nodes[0].QueuedAt {
				t.Fatalf("placement missing: %+v, %v", tr, err)
			}
			run.Scheduler, run.Steps, run.Offer = nil, nil, nil
			if _, err := run.Execute(t.Context(), once(turn)); err != nil {
				t.Fatalf("terminal replay required a runner: %v", err)
			}
		})
	}
}

func TestReadySiblingsAfterPartialCompletion(t *testing.T) {
	db := journal(t)
	run := scheduled(t, fault{History: db, after: engine.Completed}, "local")
	turn := batch(2)
	turn.Commands[1].Options = &scheduler.Options{Requires: scheduler.Requirements{Labels: []string{"gpu"}}}
	var count [2]atomic.Int32
	run.Steps["echo"] = engine.Step(func(ctx context.Context, i int) (int, error) {
		count[i].Add(1)
		return i, nil
	})
	if _, err := run.Execute(t.Context(), once(turn)); !errors.Is(err, diskError) {
		t.Fatal(err)
	}
	tr, _ := engine.Inspect(load(t, db))
	if tr.Nodes[0].Status != "passed" || tr.Nodes[1].Status != engine.Ready {
		t.Fatalf("unexpected partial trace: %+v", tr)
	}
	run.Scheduler.Remove("local")
	if err := run.Scheduler.Register(scheduler.Agent{ID: "local", Handlers: []string{"echo"}, Labels: []string{"gpu"}}); err != nil {
		t.Fatal(err)
	}
	run.Resume, run.History = true, db
	for range 2 {
		out, err := run.Execute(t.Context(), once(turn))
		if err != nil || string(out) != "0" || count[0].Load() != 1 || count[1].Load() != 1 {
			t.Fatalf("partial recovery: %s %v calls %d %d", out, err, count[0].Load(), count[1].Load())
		}
	}
}

func TestCompetingReadyOwners(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	db := journal(t)
	run := scheduled(t, fault{History: db, after: engine.Ready}, "local")
	if _, err := run.Execute(ctx, once(batch(1))); !errors.Is(err, diskError) {
		t.Fatal(err)
	}
	var offers, starts, releases atomic.Int32
	gate := make(chan struct{})
	done := make(chan error, 2)
	for range 2 {
		owner := scheduled(t, db, "remote")
		owner.Resume = true
		owner.Offer = func(ctx context.Context, _ engine.Assignment) (engine.Reservation, error) {
			if offers.Add(1) == 2 {
				close(gate)
			}
			select {
			case <-gate:
			case <-ctx.Done():
				return engine.Reservation{}, ctx.Err()
			}
			return engine.Reservation{Start: func(_ context.Context, b json.RawMessage) (engine.Result, error) {
				starts.Add(1)
				return engine.Result{Output: b}, nil
			}, Release: func() { releases.Add(1) }}, nil
		}
		go func() {
			_, err := owner.Execute(ctx, once(batch(1)))
			done <- err
		}()
	}
	a, b := <-done, <-done
	if a == nil {
		a, b = b, a
	}
	if b != nil || !errors.Is(a, engine.ErrConflict) || starts.Load() != 1 || releases.Load() != 2 {
		t.Fatalf("competing owners: %v %v, starts %d releases %d", a, b, starts.Load(), releases.Load())
	}
}

func TestCancellationBeforeAuthorization(t *testing.T) {
	db := journal(t)
	run := scheduled(t, db, "remote")
	var released atomic.Int32
	run.Offer = func(ctx context.Context, a engine.Assignment) (engine.Reservation, error) {
		if _, err := db.Heartbeat(ctx, a.Run, nil); err != nil {
			t.Error(err)
		}
		if ok, err := db.RequestCancel(ctx, a.Run, 0); !ok || err != nil {
			t.Errorf("cancel: %v %v", ok, err)
		}
		return engine.Reservation{Start: func(_ context.Context, _ json.RawMessage) (engine.Result, error) {
			t.Error("canceled work ran")
			return engine.Result{}, nil
		}, Release: func() { released.Add(1) }}, nil
	}
	_, err := run.Execute(t.Context(), once(batch(2)))
	if !errors.Is(err, engine.ErrCanceled) || released.Load() != 1 {
		t.Fatalf("cancellation: %v, releases %d", err, released.Load())
	}
	events := load(t, db)
	if len(events) != 3 || events[1].Kind != engine.Ready || events[2].Kind != engine.Canceled || len(events[2].Results) != 0 {
		t.Fatalf("spurious authorization: %+v", events)
	}
}

func TestRecoverReadyRetry(t *testing.T) {
	db := journal(t)
	run := scheduled(t, fault{History: db, after: engine.Fired}, "local")
	turn := batch(1)
	turn.Commands[0].Retry = &engine.Retry{Attempts: 2}
	turn.Commands[0].Options = &scheduler.Options{Concurrency: scheduler.Concurrency{Group: "serial", Limit: 1}}
	var calls atomic.Int32
	run.Steps["echo"] = engine.Step(func(context.Context, int) (int, error) {
		if calls.Add(1) == 1 {
			return 0, errors.New("retry")
		}
		return 17, nil
	})
	if _, err := run.Execute(t.Context(), once(turn)); !errors.Is(err, diskError) {
		t.Fatal(err)
	}
	run.Resume, run.History = true, db
	for range 2 {
		out, err := run.Execute(t.Context(), once(turn))
		if err != nil || string(out) != "17" || calls.Load() != 2 {
			t.Fatalf("retry: %s %v calls %d", out, err, calls.Load())
		}
	}
	trace, _ := engine.Inspect(load(t, db))
	history := trace.Nodes[0].History
	if len(history) != 2 || history[1].Number != 2 || history[1].Agent != "local" {
		t.Fatalf("attempt history: %+v", history)
	}
}

func TestStandaloneInfeasibleAdmissionIsTerminal(t *testing.T) {
	db := journal(t)
	run := scheduled(t, db, "local")
	run.Scheduler = nil // automatic standalone scheduling
	var calls atomic.Int32
	run.Steps["echo"] = engine.Step(func(context.Context, int) (int, error) {
		calls.Add(1)
		return 0, nil
	})
	turn := batch(2)
	turn.Commands[1].Options = &scheduler.Options{Requires: scheduler.Requirements{OS: "not-local"}}
	for range 2 {
		if _, err := run.Execute(t.Context(), once(turn)); err == nil || !strings.Contains(err.Error(), "local agent cannot satisfy") {
			t.Fatalf("unexpected admission result: %v", err)
		}
		run.Resume, run.Steps = true, nil
	}
	events := load(t, db)
	if calls.Load() != 0 || len(events) != 3 || events[2].Kind != engine.Finished || events[2].Issue.Kind != "scheduling" {
		t.Fatalf("partial or nonterminal rejection: %+v", events)
	}
}

func TestGlobalCapacityCancellationAndWake(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db := journal(t)
		first := scheduled(t, db, "local")
		s := first.Scheduler
		if err := s.Begin("next", scheduler.Policy{}); err != nil {
			t.Fatal(err)
		}
		defer s.End("next")
		second := first
		second.ID = "next"
		first.Steps = engine.Registry{"echo": engine.Step(func(ctx context.Context, _ int) (int, error) {
			<-ctx.Done()
			return 0, ctx.Err()
		})}
		firstDone, secondDone := make(chan error, 1), make(chan error, 1)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go func() {
			_, err := first.Execute(ctx, once(batch(2)))
			firstDone <- err
		}()
		synctest.Wait()
		go func() {
			_, err := second.Execute(t.Context(), once(batch(1)))
			secondDone <- err
		}()
		synctest.Wait()
		if snap := s.Snapshot(); len(snap.Active) != 1 || len(snap.Waiting) != 2 || snap.Active[0].Run != "job" {
			t.Fatalf("failed to arbitrate concurrent runs: %+v", snap)
		}
		cancel()
		if err := <-firstDone; !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		if err := <-secondDone; err != nil {
			t.Fatal(err)
		}
		events := load(t, db)
		last := events[len(events)-1]
		if last.Kind != engine.Canceled || len(last.Results) != 1 || last.Results[0].Invocation != 1 {
			t.Fatalf("expected a single active result, got %+v", last)
		}
		if snap := s.Snapshot(); len(snap.Waiting)+len(snap.Active) != 0 {
			t.Fatalf("capacity leaked on cancellation: %+v", snap)
		}
	})
}

// A recovered outcome settles the matching authorization only. Ready
// siblings still need capacity and a fresh CAS before they can execute.
func TestReconcileAlongsideReadySibling(t *testing.T) {
	db := journal(t)
	run := scheduled(t, fault{History: db, after: engine.Authorized}, "remote")
	var offers, acknowledgements atomic.Int32
	run.Offer = func(ctx context.Context, a engine.Assignment) (engine.Reservation, error) {
		if int32(a.Invocation) != offers.Add(1) {
			t.Errorf("duplicate offer for %d", a.Invocation)
		}
		return engine.Reservation{Start: run.Steps["echo"]}, nil
	}
	if _, err := run.Execute(t.Context(), once(batch(2))); !errors.Is(err, diskError) {
		t.Fatal(err)
	}
	run.Resume, run.History = true, db
	run.Reconcile = func(_ context.Context, id string, n engine.Node) (engine.Receipt, error) {
		if id != "job" || n.ID != 1 || n.Attempts != 1 || n.Agent != "remote" {
			t.Fatalf("reconciling wrong attempt: %s %+v", id, n)
		}
		return engine.Receipt{Output: json.RawMessage("42"), Committed: func() {
			events := load(t, db)
			e := events[len(events)-1]
			if e.Kind != engine.Completed || len(e.Results) != 1 || e.Results[0].Invocation != 1 {
				t.Fatal("premature receipt acknowledgement")
			}
			acknowledgements.Add(1)
		}}, nil
	}
	for range 2 {
		out, err := run.Execute(t.Context(), once(batch(2)))
		if err != nil || string(out) != "42" || offers.Load() != 2 || acknowledgements.Load() != 1 {
			t.Fatalf("reconciliation: %s %v offers %d acknowledgements %d", out, err, offers.Load(), acknowledgements.Load())
		}
	}
}
