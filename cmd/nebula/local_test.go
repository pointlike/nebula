//go:build unix

package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"nebula/internal/artifact"
	"nebula/internal/engine"
	"nebula/internal/history"
)

func TestProcessDiagnostics(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "check.ts")
	const source = `
		import { pipeline, all, exec } from "@nebula/sdk"
		export default pipeline("checks", async () => all([
			exec("ok", { argv: ["sh", "-c", "echo ready"] }),
			exec("bad", { argv: ["sh", "-c", "echo broken >&2; exit 7"] }),
		]))
	`
	if err := os.WriteFile(path, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	db := filepath.Join(dir, "runs.db")
	var out, logs bytes.Buffer
	if err := run(ctx, []string{"run", "--id", "checks", "--db", db, "--allow-exec",
		"--artifacts", dir, "--jobs", "2", path}, &out, &logs); err == nil {
		t.Fatal("expected failed process")
	}
	if err := run(ctx, []string{"inspect", "--id", "checks", "--db", db}, &out, &logs); err != nil {
		t.Fatal(err)
	}
	var trace engine.Trace
	if err := json.Unmarshal(out.Bytes(), &trace); err != nil {
		t.Fatal(err)
	}
	store, err := history.Open(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	page, err := store.Logs(ctx, "checks", 0)
	if err != nil || len(page.Logs) != 2 {
		t.Fatalf("captured logs: %+v, %v", page, err)
	}
	seen := map[string]string{}
	for _, line := range page.Logs {
		node := trace.Nodes[line.ID-1]
		if node.Timing == nil || node.QueuedAt < trace.StartedAt || node.StartedAt > line.At || node.EndedAt < line.At ||
			node.EndedAt > trace.EndedAt || node.QueueUs != node.StartedAt-node.QueuedAt || node.DurationUs != node.EndedAt-node.StartedAt {
			t.Fatalf("unexpected timing: %+v, log: %+v", node, line)
		}
		if node.Name == "bad" {
			failure := node.Failure
			if failure == nil || failure.Kind != "process" || failure.ExitCode == nil || *failure.ExitCode != 7 {
				t.Fatalf("missing process failure: %+v", node)
			}
		}
		seen[node.Name] = line.Stream + ":" + line.Text
	}
	if seen["ok"] != "stdout:ready\n" || seen["bad"] != "stderr:broken\n" {
		t.Fatalf("unexpected streams: %q", seen)
	}
}

// Opt in explicitly: a real runtime can pull layers and start containers.
func TestIsolatedBuildAndReplay(t *testing.T) {
	cli := os.Getenv("NEBULA_TEST_CONTAINER_RUNTIME")
	if cli == "" {
		t.Skip("set NEBULA_TEST_CONTAINER_RUNTIME=docker or podman on a Linux worker")
	}
	dir := t.TempDir()
	store := filepath.Join(dir, "objects")
	args := []string{"run", "--id", "isolated", "--db", filepath.Join(dir, "runs.db"), "--jobs", "2",
		"--container-runtime", cli, "--artifacts", store, "--source", "../../examples/hello", "../../examples/isolated.ts"}
	var out, logs bytes.Buffer
	if err := run(t.Context(), args, &out, &logs); err != nil {
		t.Fatalf("isolated build: %v\n%s", err, logs.String())
	}
	var refs []artifact.Ref
	if err := json.Unmarshal(out.Bytes(), &refs); err != nil || len(refs) != 2 || refs[0].Digest == refs[1].Digest {
		t.Fatalf("expected distinct debug and release binaries: %s (%v)", out.String(), err)
	}
	if files, err := os.ReadDir(store); err != nil || len(files) != 1 || files[0].Name() != "sha256" {
		t.Fatalf("unexpected cache or workspace: %v (%v)", files, err)
	}
	want := out.String()
	out.Reset()
	logs.Reset()
	args[0] = "resume"
	t.Setenv("PATH", t.TempDir())
	if err := run(t.Context(), args, &out, &logs); err != nil || out.String() != want || logs.Len() != 0 {
		t.Fatalf("replay without a runtime: %s, %v\n%s", out.String(), err, logs.String())
	}
}

func TestBuildExportAndResume(t *testing.T) {
	for _, tool := range []string{"make", "cc"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("example needs %s", tool)
		}
	}
	ctx := t.Context()
	base := t.TempDir()
	src := filepath.Join(base, "hello")
	if err := os.CopyFS(src, os.DirFS("../../examples/hello")); err != nil {
		t.Fatal(err)
	}
	store := filepath.Join(base, "store")
	named := []string{"--db", filepath.Join(base, "runs.db"), "--id", "example"}
	build := []string{"--artifacts", store, "--source", src, "../../examples/build.ts"}
	var out, logs bytes.Buffer
	invoke := func(args ...string) error {
		out.Reset()
		logs.Reset()
		return run(ctx, args, &out, &logs)
	}
	if err := invoke(append([]string{"run"}, build...)...); err == nil || !strings.Contains(err.Error(), `"exec" is not registered`) {
		t.Fatalf("expected explicit process grant: %v", err)
	}
	args := append([]string{"run", "--allow-exec"}, named...)
	args = append(args, build...)
	if err := invoke(args...); err != nil {
		t.Fatalf("build: %v\n%s", err, logs.String())
	}
	var refs map[string]artifact.Ref
	if err := json.Unmarshal(out.Bytes(), &refs); err != nil || len(refs) != 2 || refs["debug"].Digest == refs["release"].Digest {
		t.Fatalf("expected two distinct builds: %s (%v)", out.String(), err)
	}
	want := out.String()
	if files, err := os.ReadDir(src); err != nil || len(files) != 2 {
		t.Fatalf("modified source: %v, %v", files, err)
	}
	if err := invoke(append([]string{"inspect"}, named...)...); err != nil {
		t.Fatal(err)
	}
	var trace engine.Trace
	if err := json.Unmarshal(out.Bytes(), &trace); err != nil {
		t.Fatal(err)
	}
	var snapshots, compiles int
	for _, node := range trace.Nodes {
		switch node.Name {
		case "snapshot":
			if node.Handler != "source" {
				t.Fatalf("snapshot should use the existing source grant: %+v", node)
			}
			snapshots++
		case "build-debug", "build-release":
			compiles++
			if node.Parent == 0 {
				t.Fatalf("missing build pipeline: %+v", node)
			}
			parent := trace.Nodes[node.Parent-1]
			if parent.Name != "build-and-check" || len(parent.Data) != 1 || trace.Nodes[parent.Data[0]-1].Name != "snapshot" {
				t.Fatalf("missing source dependency: %+v", parent)
			}
			if node.Cache == nil || node.Cache.Status != "miss" || node.Cache.Key == "" {
				t.Fatalf("expected cold compilation: %+v", node.Cache)
			}
		}
	}
	if snapshots != 1 || compiles != 2 {
		t.Fatalf("unexpected trace: %+v", trace)
	}
	for mode, ref := range refs {
		dest := filepath.Join(base, mode)
		if err := invoke("export", "--artifacts", store, ref.Digest, dest); err != nil {
			t.Fatal(err)
		}
		if files, err := os.ReadDir(dest); err != nil || len(files) != 1 || files[0].Name() != "bin" {
			t.Fatalf("unexpected exports: %v, %v", files, err)
		}
		if err := exec.CommandContext(ctx, filepath.Join(dest, "bin", "hello"), mode).Run(); err != nil {
			t.Fatalf("%s executable: %v", mode, err)
		}
	}
	// A fresh run reuses only the builds. The checks must still run.
	warm := []string{"--db", named[1], "--id", "warm"}
	if err := invoke(append(append([]string{"run", "--allow-exec"}, warm...), build...)...); err != nil {
		t.Fatal(err)
	}
	if out.String() != want || strings.Contains(logs.String(), "cc -") ||
		!strings.Contains(logs.String(), "Hello from debug!") || !strings.Contains(logs.String(), "Hello from release!") {
		t.Fatalf("warm result = %s, logs = %s", out.String(), logs.String())
	}
	if err := invoke(append([]string{"inspect"}, warm...)...); err != nil {
		t.Fatal(err)
	}
	var reused engine.Trace
	if err := json.Unmarshal(out.Bytes(), &reused); err != nil {
		t.Fatal(err)
	}
	for i, node := range reused.Nodes {
		cold := trace.Nodes[i].Cache
		if cold == nil && node.Cache != nil || cold != nil && (node.Cache == nil || node.Cache.Status != "hit" || node.Cache.Key != cold.Key) {
			t.Fatalf("unexpected cache decision for %s: %+v", node.Name, node.Cache)
		}
	}
	if err := invoke(append([]string{"run", "--allow-exec", "--no-cache"}, build...)...); err != nil || !strings.Contains(logs.String(), "cc -") {
		t.Fatalf("forced build: %v, logs = %s", err, logs.String())
	}
	if err := os.WriteFile(filepath.Join(src, "new-file"), []byte("changed"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := invoke(append([]string{"run", "--allow-exec"}, build...)...); err != nil || strings.Count(logs.String(), "cc -") != 2 {
		t.Fatalf("changed checkout: %v, logs = %s", err, logs.String())
	}
	if err := os.RemoveAll(src); err != nil {
		t.Fatal(err)
	}
	args[0] = "resume"
	if err := invoke(args...); err != nil || out.String() != want || logs.Len() != 0 {
		t.Fatalf("resume: %v, result = %s, logs = %s", err, out.String(), logs.String())
	}
	object := strings.TrimPrefix(refs["release"].Digest, "sha256:") + ".tar"
	if err := os.Remove(filepath.Join(store, "sha256", object)); err != nil {
		t.Fatal(err)
	}
	if err := invoke(args...); err == nil || !strings.Contains(err.Error(), "recover build-release") || logs.Len() != 0 {
		t.Fatalf("missing artifacts must stop recovery without a rebuild: %v, logs = %s", err, logs.String())
	}
}
