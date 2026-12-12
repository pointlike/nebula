package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"nebula/internal/fleet"
	"nebula/internal/release"
)

// Script the wire exchanges, including the absence of writes on invalid
// arguments, stale revisions, or cancellation. Use the real authenticated client.
type fleetExchange struct {
	route       string
	body, reply any
}

func mockFleetCLI(t *testing.T, script ...fleetExchange) string {
	t.Helper()
	calls := make(chan fleetExchange, len(script))
	for _, step := range script {
		calls <- step
	}
	close(calls)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		step, ok := <-calls
		if !ok || step.route != r.Method+" "+r.URL.Path {
			t.Errorf("unexpected %s %s, expected %q", r.Method, r.URL.Path, step.route)
			http.Error(w, "unexpected request", 400)
			return
		}
		if r.Header.Get("Authorization") != "Bearer operator" || r.Header.Get("X-Nebula-Action") != "schedule" {
			t.Error("missing coordinator credentials or action header")
		}
		if step.body != nil {
			data, err := io.ReadAll(r.Body)
			var got, want any
			expected, _ := json.Marshal(step.body)
			if err != nil || json.Unmarshal(data, &got) != nil || json.Unmarshal(expected, &want) != nil || !reflect.DeepEqual(got, want) {
				t.Errorf("%s: body %s, expected %s", step.route, data, expected)
			}
		}
		json.NewEncoder(w).Encode(step.reply)
	}))
	t.Cleanup(func() {
		s.Close()
		if len(calls) != 0 {
			t.Errorf("missing %d requests, next: %s", len(calls), (<-calls).route)
		}
	})
	t.Setenv("NEBULA_TOKEN", "operator")
	t.Setenv("NEBULA_SERVER", s.URL)
	return s.URL
}

func runFleetCLI(t *testing.T, args ...string) (string, string) {
	t.Helper()
	var out, logs bytes.Buffer
	if err := fleetCommand(t.Context(), args, &out, &logs); err != nil {
		t.Fatalf("%v: %v\n%s", args, err, logs.String())
	}
	return out.String(), logs.String()
}

func TestFleetCLIInventoryAndControls(t *testing.T) {
	v := json.RawMessage(`{"newCoordinatorField":1,"agents":[
		{"id":"a","pool":"ci","labels":["linux","gpu"],"state":"offline","events":[{"kind":"disconnect","reason":"missed heartbeat"}]},
		{"id":"b","pool":"ci","labels":["linux","gpu"],"healthy":true},
		{"id":"c","pool":"ci","labels":["linux"]},
		{"id":"d","pool":"other","labels":["linux","gpu"]}]}`)
	get := fleetExchange{"GET /api/fleet", nil, v}
	server := mockFleetCLI(t, get, get, get,
		fleetExchange{"POST /api/control", change{Action: "drain", ID: "a"}, true},
		fleetExchange{"POST /api/fleet", fleet.Action{Action: "undrain", Selector: fleet.Selector{Pool: "ci", Labels: []string{"linux", "gpu"}}}, v},
		fleetExchange{"POST /api/fleet", fleet.Action{Action: "quarantine", Selector: fleet.Selector{Unhealthy: true}}, v},
		fleetExchange{"POST /api/fleet", fleet.Action{Action: "release", Selector: fleet.Selector{IDs: []string{"a"}}}, v},
	)
	out, _ := runFleetCLI(t, "agents", "--pool=ci", "--label", "gpu", "--unhealthy", "--label=linux", "--json")
	var inventory fleet.View
	if err := json.Unmarshal([]byte(out), &inventory); err != nil || len(inventory.Agents) != 1 || inventory.Agents[0].ID != "a" {
		t.Fatalf("unexpected selection: %s (%v)", out, err)
	}
	out, _ = runFleetCLI(t, "agent", "inspect", "a", "--server", server)
	if !strings.Contains(out, "missed heartbeat") || !strings.Contains(out, "offline") {
		t.Fatal(out)
	}
	if err := fleetCommand(t.Context(), []string{"agent", "inspect", "missing"}, io.Discard, io.Discard); err == nil {
		t.Fatal("missing agent silently accepted")
	}
	runFleetCLI(t, "drain", "a", "--server", server)
	runFleetCLI(t, "undrain", "--pool", "ci", "--label", "linux", "--label", "gpu")
	runFleetCLI(t, "quarantine", "--unhealthy")
	runFleetCLI(t, "unquarantine", "a")
}

