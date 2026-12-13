package engine_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"nebula/internal/binding"
	"nebula/internal/engine"
	"nebula/internal/scheduler"
)

func bindingTurn(handler string) engine.Turn {
	return buildTurn(1, handler, &scheduler.Options{Bindings: []binding.Request{
		{Env: "KEY", Name: "release"},
		{Env: "STORE", Name: "store", Type: "bucket/v1"},
	}})
}

func boundRun(t *testing.T, db engine.History, handler string, remote bool) engine.Run {
	t.Helper()
	run := engine.Run{ID: "job", Definition: "test", History: db, Steps: engine.Registry{}, Bindings: []binding.Capability{
		{Name: "release", Digest: strings.Repeat("a", 64)},
		{Name: "store", Type: "bucket/v1", Digest: strings.Repeat("b", 64)},
	}}
	run.Steps[handler] = func(context.Context, json.RawMessage) (engine.Result, error) {
		t.Error("unexpected execution")
		return engine.Result{}, errors.New("unexpected execution")
	}
	if remote {
		s := scheduler.New(scheduler.Config{})
		if err := s.Register(scheduler.Agent{ID: "remote", Handlers: []string{handler}, Bindings: run.Bindings}); err != nil {
			t.Fatal(err)
		}
		if err := s.Begin(run.ID, scheduler.Policy{}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.End(run.ID) })
		run.Scheduler = s
	}
	return run
}

func TestBindingPreflightBeforeReady(t *testing.T) {
	for _, tc := range []struct {
		name, handler, want string
		change              func(*engine.Run, *engine.Turn)
	}{
		{"missing", "exec", "binding not declared", func(r *engine.Run, _ *engine.Turn) { r.Bindings = nil }},
		{"version", "acme.upload", "type mismatch", func(r *engine.Run, _ *engine.Turn) { r.Bindings[1].Type = "bucket/v2" }},
		{"wrong-kind", "exec", "type mismatch", func(r *engine.Run, _ *engine.Turn) { r.Bindings[1].Type = "" }},
		{"invalid-grants", "exec", "binding capability", func(r *engine.Run, _ *engine.Turn) { r.Bindings[1].Digest = "" }},
		{"reserved", "exec", "reserved", func(_ *engine.Run, turn *engine.Turn) { turn.Commands[0].Options.Bindings[0].Env = "HOME" }},
		{"snapshot", "snapshot", "does not support", nil},
		{"workspace", "workspace.exec", "does not support", nil},
		{"timer", "exec", "does not support", func(_ *engine.Run, turn *engine.Turn) { turn.Invocations[0].Kind = "timer" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := journal(t)
			run := boundRun(t, db, tc.handler, true)
			turn := bindingTurn(tc.handler)
			if tc.change != nil {
				tc.change(&run, &turn)
			}
			_, err := run.Execute(t.Context(), once(turn))
			events := load(t, db)
			if err == nil || !strings.Contains(err.Error(), tc.want) || len(events) != 2 ||
				events[1].Kind != engine.Finished || run.Scheduler.Stats().Reservations != 0 {
				t.Fatalf("preflight failed: %v, events %+v", err, events)
			}
			run.Resume, run.Bindings, run.Steps = true, nil, nil
			if _, again := run.Execute(t.Context(), once(turn)); again == nil || again.Error() != err.Error() {
				t.Fatalf("failed preflight changed on replay: %v, want %v", again, err)
			}
		})
	}
}

