package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"nebula/internal/fleet"
	"nebula/internal/release"
)

// Reopen the real ledger and re-enroll the same machines. A stale browser,
// the scoped drain endpoint and an ordinary exit must not release a canary.
func TestFleetRolloutRestart(t *testing.T) {
	t.Setenv("NEBULA_TOKEN", "root")
	t.Setenv("NEBULA_RUN_TOKEN", "runner")
	t.Setenv("NEBULA_AGENT_TOKEN", "worker")
	t.Setenv("NEBULA_CONFIG_DIR", t.TempDir())
	dir := t.TempDir()
	target := release.Current()
	target.Version = "0.9.9"
	req, _ := json.Marshal(fleet.Command{Action: "start", Request: fleet.Request{Kind: "upgrade", Selector: fleet.Selector{Labels: []string{"build"}}, Target: &target, MinAvailable: 1}})
	const path = "/api/fleet/rollout"
	var revision int64
	phase := func(restart bool) {
		t.Helper()
		ctx, stop := context.WithTimeout(t.Context(), 20*time.Second)
		var wg sync.WaitGroup
		defer func() { stop(); wg.Wait() }()
		start := func(args ...string) notices {
			n := notices{make(chan string, 64)}
			wg.Go(func() {
				if err := run(ctx, args, io.Discard, n); err != nil && ctx.Err() == nil {
					t.Errorf("%s: %v", args[0], err)
				}
			})
			return n
		}
		base := start("serve", "--listen", "127.0.0.1:0", "--db", filepath.Join(dir, "runs.db")).expect(t, "Nebula coordinator: ")
		request := coordinatorQuery(t, ctx, base)
		query := func(body string, status int) fleet.View {
			t.Helper()
			var view fleet.View
			data := request("root", "/api/fleet", body, status)
			if status == 200 {
				if err := json.Unmarshal([]byte(data), &view); err != nil {
					t.Fatal(err)
				}
			}
			return view
		}
		if restart {
			v := query("", 200)
			if v.Rollout == nil || v.Rollout.Revision != revision || v.Rollout.Phase == "maintenance" || len(v.Agents) != 3 {
				t.Fatalf("lost hold or approved a disconnected machine: %+v", v)
			}
		}
		for _, name := range []string{"b", "a"} {
			start("agent", "--connect", base, "--name", name, "--dir", filepath.Join(dir, name), "--labels", "build").expect(t, "Agent "+name+" connected")
		}
		var view fleet.View
		for {
			view = query("", 200)
			if len(view.Agents) == 3 && view.Agents[0].Healthy && view.Agents[1].Healthy {
				break
			}
			select {
			case <-ctx.Done():
				t.Fatalf("agents did not register: %+v", view)
			case <-time.After(5 * time.Millisecond):
			}
		}
		if !restart {
			request("runner", "/api/fleet", "", 404)
			request("runner", "/api/doctor", "", 404)
			request("runner", path, string(req), 405)
			query(`{"action":"enter"}`, 400)
			query(`{"action":"enter","ids":["a","missing"]}`, 409)
			if query("", 200).Agents[0].Maintenance {
				t.Fatal("partial bulk change")
			}
			var result fleet.Rollout
			data := request("root", path, string(req), 200)
			if err := json.Unmarshal([]byte(data), &result); err != nil || result.Revision == 0 || result.Index != 0 {
				t.Fatalf("start: %s (%v)", data, err)
			}
			revision = result.Revision
			request("root", path, string(req), 409)
		}
		view = query("", 200)
		if view.Rollout.Phase != "maintenance" || !view.Agents[0].Maintenance || view.Agents[1].Draining || len(view.Rollout.Blockers) == 0 {
			t.Fatalf("unexpected canary: %+v %+v", view.Rollout, view.Agents)
		}
		query(`{"action":"exit","ids":["a"]}`, 409)
		request("root", "/api/control", `{"action":"undrain","id":"a"}`, 200)
		request("root", path, fmt.Sprintf(`{"action":"advance","revision":%d}`, revision), 409)
		if !query("", 200).Agents[0].Draining {
			t.Fatal("canary escaped without installing the target")
		}
		if restart {
			abort := fmt.Sprintf(`{"action":"abort","revision":%d}`, revision)
			request("root", path, abort, 200)
			request("root", path, abort, 409)
			if !query("", 200).Agents[0].Maintenance {
				t.Fatal("abort released an unverified agent")
			}
			if query(`{"action":"exit","ids":["a"]}`, 200).Agents[0].Draining {
				t.Fatal("verified exit still drained")
			}
		}
	}
	phase(false)
	phase(true)
}
