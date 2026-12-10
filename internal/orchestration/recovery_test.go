package orchestration_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"nebula/internal/engine"
	"nebula/internal/history"
	"nebula/internal/runs"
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

func TestReplayScopeCleanupFailure(t *testing.T) {
	ctx := t.Context()
	db, err := history.Open(ctx, filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	p := compile(t, `
		import { pipeline, step } from "@nebula/sdk"
		import { workspace } from "@nebula/sdk/build"
		export default pipeline("build", async fail => {
			await workspace({}, async ws => {
				await ws.exec("write", ["make"])
				if (fail) throw Error("body failed")
			})
			return step("publish")()
		})
	`)
	release := errors.New("cannot clean up scope")
	scopes := map[string]func() *engine.Scope{
		"workspace": func() *engine.Scope {
			return &engine.Scope{
				Steps: engine.Registry{"workspace.exec": engine.Step(func(context.Context, any) (any, error) { return nil, nil })},
				Close: func() error { return release },
			}
		},
	}
	for _, input := range []string{"true", "false"} {
		run := engine.Run{History: db, ID: input, Scopes: scopes}
		_, err := p.Execute(ctx, json.RawMessage(input), run)
		if !errors.Is(err, release) || strings.Contains(err.Error(), "body failed") != (input == "true") {
			t.Fatalf("unexpected failure: %v", err)
		}
		run.Resume, run.Scopes = true, nil
		if _, replay := p.Execute(ctx, json.RawMessage(input), run); replay == nil || replay.Error() != err.Error() {
			t.Fatalf("replayed %v, want %v", replay, err)
		}
	}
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

// The first command cannot finish until the second command's continuation
// dispatches another effect. A batch barrier would deadlock this workflow.
func TestParallelAwaitDeliveryAndReplay(t *testing.T) {
	p := compile(t, `
		import { pipeline, step } from "@nebula/sdk"
		const build = step<string, string>("build")
		const verify = step<string, string>("verify")
		const report = step<string[], string[]>("report")
		export default pipeline("release", async () => {
			const results = await Promise.all(["debug", "release"].map(async mode => {
				const binary = await build(mode)
				return await verify(binary)
			}))
			return report(results)
		})
	`)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	store, err := history.Open(ctx, filepath.Join(t.TempDir(), "runs.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	debugStarted, verifyingRelease := make(chan struct{}), make(chan struct{})
	run := engine.Run{History: store, ID: "parallel", Parallelism: 2, Steps: engine.Registry{
		"build": engine.Step(func(ctx context.Context, mode string) (string, error) {
			wait := debugStarted
			if mode == "debug" {
				close(debugStarted)
				wait = verifyingRelease
			}
			select {
			case <-wait:
				return mode + ".bin", nil
			case <-ctx.Done():
				return "", ctx.Err()
			}
		}),
		"verify": engine.Step(func(_ context.Context, name string) (string, error) {
			if name == "release.bin" {
				close(verifyingRelease)
			}
			return name + ":ok", nil
		}),
		"report": engine.Step(func(_ context.Context, checks []string) ([]string, error) {
			return checks, nil
		}),
	}}
	input := json.RawMessage("null")
	output, err := p.Execute(ctx, input, run)
	if err != nil || string(output) != `["debug.bin:ok","release.bin:ok"]` {
		t.Fatalf("output = %s, error = %v", output, err)
	}
	events, err := store.Load(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) < 4 || events[2].Kind != engine.Completed || len(events[2].Results) != 1 ||
		events[2].Results[0].Invocation != 3 || events[3].Kind != engine.Dispatched || events[3].Attempts[0].Invocation != 4 {
		t.Fatalf("expected build #3 to release verify #4: %+v", events)
	}
	detail, err := (runs.Service{Store: store}).Inspect(ctx, run.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(detail.Nodes) != 6 || !slices.Equal(detail.Nodes[3].Control, []engine.ID{3}) ||
		!slices.Equal(detail.Nodes[4].Control, []engine.ID{2}) || detail.Nodes[3].StartedAt > detail.Nodes[1].EndedAt {
		t.Fatalf("incorrect dependencies or timing: %+v", detail.Nodes)
	}
	for i, want := range []string{`"debug.bin"`, `"release.bin"`, `"release.bin:ok"`, `"debug.bin:ok"`} {
		if got := detail.Values[engine.ID(i+2)].Output; string(got) != want {
			t.Fatalf("invocation %d: got %s, want %s", i+2, got, want)
		}
	}

	run.Resume, run.Parallelism, run.Steps = true, 1, nil
	var verified []string
	run.Verify = func(_ context.Context, target string, output json.RawMessage) error {
		verified = append(verified, target+":"+string(output))
		return nil
	}
	replay, err := p.Execute(ctx, input, run)
	if err != nil || string(replay) != string(output) || len(verified) != 5 || verified[0] != `build:"release.bin"` {
		t.Fatalf("replay = %s, verified = %q, error = %v", replay, verified, err)
	}

	// A crash after a partial completion still leaves debug's effect
	// uncertain. Do not extend the prefix with the ready verification.
	run.ID = "interrupted"
	for i, event := range events[:3] {
		if err := store.Append(ctx, run.ID, i, event); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := p.Execute(ctx, input, run); !errors.Is(err, engine.ErrIndeterminate) {
		t.Fatalf("partial replay: %v", err)
	}
	if history, err := store.Load(ctx, run.ID); err != nil || len(history) != 3 {
		t.Fatalf("modified an ambiguous prefix: %v (%d events)", err, len(history))
	}
}

// Hold the slow handler until the first result is durably in a separate
// delivery, independent of OS thread scheduling.
type releaseAfterFirst struct {
	engine.History
	release chan struct{}
}

func (s releaseAfterFirst) Append(ctx context.Context, id string, version int, e engine.Event) error {
	if err := s.History.Append(ctx, id, version, e); err != nil {
		return err
	}
	if e.Kind == engine.Completed && version == 2 {
		close(s.release)
	}
	return nil
}

func TestEarlyFulfillmentWaitsForDispatchedSiblings(t *testing.T) {
	p := compile(t, `
		import { pipeline, step } from "@nebula/sdk"
		const slow = step<void, string>("slow")
		const fast = step<string, string>("fast")
		export default pipeline("winner", async (mode: string) => {
			const tasks = [slow(), fast(mode)]
			if (mode === "race") return Promise.race(tasks)
			if (mode === "any") return Promise.any(tasks)
			try { return await Promise.all(tasks) }
			catch { return "caught" }
		})
	`)
	store, err := history.Open(t.Context(), filepath.Join(t.TempDir(), "runs.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for _, mode := range []string{"race", "any", "caught"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			release := make(chan struct{})
			run := engine.Run{History: releaseAfterFirst{store, release}, ID: mode, Parallelism: 2, Steps: engine.Registry{
				"slow": engine.Step(func(ctx context.Context, _ any) (string, error) {
					select {
					case <-release:
						return "slow", nil
					case <-ctx.Done():
						return "", ctx.Err()
					}
				}),
				"fast": engine.Step(func(_ context.Context, mode string) (string, error) {
					if mode == "caught" {
						return "", errors.New("expected failure")
					}
					return mode, nil
				}),
			}}
			input, _ := json.Marshal(mode)
			for range 2 {
				output, err := p.Execute(ctx, input, run)
				if err != nil || string(output) != string(input) {
					t.Fatalf("resume=%t: got %s, error %v", run.Resume, output, err)
				}
				run.Resume, run.Steps = true, nil
			}
			trace := inspect(t, store, mode)
			if trace.Status != "passed" || trace.Nodes[1].Status != "passed" {
				t.Fatalf("unexpected trace: %+v", trace)
			}
		})
	}
}

func TestEarlyRejectionDrainsSiblingsAndReplays(t *testing.T) {
	p := compile(t, `
		import { pipeline, step } from "@nebula/sdk"
		export default pipeline("parent", async () => {
			return Promise.all([step("slow")(), step("fail")()])
		})
	`)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	store, err := history.Open(ctx, filepath.Join(t.TempDir(), "runs.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	started := make(chan struct{})
	run := engine.Run{History: store, ID: "failed", Parallelism: 2, Steps: engine.Registry{
		"slow": engine.Step(func(ctx context.Context, _ any) (any, error) {
			close(started)
			<-ctx.Done()
			return nil, ctx.Err()
		}),
		"fail": engine.Step(func(ctx context.Context, _ any) (any, error) {
			select {
			case <-started:
				return nil, errors.New("stop here")
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}),
	}}
	input := json.RawMessage("null")
	_, first := p.Execute(ctx, input, run)
	run.Resume, run.Steps = true, nil
	_, replay := p.Execute(ctx, input, run)
	if first == nil || !strings.Contains(first.Error(), "stop here") || replay == nil || replay.Error() != first.Error() {
		t.Fatalf("first: %v; replay: %v", first, replay)
	}
	trace := inspect(t, store, run.ID)
	if trace.Status != "failed" || trace.Nodes[1].Status != "canceled" || trace.Nodes[2].Status != "failed" {
		t.Fatalf("trace: %+v", trace)
	}
}
