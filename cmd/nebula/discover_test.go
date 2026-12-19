package main

import (
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"strings"
	"testing"
)

func describeLocal(t *testing.T, args ...string) string {
	t.Helper()
	var out, logs strings.Builder
	if err := describeCommand(t.Context(), args, &out, &logs); err != nil || logs.Len() > 0 {
		t.Fatalf("describe %v: %v, %s", args, err, logs.String())
	}
	return out.String()
}

func TestDescribeProject(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.MkdirAll("demo/jobs", 0700); err != nil {
		t.Fatal(err)
	}
	for path, content := range map[string]string{
		"nebula.json":     `{"name":"shop","pipelines":{"raw":"raw.js","plan":"jobs/release.ts"}}`,
		"raw.js":          `export default () => { throw Error("body was called") }`,
		"ignored.ts":      `import "node:fs"`,
		"jobs/release.ts": `export {default} from "../shared.ts"`,
		"shared.ts": `import {input, pipeline} from "@nebula/sdk"
			export default pipeline("stage", () => { throw Error("body was called") }, {
				title: "Plan rollout", description: "Estimate cost",
				inputs: {
					arch: input.enum(["arm64","x86_64"]), debug: input.boolean({default:false}),
					label: input.string({optional:true}), revision: input.string({description:"Git ref"}),
					minimum: input.number({min: 2, max: 10}), delta: input.number({max: -1}),
					publish: input.boolean(), count: input.number({default: 0}),
				}
			})`,
	} {
		if err := os.WriteFile("demo/"+path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	const input = `{"arch":"arm64","delta":-1,"minimum":2,"publish":false,"revision":"example"}`
	const example = `nebula run --module-root demo --input '` + input + `' demo/jobs/release.ts`
	if text := describeLocal(t, "demo/jobs/release.ts", "--module-root", "demo"); !strings.Contains(text, example) {
		t.Fatalf("missing root in example: %s", text)
	}
	text := describeLocal(t, "demo")
	for _, want := range []string{
		"shop/plan (stage) — Plan rollout", "Estimate cost", `arch: enum ["arm64","x86_64"] (required)`,
		"count: number (default: 0)", "debug: boolean (default: false)", "label: string (optional)",
		"revision: string (required) — Git ref", "min: 2, max: 10", example,
		"shop/raw", "any JSON", "nebula run demo/raw.js",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q:\n%s", want, text)
		}
	}
	data := describeLocal(t, "demo/nebula.json", "--json")
	var got []localPipeline
	if err := json.Unmarshal([]byte(data), &got); err != nil || len(got) != 2 ||
		got[0].Project != "shop" || got[0].Pipeline != "plan" || got[0].Metadata.Name != "stage" ||
		got[0].Entry != "jobs/release.ts" || got[0].Example != example || got[1].Pipeline != "raw" ||
		strings.Contains(data, "body was called") {
		t.Fatalf("unexpected JSON: %s (%v)", data, err)
	}
	if _, err := got[0].Metadata.Validate(json.RawMessage(input)); err != nil {
		t.Fatalf("invalid example: %v", err)
	}
}

func TestDescribeCompositeInputs(t *testing.T) {
	t.Chdir(t.TempDir())
	const source = `import {input, pipeline} from "@nebula/sdk"
		export default pipeline("rollout", args => args, {inputs: {
			build: input.object({
				tag: input.string({pattern: "^v[0-9]+$", minLength: 2, maxLength: 8, label: "Tag", placeholder: "v1", example: "v2"}),
				count: input.integer({min: 3, max: 5}),
				notes: input.string({multiline: true, optional: true}),
				debug: input.boolean({default: false}),
			}),
			targets: input.array(input.enum(["eu","us"]), {minItems: 2, maxItems: 3}),
			flags: input.array(input.boolean(), {example: [false, true]}),
		}})`
	if err := os.WriteFile("job.ts", []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	const input = `{"build":{"count":3,"tag":"v2"},"flags":[false,true],"targets":["eu","eu"]}`
	const example = `nebula run --input '` + input + `' job.ts`
	text := describeLocal(t, "job.ts")
	for _, want := range []string{
		`build: object (required)`, `count: integer (required, min: 3, max: 5)`,
		`notes: string (optional, multiline)`, `minLength: 2, maxLength: 8, pattern: "^v[0-9]+$"`,
		`label: "Tag", placeholder: "v1", example: "v2"`, `targets: array (required, minItems: 2, maxItems: 3)`,
		`[]: enum ["eu","us"]`, example,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q:\n%s", want, text)
		}
	}
	var jobs []localPipeline
	data := describeLocal(t, "job.ts", "--json")
	if err := json.Unmarshal([]byte(data), &jobs); err != nil || len(jobs) != 1 || jobs[0].Example != example {
		t.Fatalf("unexpected JSON: %s (%v)", data, err)
	}
	if _, err := jobs[0].Metadata.Validate(json.RawMessage(input)); err != nil {
		t.Fatalf("invalid example: %v", err)
	}
}

func TestDescribeFile(t *testing.T) {
	t.Chdir(t.TempDir())
	const path = "-it's mine.ts"
	const source = `import {input, pipeline} from "@nebula/sdk"
		export default pipeline("job", args => args, {inputs: {flavor:input.enum(["chef's choice"])}})`
	if err := os.WriteFile(path, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	const example = `nebula run --input '{"flavor":"chef'\''s choice"}' -- '-it'\''s mine.ts'`
	if text := describeLocal(t, "--", path); !strings.Contains(text, example) {
		t.Fatalf("bad shell quoting: %s", text)
	}
	if files, err := os.ReadDir("."); err != nil || len(files) != 1 {
		t.Fatalf("unexpected writes: %v (%v)", files, err)
	}
}

func TestDescribeCurrentProject(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, args := range [][]string{nil, {""}, {"a", "b"}, {"missing.ts"}, {"--allow-exec"}} {
		if err := describeCommand(t.Context(), args, io.Discard, io.Discard); err == nil {
			t.Fatalf("accepted %q", args)
		}
	}
	var logs strings.Builder
	if err := describeCommand(t.Context(), []string{"--help"}, io.Discard, &logs); !errors.Is(err, flag.ErrHelp) || !strings.Contains(logs.String(), "nebula describe") {
		t.Fatalf("help: %v %s", err, logs.String())
	}
	if err := initProject([]string{"--template", "automation"}, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	text := describeLocal(t)
	if !strings.Contains(text, `message: string (default: "Time to stretch!")`) || !strings.Contains(text, "nebula run build.ts") ||
		strings.Contains(text, "--input") || text != describeLocal(t, "nebula.ts") {
		t.Fatal(text)
	}
}
