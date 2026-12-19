package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nebula/internal/access"
	"nebula/internal/admin"
	"nebula/internal/cluster"
	"nebula/internal/history"
	"nebula/internal/pgtest"
	"nebula/internal/scheduler"
)

// Exercise real admission, policy fencing and management writes together.
// In particular an ownership change is not itself a change to the ACL.
func TestManagementHTTP(t *testing.T) {
	ctx, url := startChildServer(t, filepath.Join(t.TempDir(), "runs.db"))
	query := coordinatorQuery(t, ctx, url)
	call := func(path, body string, status int) string {
		t.Helper()
		return query("test-admin", "/api/"+path, body, status)
	}
	call("access", `{"op":"team","name":"team:build"}`, 200)
	const grant = `"subject":"team:build","role":"runner","scope":"demo"`
	call("access", `{"op":"grant",`+grant+`}`, 200)
	const declaration = `{"owner":"infra.ts","adopt":true,"config":{"queues":{"release":{"weight":2}},"grants":[{` + grant + `}]}}`
	plan := call("admin/plan", declaration, 200)
	// Standard JSON decoding would silently take the last field; another
	// review tool might display a different operation or older revision.
	call("admin/apply", `{"changes":[],`+plan[1:], 400)
	call("admin", `{"version":0,"Version":1,"config":{}}`, 400)
	if strings.Contains(call("admin", "", 200), `"release"`) {
		t.Fatal("plan created a live queue")
	}
	call("admin/apply", plan, 200)
	call("access", `{"op":"revoke",`+grant+`}`, 409)
	call("admin/apply", plan, 409)
	var state admin.State
	if err := json.Unmarshal([]byte(call("admin", "", 200)), &state); err != nil {
		t.Fatal(err)
	}
	if state.Owners["queues/release"] != "infra.ts" || state.Config.Queues["release"].Weight != 2 {
		t.Fatal(state)
	}
	call("admin", fmt.Sprintf(`{"version":%d,"config":{"queues":{"release":{"weight":3}}}}`, state.Version), 409)
	call("control", `{"action":"pause","id":"release"}`, 200)
	call("control", `{"action":"unpause","id":"release"}`, 200)
	repeat := call("admin/plan", declaration, 200)
	var same admin.Plan
	if err := json.Unmarshal([]byte(repeat), &same); err != nil || len(same.Changes) != 0 {
		t.Fatalf("reapply: %s (%v)", repeat, err)
	}
	call("admin/apply", repeat, 200)
	remove := call("admin/plan", `{"owner":"infra.ts","remove":["grants/team:build runner demo"]}`, 200)
	call("admin/apply", remove, 200)
	if strings.Contains(call("access", "", 200), `"role":"runner"`) {
		t.Fatal("removed grant remains active")
	}
	if s := call("admin/history?key=queues%2Frelease", "", 200); strings.Count(s, `"actor"`) != 1 {
		t.Fatalf("expected one creation despite reapply: %s", s)
	}
	// Catalog writes don't advance the management revision. Check the
	// dependency again at commit, including defaults in pipeline metadata.
	const archive = `{"owner":"infra.ts","config":{"queues":{"release":{"weight":2,"archived":true}}}}`
	pending := call("admin/plan", archive, 200)
	const source = `import {pipeline} from "@nebula/sdk"; export default pipeline("build", () => 1, {queue:"release"})`
	call("publish", fmt.Sprintf(`{"name":"demo","pipelines":{"job":{"entry":"job.ts","sources":{"job.ts":%q}}}}`, source), 200)
	call("admin/apply", pending, 409)
	call("admin/plan", archive, 409)
}

func TestManagementTransaction(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) { managementTransaction(t, filepath.Join(t.TempDir(), "runs.db")) })
	t.Run("postgres", func(t *testing.T) { managementTransaction(t, pgtest.Path(t)) })
}

func managementTransaction(t *testing.T, path string) {
	ctx := t.Context()
	store, err := history.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	open := func() *coordinator {
		ledger, err := cluster.OpenLedger(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { ledger.Close() })
		cfg, err := config("")
		if err != nil {
			t.Fatal(err)
		}
		sch := scheduler.New(scheduler.Config{})
		c := &coordinator{ctx: ctx, ledger: ledger, cfg: cfg, scheduler: sch, hub: cluster.NewHub(sch, ledger, store),
			timeout: time.Hour, obs: &observation{scheduler: sch}, wake: make(chan struct{}, 1)}
		if err := c.openManagement(ctx); err != nil {
			t.Fatal(err)
		}
		return c
	}
	c := open()
	auth := c.ledger.Access
	if _, err := auth.Setup(ctx, "owner", "correct-horse-configuration", true); err != nil {
		t.Fatal(err)
	}
	u := auth.System("user:owner")
	current := c.management().Version
	request := admin.Request{Owner: "ops", Adopt: true, Config: admin.Config{
		Queues:   map[string]admin.Queue{"fast": {Weight: 3}},
		Grants:   []admin.Grant{{Subject: "user:owner", Role: "runner", Scope: "demo"}},
		Settings: &admin.Settings{MaxRuns: 7},
	}}
	// Revoke the last local administrator in a multi-object change. The
	// ACL invariant must roll back both the written configuration and history.
	request.Remove = []string{"grants/user:owner admin *"}
	plan, err := c.planConfiguration(ctx, u, request)
	if err == nil {
		_, err = c.applyConfiguration(ctx, u, plan)
	}
	if !errors.Is(err, access.ErrLastAdmin) || c.management().Version != current || !u.Valid() {
		t.Fatalf("last admin removal: %v", err)
	}
	request.Remove = nil
	plan, err = c.planConfiguration(ctx, u, request)
	if err != nil {
		t.Fatal(err)
	}
	// Both editors saw the same version. Exactly one revision should commit.
	replies := make(chan error, 2)
	for range 2 {
		go func(ctx context.Context) {
			_, err := c.applyConfiguration(ctx, u, plan)
			replies <- err
		}(ctx)
	}
	writes := 0
	for range 2 {
		if err := <-replies; err == nil {
			writes++
		} else if !errors.Is(err, admin.ErrConflict) && !errors.Is(err, access.ErrDenied) {
			t.Fatal(err)
		}
	}
	if writes != 1 {
		t.Fatalf("expected one successful write; got %d", writes)
	}
	if err := c.ledger.Close(); err != nil {
		t.Fatal(err)
	}
	c = open()
	state := c.management()
	if state.Config.Settings.MaxRuns != 7 || state.Config.Settings.MaxReady == 0 || state.Owners["queues/fast"] != "ops" {
		t.Fatalf("lost settings on reopening: %+v", state)
	}
	if err := c.scheduler.Begin("new", scheduler.Policy{Queue: "fast"}); err != nil {
		t.Fatal(err)
	}
	c.scheduler.End("new")
	if grants := c.ledger.Access.Policy().Grants; len(grants) != 2 {
		t.Fatalf("lost grants on reopening: %+v", grants)
	}
	if changes, err := admin.History(ctx, c.ledger.AdminReader(), ""); err != nil || len(changes) != 1 {
		t.Fatalf("expected one committed edit, history=%+v err=%v", changes, err)
	}
}
