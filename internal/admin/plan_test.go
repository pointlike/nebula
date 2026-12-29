package admin

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"testing"
)

func initial() State {
	return State{ID: "one", Version: 1, Config: Config{
		Queues:    map[string]Queue{"default": {Weight: 1}, "ci": {Weight: 2}},
		Pools:     map[string]Pool{"general": {}, "build": {}},
		Settings:  &Settings{MaxRuns: 10, PreemptForCritical: new(false)},
		Retention: &Retention{Runs: "7d"},
	}, Owners: map[string]string{}}
}

func mustBuild(t *testing.T, s State, r Request) (Plan, State) {
	t.Helper()
	p, n, err := Build(s, r)
	if err != nil {
		t.Fatal(err)
	}
	return p, n
}

func TestPlanDeterministicAndIsolated(t *testing.T) {
	s := initial()
	req := Request{Owner: "ops.ts", Adopt: true, Config: Config{
		Projects: map[string]Project{"shop": {
			DefaultQueue: "ci", AllowedQueues: []string{"default", "ci"}, AllowedPools: []string{"general", "build"},
		}},
		Grants:   []Grant{{"user:z", "runner", "shop/build"}, {"team:a", "use", "pool:future"}},
		Settings: &Settings{MaxRuns: 12, PreemptForCritical: new(true)},
	}, Remove: []string{"projects/test", "projects/old"}}
	p, next := mustBuild(t, s, req)
	if len(p.Changes) != 4 || p.Version != s.Version || next.Version != s.Version+1 || p.Digest == "" {
		t.Fatalf("unexpected plan: %+v", p)
	}
	if req.Config.Grants[0].Subject != "user:z" || req.Config.Projects["shop"].AllowedQueues[0] != "default" ||
		req.Remove[0] != "projects/test" || !reflect.DeepEqual(s, initial()) {
		t.Fatal("planning mutated inputs")
	}
	slices.Reverse(req.Config.Grants)
	slices.Reverse(req.Config.Projects["shop"].AllowedQueues)
	slices.Reverse(req.Config.Projects["shop"].AllowedPools)
	slices.Reverse(req.Remove)
	other, _ := mustBuild(t, s, req)
	if !reflect.DeepEqual(p, other) {
		t.Fatalf("order affected plan: %+v / %+v", p, other)
	}
	again, same := mustBuild(t, next, req)
	if len(again.Changes) != 0 || !reflect.DeepEqual(next, same) {
		t.Fatal("reapplying declaration changed state")
	}
	req.Config.Projects["shop"].AllowedQueues[0] = "changed"
	p.Request.Config.Projects["shop"].AllowedPools[0] = "changed"
	*p.Request.Config.Settings.PreemptForCritical = false
	delete(next.Config.Queues, "ci")
	next.Config.Retention.Runs = ""
	if next.Config.Projects["shop"].AllowedQueues[0] != "ci" || next.Config.Projects["shop"].AllowedPools[0] != "build" ||
		!*next.Config.Settings.PreemptForCritical || !reflect.DeepEqual(s, initial()) {
		t.Fatal("state aliases a caller-owned value")
	}
}

func TestVerifyReviewedPlan(t *testing.T) {
	s := initial()
	g := Grant{"user:l", "viewer", "*"}
	p, next := mustBuild(t, s, Request{Owner: "ops", Config: Config{Grants: []Grant{g}}})
	wire, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	var saved Plan
	if err := json.Unmarshal(wire, &saved); err != nil {
		t.Fatal(err)
	}
	if got, err := Verify(s, saved); err != nil || !reflect.DeepEqual(got, next) {
		t.Fatalf("round-trip plan: %+v %v", got, err)
	}
	for name, tamper := range map[string]func(*Plan){
		"digest":       func(p *Plan) { p.Digest = "" },
		"owner":        func(p *Plan) { p.Request.Owner = "" },
		"adopt":        func(p *Plan) { p.Request.Adopt = true },
		"request":      func(p *Plan) { p.Request.Config.Grants[0].Role = "admin" },
		"changes":      func(p *Plan) { p.Changes = nil },
		"action":       func(p *Plan) { p.Changes[0].Action = "remove" },
		"value":        func(p *Plan) { p.Changes[0].After = json.RawMessage(`{"role":"admin"}`) },
		"invalid JSON": func(p *Plan) { p.Changes[0].Before = json.RawMessage(`{`) },
	} {
		var bad Plan
		if err := json.Unmarshal(wire, &bad); err != nil {
			t.Fatal(err)
		}
		tamper(&bad)
		if _, err := Verify(s, bad); !errors.Is(err, ErrConflict) {
			t.Errorf("%s tampering: %v", name, err)
		}
	}
	if _, err := Verify(next, p); !errors.Is(err, ErrConflict) {
		t.Errorf("stale plan: %v", err)
	}
	s.Config.Grants = []Grant{{"team:unrelated", "viewer", "*"}}
	if got, err := Verify(s, p); err != nil || len(got.Config.Grants) != 2 {
		t.Errorf("unrelated grant drift: %+v %v", got, err)
	}
	s.Config.Grants = []Grant{g}
	if _, err := Verify(s, p); !errors.Is(err, ErrConflict) {
		t.Errorf("touched grant added externally: %v", err)
	}
	p, _ = mustBuild(t, s, Request{Remove: []string{GrantKey(g)}})
	s.Config.Grants = nil
	if _, err := Verify(s, p); !errors.Is(err, ErrConflict) {
		t.Errorf("touched grant revoked externally: %v", err)
	}
}

