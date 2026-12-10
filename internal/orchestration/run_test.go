package orchestration_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"nebula/internal/engine"
	"nebula/internal/orchestration"
)

func compile(t *testing.T, src string) *orchestration.Program {
	t.Helper()
	p, err := orchestration.Compile("test.ts", src)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestRelease(t *testing.T) {
	p := compile(t, `
		import { pipeline, step, all } from "@nebula/sdk"
		const build = step<string, string>("build")
		const unit = step<string>("unit")
		const integration = step<string>("integration")
		const publish = step<string, string>("publish")
		const verify = pipeline("verify", async (commit: string) => {
			const image = build(commit)
			await all([unit(image), integration(image)])
			return await image
		})
		export default pipeline("release", async (commit: string) => {
			publish("unused")
			return publish(verify(commit))
		})
	`)
	for _, fail := range []bool{false, true} {
		name := "succeeds"
		if fail {
			name = "both checks fail"
		}
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			var builds, published, checked atomic.Int32
			// Neither check can finish until the other starts.
			barrier := make(chan struct{})
			check := engine.Step(func(ctx context.Context, image string) (any, error) {
				if image != "image:abc" {
					return nil, errors.New("wrong image")
				}
				if checked.Add(1) == 2 {
					close(barrier)
				}
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-barrier:
				}
				if fail {
					return nil, errors.New("failed")
				}
				return nil, nil
			})
			output, err := p.Run(ctx, json.RawMessage(`"abc"`), engine.Registry{
				"build": engine.Step(func(_ context.Context, commit string) (string, error) {
					builds.Add(1)
					return "image:" + commit, nil
				}),
				"unit": check, "integration": check,
				"publish": engine.Step(func(_ context.Context, image string) (string, error) {
					published.Add(1)
					return image, nil
				}),
			})
			if fail {
				if err == nil || !strings.Contains(err.Error(), "unit: failed") || !strings.Contains(err.Error(), "integration: failed") || published.Load() != 0 {
					t.Fatalf("error = %v, publishes = %d", err, published.Load())
				}
			} else if err != nil || string(output) != `"image:abc"` || published.Load() != 1 {
				t.Fatalf("output = %s, error = %v, publishes = %d", output, err, published.Load())
			}
			if builds.Load() != 1 || checked.Load() != 2 {
				t.Fatalf("builds = %d, checks = %d", builds.Load(), checked.Load())
			}
		})
	}
}

func TestRestrictedImports(t *testing.T) {
	for _, specifier := range []string{"@nebula/sdk/testing", "node:async_hooks", "node:fs", "node:child_process", "some-package", "./local.js"} {
		_, err := orchestration.Compile("test.js", `import "`+specifier+`"; export default () => 1`)
		if err == nil || !strings.Contains(err.Error(), specifier) {
			t.Errorf("import %q: %v", specifier, err)
		}
	}
}

func TestIsolatedRuns(t *testing.T) {
	p := compile(t, `
		let calls = 0
		export default () => {
			const absent = ["process", "require", "fetch", "setTimeout", "Date"]
			if (absent.some(key => typeof globalThis[key] !== "undefined") || Math.random)
				throw Error("ambient capabilities")
			return ++calls
		}
	`)
	for range 2 {
		output, err := p.Run(t.Context(), json.RawMessage(`null`), nil)
		if err != nil || string(output) != "1" {
			t.Fatalf("output = %s, error = %v", output, err)
		}
	}
}

func TestMissingGrantRejectsBatchBeforeEffects(t *testing.T) {
	p := compile(t, `
		import { all, step } from "@nebula/sdk"
		export default () => all([step("allowed")(), step("absent")()])
	`)
	var calls atomic.Int32
	_, err := p.Run(t.Context(), json.RawMessage("null"), engine.Registry{
		"allowed": engine.Step(func(context.Context, any) (any, error) {
			calls.Add(1)
			return nil, nil
		}),
	})
	if err == nil || !strings.Contains(err.Error(), "absent") || calls.Load() != 0 {
		t.Fatalf("error = %v, calls = %d", err, calls.Load())
	}
}

func TestUnjoinedRequestDoesNotStart(t *testing.T) {
	p := compile(t, `
		import { step } from "@nebula/sdk"
		export default () => {
			void Promise.resolve(step("orphan")())
			return "done"
		}
	`)
	_, err := p.Run(t.Context(), json.RawMessage("null"), engine.Registry{
		"orphan": engine.Step(func(context.Context, any) (any, error) {
			t.Error("unjoined step ran")
			return nil, nil
		}),
	})
	if err == nil || !strings.Contains(err.Error(), "unjoined work") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestStalledPromise(t *testing.T) {
	p := compile(t, `export default () => new Promise(() => {})`)
	_, err := p.Run(t.Context(), json.RawMessage("null"), nil)
	if err == nil || !strings.Contains(err.Error(), "stalled") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestPipelineCanRecoverFromAStepFailure(t *testing.T) {
	p := compile(t, `
		import { pipeline, step } from "@nebula/sdk"
		const lookup = step<void, string>("lookup")
		const fallback = step<string, string>("fallback")
		export default pipeline("recover", async () => {
			try {
				return await lookup()
			} catch (error) {
				if (!(error instanceof Error)) throw error
				return fallback(error.message)
			}
		})
	`)
	output, err := p.Run(t.Context(), json.RawMessage("null"), engine.Registry{
		"lookup": engine.Step(func(context.Context, any) (string, error) {
			return "", errors.New("offline")
		}),
		"fallback": engine.Step(func(_ context.Context, reason string) (string, error) {
			return reason, nil
		}),
	})
	if err != nil || string(output) != `"lookup: offline"` {
		t.Fatalf("output = %s, error = %v", output, err)
	}
}

func TestUnprintableRejection(t *testing.T) {
	p := compile(t, `export default () => { throw Object.create(null) }`)
	_, err := p.Run(t.Context(), json.RawMessage("null"), nil)
	if err == nil || !strings.Contains(err.Error(), "unprintable rejection") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestInterruptJavaScript(t *testing.T) {
	p := compile(t, `export default () => { for (;;) {} }`)
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	_, err := p.Run(ctx, json.RawMessage("null"), nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("unexpected error: %v", err)
	}
}
