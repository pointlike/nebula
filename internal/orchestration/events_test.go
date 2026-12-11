package orchestration_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"nebula/internal/engine"
	"nebula/internal/history"
	"nebula/internal/orchestration"
)

func signalStore(t *testing.T) *history.SQLite {
	t.Helper()
	store, err := history.Open(t.Context(), filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	return store
}

func TestSignalWaitAndReplay(t *testing.T) {
	files := fstest.MapFS{
		"events.ts": {Data: []byte(`
			import { signal, run } from "@nebula/sdk/events"
			export { run }
			export let decodes = 0
			export const done = signal("tests.finished", raw => {
				decodes++
				if (typeof raw !== "number") throw Error("expected count")
				return raw + 1
			})`)},
		"job.ts": {Data: []byte(`
			import { all, pipeline, step } from "@nebula/sdk"
			import { done, run, decodes } from "./events.ts"
			if ("__nebulaRunID" in globalThis) throw Error("run exposed during discovery")
			const key = "😀".repeat(64)
			const wait = done({ key, timeout: "2h" })
			export default pipeline("job", async () => {
				if (!Object.isFrozen(run) || !Object.isFrozen(done)) throw Error("mutable identity")
				done({ key, timeout: 0 })
				await step("submit")([run.id, done.signalName, key])
				const [a, b, expired] = await all([wait, wait, done({ key:"expired", timeout:0 })])
				let failure
				try { await done({key:"invalid", timeout:"1h"}) } catch (error) { failure = String(error) }
				return [a, a === b && a === await wait, expired, failure, decodes]
			})`)},
	}
	ctx := t.Context()
	snapshot, err := orchestration.CaptureFS(files, "job.ts")
	if err != nil {
		t.Fatal(err)
	}
	if meta, err := snapshot.Pin(ctx); err != nil || meta.Name != "job" {
		t.Fatalf("discovery: %+v, %v", meta, err)
	}
	snapshot.Input, snapshot.Timeout = "null", time.Minute
	p, err := snapshot.Compile()
	if err != nil {
		t.Fatal(err)
	}
	store := signalStore(t)
	key := strings.Repeat("😀", 64)
	run := engine.Run{ID: "build-42", History: store, Steps: engine.Registry{
		"submit": engine.Step(func(_ context.Context, args [3]string) (any, error) {
			if args != [3]string{"build-42", "tests.finished", key} {
				return nil, errors.New("wrong correlation data")
			}
			return nil, nil
		}),
	}}
	var wait *engine.WaitingError
	if _, err := p.Execute(ctx, json.RawMessage(snapshot.Input), run); !errors.As(err, &wait) {
		t.Fatalf("expected suspension: %v", err)
	}
	prefix, err := store.InspectEvents(ctx, run.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	// A stale wake or changed definition must fail before module initialization.
	changed := compile(t, `throw Error("module ran"); export default () => null`)
	run.Resume, run.Steps, run.ExpectedVersion = true, nil, len(prefix)+1
	if _, err := changed.Execute(ctx, json.RawMessage(snapshot.Input), run); !errors.Is(err, engine.ErrConflict) {
		t.Fatalf("stale wake: %v", err)
	}
	run.ExpectedVersion = len(prefix)
	if _, err := changed.Execute(ctx, json.RawMessage(snapshot.Input), run); !errors.Is(err, engine.ErrDiverged) {
		t.Fatalf("changed program: %v", err)
	}
	// Deliver one receipt before its wait has even been demanded.
	for _, m := range []history.Signal{
		{Run: run.ID, Name: "tests.finished", Key: "invalid", ID: "first", Data: json.RawMessage(`null`)},
		{Run: run.ID, Name: "tests.finished", Key: key, ID: "second", Data: json.RawMessage(`41`)},
	} {
		if duplicate, err := store.SendSignal(ctx, m); err != nil || duplicate {
			t.Fatalf("delivery: duplicate=%t, %v", duplicate, err)
		}
	}
	// Wake through the store's signal reader, then replay without a wake claim.
	for range 2 {
		out, err := p.Execute(ctx, json.RawMessage(snapshot.Input), run)
		if err != nil || string(out) != `[{"status":"received","data":42},true,{"status":"timeout"},"Error: expected count",2]` {
			t.Fatalf("resume: %s, %v", out, err)
		}
		run.ExpectedVersion = 0
	}
	events, err := store.Load(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	run.ExpectedVersion = len(events)
	if _, err := changed.Execute(ctx, json.RawMessage(snapshot.Input), run); !errors.Is(err, engine.ErrConflict) {
		t.Fatalf("wake after completion: %v", err)
	}
	trace, err := engine.Inspect(events)
	if err != nil {
		t.Fatal(err)
	}
	var statuses []string
	for _, node := range trace.Nodes {
		if node.Kind != "signal" {
			continue
		}
		if node.Name != "tests.finished" || node.Handler != "" || node.Attempts != 0 {
			t.Fatalf("unexpected signal invocation: %+v", node)
		}
		if node.SignalKey == key && wait.WakeAt-node.StartedAt != (2*time.Hour).Microseconds() {
			t.Fatal("wrong timeout conversion")
		}
		statuses = append(statuses, node.SignalStatus)
	}
	if strings.Join(statuses, ",") != "received,timeout,received" {
		t.Fatalf("signal statuses: %v", statuses)
	}
}

func TestSignalValidationInVM(t *testing.T) {
	p := compile(t, `
		import { pipeline } from "@nebula/sdk"
		import { signal, run } from "@nebula/sdk/events"
		const done = signal("done", value => value)
		export default pipeline("job", () => {
			for (const invalid of [
				() => run.id,
				() => signal(".invalid", String),
				() => signal("missing"),
				() => done({key:"", timeout:0}),
				() => done({key:"bad\0key", timeout:0}),
				() => done({key:"😀".repeat(65), timeout:0}),
				() => done({key:"\ud800", timeout:0}),
				() => done({key:"x"}),
				() => done({key:"x", timeout:"36501d"}),
			]) {
				try { invalid() } catch { continue }
				throw Error("accepted " + invalid)
			}
			return "ok"
		})`)
	if out, err := p.Run(t.Context(), nil, nil); err != nil || string(out) != `"ok"` {
		t.Fatalf("accepted invalid values: %s, %v", out, err)
	}
}
