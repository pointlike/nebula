package cluster

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"nebula/internal/engine"
	"nebula/internal/environment"
	"nebula/internal/scheduler"
)

func remoteTools() environment.Spec {
	return environment.Spec{
		Name: "tools", Image: "example.org/team/tools:latest", Network: "bridge",
		Pin: &environment.Pin{Version: 1, Executor: "container", OS: "linux", Arch: "amd64", Network: "bridge",
			Image: "example.org/team/tools@sha256:" + strings.Repeat("a", 64)},
	}
}

func TestRemoteEnvironmentPlacement(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ledger, store := testLedger(t)
	s := scheduler.New(scheduler.Config{})
	if err := s.Begin("job", scheduler.Policy{}); err != nil {
		t.Fatal(err)
	}
	defer s.End("job")
	h := NewHub(s, ledger, store)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeAgent(w, r, "general", []string{"exec"})
	}))
	defer server.Close()
	want := remoteTools()
	a := Agent{
		Info: scheduler.Agent{ID: "builder", OS: "linux", Arch: "amd64", Handlers: []string{"exec"},
			Capacity: scheduler.Resources{CPUMillis: 1000}, Container: true, ContainerOnly: true, Network: true},
		Dir: t.TempDir(), Server: server.URL, Logs: io.Discard,
		Steps: engine.Registry{"exec": func(ctx context.Context, b json.RawMessage) (engine.Result, error) {
			got := engine.Placement(ctx)
			if got.Environment == nil || !want.Equal(*got.Environment) || string(b) != `{"argv":["build"]}` {
				return engine.Result{}, errors.New("agent received wrong pin or command")
			}
			return engine.Result{Output: json.RawMessage("null"), Cache: &engine.CacheInfo{Status: "bypass", Reason: "container execution"}}, nil
		}},
	}
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	run := engine.Run{
		ID: "job", Definition: "test", History: store, Scheduler: s, Offer: h.Offer,
		Container: true, ContainerOnly: true, Network: true,
		ResolveEnvironment: func(context.Context, environment.Spec, scheduler.Requirements) (environment.Pin, error) {
			return *want.Pin, nil
		},
		Steps: engine.Registry{"exec": func(context.Context, json.RawMessage) (engine.Result, error) {
			return engine.Result{}, errors.New("unexpected local execution")
		}},
	}
	spec := want
	spec.Pin = nil
	out, err := run.Execute(ctx, func(results []engine.Result) (engine.Turn, error) {
		if results == nil {
			return engine.Turn{
				Changes:  engine.Changes{Invocations: []engine.Invocation{{ID: 1, Kind: "step", Name: "build", Handler: "exec"}}},
				Commands: []engine.Command{{ID: 1, Input: json.RawMessage(`{"argv":["build"]}`), Options: &scheduler.Options{Environment: &spec}}},
			}, nil
		}
		if results[0].Error != "" {
			return engine.Turn{}, errors.New(results[0].Error)
		}
		if c := results[0].Cache; c == nil || c.Status != "bypass" || c.Reason != "container execution" {
			t.Fatalf("missing cache bypass: %+v", c)
		}
		return engine.Turn{Output: results[0].Output}, nil
	})
	if err != nil || string(out) != "null" {
		t.Fatalf("remote execution: %s %v", out, err)
	}
}

func TestAgentRejectsIncompatibleEnvironmentOffers(t *testing.T) {
	spec := remoteTools()
	agent := Agent{
		Info: scheduler.Agent{ID: "builder", OS: "linux", Arch: "amd64", Handlers: []string{"*"},
			Capacity: scheduler.Resources{CPUMillis: 1000}, Container: true, Network: true},
		Workspace: func() *engine.Scope {
			return &engine.Scope{Steps: engine.Registry{"workspace.exec": func(context.Context, json.RawMessage) (engine.Result, error) {
				return engine.Result{Output: json.RawMessage("null")}, nil
			}}}
		},
		scopes: make(map[scopeKey]*workspace),
	}
	m := frame{Run: "job", Scope: 1, Invocation: 2, Handler: "workspace.exec",
		Options: &scheduler.Options{Resources: agent.Info.Capacity, Environment: &spec}}
	agent.Info.Network = false
	if agent.accept(m) {
		t.Fatal("accepted bridge networking without a grant")
	}
	agent.Info.Network = true
	spec.Pin.Arch = "arm64"
	if agent.accept(m) {
		t.Fatal("accepted wrong platform")
	}
	spec.Pin = nil
	if agent.accept(m) {
		t.Fatal("accepted an unresolved environment")
	}
	spec = remoteTools()
	if !agent.accept(m) {
		t.Fatal("rejected valid offer")
	}
	command := m
	command.Input = json.RawMessage(`{}`)
	if agent.accept(command) {
		t.Fatal("accepted an offer containing the command input")
	}
	if _, err := agent.invoke(t.Context(), command); err != nil {
		t.Fatal(err)
	}
	m.Handler, m.Invocation = "workspace.snapshot", 3
	opt := m.Options.Clone()
	m.Options = &opt
	if !agent.accept(m) {
		t.Fatal("workspace pin did not survive a fresh offer")
	}
	opt.Environment.Pin.Image = "example.org/team/tools@sha256:" + strings.Repeat("b", 64)
	if agent.accept(m) {
		t.Fatal("workspace accepted a different digest for the same tag")
	}
	opt.Environment = nil
	if agent.accept(m) {
		t.Fatal("workspace dropped its environment")
	}
}
