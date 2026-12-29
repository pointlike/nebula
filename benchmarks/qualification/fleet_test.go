package qualification

import (
	"archive/tar"
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"nebula/internal/engine"
	"nebula/internal/scheduler"
)

// The gate and markers are test instrumentation. The only copy of payload
// available to the verifier is the tree published by the builder.
const fleetPipeline = `
import { pipeline } from "@nebula/sdk"
import { exec } from "@nebula/sdk/build"
import { signal } from "@nebula/sdk/events"

const review = signal("review", value => value)
export default pipeline("fleet", async ({id, marker, gate}) => {
  const tree = await exec("publish", {
    requires: {pool: "build", labels: ["compiler"]},
    argv: ["sh", "-ec", 'printf "%s" "$1" > payload', "publish", id],
    outputs: ["payload"]
  })
  if (id === "pending") {
    const approval = await review({key: id, timeout: "1h"})
    if (approval.status === "timeout" || approval.data !== "approve") throw Error("approval missing")
  }
  await exec("verify", {
    input: tree, recovery: "repeat",
    requires: {pool: "test", labels: ["verifier"]},
    argv: ["sh", "-ec",
      'printf "%s" "$1" | cmp - payload; printf x >> "$2"; ' +
      'i=0; while [ -f "$3" ]; do i=$((i+1)); [ "$i" -lt 600 ] || exit 1; sleep 0.05; done; ' +
      'printf y >> "$2"', "verify", id, marker, gate]
  })
  return tree
})`

