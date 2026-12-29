package orchestration

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"nebula/internal/engine"
)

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
		ApplyPolicy: func(policy engine.RunPolicy) error {
			if policy.Group != "MAIN" {
				t.Fatalf("policy did not see defaults: %+v", policy)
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

func TestDiscoveryRejectsMalformedQueueMetadata(t *testing.T) {
	var saved Metadata
	if err := json.Unmarshal([]byte(`{"name":"old","queue":"release/linux"}`), &saved); err != nil || saved.Queue != "release/linux" {
		t.Fatalf("cannot read older catalog metadata: %+v, %v", saved, err)
	}
	for _, queue := range []string{`"release/linux"`, `""`, `null`, `17`} {
		s := Snapshot{Entry: "main.js", Sources: map[string]string{"main.js": `
			const job = () => {}
			job.__nebulaMetadata = {name:"raw", queue:` + queue + `}
			export default job`}}
		if _, err := s.Pin(t.Context()); err == nil || !strings.Contains(err.Error(), "invalid pipeline queue") || s.Digest != "" {
			t.Fatalf("pinned malformed queue %s: %q, %v", queue, s.Digest, err)
		}
	}
}

func TestDiscoveryRejectsMalformedWireSchemas(t *testing.T) {
	for _, field := range []string{
		`{type:"object"}`, `{type:"array"}`, `{type:"enum",values:[]}`,
		`{type:"array",items:{type:"integer"},default:[1.5]}`,
		`{type:"object",fields:{key:{type:"string",pattern:"^(a+)+$"}}}`,
		`{type:"string",minLength:2,maxLength:1}`,
	} {
		source := `const job = () => {}
			Object.defineProperty(job, "__nebulaMetadata", {value:{name:"raw",inputs:{bad:` + field + `}}})
			export default job`
		s := Snapshot{Entry: "main.js", Sources: map[string]string{"main.js": source}}
		if _, err := s.Pin(t.Context()); err == nil || !strings.Contains(err.Error(), "invalid pipeline inputs") {
			t.Errorf("descriptor %s: %v", field, err)
		}
	}
}

func TestCompositeInputParity(t *testing.T) {
	s := Snapshot{Entry: "job.ts", Sources: map[string]string{"job.ts": `
		import {input, pipeline} from "@nebula/sdk"
		const target = input.object({
			name: input.string({pattern: "^[a-z][a-z0-9-]{0,9}$", minLength: 2, maxLength: 10, label: "Region", placeholder: "eu", example: "eu"}),
			copies: input.integer({min: 1, max: 3, default: 1}),
			note: input.string({optional: true, minLength: 1, maxLength: 2, multiline: true}),
			modes: input.array(input.enum(["fast","full"]), {minItems: 1, maxItems: 2, default: ["fast"]}),
		})
		export default pipeline("rollout", args => args, {
			inputs: {
				targets: input.array(target, {minItems: 1, maxItems: 2, example: [{name:"eu"}]}),
				config: input.object({debug: input.boolean({default: false}), tag: input.string({pattern:"^v\\d+\\.\\d+$", default:"v1.2"})}, {default:{}}),
				empty: input.object({}, {default:{}}),
				key: input.integer({optional: true}),
				char: input.string({pattern: "^.$", optional: true}),
			}
		})`,
	}}
	m, err := s.Pin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	var saved Metadata
	if err := json.Unmarshal(data, &saved); err != nil {
		t.Fatal(err)
	}
	targets := saved.Inputs["targets"]
	if targets.Items == nil || targets.Items.Type != "object" || targets.Example == nil || *targets.MinItems != 1 || *targets.MaxItems != 2 {
		t.Fatal(string(data))
	}
	name := targets.Items.Fields["name"]
	if name.Label != "Region" || name.Placeholder != "eu" || name.Example != "eu" || !targets.Items.Fields["note"].Multiline {
		t.Fatal(string(data))
	}
	s.Input, s.Timeout = "{}", time.Second
	p, err := s.Compile()
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{
		`{"targets":[{"name":"eu"}]}`,
		`{"targets":[{"name":"eu","note":"✨🚀"},{"name":"us","modes":["full"],"copies":3}],"key":9007199254740991,"char":"🚀"}`,
		`{"targets":[{"name":"eu","note":"\ud83d\ude80"}],"key":-9007199254740991,"config":{"tag":"v27.1000"}}`,
	} {
		got, err := saved.Validate(json.RawMessage(raw))
		if err != nil {
			t.Fatalf("admission rejected %s: %v", raw, err)
		}
		if !strings.Contains(string(got), `"debug":false`) || !strings.Contains(string(got), `"copies":1`) ||
			!strings.Contains(string(got), `"modes":["fast"]`) || !strings.Contains(string(got), `"empty":{}`) {
			t.Fatalf("missing defaults: %s", got)
		}
		for _, input := range []json.RawMessage{json.RawMessage(raw), got} {
			out, err := p.Run(t.Context(), input, nil)
			if err != nil {
				t.Fatalf("runtime rejected %s: %v", input, err)
			}
			var normalized map[string]any
			if err := json.Unmarshal(out, &normalized); err != nil {
				t.Fatal(err)
			}
			if canonical, _ := json.Marshal(normalized); string(canonical) != string(got) {
				t.Fatalf("runtime %s disagrees with descriptor %s", out, got)
			}
		}
	}
	if len(saved.Inputs["config"].Default.(map[string]any)) != 0 {
		t.Fatal("normalization changed the declared default")
	}
	for _, raw := range []string{
		`{"targets":[{"name":"eu"}],"char":"\ud800"}`,
		`{"targets":[{"name":"eu"}],"char":"\uDFFF"}`,
	} {
		_, admission := saved.Validate(json.RawMessage(raw))
		_, runtime := p.Run(t.Context(), json.RawMessage(raw), nil)
		if admission == nil || runtime == nil {
			t.Errorf("unpaired surrogate %s: admission %v, runtime %v", raw, admission, runtime)
		}
	}
	for raw, path := range map[string]string{
		`{"targets":[{"name":"eu"}],"char":"\r"}`:     "char",
		`{"targets":[{"name":"eu"}],"char":"\u2028"}`: "char",
		`{"targets":[]}`:                                        "targets",
		`{"targets":[{}, {}, {}]}`:                              "targets",
		`{"targets":[null]}`:                                    "targets[0]",
		`{"targets":[{"name":"eu"},{}]}`:                        "targets[1].name",
		`{"targets":[{"name":"EU"}]}`:                           "targets[0].name",
		`{"targets":[{"name":"eu","note":"🚀🚀🚀"}]}`:              "targets[0].note",
		`{"targets":[{"name":"eu","copies":1.1}]}`:              "targets[0].copies",
		`{"targets":[{"name":"eu","copies":0}]}`:                "targets[0].copies",
		`{"targets":[{"name":"eu","modes":["fast","slow"]}]}`:   "targets[0].modes[1]",
		`{"targets":[{"name":"eu","modes":null}]}`:              "targets[0].modes",
		`{"targets":[{"name":"eu","__proto__":{}}]}`:            "targets[0].__proto__",
		`{"targets":[{"name":"eu"}],"key":9007199254740992}`:    "key",
		`{"targets":[{"name":"eu"}],"key":-9007199254740992}`:   "key",
		`{"targets":[{"name":"eu"}],"config":{"tag":"v01.a"}}`:  "config.tag",
		`{"targets":[{"name":"eu"}],"empty":{"constructor":1}}`: "empty.constructor",
	} {
		_, admission := saved.Validate(json.RawMessage(raw))
		_, runtime := p.Run(t.Context(), json.RawMessage(raw), nil)
		for _, err := range []error{admission, runtime} {
			if err == nil || !strings.Contains(err.Error(), path) {
				t.Errorf("expected diagnostic at %s for %s; admission: %v; runtime: %v", path, raw, admission, runtime)
			}
		}
	}
}

func TestCompositeTriggerInput(t *testing.T) {
	s, _, err := CaptureProject(t.Context(), fstest.MapFS{
		ProjectEntry: {Data: []byte(`
			import {project, webhook} from "@nebula/sdk/project"
			import job from "./job.ts"
			export default project({name:"app", pipelines:{job}, triggers:{
				start: webhook(job, {secretEnv:"KEY", input:e => ({targets:[{name:e.body.name, copies:e.body.count}]})}),
			}})`)},
		"job.ts": {Data: []byte(`
			import {input, pipeline} from "@nebula/sdk"
			export default pipeline("job", args => args, {inputs:{
				targets:input.array(input.object({name:input.string(), copies:input.integer({default:2})})),
			}})`)},
	})
	if err != nil {
		t.Fatal(err)
	}
	raw, matched, err := s.EvaluateTrigger(t.Context(), "start", json.RawMessage(`{"body":{"name":"eu"}}`))
	if err != nil || !matched || string(raw) != `{"targets":[{"name":"eu"}]}` {
		t.Fatalf("mapper should leave defaults to the pinned revision: %s (%v)", raw, err)
	}
	job, err := s.CaptureEntry("job.ts")
	if err != nil {
		t.Fatal(err)
	}
	m, err := job.Describe(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	input, err := m.Validate(raw)
	if err != nil || string(input) != `{"targets":[{"copies":2,"name":"eu"}]}` {
		t.Fatalf("unexpected normalized trigger input %s (%v)", input, err)
	}
}

func TestCompositeInputDefinitions(t *testing.T) {
	for _, field := range []string{
		`input.integer({min:0.1})`, `input.integer({default:9007199254740992})`,
		`input.string({multiline:1})`, `input.string({minLength:-1})`, `input.string({pattern:"["})`, `input.string({pattern:"[^]"})`,
		`input.string({pattern:"(a+)+$"})`, `input.string({pattern:"^a*a*b$"})`, `input.string({pattern:"(?=x)"})`,
		`input.array(input.string(),{minItems:1, default:[]})`, `input.array(input.integer(),{maxItems:0.5})`,
		`input.array(input.object({name:input.string()}),{example:[{}]})`, `input.array(null)`,
		`input.object({a: input.enum(["a"])}, {default:{a:"x"}})`, `input.object({name:input.string()}, {default:{other:"a"}})`,
		`input.object({x:input.string({label:1})})`, `input.object([])`, `input.object(null)`,
		`Array.from({length: 17}).reduce(f => input.array(f), input.boolean())`,
		`input.object(Object.fromEntries(Array.from({length:1025}, (_,i) => [i,input.boolean()])))`,
	} {
		s := Snapshot{Entry: "job.ts", Sources: map[string]string{"job.ts": `
			import {input, pipeline} from "@nebula/sdk"
			export default pipeline("job", args => args, {inputs:{a:` + field + `}})`}}
		if _, err := s.Describe(t.Context()); err == nil || !strings.Contains(err.Error(), "input") && !strings.Contains(err.Error(), "Input") {
			t.Errorf("expected input diagnostic for %s, got %v", field, err)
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
	unpinned := s
	unpinned.Input, unpinned.Timeout, unpinned.Digest = "null", time.Second, ""
	if _, err := unpinned.Compile(); err == nil {
		t.Fatal("executed an unpinned snapshot")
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
