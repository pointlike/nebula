package main

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nebula/internal/access"
	"nebula/internal/binding"
	"nebula/internal/cluster"
	"nebula/internal/engine"
	"nebula/internal/history"
	"nebula/internal/orchestration"
	"nebula/internal/project"
	"nebula/internal/scheduler"
)

func TestDelegatedBindingAccessFence(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	path := filepath.Join(t.TempDir(), "runs.db")
	store, err := history.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ledger, err := cluster.OpenLedger(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	refs, err := ledger.Catalog.Publish(ctx, project.Project{Name: "app", Pipelines: map[string]orchestration.Snapshot{
		"build": {Entry: "main.ts", Sources: map[string]string{"main.ts": catalogEntry}},
	}}, "published")
	if err != nil {
		t.Fatal(err)
	}
	const ci = "service:ci"
	edit := func(change access.Change) error {
		_, err := ledger.Access.Apply(ctx, ledger.Access.System(access.Admin), change)
		return err
	}
	for _, change := range []access.Change{
		{Op: "create", Name: ci},
		{Op: "grant", Subject: ci, Role: "use", Scope: "agent:local"},
		{Op: "grant", Subject: ci, Role: "use", Scope: "secret:publish"},
		{Op: "boundary", Scope: "app/build", RunAs: ci, Revision: refs["build"]},
	} {
		if err := edit(change); err != nil {
			t.Fatal(err)
		}
	}
	s := scheduler.New(scheduler.Config{})
	c := coordinator{tokenAuth: true, ledger: ledger, scheduler: s, cfg: serverConfig{LocalPool: "general"}}
	who := ledger.Access.Policy().ForLaunch(access.Admin, "app/build", refs["build"])
	caps := []binding.Capability{
		{Name: "publish", Digest: strings.Repeat("a", 64)},
		{Name: "store", Type: "bucket/v1", Digest: strings.Repeat("b", 64)},
	}
	if err := s.Register(scheduler.Agent{ID: "local", Pool: "general", Handlers: []string{"exec"}, Bindings: caps}); err != nil {
		t.Fatal(err)
	}
	var starts int
	execute := func(id string, declared []binding.Capability) error {
		t.Helper()
		if err := s.BeginScoped(id, scheduler.Policy{}, c.agentScope(ledger.Access.Policy(), who)); err != nil {
			t.Fatal(err)
		}
		defer s.End(id)
		run := engine.Run{
			ID: id, Definition: "test", Scheduler: s, Bindings: declared,
			History: &authorizedHistory{History: store, c: &c, who: who},
			Steps: engine.Registry{"exec": engine.Step(func(context.Context, int) (int, error) {
				starts++
				// Leave the scheduler's snapshot stale. The live policy at
				// durable authorization must still fence off the retry.
				if err := edit(access.Change{Op: "revoke", Subject: ci, Role: "use", Scope: "resource:store"}); err != nil {
					t.Error(err)
				}
				return 0, errors.New("transient")
			})},
		}
		_, err := run.Execute(ctx, func(results []engine.Result) (engine.Turn, error) {
			if results != nil {
				return engine.Turn{}, errors.New("unexpected delivery")
			}
			return engine.Turn{
				Changes: engine.Changes{Invocations: []engine.Invocation{{ID: 1, Kind: "step", Name: "exec"}}},
				Commands: []engine.Command{{ID: 1, Input: []byte("0"), Retry: &engine.Retry{Attempts: 2},
					Options: &scheduler.Options{Bindings: []binding.Request{
						{Env: "KEY", Name: "publish"}, {Env: "STORE", Name: "store", Type: "bucket/v1"},
					}},
				}},
			}, nil
		})
		return err
	}
	// Even an administrator's launch cannot bypass the delegated identity.
	missing, present := execute("unknown", nil), execute("known", caps)
	if !errors.Is(missing, scheduler.ErrAccess) || !errors.Is(present, scheduler.ErrAccess) ||
		missing.Error() != present.Error() || starts != 0 || s.Stats().Reservations != 0 {
		t.Fatalf("preflight disclosed availability: %v vs %v, starts %d", missing, present, starts)
	}
	if err := edit(access.Change{Op: "grant", Subject: ci, Role: "use", Scope: "resource:store"}); err != nil {
		t.Fatal(err)
	}
	if err := execute("retry", caps); !errors.Is(err, scheduler.ErrAccess) || starts != 1 || s.Stats().Reservations != 2 {
		t.Fatalf("retry escaped the durable fence: %v, starts %d, stats %+v", err, starts, s.Stats())
	}
	events, err := store.Load(ctx, "retry")
	if err != nil {
		t.Fatal(err)
	}
	tr, err := engine.Inspect(events)
	if err != nil || tr.Failure == nil || tr.Failure.Kind != "agent_access" || tr.Nodes[0].CompletedAttempts != 1 || tr.Nodes[0].Attempts != 2 {
		t.Fatalf("unexpected revocation history: %v, %+v", err, tr)
	}
}