func TestFleetCLIWaitTracksOriginalIDs(t *testing.T) {
	mockFleetCLI(t,
		fleetExchange{"GET /api/fleet", nil, json.RawMessage(`{"agents":[{"id":"a","healthy":false}]}`)},
		fleetExchange{"POST /api/fleet", fleet.Action{Action: "enter", Selector: fleet.Selector{IDs: []string{"a"}, Unhealthy: true}},
			json.RawMessage(`{"agents":[{"id":"a","healthy":true,"maintenance":true,"state":"verifying","receipts":1,"blockers":["unacknowledged receipts"]}]}`)},
		fleetExchange{"GET /api/fleet", nil, json.RawMessage(`{"agents":[{"id":"a","healthy":true,"state":"maintenance","maintenance":true},{"id":"new","state":"offline"}]}`)},
		fleetExchange{"POST /api/fleet", fleet.Action{Action: "exit", Selector: fleet.Selector{IDs: []string{"a"}}},
			json.RawMessage(`{"agents":[{"id":"a","state":"draining","manualDrain":true}]}`)},
	)
	out, logs := runFleetCLI(t, "maintenance", "enter", "--unhealthy", "--wait", "--timeout", "4s", "--json")
	if !strings.Contains(logs, "unacknowledged receipts") || !strings.Contains(logs, "verifying") {
		t.Fatal(logs)
	}
	var v fleet.View
	if err := json.Unmarshal([]byte(out), &v); err != nil || len(v.Agents) != 1 || v.Agents[0].ID != "a" || v.Agents[0].State != "maintenance" {
		t.Fatalf("unexpected wait result: %s (%v)", out, err)
	}
	out, _ = runFleetCLI(t, "maintenance", "exit", "--wait", "a", "--timeout=1s")
	if !strings.Contains(out, "draining") {
		t.Fatal(out)
	}
}

func TestFleetCLIWaitDeadline(t *testing.T) {
	mockFleetCLI(t, fleetExchange{"POST /api/fleet", fleet.Action{Action: "enter", Selector: fleet.Selector{IDs: []string{"a"}}},
		json.RawMessage(`{"agents":[{"id":"a","state":"draining","blockers":["active attempts"]}]}`)})
	err := fleetCommand(t.Context(), []string{"maintenance", "enter", "a", "--wait", "--timeout=200ms"}, io.Discard, io.Discard)
	if !errors.Is(err, context.DeadlineExceeded) || t.Context().Err() != nil {
		t.Fatalf("wait deadline: %v", err)
	}
}

