package orchestration_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"nebula/internal/engine"
	"nebula/internal/history"
)

func TestLocalChildren(t *testing.T) {
	p := compile(t, `
		import { pipeline, child, all, step } from "@nebula/sdk"
		let counter = 0
		const leaf = pipeline("same", (a, b) => [++counter, a, b])
		const sub = pipeline("same", async x => [++counter, await child(leaf, x, [2])])
		const bad = pipeline("bad", () => { throw Error("expected rejection") })
		export default pipeline("main", async () => {
			child(bad)
			const x = child(sub, step("once")())
			const results = await all([x, x, leaf("inline", 3)])
			try { await child(bad) } catch (e) {
				return [results, counter, String(e)]
			}
			throw Error("child did not reject")
		})
	`)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var calls atomic.Int32
	steps := engine.Registry{"once": engine.Step(func(context.Context, any) (string, error) {
		calls.Add(1)
		return "a", nil
	})}
	const want = `[[[1,[1,"a",[2]]],[1,[1,"a",[2]]],[1,"inline",3]],1,"Error: bad: pipeline failed: Error: expected rejection"]`
	if out, err := p.Run(ctx, nil, steps); err != nil || string(out) != want || calls.Load() != 1 {
		t.Fatalf("anonymous: output %s, error %v, calls %d", out, err, calls.Load())
	}
	store := signalStore(t)
	run := engine.Run{ID: "tree", History: store, Steps: steps, Parallelism: 1}
	for range 2 {
		out, err := p.Execute(ctx, nil, run)
		if err != nil || string(out) != want || calls.Load() != 2 {
			t.Fatalf("named: output %s, error %v, calls %d", out, err, calls.Load())
		}
		run.Resume, run.Steps = true, nil
		run.Children = func(context.Context, []engine.ChildRequest) ([]engine.Result, error) {
			t.Fatal("child supervisor called during completed replay")
			return nil, nil
		}
	}
	if runs, err := store.List(ctx); err != nil || len(runs) != 4 {
		t.Fatalf("expected root, sub, leaf and failed child, got %v, %v", runs, err)
	}
}

func TestChildTargetsAreSealedBeforeExecution(t *testing.T) {
	p := compile(t, `
		import { pipeline, child, input } from "@nebula/sdk"
		const target = pipeline("job", ({name}) => name, { inputs: { name: input.string({default: "default"}) } })
		const task = child(target)
		export default pipeline("main", async () => {
			try { await child(pipeline("job", () => "dynamic")) }
			catch (error) { return [String(error), await task, await child(target, {name:"explicit"})] }
			throw Error("accepted a dynamic declaration")
		})
	`)
	out, err := p.Run(t.Context(), nil, nil)
	if err != nil || string(out) != `["TypeError: child() requires a module-level pipeline","default","explicit"]` {
		t.Fatalf("child declarations: %s, %v", out, err)
	}
}

func TestLocalChildDeliveryNeedsNoClockTick(t *testing.T) {
	p := compile(t, `
		import { pipeline, child, all, step } from "@nebula/sdk"
		const leaf = pipeline("leaf", x => x + 1)
		const options = { resources: { cpu: 0.25 } }
		const branch = pipeline("branch", async () => step("release", options)(await child(leaf, 1)))
		export default pipeline("main", () => all([step("wait", options)(), child(branch)]))
	`)
	synctest.Test(t, func(t *testing.T) {
		// Exercise both a child-only wait and a parent with a worker in flight.
		ctx, cancel := context.WithTimeout(t.Context(), time.Millisecond)
		defer cancel()
		release := make(chan struct{})
		start := time.Now()
		out, err := p.Run(ctx, nil, engine.Registry{
			"wait": engine.Step(func(ctx context.Context, _ any) (int, error) {
				select {
				case <-release:
					return 1, nil
				case <-ctx.Done():
					return 0, ctx.Err()
				}
			}),
			"release": engine.Step(func(_ context.Context, x int) (int, error) {
				close(release)
				return x, nil
			}),
		})
		if err != nil || string(out) != "[1,2]" || time.Since(start) != 0 {
			t.Fatalf("delivery after %s: %s %v", time.Since(start), out, err)
		}
	})
}

