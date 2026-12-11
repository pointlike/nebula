package scheduler_test

import (
	"strings"
	"testing"

	"nebula/internal/environment"
	"nebula/internal/scheduler"
)

func containerOptions() scheduler.Options {
	return scheduler.Options{Resources: scheduler.Resources{CPUMillis: 1000}, Environment: &environment.Spec{
		Name: "tools", Image: "tools:latest", Network: "bridge",
		Pin: &environment.Pin{Version: 1, Executor: "container", OS: "linux", Arch: "arm64",
			Image: "docker.io/library/tools@sha256:" + strings.Repeat("a", 64), Network: "bridge"},
	}}
}

func TestEnvironmentPlacement(t *testing.T) {
	s := scheduler.New(scheduler.Config{})
	c := open(t, s, "job", scheduler.Policy{})
	opt := containerOptions()
	target := scheduler.Agent{ID: "builder", OS: "linux", Arch: "arm64", Handlers: []string{"*"},
		Container: true, Network: true, ContainerOnly: true}
	for _, handler := range []string{"exec", "workspace.exec", "workspace.snapshot"} {
		if !target.Fits(handler, opt) || target.Fits(handler, scheduler.Options{}) {
			t.Fatalf("invalid container-only policy for %s", handler)
		}
	}
	if target.Fits("log", opt) || !target.Fits("log", scheduler.Options{}) {
		t.Fatal("container-only policy applied to a non-execution handler")
	}

	for id, change := range map[string]func(*scheduler.Agent){
		"wrong-os":   func(a *scheduler.Agent) { a.OS = "darwin" },
		"wrong-arch": func(a *scheduler.Agent) { a.Arch = "amd64" },
		"host":       func(a *scheduler.Agent) { a.Container, a.ContainerOnly = false, false },
		"offline":    func(a *scheduler.Agent) { a.Network = false },
	} {
		a := target
		a.ID = id
		change(&a)
		if a.Fits("exec", opt) {
			t.Fatalf("incompatible agent %s accepted the pin", id)
		}
		check(t, s.Register(a))
	}

	// A blocked bridge request must not hide an eligible offline sibling.
	offline := opt.Clone()
	offline.Environment.Network, offline.Environment.Pin.Network = "none", "none"
	check(t, c.Submit([]scheduler.Request{
		{Invocation: 1, Handler: "exec", Options: opt},
		{Invocation: 2, Handler: "exec", Options: offline},
	}))
	l := one(t, c)
	if l.Agent != "offline" || l.Invocation != 2 {
		t.Fatalf("unexpected placement: %+v", l)
	}
	l.Release()
	opt.Environment.Pin.Arch = "amd64"
	snap := s.Snapshot()
	if len(snap.Waiting) != 1 || !snap.Waiting[0].Options.Equal(containerOptions()) {
		t.Fatalf("scheduler retained mutable caller options: %+v", snap)
	}
	snap.Waiting[0].Options.Environment.Pin.Arch = "amd64"
	check(t, s.Register(target))
	l = one(t, c)
	defer l.Release()
	if l.Invocation != 1 || l.Agent != target.ID {
		t.Fatalf("snapshot mutation affected admission: %+v", l)
	}
}

func TestEnvironmentValidationBeforeAdmission(t *testing.T) {
	s := scheduler.New(scheduler.Config{})
	c := open(t, s, "job", scheduler.Policy{})
	a := scheduler.Agent{ID: "builder", OS: "linux", Arch: "arm64", Handlers: []string{"*"}, Container: true, Network: true}
	for name, change := range map[string]func(*scheduler.Request){
		"unresolved": func(r *scheduler.Request) { r.Options.Environment.Pin = nil },
		"short-name": func(r *scheduler.Request) {
			r.Options.Environment.Pin.Image = "tools@sha256:" + strings.Repeat("a", 64)
		},
		"mutable":     func(r *scheduler.Request) { r.Options.Environment.Pin.Image = "tools:latest" },
		"wrong-os":    func(r *scheduler.Request) { r.Options.Requires.OS = "darwin" },
		"wrong-arch":  func(r *scheduler.Request) { r.Options.Requires.Arch = "amd64" },
		"unsupported": func(r *scheduler.Request) { r.Handler = "log" },
	} {
		req := scheduler.Request{Invocation: 1, Handler: "exec", Options: containerOptions()}
		change(&req)
		if a.Fits(req.Handler, req.Options) || c.Submit([]scheduler.Request{req}) == nil {
			t.Errorf("%s reached admission", name)
		}
	}
	host := containerOptions()
	host.Environment.Pin = &environment.Pin{Version: 1, Executor: "host", OS: a.OS, Arch: a.Arch}
	a.Container, a.Network = false, false
	if !a.Fits("exec", host) {
		t.Fatal("explicit host override required container grants")
	}
	a.ContainerOnly = true
	if a.Fits("exec", host) {
		t.Fatal("host override bypassed container-only policy")
	}
}
