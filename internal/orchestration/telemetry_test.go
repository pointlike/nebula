package orchestration_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"nebula/internal/engine"
	"nebula/internal/history"
	"nebula/internal/orchestration"
)

// Existing publications pin both bundles, including namespace exports and
// even esbuild's spelling of locals. Only an explicit import opts into telemetry.
func TestPreTelemetryBundleDigests(t *testing.T) {
	files := fstest.MapFS{
		"nebula.ts": {Data: []byte(`import { project } from "@nebula/sdk/project"
			import job from "./job.ts"
			export default project({name:"old", pipelines:{job}})`)},
		"job.ts": {Data: []byte(`import * as sdk from "@nebula/sdk"
			export default sdk.pipeline("job", () => {
				const counter = Object.keys(sdk)
				return [counter, typeof globalThis.__nebulaObserve]
			})`)},
	}
	project, _, err := orchestration.CaptureProject(t.Context(), files)
	if err != nil {
		t.Fatal(err)
	}
	entry, err := project.CaptureEntry("job.ts")
	if err != nil {
		t.Fatal(err)
	}
	project.Digest = "4546ecea43531049110d2a906c7ea0319cb968f1b1ad16712fcee847fa6c5e0b"
	if _, err := project.PinProject(t.Context()); err != nil {
		t.Fatalf("pre-telemetry project: %v", err)
	}
	entry.Digest = "e7649642281dbc88584802bf24f9f60bfd957008ce1a48d9987bf6666a10c904"
	entry.Input, entry.Timeout = "null", time.Minute
	p, err := entry.Compile()
	if err != nil {
		t.Fatalf("pre-telemetry pipeline: %v", err)
	}
	out, err := p.Run(t.Context(), nil, nil)
	if err != nil || !strings.HasSuffix(string(out), `,"undefined"]`) {
		t.Fatalf("unexpected runtime: %s, %v", out, err)
	}
}