func TestLocalChildDoesNotBlockTimers(t *testing.T) {
	p := compile(t, `
		import { pipeline, child, all, sleep, step } from "@nebula/sdk"
		const options = { resources: { cpu: 0.25 } }
		const slow = pipeline("slow", () => step("wait", options)())
		const fast = pipeline("fast", async () => {
			await sleep(40)
			return step("release", options)()
		})
		export default pipeline("parent", inChild => all([child(slow), inChild ? child(fast) : fast()]))
	`)
	for _, inChild := range []string{"false", "true"} {
		t.Run("inChild="+inChild, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			started, release := make(chan struct{}), make(chan struct{})
			run := engine.Run{ID: "tree", History: signalStore(t), Parallelism: 2, Steps: engine.Registry{
				"wait": engine.Step(func(ctx context.Context, _ any) (int, error) {
					close(started)
					select {
					case <-release:
						return 1, nil
					case <-ctx.Done():
						return 0, ctx.Err()
					}
				}),
				"release": engine.Step(func(ctx context.Context, _ any) (int, error) {
					select {
					case <-started:
						close(release)
						return 2, nil
					case <-ctx.Done():
						return 0, ctx.Err()
					}
				}),
			}}
			if out, err := p.Execute(ctx, json.RawMessage(inChild), run); err != nil || string(out) != "[1,2]" {
				t.Fatalf("timer stalled: %s, %v", out, err)
			}
		})
	}
}

// A manual run holds the root lock, so even a separate serve process cannot
// deliver this receipt until the foreground owner checks the sleeping branch.
func TestLocalSignalWakesGrandchildWhileSiblingRuns(t *testing.T) {
	p := compile(t, `
		import { pipeline, child, all, step } from "@nebula/sdk"
		import { signal } from "@nebula/sdk/events"
		const ready = signal("ready", x => x)
		const options = { resources: { cpu: 0.25 } }
		const slow = pipeline("slow", () => step("wait", options)())
		const leaf = pipeline("leaf", async () => {
			await ready({ key: "key", timeout: "1h" })
			return step("release", options)()
		})
		const middle = pipeline("middle", () => child(leaf))
		export default pipeline("parent", () => all([child(slow), child(middle)]))
	`)
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		store := signalStore(t)
		release := make(chan struct{})
		run := engine.Run{ID: "tree", History: store, Parallelism: 2, Steps: engine.Registry{
			"wait": engine.Step(func(ctx context.Context, _ any) (int, error) {
				select {
				case <-release:
					return 1, nil
				case <-ctx.Done():
					return 0, ctx.Err()
				}
			}),
			"release": engine.Step(func(context.Context, any) (int, error) {
				close(release)
				return 2, nil
			}),
		}}
		go func() {
			time.Sleep(time.Second)
			id := engine.ChildID(engine.ChildID("tree", 3), 2)
			if _, err := store.SendSignal(ctx, history.Signal{Run: id, Name: "ready", Key: "key", ID: "receipt", Data: []byte("1")}); err != nil {
				t.Error(err)
			}
		}()
		if out, err := p.Execute(ctx, nil, run); err != nil || string(out) != "[1,2]" {
			t.Fatalf("signal stalled: %s, %v", out, err)
		}
	})
}

func TestLocalChildrenShareHandlerCapacity(t *testing.T) {
	p := compile(t, `
		import { pipeline, step, child, all } from "@nebula/sdk"
		const resources = { cpu: 0.25 }
		const write = step("write", {resources, concurrency: {group: "one", limit: 1}})
		const work = step("work", {resources})
		const branch = pipeline("branch", n => all([write(n), work(n)]))
		export default pipeline("parent", () => all([
			child(branch, 1), child(branch, 2), write(3), work(4)
		]))
	`)
	for _, name := range []string{"anonymous", "named", "serial"} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				run := engine.Run{Parallelism: 2}
				if name != "anonymous" {
					run.ID, run.History = "root", signalStore(t)
				}
				if name == "serial" {
					run.Parallelism = 1
				}
				var active, writes atomic.Int32
				var full atomic.Bool
				work := func(ctx context.Context, n int) (int, error) {
					if (engine.IdempotencyKey(ctx) == "") != (name == "anonymous") {
						t.Error("scheduler session changed the handler's run identity")
					}
					got := int(active.Add(1))
					defer active.Add(-1)
					if got > run.Parallelism {
						t.Error("exceeded --jobs")
					}
					if got == run.Parallelism {
						full.Store(true)
					}
					// All runnable siblings get a chance before this returns.
					time.Sleep(time.Second)
					return n, nil
				}
				run.Steps = engine.Registry{
					"work": engine.Step(work),
					"write": engine.Step(func(ctx context.Context, n int) (int, error) {
						if writes.Add(1) != 1 {
							t.Error("overlapping writes in one concurrency group")
						}
						defer writes.Add(-1)
						return work(ctx, n)
					}),
				}
				out, err := p.Execute(t.Context(), nil, run)
				if err != nil || string(out) != `[[1,1],[2,2],3,4]` || !full.Load() {
					t.Fatalf("output %s, error %v, filled available slots: %v", out, err, full.Load())
				}
			})
		})
	}
}

