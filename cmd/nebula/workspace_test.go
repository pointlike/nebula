//go:build unix

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"nebula/internal/artifact"
	"nebula/internal/engine"
	"nebula/internal/history"
	"nebula/internal/orchestration"
	"nebula/internal/runs"
)

func TestWorkspaceBuildAndReplay(t *testing.T) {
	for _, tool := range []string{"make", "cc"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("example needs %s", tool)
		}
	}
	dir := t.TempDir()
	src, objects := filepath.Join(dir, "hello"), filepath.Join(dir, "objects")
	if err := os.CopyFS(src, os.DirFS("../../examples/hello")); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	db := filepath.Join(dir, "runs.db")
	args := []string{"run", "--id", "stages", "--db", db, "--jobs", "2", "--allow-exec",
		"--artifacts", objects, "--allow-read", src, "../../examples/workspace.ts"}
	var out, logs bytes.Buffer
	if err := run(ctx, args, &out, &logs); err != nil {
		t.Fatalf("build: %v\n%s", err, logs.String())
	}
	want := out.String()
	var refs map[string]artifact.Ref
	if err := json.Unmarshal(out.Bytes(), &refs); err != nil || len(refs) != 2 || refs["debug"] == refs["release"] {
		t.Fatalf("build outputs = %s (%v)", want, err)
	}
	if files, err := os.ReadDir(src); err != nil || len(files) != 2 {
		t.Fatalf("modified source: %v (%v)", files, err)
	}
	if files, err := os.ReadDir(objects); err != nil || len(files) != 1 || files[0].Name() != "sha256" {
		t.Fatalf("unexpected cache or workspace: %v (%v)", files, err)
	}
	if files, err := filepath.Glob(filepath.Join(objects, "sha256", "*.tar")); err != nil || len(files) != 3 {
		t.Fatalf("expected source and two binaries only: %v (%v)", files, err)
	}
	store, err := artifact.Open(objects)
	if err != nil {
		t.Fatal(err)
	}
	for mode, ref := range refs {
		dest := filepath.Join(dir, mode)
		if err := store.Materialize(ctx, ref.Digest, dest); err != nil {
			t.Fatal(err)
		}
		if files, err := os.ReadDir(dest); err != nil || len(files) != 1 || files[0].Name() != "bin" {
			t.Fatalf("unselected files: %v (%v)", files, err)
		}
		if err := exec.CommandContext(ctx, filepath.Join(dest, "bin", "hello"), mode).Run(); err != nil {
			t.Fatalf("%s binary: %v", mode, err)
		}
	}

	h, err := history.Open(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	events, err := h.Load(ctx, "stages")
	if err != nil {
		t.Fatal(err)
	}
	trace, err := engine.Inspect(events)
	if err != nil {
		t.Fatal(err)
	}
	previous := map[engine.ID]engine.ID{}
	var commands, snapshots int
	for _, node := range trace.Nodes {
		switch node.Handler {
		case "workspace.exec":
			commands++
		case "workspace.snapshot":
			snapshots++
		default:
			continue
		}
		parent := trace.Nodes[node.Parent-1]
		if parent.Handler != "workspace" || len(parent.Data) != 1 || trace.Nodes[parent.Data[0]-1].Name != "snapshot" ||
			node.Timing == nil || node.Attempts != 1 || node.Cache != nil || node.Status != "passed" {
			t.Fatalf("bad scoped invocation: %+v (%+v)", node, parent)
		}
		if prev := previous[node.Parent]; prev != 0 && !slices.Equal(node.Control, []engine.ID{prev}) {
			t.Fatalf("missing edge from %d to %+v", prev, node)
		}
		previous[node.Parent] = node.ID
	}
	if len(previous) != 2 || commands != 8 || snapshots != 2 {
		t.Fatalf("bad graph: %+v", trace.Nodes)
	}
	page, err := h.Logs(ctx, "stages", 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"debug", "release"} {
		if !slices.ContainsFunc(page.Logs, func(line runs.Log) bool {
			return trace.Nodes[line.ID-1].Name == "check-"+mode && strings.Contains(line.Text, "Hello from "+mode)
		}) {
			t.Fatalf("missing check-%s logs: %+v", mode, page.Logs)
		}
	}
	if err := os.RemoveAll(src); err != nil {
		t.Fatal(err)
	}
	args[0] = "resume"
	out.Reset()
	logs.Reset()
	if err := run(ctx, args, &out, &logs); err != nil || out.String() != want || logs.Len() != 0 {
		t.Fatalf("replay: %v, output=%s logs=%s", err, out.String(), logs.String())
	}
	file := strings.TrimPrefix(refs["release"].Digest, "sha256:") + ".tar"
	if err := os.Remove(filepath.Join(objects, "sha256", file)); err != nil {
		t.Fatal(err)
	}
	if err := run(ctx, args, &out, &logs); err == nil || !strings.Contains(err.Error(), "recover snapshot") || logs.Len() != 0 {
		t.Fatalf("missing snapshot: %v, logs=%s", err, logs.String())
	}
}

