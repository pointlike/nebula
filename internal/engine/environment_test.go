package engine_test

import (
	"context"
	"encoding/json"
	"errors"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"nebula/internal/engine"
	"nebula/internal/environment"
	"nebula/internal/history"
	"nebula/internal/scheduler"
)

func tools() *scheduler.Options {
	return &scheduler.Options{Environment: &environment.Spec{Name: "tools", Image: "tools:v1", Network: "none"}}
}

func hostPin() environment.Pin {
	return environment.Pin{Version: 1, Executor: "host", OS: runtime.GOOS, Arch: runtime.GOARCH}
}

func buildTurn(id engine.ID, handler string, options *scheduler.Options) engine.Turn {
	return engine.Turn{
		Changes:  engine.Changes{Invocations: []engine.Invocation{{ID: id, Kind: "step", Name: "build", Handler: handler}}},
		Commands: []engine.Command{{ID: id, Options: options, Input: json.RawMessage(` { "argv": ["build"] } `)}},
	}
}

func TestEnvironmentPinnedOnceAcrossSuspension(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("standalone container placement requires a Linux agent")
	}
	db := journal(t)
	opt := tools()
	opt.Requires.Arch = runtime.GOARCH
	opt.Environment.Network = "bridge"
	want := *opt.Environment
	want.Pin = &environment.Pin{Version: 1, Executor: "container", OS: "linux", Arch: runtime.GOARCH,
		Image: "docker.io/library/tools@sha256:" + strings.Repeat("a", 64), Network: "bridge"}
	var first engine.Turn
	waitFor(&first, "release", 60_000)
	for _, id := range []engine.ID{2, 3} {
		part := buildTurn(id, "exec", opt)
		first.Invocations = append(first.Invocations, part.Invocations...)
		first.Commands = append(first.Commands, part.Commands...)
	}
	advance := func() engine.Advance {
		var delivered int
		return func(results []engine.Result) (engine.Turn, error) {
			if results == nil {
				return first, nil
			}
			delivered += len(results)
			switch delivered {
			case 3:
				return buildTurn(4, "exec", opt), nil
			case 4:
				return engine.Turn{Output: json.RawMessage("42")}, nil
			}
			return engine.Turn{}, nil
		}
	}
	var starts atomic.Int32
	var resolutions int
	run := engine.Run{
		ID: "job", Definition: "test", History: db, Private: true, ContainerOnly: true, Container: true, Network: true,
		ResolveEnvironment: func(ctx context.Context, spec environment.Spec, req scheduler.Requirements) (environment.Pin, error) {
			resolutions++
			if !spec.Equal(*opt.Environment) || req.Arch != runtime.GOARCH || len(load(t, db)) != 1 {
				t.Fatal("resolver did not receive the authored request before ready")
			}
			return *want.Pin, nil
		},
		Steps: engine.Registry{"exec": func(ctx context.Context, b json.RawMessage) (engine.Result, error) {
			got := engine.Placement(ctx).Environment
			if got == nil || !want.Equal(*got) || string(b) != ` { "argv": ["build"] } ` {
				t.Errorf("incorrect placement or changed bytes: %+v %s", got, b)
			} else {
				got.Pin.Image = "mutated by handler"
			}
			starts.Add(1)
			return engine.Result{Output: json.RawMessage("null")}, nil
		}},
	}
	var waiting *engine.WaitingError
	if _, err := run.Execute(t.Context(), advance()); !errors.As(err, &waiting) || starts.Load() != 2 || resolutions != 1 {
		t.Fatalf("suspension: %v, starts %d, resolutions %d", err, starts.Load(), resolutions)
	}
	if opt.Environment.Pin != nil || first.Commands[1].Options != opt {
		t.Fatal("engine modified the authored request")
	}
	if _, err := db.SendSignal(t.Context(), history.Signal{Run: "job", ID: "s1", Name: "release.ok", Key: "release", Data: json.RawMessage("null")}); err != nil {
		t.Fatal(err)
	}
	run.Resume, run.ResolveEnvironment = true, nil
	for range 2 {
		out, err := run.Execute(t.Context(), advance())
		if err != nil || string(out) != "42" || starts.Load() != 3 {
			t.Fatalf("resume: %s %v, starts %d", out, err, starts.Load())
		}
		run.Steps, run.Container, run.Network = nil, false, false
	}
	events := load(t, db)
	trace, _ := engine.Inspect(events)
	for _, n := range trace.Nodes[1:] {
		if n.Options == nil || n.Options.Environment == nil || !want.Equal(*n.Options.Environment) || n.Agent != "local" {
			t.Fatalf("lost pin in trace: %+v", n)
		}
	}
	opt.Environment.Image = "tools:v2"
	if _, err := run.Execute(t.Context(), advance()); !errors.Is(err, engine.ErrDiverged) {
		t.Fatalf("changed author image matched recorded pin: %v", err)
	}
	opt.Environment.Image = want.Image
	opt.Requires.Arch = ""
	if _, err := run.Execute(t.Context(), advance()); !errors.Is(err, engine.ErrDiverged) {
		t.Fatalf("changed requirements matched recorded pin: %v", err)
	}
	opt.Requires.Arch = runtime.GOARCH
	events[1].Attempts[1].Options.Environment.Pin.Image = "docker.io/library/tools@sha256:" + strings.Repeat("b", 64)
	run.History = replayHistory(events)
	if _, err := run.Execute(t.Context(), advance()); err == nil {
		t.Fatal("accepted inconsistent pins for a single name")
	}
	events[1].Attempts[1].Options.Environment.Pin = nil
	if _, err := engine.Inspect(events); err == nil {
		t.Fatal("accepted a missing pin")
	}
}