func TestProductionFleet(t *testing.T) {
	binary := candidate(t)
	ctx := t.Context()
	root := t.TempDir()
	data := filepath.Join(root, "live", "data")
	fleetCheck(t, os.MkdirAll(data, 0700))
	fleetCheck(t, os.WriteFile(filepath.Join(root, "job.ts"), []byte(fleetPipeline), 0600))
	const grants = `{"agents":{
		"builder":{"pool":"build","tokenEnv":"BUILDER_TOKEN"},
		"checker":{"pool":"test","tokenEnv":"CHECKER_TOKEN"}
	}}`
	fleetCheck(t, os.WriteFile(filepath.Join(data, "config.json"), []byte(grants), 0600))
	location, err := json.Marshal(map[string]string{
		"endpoint": os.Getenv("NEBULA_TEST_S3_ENDPOINT"), "bucket": os.Getenv("NEBULA_TEST_S3_BUCKET"),
		"region": os.Getenv("AWS_REGION"), "prefix": "fleet-" + rand.Text(),
	})
	fleetCheck(t, err)
	fleetCheck(t, os.WriteFile(filepath.Join(data, "s3.json"), location, 0600))

	f := fleetStart(t, ctx, binary, root, os.Getenv("NEBULA_TEST_POSTGRES"))
	first := f.fleetEpoch("one")
	f.fleetAwait("agent registration", func() bool { return f.fleetSnapshot().fleetAgents(false, false) })
	gate := filepath.Join(root, "hold")
	fleetCheck(t, os.WriteFile(gate, nil, 0600))
	f.fleetSubmit("active")
	f.fleetAwait("first effect", func() bool {
		b, _ := os.ReadFile(filepath.Join(root, "active"))
		return string(b) == "x"
	})
	before := f.fleetTrace("active")
	if len(before.Nodes) != 3 || before.Nodes[2].Agent != "checker" || before.Nodes[2].AuthorizedAt == 0 {
		t.Fatal("expected a live authorized verifier")
	}

	// Both runs have published to S3, but the only verifier slot is held.
	f.fleetSubmit("queued")
	f.fleetAwait("accepted work in the verifier queue", func() bool {
		q := f.fleetSnapshot().Waiting
		return len(q) == 1 && q[0].Run == "queued" && q[0].Invocation == 3
	})
	cut := time.Now()
	f.fleetKillLeader()
	f.fleetAwait("standby promotion", func() bool { return f.fleetProbe(f.standby+"/leaderz") == 204 })
	t.Logf("metric fleet_promotion_ms=%v", time.Since(cut).Milliseconds())
	second := f.fleetEpoch("two")
	if second <= first {
		t.Fatal("promotion did not advance the fencing epoch")
	}
	// The promoted coordinator drains the checker while adopting its live job.
	f.fleetAwait("agent reconnection and adoption", func() bool { return f.fleetSnapshot().fleetAgents(false, true) })
	t.Logf("metric fleet_reconnect_ms=%v", time.Since(cut).Milliseconds())
	if time.Since(cut) >= 15*time.Second {
		t.Fatal("reconnection exceeded the agent's disconnected execution budget")
	}
	fleetCheck(t, os.Remove(gate))
	digest := f.fleetResult("active", before.Nodes[2].AuthorizedAt)
	f.fleetResult("queued", 0)
	t.Logf("metric fleet_recovery_ms=%v", time.Since(cut).Milliseconds())
	if time.Since(cut) > 30*time.Second {
		t.Fatal("accepted work exceeded the recovery budget")
	}
	f.fleetSubmit("fresh")
	f.fleetResult("fresh", 0)
	// This workflow must finish using a pre-checkpoint artifact with no
	// coordinator or agent cache available after the restore.
	f.fleetSubmit("pending")
	var waiting engine.Trace
	f.fleetAwait("pending review", func() bool {
		waiting = f.fleetTrace("pending")
		return waiting.Status == engine.Waiting
	})
	if len(waiting.Nodes) != 3 || waiting.Nodes[1].Status != "passed" || waiting.Nodes[2].SignalKey != "pending" {
		t.Fatal("expected a completed publication and a pending review")
	}

	// Stop all writers before taking a matched checkpoint. Keep the receipt
	// spools, epoch files and bootstrap configuration, discard every cache.
	for _, name := range []string{"builder", "checker"} {
		f.fleetCLI("drain", name)
	}
	f.fleetAwait("idle drained fleet", func() bool {
		s := f.fleetSnapshot()
		return s.Total == 0 && len(s.Active) == 0 && len(s.Runs) == 0 && s.fleetAgents(true, true)
	})
	f.fleetStop()
	start := time.Now()
	backup := filepath.Join(root, "checkpoint")
	for _, name := range []string{"builder", "checker"} {
		fleetCheck(t, os.RemoveAll(filepath.Join(data, name, "sha256")))
	}
	fleetCheck(t, os.CopyFS(backup, os.DirFS(data)))
	fleetCheck(t, os.RemoveAll(filepath.Join(root, "live")))
	dsn := restoreBackends(t)
	fleetCheck(t, os.CopyFS(data, os.DirFS(backup)))
	// Check before startup can recreate a missing spool or replace an epoch.
	for _, name := range []string{"builder", "checker"} {
		epoch, err := os.ReadFile(filepath.Join(data, name, "epoch"))
		fleetCheck(t, err)
		if string(epoch) != fmt.Sprint(second) {
			t.Fatalf("%s checkpoint did not retain the promoted epoch", name)
		}
		_, err = os.ReadDir(filepath.Join(data, name, "receipts"))
		fleetCheck(t, err)
	}

	// Each start issues a new certificate and independent admin/worker tokens.
	old := f.admin
	f = fleetStart(t, ctx, binary, root, dsn)
	if f.fleetEpoch("one") <= second {
		t.Fatal("restored leadership did not advance the epoch")
	}
	f.fleetGet("/api/cluster", old, http.StatusUnauthorized)
	f.fleetAwait("restored drain holds", func() bool { return f.fleetSnapshot().fleetAgents(true, true) })
	if f.fleetResult("active", before.Nodes[2].AuthorizedAt) != digest {
		t.Fatal("restored export differs from the original")
	}
	for _, name := range []string{"builder", "checker"} {
		f.fleetCLI("undrain", name)
	}
	if restored := f.fleetTrace("pending"); restored.Status != engine.Waiting || restored.StartedAt != waiting.StartedAt {
		t.Fatal("restored journal lost the pending review")
	}
	for _, status := range []string{"accepted", "duplicate"} {
		var reply struct{ ID, Status string }
		fleetCheck(t, json.Unmarshal(f.fleetCLI("signal", "--id", "release", "--key", "pending",
			"--data", `"approve"`, "pending", "review"), &reply))
		if reply.Status != status || reply.ID != "release" {
			t.Fatalf("expected %s approval", status)
		}
	}
	f.fleetResult("pending", 0)
	if resumed := f.fleetTrace("pending"); resumed.Nodes[1].AuthorizedAt != waiting.Nodes[1].AuthorizedAt {
		t.Fatal("resumed workflow repeated publication")
	}
	f.fleetSubmit("restored")
	f.fleetResult("restored", 0)
	f.fleetAwait("restored reservations to drain", func() bool {
		s := f.fleetSnapshot()
		return s.Total == 0 && len(s.Active) == 0 && len(s.Runs) == 0
	})
	t.Logf("metric fleet_restore_ms=%v", time.Since(start).Milliseconds())
}