const workspaceImports = `
	import { pipeline, step, all } from "@nebula/sdk"
	import { workspace, snapshot } from "@nebula/sdk/build"
`

func TestWorkspaceGrantsAndLifetime(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "build.ts")
	objects := filepath.Join(dir, "objects")
	read := []string{"--allow-read", "../../examples/hello"}
	enabled := []string{"--allow-read", "../../examples/hello", "--allow-exec"}
	for _, tc := range []struct {
		name, body, want string
		flags            []string
	}{
		{"exec grant", `return workspace(snapshot("."), ws => ws.exec("x", ["true"]))`, `"workspace.exec" is not registered`, read},
		{"snapshot grant", `return workspace(snapshot("."), ws => ws.snapshot(["."]))`, `"workspace.snapshot" is not registered`, read},
		{"read grant", `return workspace(snapshot("."), ws => ws.exec("x", ["true"]))`, `"snapshot" is not registered`, []string{"--allow-exec"}},
		{"outside", `return step("workspace.exec")({argv: ["true"]})`, "not registered", enabled},
		{"escape", `let handle; await workspace(snapshot("."), ws => { handle = ws }); return handle.exec("x", ["true"])`, "escape", enabled},
		{"task", `let task; await workspace(snapshot("."), ws => { task = ws.exec("x", ["true"]) }); return task`, "escape", enabled},
		{"overlap", `return workspace(snapshot("."), ws => Promise.all([ws.exec("x", ["true"]), ws.snapshot(["."])]))`, "Overlapping", enabled},
		{"traversal", `return workspace(snapshot("."), ws => ws.snapshot(["../other"]))`, "invalid artifact path", enabled},
		{"swapped root", `return workspace(snapshot("."), async ws => {
			await ws.exec("swap", ["sh", "-c", "cd ..; mv workspace saved; ln -s saved workspace"])
			return ws.snapshot(["hello.c"])
		})`, "workspace root was replaced", enabled},
		{"empty", `return workspace(snapshot("."), ws => ws.snapshot([]))`, "at least one path", enabled},
		{"process failure", `return workspace(snapshot("."), ws => ws.exec("configure", ["sh","-c","exit 17"]))`, "configure: sh: exit status 17", enabled},
		{"callback failure", `return workspace(snapshot("."), async ws => { await ws.exec("x", ["true"]); throw Error("stop now") })`, "stop now", enabled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code := workspaceImports + `export default pipeline("test", async () => {` + tc.body + `})`
			if err := os.WriteFile(file, []byte(code), 0600); err != nil {
				t.Fatal(err)
			}
			args := append([]string{"run", "--artifacts", objects}, tc.flags...)
			err := run(t.Context(), append(args, file), io.Discard, io.Discard)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected %q, got %v", tc.want, err)
			}
			assertNoWorkspaces(t, objects)
		})
	}
	err := run(t.Context(), []string{"run", "--allow-exec", file}, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "require --artifacts") {
		t.Fatalf("missing artifact grant: %v", err)
	}
}

func assertNoWorkspaces(t *testing.T, dir string) {
	t.Helper()
	if files, err := filepath.Glob(filepath.Join(dir, "work-*")); err != nil || len(files) != 0 {
		t.Fatalf("workspace leak: %v (%v)", files, err)
	}
}

