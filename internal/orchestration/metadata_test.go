package orchestration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"nebula/internal/engine"
)

func TestSchedulingSDKReplay(t *testing.T) {
	p, err := Compile("scheduled.ts", `import * as sdk from "@nebula/sdk"
		export default sdk.pipeline("job", () => Object.keys(sdk), {priority:"high"})`)
	if err != nil {
		t.Fatal(err)
	}
	const recorded = "a6cce3b80a4753d545b7abe5d0407bcebb3225d3bd8445a10b8ab40aee841d60"
	h := loadedHistory{events: []engine.Event{{Kind: engine.Started, Definition: currentVersion + ":" + recorded + ":"}}}
	if got := fmt.Sprintf("%x", h.compatibleBuild(p).digest); got != recorded {
		t.Fatalf("scheduling fingerprint changed: %s", got)
	}
	// A persisted pin must also select the exact old SDK before any run
	// history exists. New publications require the current SDK.
	s := p.snapshot()
	s.Digest, s.Input, s.Timeout = recorded, "null", time.Minute
	old, err := s.Compile()
	if err != nil || fmt.Sprintf("%x", old.digest) != recorded {
		t.Fatalf("saved revision: %v", err)
	}
	if _, err := s.Describe(t.Context()); err == nil {
		t.Fatal("published outdated metadata")
	}
}

func TestDiscoverAndValidateInputs(t *testing.T) {
	s := Snapshot{Entry: "main.ts", Sources: map[string]string{
		"main.ts": `export { job as default } from "./job.ts"`,
		"job.ts": `
			import { input, pipeline, step } from "@nebula/sdk"
			if (["process","fetch","Date","__nebulaScope","__nebulaRequest"].some(key => key in globalThis))
				throw Error("unexpected host capability")
			export const job = pipeline("plan", params => step("plan")(params), {
				title: "Plan", description: "Estimate cost", queue: "test", priority: "low",
				concurrency: {group: params => params.revision.toUpperCase()},
				inputs: {
					revision: input.string({description:"Git ref",default:"main"}),
					arch: input.enum(["arm64","x86_64"]),
					debug: input.boolean({default:false}),
					count: input.number({default:0,min:0,max:10}),
					label: input.string({optional:true}),
				}
			})
			const other = pipeline("other", () => { throw Error("not the entry") })`,
	}}
	m, err := s.Pin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Digest) != 64 || m.Name != "plan" || m.Title != "Plan" || m.Description != "Estimate cost" ||
		m.Queue != "test" || m.Priority != "low" || m.Inputs["revision"].Description != "Git ref" {
		t.Fatalf("unexpected metadata: %+v, digest: %s", m, s.Digest)
	}
	// Validation must also work from the persisted descriptor alone.
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	var persisted Metadata
	if err := json.Unmarshal(data, &persisted); err != nil {
		t.Fatal(err)
	}
	const input = `{"arch":"arm64"}`
	out, err := persisted.Validate(json.RawMessage(input))
	if err != nil || string(out) != `{"arch":"arm64","count":0,"debug":false,"revision":"main"}` {
		t.Fatalf("unexpected validated input: %s, %v", out, err)
	}
	s.Input, s.Timeout = input, time.Second
	p, err := s.Compile()
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	run := engine.Run{
		ApplyPolicy: func(raw string) error {
			if !strings.Contains(raw, `"group":"MAIN"`) {
				t.Fatalf("policy did not see defaults: %s", raw)
			}
			return nil
		},
		Steps: engine.Registry{"plan": engine.Step(func(_ context.Context, data map[string]any) (map[string]any, error) {
			calls++
			return data, nil
		})},
	}
	got, err := p.Execute(t.Context(), json.RawMessage(input), run)
	if err != nil || string(got) != string(out) || calls != 1 {
		t.Fatalf("runtime disagrees with descriptor: %s, %v, %d calls", got, err, calls)
	}
	for _, invalid := range []string{
		`null`, `false`, `[]`, `{}`, `{"arch":"bad"}`, `{"arch":"arm64","count":-1}`,
		`{"arch":"arm64","count":11}`, `{"arch":"arm64","count":"1"}`, `{"arch":"arm64","debug":1}`,
		`{"arch":"arm64","revision":null}`, `{"arch":"arm64","label":{}}`, `{"arch":"arm64","unknown":true}`,
		`{"arch":"arm64","__proto__":{}}`, `{"arch":"arm64","constructor":false}`,
	} {
		if _, err := persisted.Validate(json.RawMessage(invalid)); err == nil {
			t.Errorf("server accepted %s", invalid)
		}
		if _, err := p.Run(t.Context(), json.RawMessage(invalid), run.Steps); err == nil || calls != 1 {
			t.Errorf("runtime accepted %s", invalid)
		}
	}
}

