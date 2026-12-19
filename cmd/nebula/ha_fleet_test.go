//go:build unix

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"nebula/internal/catalog"
	"nebula/internal/engine"
	"nebula/internal/pgtest"
)

// Stop the only writer after the command has made an observable effect,
// but before it can return a receipt. The same agent must finish that
// authorization and drain the other accepted IDs through the new leader.
func TestPostgresHAFleet(t *testing.T) {
	t.Run("Crash", func(t *testing.T) { testHAFleet(t, false) })
	t.Run("StaleLeader", func(t *testing.T) { testHAFleet(t, true) })
}

func testHAFleet(t *testing.T, pause bool) {
	dsn := pgtest.DSN(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	t.Setenv("NEBULA_TEST_POSTGRES", "")
	t.Setenv("NEBULA_POSTGRES_URL", dsn)
	t.Setenv("NEBULA_TOKEN", "root")
	t.Setenv("NEBULA_RUN_TOKEN", "")
	t.Setenv("NEBULA_AGENT_TOKEN", "")
	t.Setenv("BUILDER_TOKEN", "worker")
	dir := t.TempDir()
	config := filepath.Join(dir, "config.json")
	bootstrap := `{"agents":{"builder":{"pool":"build","tokenEnv":"BUILDER_TOKEN"}}}`
	if pause {
		bootstrap = `{"agents":{}}` // Exercise durable enrollment as well as static credentials.
	}
	fleetCheck(t, os.WriteFile(config, []byte(bootstrap), 0600))
	start := func(replica string) (string, *os.Process, func()) {
		t.Helper()
		t.Chdir(t.TempDir())
		t.Setenv("NEBULA_CONFIG_DIR", t.TempDir())
		process, stop, log := fleetChild(t, ctx, "serve", "--listen", "127.0.0.1:0", "--postgres", "--replica", replica,
			"--no-local-exec", "--allow-exec", "--artifacts", filepath.Join(dir, "objects"), "--config", config)
		base := log("Nebula replica " + replica + ": ")
		fleetCheck(t, fleetProbe(ctx, base, "/livez"))
		return base, process, stop
	}
	leader, process, kill := start("one")
	fleetAwait(t, ctx, "first leader", func() error { return fleetProbe(ctx, leader, "/leaderz") })
	standby, _, _ := start("two")
	query := coordinatorQuery(t, ctx, standby)
	query("", "/leaderz", "", 503)
	query("root", "/api/cluster", "", 503)
	query("root", "/api/submit", `{}`, 503)

	t.Chdir(t.TempDir())
	t.Setenv("NEBULA_CONFIG_DIR", t.TempDir())
	t.Setenv("NEBULA_POSTGRES_URL", "")
	endpoint := fleetHAEndpoint(t, ctx, leader, standby)
	agentDir := t.TempDir()
	var savedPlan string
	if pause {
		manage := coordinatorQuery(t, ctx, leader)
		plan := manage("root", "/api/admin/plan", `{"owner":"infra","adopt":true,"config":{
			"queues":{"deploy":{"weight":3}},"pools":{"build":{"maxAgents":1}},"settings":{"defaultQueue":"deploy"}
		}}`, 200)
		manage("root", "/api/admin/apply", plan, 200)
		savedPlan = manage("root", "/api/admin/plan", `{"owner":"infra","config":{"queues":{"deploy":{"weight":5}}}}`, 200)
		var invite enrollment
		fleetCheck(t, json.Unmarshal([]byte(manage("root", "/api/admin/agents/enroll", `{"pool":"build","id":"builder"}`, 200)), &invite))
		t.Setenv("NEBULA_TEST_INVITE", invite.Token)
		fleetCheck(t, run(ctx, []string{"agent", "enroll", "--name", "builder", "--dir", agentDir,
			"--server", endpoint, "--token-env", "NEBULA_TEST_INVITE"}, io.Discard, io.Discard))
		t.Setenv("NEBULA_TEST_INVITE", "")
	} else {
		t.Setenv("NEBULA_AGENT_TOKEN", "worker")
	}
	_, log := fleetProcess(t, ctx, "agent", "--name", "builder", "--slots", "1", "--dir", agentDir,
		"--connect", endpoint, "--allow-exec")
	log("Agent builder connected")

	entry, gate := filepath.Join(dir, "effect.ts"), filepath.Join(dir, "hold")
	fleetCheck(t, os.WriteFile(entry, []byte(`
		import {pipeline} from "@nebula/sdk"
		import {exec} from "@nebula/sdk/build"
		export default pipeline("effect", argv => exec("effect", {
			argv, requires:{pool:"build"}, recovery:"repeat"
		}))
	`), 0600))
	fleetCheck(t, os.WriteFile(gate, nil, 0600))
	submit := func(id string) {
		t.Helper()
		const script = `
			printf x >> "$1"
			i=0
			while [ -f "$2" ]; do
				i=$((i+1))
				[ "$i" -lt 600 ] || exit 1
				sleep 0.05
			done
			printf y >> "$1"`
		fleetSubmit(t, ctx, leader, entry, id, []string{"sh", "-ec", script, "effect", filepath.Join(dir, id), gate})
	}
	submit("active")
	fleetAwait(t, ctx, "first effect", func() error {
		b, err := os.ReadFile(filepath.Join(dir, "active"))
		if err != nil {
			return err
		}
		if string(b) != "x" {
			return fmt.Errorf("marker = %q", b)
		}
		return nil
	})
	before := fleetInvocation(t, ctx, leader, "active", "running")
	// One slot, still occupied. Cut immediately after the final acceptance.
	submit("queued-a")
	submit("queued-b")
	cutover, stop := context.WithTimeout(ctx, 10*time.Second)
	defer stop()
	if pause {
		fleetCheck(t, process.Signal(syscall.SIGSTOP))
	} else {
		kill()
	}
	fleetAwait(t, cutover, "standby promotion", func() error { return fleetProbe(cutover, standby, "/leaderz") })
	if pause {
		fleetCheck(t, process.Signal(syscall.SIGCONT))
		stale := coordinatorQuery(t, ctx, leader)
		stale("", "/livez", "", 204)
		stale("root", "/api/submit", `{}`, 503)
		stale("root", "/api/admin/apply", savedPlan, 503)
		// A plan belongs to the installation, not an individual term.
		query("root", "/api/admin/apply", savedPlan, 200)
		query("root", "/api/admin/apply", savedPlan, 409)
		var recorded catalog.Configuration
		fleetCheck(t, json.Unmarshal([]byte(query("root", "/api/admin/config?run=active", "", 200)), &recorded))
		if recorded.Version != 2 || recorded.Queue.Effective != "deploy" {
			t.Fatalf("lost launch configuration across failover: %+v", recorded)
		}
	}
	// A socket upgrade alone could race completion and exercise only spool
	// replay. The new leader drains the builder while it owns the live job.
	fleetAwait(t, ctx, "adoption of live command", func() error {
		var agents []agentView
		fleetCheck(t, json.Unmarshal([]byte(query("root", "/api/agents", "", 200)), &agents))
		for _, a := range agents {
			if a.ID == "builder" && a.Pool == "build" && a.Online && a.Draining {
				return nil
			}
		}
		return fmt.Errorf("agents: %+v", agents)
	})
	fleetCheck(t, os.Remove(gate))

	for _, id := range []string{"active", "queued-a", "queued-b"} {
		n := fleetInvocation(t, ctx, standby, id, "passed")
		if n.Agent != "builder" || n.Attempts != 1 || n.Recoveries != 0 || len(n.History) != 1 || n.History[0].Status != "passed" {
			t.Fatalf("%s: expected one successful remote attempt, got %+v", id, n)
		}
		if id == "active" && (before.AuthorizedAt == 0 || before.AuthorizedAt != n.AuthorizedAt) {
			t.Fatalf("authorization changed across failover: %d -> %d", before.AuthorizedAt, n.AuthorizedAt)
		}
		if b, err := os.ReadFile(filepath.Join(dir, id)); err != nil || string(b) != "xy" {
			t.Fatalf("%s: expected one start and finish, got %q (%v)", id, b, err)
		}
	}
}

// A stable loopback address for the agent, including WebSocket upgrades.
func fleetHAEndpoint(t *testing.T, ctx context.Context, leader, standby string) string {
	t.Helper()
	proxy := func(base string) *httputil.ReverseProxy {
		u, err := url.Parse(base)
		fleetCheck(t, err)
		return httputil.NewSingleHostReverseProxy(u)
	}
	first, second := proxy(leader), proxy(standby)
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		probe, cancel := context.WithTimeout(ctx, time.Second)
		err := fleetProbe(probe, leader, "/leaderz")
		cancel()
		if err == nil {
			first.ServeHTTP(w, r)
		} else {
			second.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(endpoint.Close)
	return endpoint.URL
}

func fleetProbe(ctx context.Context, base, path string) error {
	res, err := coordinatorRequest(ctx, base, path, "", nil)
	if err != nil {
		return err
	}
	res.Body.Close()
	if res.StatusCode != http.StatusNoContent {
		return fmt.Errorf("%s: %s", path, res.Status)
	}
	return nil
}

func fleetInvocation(t *testing.T, ctx context.Context, base, id, want string) engine.Node {
	t.Helper()
	var node engine.Node
	fleetAwait(t, ctx, id+" "+want, func() error {
		res, err := coordinatorRequest(ctx, base, "/api/run?id="+id, "root", nil)
		fleetCheck(t, err)
		defer res.Body.Close()
		if res.StatusCode == http.StatusNotFound {
			return fmt.Errorf("no history yet")
		}
		if res.StatusCode != http.StatusOK {
			t.Fatalf("inspect %s: %s", id, res.Status)
		}
		var run engine.Trace
		fleetCheck(t, json.NewDecoder(res.Body).Decode(&run))
		if run.Status == "failed" || run.Status == engine.Canceled {
			t.Fatalf("%s %s: %s", id, run.Status, run.Error)
		}
		if run.Status != want {
			return fmt.Errorf("status %q: %s", run.Status, run.Error)
		}
		if len(run.Nodes) != 2 {
			t.Fatalf("%s: unexpected invocations: %+v", id, run.Nodes)
		}
		node = run.Nodes[1]
		return nil
	})
	return node
}

func fleetAwait(t *testing.T, ctx context.Context, what string, probe func() error) {
	t.Helper()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		err := probe()
		if err == nil {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("waiting for %s: %v (last observation: %v)", what, ctx.Err(), err)
		case <-tick.C:
		}
	}
}