func TestWorkspaceMaterializationAndFailureCleanup(t *testing.T) {
	dir := t.TempDir()
	p, err := orchestration.Compile("workspace.ts", workspaceImports+`
		const count = step("count")
		export default pipeline("build", async () => {
			const tree = await snapshot(".")
			await workspace(tree, ws => {
				ws.exec("unused", ["false"])
				return count(0)
			})
			try {
				await workspace(tree, async ws => {
					const once = ws.exec("write", ["sh", "-c", "test ! -e marker && pwd > marker"])
					await all([once, once])
					await count(1)
					await ws.exec("read", ["sh", "-c", 'test "$(cat marker)" = "$PWD"'])
					await ws.exec("private", ["sh", "-c", "mkdir hidden && touch hidden/file && chmod 000 hidden"])
					await ws.exec("fail", ["false"])
				})
			} catch (error) {
				if (!String(error).includes("fail: false")) throw error
				await count(0)
				return workspace(tree, ws => ws.snapshot(["hello.c"]))
			}
			throw Error("expected process failure")
		})
	`)
	if err != nil {
		t.Fatal(err)
	}
	var counts []int
	run := engine.Run{Steps: engine.Registry{
		"count": engine.Step(func(_ context.Context, want int) (any, error) {
			matches, err := filepath.Glob(filepath.Join(dir, "work-*"))
			counts = append(counts, len(matches))
			if len(matches) != want {
				return nil, errors.New("wrong number of live workspaces")
			}
			return nil, err
		}),
	}}
	options := buildOptions{allowExec: true, allowRead: "../../examples/hello", artifacts: dir}
	if err := options.configure(&run, io.Discard, "workspace.ts"); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Execute(t.Context(), json.RawMessage("null"), run); err != nil || !slices.Equal(counts, []int{0, 1, 0}) {
		t.Fatalf("materialization: counts=%v, error=%v", counts, err)
	}
	assertNoWorkspaces(t, dir)
}

func TestWorkspaceInterruptedHistory(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	db, err := history.Open(ctx, filepath.Join(dir, "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	p, err := orchestration.Compile("test.ts", workspaceImports+`
		const log = step("log")
		export default pipeline("build", async () => {
			const ref = await workspace(snapshot("."), async ws => {
				await ws.exec("generate", ["sh", "-c", "echo generated > file; echo mutated"])
				await log("before snapshot")
				return ws.snapshot(["file"])
			})
			await log("after snapshot")
			return ref
		})
	`)
	if err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	options := buildOptions{allowExec: true, allowRead: "../../examples/hello", artifacts: dir}
	run := engine.Run{History: db, ID: "original", Steps: builtinSteps(&logs)}
	if err := options.configure(&run, &logs, "test.ts"); err != nil {
		t.Fatal(err)
	}
	after := run.Steps["log"]
	run.Steps["log"] = func(ctx context.Context, payload json.RawMessage) (engine.Result, error) {
		if string(payload) == `"after snapshot"` {
			assertNoWorkspaces(t, dir)
		}
		return after(ctx, payload)
	}
	input := json.RawMessage("null")
	want, err := p.Execute(ctx, input, run)
	if err != nil {
		t.Fatal(err)
	}
	events, err := db.Load(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	// Cut the journal at each committed outcome. Even a fresh log step
	// must not run when a previous mutation has left a live scope.
	run.Resume = true
	var completions int
	for i, event := range events {
		if event.Kind != engine.Completed {
			continue
		}
		completions++
		run.ID = []string{"", "source", "mutated", "logged", "snapshotted", "finished"}[completions]
		for version, e := range events[:i+1] {
			if err := db.Append(ctx, run.ID, version, e); err != nil {
				t.Fatal(err)
			}
		}
		logs.Reset()
		got, err := p.Execute(ctx, input, run)
		switch run.ID {
		case "mutated", "logged":
			if err == nil || !strings.Contains(err.Error(), "workspace") || !strings.Contains(err.Error(), "new run ID") || logs.Len() != 0 {
				t.Fatalf("%s: expected unsafe resume refusal, got %v, logs=%q", run.ID, err, logs.String())
			}
			if prefix, err := db.Load(ctx, run.ID); err != nil || len(prefix) != i+1 {
				t.Fatalf("unsafe resume changed history: %d events, %v", len(prefix), err)
			}
		default:
			if err != nil || !bytes.Equal(got, want) {
				t.Fatalf("%s: %v, output=%s", run.ID, err, got)
			}
			if run.ID == "snapshotted" && logs.String() != "after snapshot\n" {
				t.Fatalf("repeated work: %q", logs.String())
			}
		}
		assertNoWorkspaces(t, dir)
	}
}

type cancelOnReady struct{ cancel context.CancelFunc }

func (w cancelOnReady) Write(p []byte) (int, error) {
	if strings.Contains(string(p), "ready") {
		w.cancel()
	}
	return len(p), nil
}

func TestCancelActiveWorkspace(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "build.ts")
	code := workspaceImports + `
		export default () => workspace(snapshot("."), async ws => {
			await ws.exec("setup", ["sh", "-c", "echo configured > config"])
			await ws.exec("wait", ["sh", "-c", "test -s config && echo ready; sleep 10"])
		})
	`
	if err := os.WriteFile(file, []byte(code), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	err := run(ctx, []string{"run", "--artifacts", dir, "--allow-read", "../../examples/hello", "--allow-exec", file}, io.Discard, cancelOnReady{cancel})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
	assertNoWorkspaces(t, dir)
}