func (f *fleetTest) fleetSubmit(id string) {
	f.t.Helper()
	input, err := json.Marshal(map[string]string{
		"id": id, "marker": filepath.Join(f.root, id), "gate": filepath.Join(f.root, "hold"),
	})
	fleetCheck(f.t, err)
	raw := f.fleetCLI("run", "--remote", "--detach", "--id", id, "--input", string(input), filepath.Join(f.root, "job.ts"))
	var reply struct{ ID, Status string }
	fleetCheck(f.t, json.Unmarshal(raw, &reply))
	if reply.ID != id || reply.Status != "accepted" {
		f.t.Fatalf("run %s was not accepted", id)
	}
}

func (f *fleetTest) fleetTrace(id string) engine.Trace {
	f.t.Helper()
	var trace engine.Trace
	if b := f.fleetGet("/api/run?id="+id, f.admin, 200, 404); b != nil {
		fleetCheck(f.t, json.Unmarshal(b, &trace))
	}
	if trace.Status == "failed" || trace.Status == engine.Canceled {
		f.t.Fatalf("run %s %s", id, trace.Status)
	}
	return trace
}

func (f *fleetTest) fleetResult(id string, authorized int64) string {
	t := f.t
	t.Helper()
	var run engine.Trace
	f.fleetAwait(id+" completion", func() bool {
		run = f.fleetTrace(id)
		return run.Status == "passed"
	})
	want := 3
	if id == "pending" {
		want++
	}
	if len(run.Nodes) != want || authorized != 0 && run.Nodes[2].AuthorizedAt != authorized {
		t.Fatalf("%s: lost or replaced invocation", id)
	}
	if id == "pending" && run.Nodes[2].SignalStatus != "received" {
		t.Fatal("missing restored approval")
	}
	for i, agent := range map[int]string{1: "builder", want - 1: "checker"} {
		n := run.Nodes[i]
		if n.Agent != agent || n.AuthorizedAt == 0 || n.Attempts != 1 || n.Recoveries != 0 || n.Status != "passed" {
			t.Fatalf("%s: expected one successful attempt on %s", id, agent)
		}
	}
	marker, err := os.ReadFile(filepath.Join(f.root, id))
	fleetCheck(t, err)
	if string(marker) != "xy" {
		t.Fatalf("%s: expected exactly one verifier start and finish", id)
	}
	path := "/api/run-artifact?id=" + id
	var exports []struct{ Digest string }
	fleetCheck(t, json.Unmarshal(f.fleetGet(path, f.admin, 200), &exports))
	if len(exports) != 1 {
		t.Fatalf("%s: expected one exported tree", id)
	}
	digest := exports[0].Digest
	archive := f.fleetGet(path+"&digest="+digest, f.admin, 200)
	tr := tar.NewReader(bytes.NewReader(archive))
	h, err := tr.Next()
	fleetCheck(t, err)
	b, err := io.ReadAll(tr)
	fleetCheck(t, err)
	if h.Name != "payload" || string(b) != id || fmt.Sprintf("sha256:%x", sha256.Sum256(archive)) != digest {
		t.Fatalf("%s: wrong archive contents or digest", id)
	}
	return digest
}

type fleetCluster struct {
	scheduler.Snapshot
	Runs           []json.RawMessage
	Infrastructure struct {
		Leader, Database, Storage string
		Epoch, Term               int64
	}
}

func (f *fleetTest) fleetSnapshot() fleetCluster {
	f.t.Helper()
	var s fleetCluster
	fleetCheck(f.t, json.Unmarshal(f.fleetGet("/api/cluster", f.admin, 200), &s))
	return s
}

func (f *fleetTest) fleetEpoch(leader string) int64 {
	f.t.Helper()
	i := f.fleetSnapshot().Infrastructure
	if i.Leader != leader || i.Term != i.Epoch || i.Epoch <= 0 || i.Storage != "s3" || i.Database != "postgres" {
		f.t.Fatalf("expected PostgreSQL/S3 leader %s with a current lease", leader)
	}
	metrics := f.fleetGet("/metrics", f.admin, 200)
	if !bytes.Contains(metrics, fmt.Appendf(nil, "\nnebula_coordinator_epoch %d\n", i.Epoch)) {
		f.t.Fatal("metrics do not report the elected epoch")
	}
	return i.Epoch
}

func (s fleetCluster) fleetAgents(buildDrain, testDrain bool) bool {
	var builder, checker bool
	for _, a := range s.Agents {
		switch a.ID {
		case "builder":
			builder = a.Pool == "build" && slices.Contains(a.Labels, "compiler") && a.Draining == buildDrain
		case "checker":
			checker = a.Pool == "test" && slices.Contains(a.Labels, "verifier") && a.Draining == testDrain
		}
	}
	return builder && checker
}