func TestMetadataSchemaPresenceAndRawFallback(t *testing.T) {
	for _, tc := range []struct {
		source, name string
		typed        bool
	}{
		{`export default () => { throw Error("called body") }`, "entry", false},
		{`export default pipeline("plain", () => { throw Error("called body") })`, "plain", false},
		{`export default pipeline("empty", () => { throw Error("called body") }, {
			inputs:{},concurrency:{group:()=>{throw Error("called selector")}}
		})`, "empty", true},
	} {
		s := Snapshot{Entry: "entry.ts", Sources: map[string]string{
			"entry.ts": `import {pipeline} from "@nebula/sdk";` + tc.source,
		}}
		m, err := s.Describe(t.Context())
		if err != nil || m.Name != tc.name || (m.Inputs != nil) != tc.typed {
			t.Fatalf("%s: %+v, %v", tc.name, m, err)
		}
		metadata, err := json.Marshal(m)
		if err != nil || strings.Contains(string(metadata), `"inputs":{}`) != tc.typed {
			t.Fatalf("wrong schema: %s, %v", metadata, err)
		}
		got, err := m.Validate(nil)
		if err != nil || (tc.typed && string(got) != "{}") || (!tc.typed && string(got) != "null") {
			t.Fatalf("missing input: %s, %v", got, err)
		}
		const raw = ` [100.0,"two"] `
		got, err = m.Validate(json.RawMessage(raw))
		if (tc.typed && err == nil) || (!tc.typed && (err != nil || string(got) != raw)) {
			t.Fatalf("raw input: %s, %v", got, err)
		}
		if _, err := m.Validate(json.RawMessage(`broken`)); err == nil {
			t.Fatal("invalid JSON accepted")
		}
	}
}

func TestDiscoveryIsBounded(t *testing.T) {
	for _, source := range []string{
		`while(true) {}; export default () => 1`,
		`throw {toString(){for(;;){}}}; export default () => 1`,
	} {
		s := Snapshot{Entry: "job.js", Sources: map[string]string{"job.js": source}}
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		_, err := s.Describe(ctx)
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected deadline for %s, got %v", source, err)
		}
		if _, err := s.Describe(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("discovery ignored expired context: %v", err)
		}
	}
}

func TestInvalidDefinitions(t *testing.T) {
	for _, options := range []string{
		`{title:5}`, `{priority:"fast"}`, `{inputs:null}`, `{inputs:[]}`, `{inputs:{a:{type:"date"}}}`,
		`{inputs:{a:input.enum([])}}`, `{inputs:{a:input.enum(["a","a"])}}`,
		`{inputs:{a:input.enum(["a"],{default:"b"})}}`, `{inputs:{a:input.boolean({default:null})}}`,
		`{inputs:{a:input.number({default:Infinity})}}`, `{inputs:{a:input.number({min:1,default:0})}}`,
		`{inputs:{a:input.string({optional:"yes"})}}`, `{inputs:{a:input.string({defaut:"main"})}}`,
	} {
		s := Snapshot{Entry: "job.js", Sources: map[string]string{
			"job.js": `import {input,pipeline} from "@nebula/sdk"; export default pipeline("job", () => null, ` + options + `)`,
		}}
		if _, err := s.Pin(t.Context()); err == nil || s.Digest != "" {
			t.Errorf("accepted %s", options)
		}
	}
}

func TestPortableClosureIsExactAndPinned(t *testing.T) {
	s, err := CaptureFS(fstest.MapFS{
		"jobs/main.ts": {Data: []byte(`export { default } from "../job.js"`)},
		"job.js":       {Data: []byte(`export default () => 1`)},
		"other.js":     {Data: []byte(`unrelated`)},
	}, "jobs/main.ts")
	if err != nil || len(s.Sources) != 2 || s.Digest == "" {
		t.Fatalf("capture: %+v, %v", s, err)
	}
	if _, err := s.Describe(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*Snapshot){
		func(s *Snapshot) { s.Sources["job.js"] = `export default () => 2` },
		func(s *Snapshot) { s.Sources["other.js"] = "" },
		func(s *Snapshot) { delete(s.Sources, "job.js") },
		func(s *Snapshot) { delete(s.Sources, s.Entry) },
		func(s *Snapshot) { s.Entry = "../jobs/main.ts" },
		func(s *Snapshot) { s.Entry = "./jobs/main.ts" },
		func(s *Snapshot) { s.Digest = "stale" },
	} {
		bad := s
		bad.Sources = maps.Clone(s.Sources)
		change(&bad)
		if _, err := bad.Describe(t.Context()); err == nil {
			t.Errorf("discovered invalid definition %+v", bad)
		}
		bad.Input, bad.Timeout = "null", time.Second
		if _, err := bad.Compile(); err == nil {
			t.Errorf("compiled invalid definition %+v", bad)
		}
	}
}
