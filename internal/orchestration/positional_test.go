package orchestration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"nebula/internal/engine"
	"nebula/internal/history"
)

func TestSnapshotArgumentsInVM(t *testing.T) {
	p := compile(t, `
		import { all } from "@nebula/sdk"
		import { snapshot as capture } from "@nebula/sdk/build"
		export default () => {
			for (const args of [[], [null], [{path: "."}], [".", "src"], [""], ["/src"], ["src/.."],
				["a//b"], ["a\\b"], ["a\0b"], ["C:src"], ["\ud800"]]) {
				try { capture(...args) } catch (e) {
					if (e instanceof TypeError && e.message.includes("snapshot") && e.message.includes("path")) continue
					throw e
				}
				throw Error("accepted " + JSON.stringify(args))
			}
			return all([capture("."), capture("apps/🌱")])
		}
	`)
	out, err := p.Run(t.Context(), nil, engine.Registry{
		"snapshot": engine.Step(func(_ context.Context, path string) (map[string]string, error) {
			return map[string]string{"digest": path}, nil
		}),
	})
	if err != nil || string(out) != `[{"digest":"."},{"digest":"apps/🌱"}]` {
		t.Fatalf("snapshot inputs: %s, %v", out, err)
	}
}

func TestImmediateStepRejectionOrder(t *testing.T) {
	p := compile(t, `
		import { pipeline, step } from "@nebula/sdk"
		const configured = step("configured", {})
		const plain = step("plain")
		export default pipeline("main", async () => {
			const seen = []
			const watch = task => task.then(null, error => seen.push(error.message))
			await Promise.all([watch(configured(undefined)), watch(plain(undefined))])
			return seen
		})
	`)
	out, err := p.Run(t.Context(), nil, nil)
	if err != nil || string(out) != `["configured: expected a JSON input","plain: expected a JSON input"]` {
		t.Fatalf("rejections: %s, %v", out, err)
	}
}

func TestPositionalDependencies(t *testing.T) {
	p := compile(t, `
		import { pipeline, step } from "@nebula/sdk"
		const files = step<string[], string[]>("files")
		const mode = step<() => string>("mode")
		const compile = step<(sources: string[], mode: string) => string>("compile")
		const verify = pipeline("verify", (binary: string, label: string, mode: string) =>
			[binary, label, mode])
		export default pipeline("main", (input: string[]) => {
			const shared = mode()
			return verify(compile(files(input), shared), "ok", shared)
		})
	`)
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprintf("failure=%t", fail), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			store, err := history.Open(ctx, filepath.Join(t.TempDir(), "runs.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			var modes, compiles atomic.Int32
			started := make(chan struct{})
			run := engine.Run{ID: "test", History: store, Parallelism: 2, Steps: engine.Registry{
				"files": engine.Step(func(ctx context.Context, files []string) ([]string, error) {
					select {
					case <-started:
						return files, nil
					case <-ctx.Done():
						return nil, ctx.Err()
					}
				}),
				"mode": engine.Step(func(_ context.Context, input any) (string, error) {
					if modes.Add(1) == 1 {
						close(started)
					}
					if input != nil {
						return "", fmt.Errorf("expected null, got %v", input)
					}
					if fail {
						return "", errors.New("bad mode")
					}
					return "debug", nil
				}),
				"compile": engine.Step2(func(_ context.Context, files []string, mode string) (string, error) {
					compiles.Add(1)
					return strings.Join(files, ",") + ":" + mode, nil
				}),
			}}
			for range 2 {
				output, err := p.Execute(ctx, json.RawMessage(`["a","b"]`), run)
				if fail {
					if err == nil || !strings.Contains(err.Error(), "bad mode") || compiles.Load() != 0 {
						t.Fatalf("failed dependency: %v, compiles=%d", err, compiles.Load())
					}
				} else if err != nil || string(output) != `["a,b:debug","ok","debug"]` || compiles.Load() != 1 {
					t.Fatalf("output=%s, compiles=%d, err=%v", output, compiles.Load(), err)
				}
				run.Resume, run.Steps = true, nil
			}
			trace := inspect(t, store, run.ID)
			if modes.Load() != 1 || len(trace.Nodes) != 5 ||
				!slices.Equal(trace.Nodes[3].Data, []engine.ID{2, 3}) ||
				!slices.Equal(trace.Nodes[4].Data, []engine.ID{4, 3}) {
				t.Fatalf("expected one shared mode: %+v", trace.Nodes)
			}
			if fail && (trace.Nodes[3].Status != "blocked" || trace.Nodes[4].Status != "blocked") {
				t.Fatalf("expected blocked consumers: %+v", trace.Nodes)
			}
		})
	}
}