func TestEnvironmentRecoveryAndRetry(t *testing.T) {
	db := journal(t)
	turn := buildTurn(1, "exec", tools())
	cmd := &turn.Commands[0]
	cmd.Recovery, cmd.Retry = "repeat", &engine.Retry{Attempts: 2}
	var starts atomic.Int32
	run := engine.Run{
		ID: "job", Definition: "test", History: fault{History: db, after: engine.Authorized},
		ResolveEnvironment: func(context.Context, environment.Spec, scheduler.Requirements) (environment.Pin, error) {
			return hostPin(), nil
		},
		Steps: engine.Registry{"exec": func(ctx context.Context, b json.RawMessage) (engine.Result, error) {
			env := engine.Placement(ctx).Environment
			if env == nil || env.Pin == nil || *env.Pin != hostPin() || string(b) != ` { "argv": ["build"] } ` {
				t.Errorf("wrong recovery placement or input: %+v %s", env, b)
			}
			if starts.Add(1) == 1 {
				b[1] = '!'
				return engine.Result{}, errors.New("transient")
			}
			return engine.Result{Output: json.RawMessage("7")}, nil
		}},
	}
	if _, err := run.Execute(t.Context(), once(turn)); !errors.Is(err, diskError) {
		t.Fatal(err)
	}
	run.Resume, run.ResolveEnvironment, run.History = true, nil, fault{History: db, after: engine.Fired}
	if _, err := run.Execute(t.Context(), once(turn)); !errors.Is(err, diskError) || starts.Load() != 0 {
		t.Fatalf("repeat was not separately fenced: %v", err)
	}
	run.History = db
	for range 2 {
		if out, err := run.Execute(t.Context(), once(turn)); err != nil || string(out) != "7" || starts.Load() != 2 {
			t.Fatalf("repeat and retry: %s %v, starts %d", out, err, starts.Load())
		}
	}
	events := load(t, db)
	trace, _ := engine.Inspect(events)
	if n := trace.Nodes[0]; n.Attempts != 3 || n.Recoveries != 1 || *n.Options.Environment.Pin != hostPin() {
		t.Fatalf("unexpected recovery history: %+v", n)
	}
}

func TestRecoveredEnvironmentRequiresCurrentRunGrants(t *testing.T) {
	db := journal(t)
	run := scheduled(t, fault{History: db, after: engine.Ready}, "remote")
	run.Steps["exec"] = run.Steps["echo"]
	run.Scheduler.Remove("remote")
	if err := run.Scheduler.Register(scheduler.Agent{ID: "remote", Handlers: []string{"exec"},
		OS: "linux", Arch: "amd64", Container: true, Network: true}); err != nil {
		t.Fatal(err)
	}
	run.Container, run.Network = true, true
	run.ResolveEnvironment = func(context.Context, environment.Spec, scheduler.Requirements) (environment.Pin, error) {
		return environment.Pin{Version: 1, Executor: "container", OS: "linux", Arch: "amd64", Network: "bridge",
			Image: "docker.io/library/tools@sha256:" + strings.Repeat("a", 64)}, nil
	}
	opt := tools()
	opt.Environment.Network = "bridge"
	turn := buildTurn(1, "exec", opt)
	if _, err := run.Execute(t.Context(), once(turn)); !errors.Is(err, diskError) {
		t.Fatal(err)
	}
	run.Resume, run.History, run.ResolveEnvironment, run.Network = true, db, nil, false
	run.Offer = func(context.Context, engine.Assignment) (engine.Reservation, error) {
		t.Error("recovered command reached an agent with extra grants")
		return engine.Reservation{}, errors.New("unexpected offer")
	}
	if _, err := run.Execute(t.Context(), once(turn)); err == nil || !strings.Contains(err.Error(), "network") {
		t.Fatalf("recovered ready grant: %v", err)
	}
	if events := load(t, db); len(events) != 3 || events[2].Kind != engine.Finished {
		t.Fatalf("unexpected authorization: %+v", events)
	}
}

