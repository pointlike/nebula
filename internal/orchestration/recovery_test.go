package orchestration_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"

	"nebula/internal/engine"
	"nebula/internal/history"
)

// Exit between SQLite's commit and delivery of the build result to Sobek.
// The parent must reopen the database without a clean shutdown or a live VM.
type exitAfterBuild struct{ engine.History }

func (s exitAfterBuild) Append(ctx context.Context, id string, version int, e engine.Event) error {
	if err := s.History.Append(ctx, id, version, e); err != nil {
		return err
	}
	if e.Kind == engine.Completed {
		os.Exit(42)
	}
	return nil
}

func TestResumeAfterBuild(t *testing.T) {
	p := compile(t, `
		import { pipeline, step, all } from "@nebula/sdk"
		const build = step<string, string>("build")
		const unit = step<string>("unit")
		const integration = step<string>("integration")
		const publish = step<string, string>("publish")
		export default pipeline("release", async (commit: string) => {
			const image = build(commit)
			await all([unit(image), integration(image)])
			return publish(image)
		})
	`)
	ctx := t.Context()
	path := os.Getenv("NEBULA_TEST_CRASH_DB")
	child := path != ""
	if !child {
		path = filepath.Join(t.TempDir(), "runs.db")
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestResumeAfterBuild$")
		cmd.Env = append(os.Environ(), "NEBULA_TEST_CRASH_DB="+path)
		var exit *exec.ExitError
		if output, err := cmd.CombinedOutput(); !errors.As(err, &exit) || exit.ExitCode() != 42 {
			t.Fatalf("build process: %v: %s", err, output)
		}
	}
	store, err := history.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	input := json.RawMessage(`"abc"`)
	run := engine.Run{History: store, ID: "release", Steps: engine.Registry{}}
	if child {
		run.History = exitAfterBuild{store}
		run.Steps["build"] = engine.Step(func(_ context.Context, commit string) (string, error) {
			return "image:" + commit, nil
		})
		_, err := p.Execute(ctx, input, run)
		t.Fatalf("expected interruption, got %v", err)
	}

	var checks, publishes atomic.Int32
	run.Resume = true
	check := engine.Step(func(_ context.Context, image string) (any, error) {
		if image != "image:abc" {
			return nil, errors.New("wrong image")
		}
		checks.Add(1)
		return nil, nil
	})
	run.Steps["unit"], run.Steps["integration"] = check, check
	run.Steps["publish"] = engine.Step(func(_ context.Context, image string) (string, error) {
		publishes.Add(1)
		return image, nil
	})
	// A second resume of a finished run must also be free of effects.
	for range 2 {
		got, err := p.Execute(ctx, input, run)
		if err != nil || string(got) != `"image:abc"` {
			t.Fatalf("result = %s, error = %v", got, err)
		}
	}
	if checks.Load() != 2 || publishes.Load() != 1 {
		t.Fatalf("checks = %d, publishes = %d", checks.Load(), publishes.Load())
	}
	trace := inspect(t, store, run.ID)
	if trace.Status != "passed" || len(trace.Nodes) != 6 {
		t.Fatalf("trace = %+v", trace)
	}
	for i, name := range []string{"release", "build", "unit", "integration", "all", "publish"} {
		n := trace.Nodes[i]
		if n.Name != name || n.Status != "passed" || (i != 0 && n.Parent != 1) {
			t.Fatalf("invocation %d = %+v", i+1, n)
		}
	}
	for _, i := range []int{2, 3, 5} {
		if !slices.Equal(trace.Nodes[i].Data, []engine.ID{2}) {
			t.Fatalf("expected shared build: %+v", trace.Nodes[i])
		}
	}
	if !slices.Equal(trace.Nodes[4].Control, []engine.ID{3, 4}) || !slices.Equal(trace.Nodes[5].Control, []engine.ID{5}) {
		t.Fatalf("missing publication gate: %+v", trace.Nodes)
	}
}

func inspect(t *testing.T, store engine.History, id string) engine.Trace {
	t.Helper()
	events, err := store.Load(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	trace, err := engine.Inspect(events)
	if err != nil {
		t.Fatal(err)
	}
	return trace
}

func TestParallelScopesAndReplayedFailure(t *testing.T) {
	p := compile(t, `
		import { pipeline, step, all } from "@nebula/sdk"
		const lookup = step<string, string>("lookup")
		const send = step<string>("send")
		const child = pipeline("child", async (name: string) => {
			const found = lookup(name)
			return send(found)
		})
		export default pipeline("parent", async () => all([child("a"), child("b")]))
	`)
	store, err := history.Open(t.Context(), filepath.Join(t.TempDir(), "runs.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	run := engine.Run{History: store, ID: "test", Steps: engine.Registry{
		"lookup": engine.Step(func(_ context.Context, name string) (string, error) {
			if name == "b" {
				return "", errors.New("missing")
			}
			return name, nil
		}),
		"send": engine.Step(func(context.Context, string) (any, error) { return nil, nil }),
	}}
	_, first := p.Execute(t.Context(), json.RawMessage(`null`), run)
	run.Steps, run.Resume = nil, true
	_, replay := p.Execute(t.Context(), json.RawMessage(`null`), run)
	if first == nil || replay == nil || replay.Error() != first.Error() {
		t.Fatalf("first = %v, replay = %v", first, replay)
	}
	trace := inspect(t, store, run.ID)
	if trace.Status != "failed" || len(trace.Nodes) != 8 {
		t.Fatalf("trace = %+v", trace)
	}
	for _, node := range trace.Nodes[4:] {
		if node.Parent != 2 && node.Parent != 3 {
			t.Fatalf("lost child scope: %+v", node)
		}
		if node.Name == "send" {
			if len(node.Data) != 1 || trace.Nodes[node.Data[0]-1].Parent != node.Parent || len(node.Control) != 0 {
				t.Fatalf("mixed branches: %+v", node)
			}
			if node.Parent == 3 && (node.Status != "blocked" || node.Attempts != 0) {
				t.Fatalf("failed dependency should block send: %+v", node)
			}
		}
	}
}
