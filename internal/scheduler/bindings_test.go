package scheduler_test

import (
	"errors"
	"strings"
	"testing"

	"nebula/internal/binding"
	"nebula/internal/scheduler"
)

func bindingOptions() scheduler.Options {
	return scheduler.Options{Bindings: []binding.Request{
		{Env: "KEY", Name: "release"},
		{Env: "STORE", Name: "store", Type: "bucket/v1"},
	}}
}

func bindingAgent(id string) scheduler.Agent {
	return scheduler.Agent{ID: id, Pool: "ci", Handlers: []string{"*"}, Bindings: []binding.Capability{
		{Name: "release", Digest: strings.Repeat("a", 64)},
		{Name: "store", Type: "bucket/v1", Digest: strings.Repeat("b", 64)},
	}}
}

func TestBindingValidationAndEquality(t *testing.T) {
	opt, a := bindingOptions(), bindingAgent("builder")
	for _, handler := range []string{"exec", "acme.upload"} {
		if !a.Fits(handler, opt) {
			t.Fatalf("valid handler rejected: %s", handler)
		}
	}
	for _, handler := range []string{"workspace.exec", "workspace.snapshot", "snapshot", "log"} {
		if a.Fits(handler, opt) || opt.ValidateFor(handler) == nil {
			t.Fatalf("unexpected binding handler: %s", handler)
		}
	}
	for _, change := range []func(*binding.Request){
		func(r *binding.Request) { r.Env = "UPLOAD" },
		func(r *binding.Request) { r.Type = "bucket/v2" },
		func(r *binding.Request) { r.Name = "backup" },
	} {
		other := opt.Clone()
		if !other.Equal(opt) {
			t.Fatal("clone changed request")
		}
		change(&other.Bindings[1])
		if other.Equal(opt) || !opt.Equal(bindingOptions()) {
			t.Fatal("mutable or ignored binding request")
		}
	}
	s := scheduler.New(scheduler.Config{})
	a.Bindings[0].Digest = "invalid"
	if s.Register(a) == nil {
		t.Fatal("accepted invalid capabilities")
	}
	c := open(t, s, "job", scheduler.Policy{})
	opt.Bindings[1].Env = "KEY"
	if err := c.Submit([]scheduler.Request{{Handler: "log"}, {Handler: "exec", Options: opt}}); err == nil || s.Stats().Ready != 0 {
		t.Fatal("invalid binding request reached admission")
	}
}

func TestBindingPlacementAndBackfill(t *testing.T) {
	s := scheduler.New(scheduler.Config{})
	c := open(t, s, "job", scheduler.Policy{})
	a := bindingAgent("a")
	a.Bindings[1].Type = "bucket/v2"
	check(t, s.Register(a))
	a.Bindings[1].Type = "bucket/v1" // registration must own its capabilities
	s.Agents()[0].Bindings[1].Type = "bucket/v1"
	opt := bindingOptions()
	check(t, c.Submit([]scheduler.Request{
		{Invocation: 1, Handler: "exec", Options: opt},
		{Invocation: 2, Handler: "exec"},
	}))
	opt.Bindings[1].Type = "bucket/v2"
	l := one(t, c)
	if l.Invocation != 2 || l.Agent != "a" {
		t.Fatalf("expected ordinary work to backfill, got %+v", l)
	}
	l.Release()
	waiting := s.Snapshot().Waiting
	if len(waiting) != 1 || waiting[0].Reason != "binding unavailable" ||
		waiting[0].Blocked["a"] != waiting[0].Reason || s.Stats().Blocked.NoAgent != 1 {
		t.Fatalf("unexpected binding diagnostics: %+v", waiting)
	}
	waiting[0].Options.Bindings[1].Type = "bucket/v2"
	check(t, s.Register(bindingAgent("b")))
	l = one(t, c)
	defer l.Release()
	if l.Invocation != 1 || l.Agent != "b" {
		t.Fatalf("misplaced bound work: %+v", l)
	}
}

func TestBindingScopeRevocation(t *testing.T) {
	s := scheduler.New(scheduler.Config{})
	scope := &scheduler.Scope{Agents: map[string]string{"builder": "ci"}, BindingUses: map[string]bool{"secret:release": true}}
	c := scoped(t, s, "job", scheduler.Policy{}, scope)
	req := []scheduler.Request{{Handler: "exec", Options: bindingOptions()}}
	scope.BindingUses["resource:store"] = true
	if err := c.Submit(req); !errors.Is(err, scheduler.ErrAccess) {
		t.Fatalf("missing use right accepted while offline: %v", err)
	}
	s.SetScope("job", scope)
	check(t, c.Submit(req))
	delete(scope.BindingUses, "secret:release")
	s.SetScope("job", scope)
	denied(t, c)
	if s.Stats().Ready != 0 {
		t.Fatal("revocation stranded waiting work")
	}

	// A taken lease also becomes stale, even if the agent is still allowed.
	check(t, s.Register(bindingAgent("builder")))
	scope.BindingUses = nil
	c = scoped(t, s, "other", scheduler.Policy{}, scope)
	check(t, c.Submit(req))
	l := one(t, c)
	defer l.Release()
	scope.BindingUses = map[string]bool{}
	s.SetScope("other", scope)
	if l.Current() || !errors.Is(c.Submit(req), scheduler.ErrAccess) {
		t.Fatal("empty binding access mistaken for unrestricted")
	}
}