func TestWorkspaceEnvironmentIsImmutable(t *testing.T) {
	other := tools()
	other.Environment.Name = "other"
	for _, tc := range []struct {
		name        string
		first, next *scheduler.Options
	}{
		{"add", nil, tools()},
		{"drop", tools(), nil},
		{"rename", tools(), other},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first := buildTurn(2, "workspace.exec", tc.first)
			next := buildTurn(3, "workspace.snapshot", tc.next)
			first.Invocations[0].Parent, next.Invocations[0].Parent = 1, 1
			first.Invocations = append([]engine.Invocation{{ID: 1, Kind: "pipeline", Name: "workspace", Handler: "workspace"}}, first.Invocations...)
			var starts atomic.Int32
			handler := func(context.Context, json.RawMessage) (engine.Result, error) {
				starts.Add(1)
				return engine.Result{Output: json.RawMessage("null")}, nil
			}
			run := engine.Run{
				ResolveEnvironment: func(context.Context, environment.Spec, scheduler.Requirements) (environment.Pin, error) {
					return hostPin(), nil
				},
				Scopes: map[string]func() *engine.Scope{"workspace": func() *engine.Scope {
					return &engine.Scope{Close: func() error { return nil }, Steps: engine.Registry{
						"workspace.exec": handler, "workspace.snapshot": handler,
					}}
				}},
			}
			_, err := run.Execute(t.Context(), func(results []engine.Result) (engine.Turn, error) {
				if results == nil {
					return first, nil
				}
				return next, nil
			})
			if err == nil || !strings.Contains(err.Error(), "workspace cannot change environment") || starts.Load() != 1 {
				t.Fatalf("workspace environment switch: %v, starts %d", err, starts.Load())
			}
		})
	}
}

func TestEnvironmentRejectedBeforeReady(t *testing.T) {
	pin := hostPin()
	container := environment.Pin{Version: 1, Executor: "container", OS: "linux", Arch: "amd64",
		Image: "docker.io/library/tools@sha256:" + strings.Repeat("a", 64), Network: "none"}
	for _, tc := range []struct {
		name    string
		handler string
		change  func(*engine.Run, *engine.Turn, *environment.Pin)
	}{
		{"unassigned", "exec", func(r *engine.Run, turn *engine.Turn, p *environment.Pin) {
			r.ContainerOnly, turn.Commands[0].Options = true, nil
		}},
		{"snapshot", "workspace.snapshot", func(r *engine.Run, turn *engine.Turn, p *environment.Pin) {
			r.ContainerOnly, turn.Commands[0].Options.Environment = true, nil
		}},
		{"host-override", "workspace.exec", func(r *engine.Run, turn *engine.Turn, p *environment.Pin) {
			r.ContainerOnly, *p = true, pin
		}},
		{"pre-pinned", "exec", func(r *engine.Run, turn *engine.Turn, p *environment.Pin) {
			turn.Commands[0].Options.Environment.Pin = p
		}},
		{"ungranted-container", "exec", func(r *engine.Run, turn *engine.Turn, p *environment.Pin) { r.Container = false }},
		{"ungranted-bridge", "exec", func(r *engine.Run, turn *engine.Turn, p *environment.Pin) {
			p.Network, turn.Commands[0].Options.Environment.Network = "bridge", "bridge"
		}},
		{"malformed", "exec", func(r *engine.Run, turn *engine.Turn, p *environment.Pin) { p.Version++ }},
		{"platform-conflict", "exec", func(r *engine.Run, turn *engine.Turn, p *environment.Pin) {
			turn.Commands[0].Options.Requires.Arch = "arm64"
		}},
		{"name-conflict", "exec", func(r *engine.Run, turn *engine.Turn, p *environment.Pin) {
			next := buildTurn(2, "exec", tools())
			next.Commands[0].Options.Environment.Image = "tools:v2"
			turn.Invocations = append(turn.Invocations, next.Invocations...)
			turn.Commands = append(turn.Commands, next.Commands...)
		}},
		{"unsupported", "echo", func(r *engine.Run, turn *engine.Turn, p *environment.Pin) {}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := journal(t)
			run := scheduled(t, db, "remote")
			run.Scheduler.Remove("remote")
			if err := run.Scheduler.Register(scheduler.Agent{ID: "remote", Handlers: []string{"*"}, OS: "linux", Arch: "amd64", Container: true, Network: true}); err != nil {
				t.Fatal(err)
			}
			run.Steps[tc.handler] = run.Steps["echo"]
			run.Container = true
			turn := buildTurn(1, tc.handler, tools())
			resolved := container
			tc.change(&run, &turn, &resolved)
			resolutions := 0
			run.ResolveEnvironment = func(context.Context, environment.Spec, scheduler.Requirements) (environment.Pin, error) {
				resolutions++
				return resolved, nil
			}
			_, err := run.Execute(t.Context(), once(turn))
			events := load(t, db)
			if err == nil || len(events) != 2 || events[1].Kind != engine.Finished || resolutions > 1 {
				t.Fatalf("invalid request reached admission: %v, events %+v", err, events)
			}
			if (tc.name == "pre-pinned" || tc.name == "unsupported") && resolutions != 0 {
				t.Fatal("resolver saw a forbidden request")
			}
			run.Resume, run.ResolveEnvironment, run.Steps = true, nil, nil
			if _, again := run.Execute(t.Context(), once(turn)); again == nil || again.Error() != err.Error() {
				t.Fatalf("replayed failure: %v, want %v", again, err)
			}
		})
	}
}