func TestFleetCLIPlansAndManifest(t *testing.T) {
	target := release.Current()
	plan := fleet.Plan{Kind: "upgrade", Target: &target, Compatible: true}
	preview := fleet.Plan{Kind: "upgrade", Blockers: []string{"unverified version"}}
	mockFleetCLI(t,
		fleetExchange{"POST /api/fleet/plan", fleet.Request{Kind: "maintenance", BatchSize: 3}, fleet.Plan{Kind: "maintenance"}},
		fleetExchange{"POST /api/fleet/plan", fleet.Request{Kind: "upgrade"}, plan},
		fleetExchange{"POST /api/fleet/plan", fleet.Request{Kind: "upgrade", Version: "next"}, preview},
		fleetExchange{"POST /api/fleet/plan", fleet.Request{Kind: "upgrade", Version: "next"}, preview},
		fleetExchange{"POST /api/fleet/rollout", fleet.Command{Action: "start", Request: fleet.Request{Kind: "upgrade", Selector: fleet.Selector{Pool: "ci"}, Target: &target, Version: target.Version, Canary: 1, BatchSize: 2, MinAvailable: 3, Since: "24h"}},
			fleet.Rollout{Plan: plan, Phase: "maintenance", Revision: 7, Blockers: []string{"install target"}}},
	)
	manifest, _ := runFleetCLI(t, "version", "--json")
	path := filepath.Join(t.TempDir(), "target.json")
	if err := os.WriteFile(path, []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	runFleetCLI(t, "maintenance", "plan", "--batch-size", "3")
	runFleetCLI(t, "upgrade", "--json", "check")
	var check strings.Builder
	if err := fleetCommand(t.Context(), []string{"upgrade", "check", "--version", "next"}, &check, io.Discard); err == nil || !strings.Contains(check.String(), "unverified version") {
		t.Fatal("expected blocked check with a printable report")
	}
	out, _ := runFleetCLI(t, "upgrade", "plan", "--version", "next")
	if !strings.Contains(out, "unverified version") {
		t.Fatal(out)
	}
	out, _ = runFleetCLI(t, "upgrade", "start", "--pool", "ci", "--manifest", path, "--canary=1", "--batch-size=2", "--min-available=3", "--since=24h")
	if !strings.Contains(out, "revision 7") || !strings.Contains(out, "install target") {
		t.Fatal(out)
	}
}

func TestFleetCLIGuardedRollout(t *testing.T) {
	r := fleet.Rollout{Phase: "ready", Revision: 7, Blockers: []string{"need 3 available"}}
	get := fleetExchange{"GET /api/fleet", nil, fleet.View{Rollout: &r}}
	mockFleetCLI(t, get, get, get,
		fleetExchange{"POST /api/fleet/rollout", fleet.Command{Action: "advance", Revision: 7}, fleet.Rollout{Phase: "entering", Revision: 8}},
		fleetExchange{"GET /api/fleet", nil, fleet.View{Rollout: &fleet.Rollout{Phase: "entering", Revision: 8}}},
		fleetExchange{"POST /api/fleet/rollout", fleet.Command{Action: "abort", Revision: 8}, fleet.Rollout{Phase: "aborted", Revision: 9}},
	)
	out, _ := runFleetCLI(t, "upgrade", "status")
	if !strings.Contains(out, "ready") || !strings.Contains(out, "need 3 available") {
		t.Fatal(out)
	}
	if err := fleetCommand(t.Context(), []string{"upgrade", "advance", "--revision=6"}, io.Discard, io.Discard); err == nil {
		t.Fatal("accepted stale revision")
	}
	runFleetCLI(t, "upgrade", "advance")
	out, _ = runFleetCLI(t, "upgrade", "abort", "--revision", "8")
	if !strings.Contains(out, "retained") {
		t.Fatal(out)
	}
}

func TestFleetCLIInvalidArgumentsDoNotMutate(t *testing.T) {
	mockFleetCLI(t)
	path := filepath.Join(t.TempDir(), "invalid.json")
	if err := os.WriteFile(path, []byte(`{"version":"next"}`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"agents", "a"}, {"agent", "inspect"}, {"agent", "inspect", "a", "b"}, {"version", "--server", "bogus"},
		{"drain"}, {"undrain", "--pool="}, {"quarantine", "--unhealthy=false"}, {"unquarantine", "--label", " "},
		{"maintenance", "enter"}, {"maintenance", "exit", "a", "--timeout=1s"}, {"maintenance", "enter", "a", "--wait", "--timeout=0"},
		{"maintenance", "plan", "--version=next"}, {"upgrade", "start"}, {"upgrade", "start", "--pool=x", "--version=next"},
		{"upgrade", "start", "a", "--manifest", path}, {"upgrade", "advance", "--revision=0"}, {"upgrade", "status", "a"},
		{"upgrade", "plan", "--since=-1h"}, {"upgrade", "plan", "--batch-size=0"}, {"upgrade", "plan", "--min-available=-1"},
	} {
		var out bytes.Buffer
		if err := fleetCommand(t.Context(), args, &out, io.Discard); err == nil || out.Len() != 0 {
			t.Errorf("%v: %v, output %q", args, err, out.String())
		}
	}
}