func TestOwnershipAndRemoval(t *testing.T) {
	s := initial()
	g := Grant{"service:bot", "use", "pool:build"}
	s.Config.Grants = []Grant{g}
	s.Config.Projects = map[string]Project{"shop": {DefaultQueue: "ci"}}
	req := Request{Owner: "ops.ts", Config: s.Config}
	if _, _, err := Build(s, req); !errors.Is(err, ErrConflict) {
		t.Fatalf("adoption without opt-in: %v", err)
	}
	req.Adopt = true
	p, owned := mustBuild(t, s, req)
	if len(p.Changes) != 8 {
		t.Fatalf("missed adoption: %v", p.Changes)
	}
	for _, change := range p.Changes {
		if change.Action != "adopt" || owned.Owners[change.Key] != req.Owner {
			t.Fatalf("expected adoption of %s", change.Key)
		}
	}
	for _, other := range []Request{
		{Config: Config{Settings: s.Config.Settings}},
		{Config: Config{Grants: []Grant{g}}, Adopt: true},
		{Config: Config{Queues: map[string]Queue{"ci": {Weight: 1}}}, Owner: "elsewhere", Adopt: true},
		{Remove: []string{"projects/shop"}},
		{Remove: []string{GrantKey(g)}, Owner: "elsewhere", Adopt: true},
	} {
		if _, _, err := Build(owned, other); !errors.Is(err, ErrConflict) {
			t.Errorf("unexpected takeover: %+v: %v", other, err)
		}
	}
	_, edited := mustBuild(t, owned, Request{Config: Config{Pools: map[string]Pool{"new": {}}}})
	if !reflect.DeepEqual(owned.Owners, edited.Owners) || !reflect.DeepEqual(owned.Config.Projects, edited.Config.Projects) {
		t.Fatal("unrelated manual edit dropped ownership or resources")
	}
	remove := Request{Owner: req.Owner, Remove: []string{GrantKey(g), "projects/shop"}}
	p, after := mustBuild(t, edited, remove)
	if len(p.Changes) != 2 || len(after.Config.Grants)+len(after.Config.Projects) != 0 ||
		after.Owners["projects/shop"] != "" || after.Owners[GrantKey(g)] != "" {
		t.Fatalf("removal: %+v", after)
	}
	if p, _ := mustBuild(t, after, remove); len(p.Changes) != 0 {
		t.Fatal("repeated removal not idempotent")
	}
}

func TestArchiveReferenceChecks(t *testing.T) {
	s := initial()
	s.Config.Projects = map[string]Project{"shop": {AllowedQueues: []string{"ci"}, AllowedPools: []string{"build"}}}
	q := Config{Queues: map[string]Queue{"ci": {Weight: 2, Archived: true}}}
	pool := Config{Pools: map[string]Pool{"build": {Archived: true}}}
	for _, c := range []Config{q, pool, {Settings: &Settings{DefaultQueue: "missing"}},
		{Projects: map[string]Project{"new": {DefaultQueue: "missing"}}},
		{Projects: map[string]Project{"new": {AllowedPools: []string{"missing"}}}},
	} {
		if Validate(c) != nil {
			t.Errorf("partial declaration rejected: %+v", c)
		}
		if _, _, err := Build(s, Request{Config: c}); err == nil {
			t.Errorf("invalid references accepted: %+v", c)
		}
	}
	p, archived := mustBuild(t, s, Request{Config: q, Remove: []string{"projects/shop"}})
	if !archived.Config.Queues["ci"].Archived || p.Changes[1].Action != "archive" {
		t.Fatal("expected soft archive after clearing references")
	}
	if _, _, err := Build(archived, Request{Config: Config{Settings: &Settings{DefaultQueue: "ci"}}}); err == nil {
		t.Fatal("archived queue used as default")
	}
	if _, _, err := Build(archived, Request{Config: Config{Projects: s.Config.Projects}}); err == nil {
		t.Fatal("archived queue in allowed list")
	}
	s.Config.Settings.DefaultQueue = "ci"
	s.Config.Projects = nil
	if _, _, err := Build(s, Request{Config: q}); err == nil {
		t.Fatal("archived an in-use system default")
	}
}