type interruptChild struct {
	*history.SQLite
	at string
}

func (s interruptChild) Append(ctx context.Context, id string, version int, e engine.Event) error {
	if e.Kind == s.at && (engine.IsChildID(id) || e.Kind == engine.ChildCompleted) {
		return errors.New("interrupted write")
	}
	return s.SQLite.Append(ctx, id, version, e)
}

func TestLocalChildRecovery(t *testing.T) {
	p := compile(t, `
		import { pipeline, child, step } from "@nebula/sdk"
		const effect = pipeline("effect", () => step("write")())
		export default pipeline("root", async () => {
			try { return await child(effect) }
			catch { return "caught" }
		})
	`)
	for _, at := range []string{engine.Started, engine.Completed, engine.ChildCompleted} {
		t.Run(at, func(t *testing.T) {
			ctx := t.Context()
			store := signalStore(t)
			var calls atomic.Int32
			run := engine.Run{ID: "root", History: interruptChild{store, at}, Steps: engine.Registry{
				"write": engine.Step(func(context.Context, any) (int32, error) { return calls.Add(1), nil }),
			}}
			if out, err := p.Execute(ctx, nil, run); err == nil || !strings.Contains(err.Error(), "interrupted write") {
				t.Fatalf("interruption became output %s, err %v", out, err)
			}
			run.Resume, run.History = true, store
			out, err := p.Execute(ctx, nil, run)
			if at == engine.Completed {
				if !errors.Is(err, engine.ErrIndeterminate) {
					t.Fatalf("unknown child outcome became output %s, error %v", out, err)
				}
			} else if err != nil || string(out) != "1" {
				t.Fatalf("safe recovery: output %s, error %v", out, err)
			}
			if calls.Load() != 1 {
				t.Fatalf("ran the effect %d times", calls.Load())
			}
		})
	}
}

func TestLocalChildContextAndDepth(t *testing.T) {
	p := compile(t, `
		import {pipeline, child, step} from "@nebula/sdk"
		const leaf = pipeline("leaf", () => step("block")())
		const middle = pipeline("middle", () => child(leaf))
		export default pipeline("main", () => child(middle))
	`)
	for _, name := range []string{"anonymous", "named"} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var stopped atomic.Bool
			run := engine.Run{Parallelism: 1, Steps: engine.Registry{
				"block": engine.Step(func(ctx context.Context, _ any) (any, error) {
					cancel()
					<-ctx.Done()
					stopped.Store(true)
					return nil, ctx.Err()
				}),
			}}
			if name == "named" {
				run.ID, run.History = "root", signalStore(t)
			}
			if _, err := p.Execute(ctx, nil, run); !errors.Is(err, context.Canceled) || !stopped.Load() {
				t.Fatalf("child did not stop on cancellation: %v", err)
			}
			if run.History != nil {
				middle := engine.ChildID(run.ID, 2)
				for _, id := range []string{run.ID, middle, engine.ChildID(middle, 2)} {
					events, err := run.History.Load(t.Context(), id)
					if err != nil || len(events) == 0 || events[len(events)-1].Kind != engine.Canceled {
						t.Fatalf("cancellation not durable for %s: %v, %v", id, events, err)
					}
				}
			}
		})
	}
	run := engine.Run{ChildDepth: engine.MaxChildDepth}
	if _, err := p.Execute(t.Context(), json.RawMessage(`{"target":2,"args":[]}`), run); err == nil || !strings.Contains(err.Error(), "depth") {
		t.Fatalf("child depth limit: %v", err)
	}
}