func TestTelemetryProject(t *testing.T) {
	ctx := t.Context()
	project, def, err := orchestration.CaptureProject(ctx, os.DirFS("../../examples/telemetry"))
	if err != nil || len(def.Pipelines) != 1 || def.Pipelines[0].Key != "budget" {
		t.Fatalf("capture: %+v, %v", def, err)
	}
	entry, err := project.CaptureEntry(def.Pipelines[0].Entry)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := entry.Pin(ctx); err != nil {
		t.Fatal(err)
	}
	entry.Input, entry.Timeout = `{}`, time.Minute
	program, err := entry.Compile()
	if err != nil {
		t.Fatal(err)
	}
	store, err := history.Open(ctx, filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	run := engine.Run{ID: "budget", History: store, Private: true}
	for range 2 {
		out, err := program.Execute(ctx, json.RawMessage(entry.Input), run)
		if err != nil || string(out) != `{"target":"web","result":"within","remaining":128}` {
			t.Fatalf("budget: %s, %v", out, err)
		}
		run.Resume = true
	}
	events, err := store.Load(ctx, run.ID)
	if err != nil || len(events) != 2 || events[1].Kind != engine.Finished || len(events[1].Invocations) != 1 || len(events[1].Attempts) != 0 {
		t.Fatalf("expected one pipeline, no physical attempts: %+v, %v", events, err)
	}
	want := []engine.ObservationRecord{
		{Kind: "counter", Name: "bundle.checks", Description: "Bundle size checks", Value: 1, Labels: map[string]string{"target": "web", "result": "within"}},
		{Kind: "histogram", Name: "bundle.size_kib", Value: 384, Labels: map[string]string{"target": "web"}},
		{Kind: "gauge", Name: "bundle.headroom_kib", Value: 128, Labels: map[string]string{"target": "web"}},
		{Kind: "log", Level: "info", Message: "Bundle fits budget", Fields: json.RawMessage(`{"limitKiB":512,"sizeKiB":384,"target":"web"}`)},
	}
	if !reflect.DeepEqual(events[1].Observations, want) {
		t.Fatalf("public telemetry: %+v", events[1].Observations)
	}
}

func TestTelemetryTurnsAndReplay(t *testing.T) {
	p := compile(t, `
		import { pipeline, sleep, step } from "@nebula/sdk"
		import { counter, gauge, log } from "@nebula/sdk/telemetry"
		const started = counter("started").inc()
		if ("__nebulaObserve" in globalThis) throw Error("hook exposed during discovery")
		export default pipeline("report", async () => {
			log.warn("unused")
			counter("unused").add(-1)
			await Promise.all([started, started])
			const n = await step("read")()
			await log.info("Read", {n, cached:true, ref:"<tag>&", reason:null})
			await Promise.all([sleep(0).then(() => gauge("active").set(n)), sleep(0)])
			await started
			await log.debug("done")
			return n
		})`)
	ctx := t.Context()
	store, err := history.Open(ctx, filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	run := engine.Run{ID: "job", History: store, Steps: engine.Registry{
		"read": engine.Step(func(context.Context, any) (int, error) { return 0, nil }),
	}}
	for range 2 {
		out, err := p.Execute(ctx, nil, run)
		if err != nil || string(out) != "0" {
			t.Fatalf("execution: %s, %v", out, err)
		}
		run.Resume, run.Steps = true, nil
	}
	events, err := store.Load(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	trace, err := engine.Inspect(events)
	if err != nil || len(trace.Nodes) != 4 || trace.Nodes[1].Attempts != 1 {
		t.Fatalf("unexpected work: %+v, %v", trace, err)
	}
	var turns []string
	for _, e := range events {
		for _, o := range e.Observations {
			turns = append(turns, e.Kind+":"+o.Kind+":"+o.Name+o.Message)
		}
		if e.Kind == engine.Advanced && (len(e.Invocations) != 0 || len(e.Settled) != 0 || len(e.Attempts) != 0) {
			t.Fatal("expected a telemetry-only turn")
		}
	}
	if got := strings.Join(turns, ","); got != "dispatched:counter:started,dispatched:log:Read,advanced:gauge:active,finished:log:done" {
		t.Fatalf("observations duplicated, lost or misbatched: %s", got)
	}
	// A mismatched observation in the recorded prefix is divergence,
	// not permission to append a second sample.
	run.ID = "changed"
	events[1].Observations[0].Value++
	for i, event := range events {
		if err := store.Append(ctx, run.ID, i, event); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := p.Execute(ctx, nil, run); !errors.Is(err, engine.ErrDiverged) {
		t.Fatalf("replayed altered telemetry: %v", err)
	}
}

func TestTelemetryBridgeLimits(t *testing.T) {
	p := compile(t, `
		import { gauge } from "@nebula/sdk/telemetry"
		export default async raw => {
			if (raw) return globalThis.__nebulaObserve(raw)
			const metric = gauge("active", {labels:["target"]})
			for (let i = 0; i < 256; i++) await metric.set(i, {target:String(i)})
			await metric.set(0, {target:"0"})
			await metric.set(0, {target:"next"})
		}`)
	for _, raw := range []string{
		`{"kind":"gauge","name":"wrong name","value":2}`,
		`{"kind":"gauge","name":"size","value":null}`,
		`{"kind":"counter","name":"count","value":-1}`,
		`{"kind":"counter","name":"count","value":1,"labels":{"bad name":"a"}}`,
		`{"kind":"log","level":"info","message":"hi","fields":{"bad":[]}}`,
		`{"kind":"log","level":"fatal","message":"hi"}`,
		`{"kind":"log","level":"info","message":"` + strings.Repeat("x", 8192) + `"}`,
	} {
		input, _ := json.Marshal(raw)
		if _, err := p.Run(t.Context(), input, nil); err == nil {
			t.Errorf("accepted invalid direct telemetry (%d bytes)", len(raw))
		}
	}
	if _, err := p.Run(t.Context(), nil, nil); err == nil || !strings.Contains(err.Error(), "series limit") {
		t.Fatalf("metric cardinality: %v", err)
	}
}