func TestSettingsPresence(t *testing.T) {
	for _, name := range []string{"maxRuns", "maxReady", "maxPendingEvents", "maxPendingBytes", "auditRetentionDays", "deliveryRetentionDays", "MaxRuns"} {
		var req Request
		if err := json.Unmarshal([]byte(`{"config":{"settings":{"`+name+`":0}}}`), &req); err == nil {
			t.Errorf("accepted explicit zero for %s", name)
		}
	}
	var cfg Config
	if err := json.Unmarshal([]byte(`{
		"settings":{"preemptForCritical":false,"maxParallelism":0},
		"queues":{"ci":{"weight":1,"maxConcurrentRuns":0}},
		"pools":{"build":{"maxAgents":0}},"retention":{"keepLast":0}
	}`), &cfg); err != nil {
		t.Fatal(err)
	}
	if err := Validate(cfg); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(cfg.Settings)
	if err != nil || string(data) != `{"preemptForCritical":false}` {
		t.Fatalf("omitted limits and explicit false: %s (%v)", data, err)
	}
}

func TestInvalidRequests(t *testing.T) {
	for _, raw := range []string{
		`{"owner":"ops","owner":""}`, `{"adopt":true}`, `{"owner":"../a"}`,
		`{"config":null}`, `{"config":{"pools":{"ci":null}}}`, `{"config":{"settings":{"preemptForCritical":null}}}`,
		`{"config":{"queues":{"ci":{"weight":1},"\u0063i":{"weight":2}}}}`,
		`{"config":{"queues":{"ci":{"weight":1,"Weight":2}}}}`,
		`{"config":{"queues":{"ci":{"weight":0}}}}`, `{"config":{"pools":{"...":{"archived":false}}}}`,
		`{"config":{"pools":{"bad/name":{}}}}`, `{"config":{"projects":{"x":{"allowedPools":["a","a"]}}}}`,
		`{"config":{"queues":{"default":{"weight":1,"archived":true}}}}`, `{"config":{"settings":{"maxReady":-1}}}`,
		`{"config":{"pools":{"x":{"maxAgents":1.1}}}}`, `{"config":{"projects":{"x":{"limits":{"maxParallelism":1000001}}}}}`,
		`{"config":{"settings":{"maxTimeout":"-1s"}}}`, `{"config":{"settings":{"maxPendingBytes":9007199254740992}}}`,
		`{"config":{"settings":{"maxTimeout":"1m","defaultTimeout":"2m"}}}`, `{"config":{"settings":{"defaultTimeout":"1ns"}}}`,
		`{"config":{"projects":{"x":{"defaultQueue":"ci","allowedQueues":["default"]}}}}`,
		`{"config":{"retention":{"runs":"1.5d"}}}`, `{"config":{"retention":{"logs":"1ms"}}}`,
		`{"config":{"settings":{"preemptForCritial":true}}}`, `{"config":{"settings":{"auditRetentionDays":3651}}}`,
		`{"config":{"grants":[{"subject":"user:x","role":"runner","scope":"bad id"}]}}`,
		`{"config":{"grants":[{"subject":"user:x","role":"runner","scope":"*"},{"subject":"user:x","role":"runner","scope":"*"}]}}`,
		`{"remove":["queues/ci"]}`, `{"remove":["pools/general"]}`, `{"remove":["settings"]}`, `{"remove":["retention"]}`,
		`{"remove":["grants/user:x  runner *"]}`, `{"remove":["projects/x","projects/x"]}`,
		`{"remove":["projects/x"],"config":{"projects":{"x":{}}}}`,
		`{"remove":["grants/user:x runner *"],"config":{"grants":[{"subject":"user:x","role":"runner","scope":"*"}]}}`,
	} {
		var req Request
		if json.Unmarshal([]byte(raw), &req) == nil {
			if _, _, err := Build(initial(), req); err == nil {
				t.Errorf("accepted %s", raw)
			}
		}
	}
}