func TestRecoveredBindingsRequireLiveGrants(t *testing.T) {
	for _, cut := range []string{engine.Ready, engine.Fired} {
		t.Run(cut, func(t *testing.T) {
			db := journal(t)
			run := boundRun(t, fault{History: db, after: cut}, "exec", true)
			turn := bindingTurn("exec")
			if cut == engine.Fired {
				turn.Commands[0].Retry = &engine.Retry{Attempts: 2}
				run.Offer = func(context.Context, engine.Assignment) (engine.Reservation, error) {
					return engine.Reservation{Start: func(context.Context, json.RawMessage) (engine.Result, error) {
						return engine.Result{}, errors.New("try again")
					}}, nil
				}
			}
			if _, err := run.Execute(t.Context(), once(turn)); !errors.Is(err, diskError) {
				t.Fatalf("missed crash: %v", err)
			}
			before := run.Scheduler.Stats().Reservations
			run.Resume, run.History, run.Bindings, run.Offer = true, db, nil, nil
			for range 2 {
				if _, err := run.Execute(t.Context(), once(turn)); err == nil || !strings.Contains(err.Error(), "binding not declared") {
					t.Fatalf("accepted extra agent grants on resume: %v", err)
				}
			}
			events := load(t, db)
			if events[len(events)-1].Kind != engine.Finished || run.Scheduler.Stats().Reservations != before {
				t.Fatal("recovered undeclared request reached placement")
			}
		})
	}
}

type bindingFence struct {
	engine.History
	uses [][]string
}

func (h *bindingFence) Append(ctx context.Context, id string, version int, e engine.Event) error {
	if e.Kind == engine.Authorized {
		h.uses = append(h.uses, e.BindingUses)
	}
	return h.History.Append(ctx, id, version, e)
}

func TestBindingIsolationRetryAndReplay(t *testing.T) {
	for _, handler := range []string{"exec", "acme.upload"} {
		t.Run(handler, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			db := journal(t)
			fence := &bindingFence{History: db}
			remote := handler != "exec"
			run := boundRun(t, fence, handler, remote)
			turn := bindingTurn(handler)
			turn.Commands[0].Retry = &engine.Retry{Attempts: 2}
			want := turn.Commands[0].Options.Clone()
			var starts atomic.Int32
			start := func(ctx context.Context, _ json.RawMessage) (engine.Result, error) {
				opt := engine.Placement(ctx)
				if !opt.Equal(want) {
					t.Errorf("changed placement: %+v", opt)
				}
				opt.Bindings[0].Name = "changed"
				if starts.Add(1) == 1 {
					return engine.Result{}, errors.New("try again")
				}
				return engine.Result{Output: json.RawMessage("42")}, nil
			}
			if remote {
				run.Offer = func(_ context.Context, a engine.Assignment) (engine.Reservation, error) {
					if !slices.Equal(a.Options.Bindings, want.Bindings) {
						t.Errorf("changed assignment: %+v", a.Options)
					}
					a.Options.Bindings[0].Name = "changed"
					return engine.Reservation{Start: start}, nil
				}
			} else {
				run.Steps[handler] = start
			}
			for range 2 {
				out, err := run.Execute(ctx, once(turn))
				if err != nil || string(out) != "42" || starts.Load() != 2 || len(fence.uses) != 2 {
					t.Fatalf("got %s, %v, starts %d, authorizations %v", out, err, starts.Load(), fence.uses)
				}
				run.Resume, run.Bindings, run.Scheduler, run.Steps, run.Offer = true, nil, nil, nil, nil
			}
			for _, uses := range fence.uses {
				if !slices.Equal(uses, []string{"secret:release", "resource:store"}) {
					t.Fatal(uses)
				}
			}
			events := load(t, db)
			for _, e := range events {
				if len(e.BindingUses) != 0 || len(e.Attempts) > 0 && !e.Attempts[0].Options.Equal(want) {
					t.Fatalf("incorrect journal metadata: %+v", e)
				}
			}
			turn.Commands[0].Options.Bindings[0].Env = "ANOTHER_KEY"
			if _, err := run.Execute(ctx, once(turn)); !errors.Is(err, engine.ErrDiverged) {
				t.Fatalf("changed binding matched recorded attempt: %v", err)
			}
			events[1].Kind = engine.Dispatched
			if _, err := engine.Inspect(events[:2]); err == nil {
				t.Fatal("accepted bound work without admission")
			}
		})
	}
}
