package project

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"nebula/internal/orchestration"
)

func TestAutomationExample(t *testing.T) {
	dir := filepath.Join("..", "..", "examples", "automation")
	p, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if p.Config == nil || len(p.Config.Sources) != 4 || p.Name != "automation" || p.Changed(dir) {
		t.Fatalf("unexpected project: %+v", p)
	}
	// Importing the pipeline in a project must not change its revision.
	standalone, err := orchestration.Capture(filepath.Join(dir, "build.ts"), dir)
	if err != nil || !reflect.DeepEqual(p.Pipelines["build"], standalone) {
		t.Fatalf("standalone pipeline differs: %v", err)
	}
	data, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	var published Project
	if err := json.Unmarshal(data, &published); err != nil {
		t.Fatal(err)
	}
	specs, err := published.Triggers(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	rules := map[string]orchestration.TriggerSpec{}
	for _, spec := range specs {
		rules[spec.Name] = spec
	}
	if len(rules) != 8 || rules["nightly"].Cron != "0 2 * * *" || rules["nightly"].Missed != "latest" ||
		string(rules["nightly"].Input) != `{"revision":"main"}` || rules["sync"].Every != "15m" ||
		rules["sync"].Pipeline != "synchronize" || string(rules["sync"].Input) != "null" ||
		rules["publish"].Authentication != "hmac" || rules["publish"].SecretEnv != "RELEASE_KEY" ||
		!rules["main"].Dynamic || rules["main"].Input != nil || rules["main"].Kind != "github" ||
		rules["review"].Event != "pull_request" || rules["review"].Authentication != "token" ||
		rules["report"].Source != "build" || rules["report"].Pipeline != "notify" || !rules["report"].Dynamic ||
		rules["index"].Event != "success" || rules["index"].Dynamic {
		t.Fatalf("unexpected trigger specs: %+v", rules)
	}
	for _, tc := range []struct{ key, event, input string }{
		{"publish", `{"body":{"action":"publish","revision":"123"}}`, `{"revision":"123"}`},
		{"publish", `{"body":{"action":"none"}}`, ""},
		{"main", `{"repository":"org/repo","branch":"main","commit":{"sha":"abc"}}`, `{"revision":"abc"}`},
		{"main", `{"repository":"org/repo","branch":"main","event":"tag"}`, ""},
		{"main", `{"repository":"other","branch":"main"}`, ""},
		{"main", `{"repository":"org/repo","branch":"dev"}`, ""},
		{"release", `{"repository":"org/repo","tag":"v1/rc"}`, `{"revision":"v1/rc"}`},
		{"review", `{"repository":"org/repo","branch":"main","head":{"sha":"def"}}`, `{"revision":"def"}`},
		{"report", `{"run":{"id":"b1","status":"failed"}}`, `{"run":"b1","status":"failed"}`},
		{"index", `{"run":{"status":"failed"}}`, ""},
		{"index", `{"run":{"status":"passed"}}`, "null"},
	} {
		input, matched, err := published.Config.EvaluateTrigger(t.Context(), tc.key, json.RawMessage(tc.event))
		if err != nil || matched != (tc.input != "") || string(input) != tc.input {
			t.Errorf("%s: %s, %v, %v", tc.key, input, matched, err)
		}
	}
	meta, err := published.Pipelines["build"].Describe(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	input, matched, err := published.Config.EvaluateTrigger(t.Context(), "publish", json.RawMessage(`{"body":{"action":"publish"}}`))
	if err != nil || !matched {
		t.Fatalf("mapping: %s %v", input, err)
	}
	if _, err := meta.Validate(input); err == nil || !strings.Contains(err.Error(), "revision") {
		t.Fatalf("invalid input accepted: %v", err)
	}
}

const configImports = `import { project, interval, webhook } from "@nebula/sdk/project"
import build from "./jobs/build.ts"
`

const buildEntry = `import { pipeline, input } from "@nebula/sdk"
import { branch } from "../shared.ts"
export default pipeline("display", () => { throw Error("body") }, {
	inputs: { ref: input.string({default: branch}) },
	concurrency: {group: () => { throw Error("selector") }}
})`

func configDir(t *testing.T, source string) string {
	dir := t.TempDir()
	write(t, dir, "shared.ts", `export const branch = "main"`)
	write(t, dir, "jobs/build.ts", buildEntry)
	write(t, dir, "nebula.ts", configImports+source)
	return dir
}

func TestProjectClosureWatchAndIsolation(t *testing.T) {
	dir := configDir(t, `import { allowed } from "./filter.js"
	export default project({name:"app",pipelines:{ci:build},triggers:{
		hook:webhook(build,{secretEnv:"KEY", keepPayload:true, when:allowed}),
		plain:webhook(build,{secretEnv:"KEY"}),
		sync:interval("2h",build,{missed:"all",limit:3})
	}})`)
	write(t, dir, "filter.js", `
		if (["process","fetch","Date","__nebulaScope","__nebulaRequest"].some(k => k in globalThis))
			throw Error("unexpected capability")
		let calls = 0
		export const allowed = () => ++calls === 1 && !Math.random
	`)
	p, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	write(t, dir, "ignored.js", "unrelated")
	if p.Changed(dir) || p.Pipelines["ci"].Entry != "jobs/build.ts" || len(p.Pipelines["ci"].Sources) != 2 || len(p.Config.Sources) != 4 {
		t.Fatal("incorrect closure")
	}
	write(t, dir, "filter.js", "throw Error('changed')")
	if !p.Changed(dir) {
		t.Fatal("missed edit to config helper")
	}
	specs, err := p.Triggers(t.Context())
	if err != nil || len(specs) != 3 || !specs[0].Dynamic || !specs[0].KeepPayload ||
		specs[1].Dynamic || specs[1].Input != nil || string(specs[2].Input) != "{}" || specs[2].Limit != 3 {
		t.Fatalf("unexpected rules %+v: %v", specs, err)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			got, matched, err := p.Config.EvaluateTrigger(t.Context(), "hook", json.RawMessage(`{"body":{}}`))
			if !matched || err != nil || string(got) != `{}` {
				t.Errorf("body ran or VM state leaked between deliveries: %s %v", got, err)
			}
		})
	}
	wg.Wait()
}

func TestProjectUploadMismatches(t *testing.T) {
	for _, wire := range []string{
		`{"name":"app","pipelines":{"job":{},"j\u006fb":{}}}`,
		`{"name":"app","pipelines":{"job":{"unchecked":true}}}`,
	} {
		if err := json.Unmarshal([]byte(wire), new(Project)); err == nil {
			t.Errorf("accepted invalid upload %s", wire)
		}
	}
	dir := configDir(t, `export default project({name:"app",pipelines:{build}})`)
	p, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*Project){
		func(p *Project) { p.Name = "other" },
		func(p *Project) { delete(p.Pipelines, "build") },
		func(p *Project) { p.Pipelines["other"] = p.Pipelines["build"] },
		func(p *Project) { p.Config.Digest = "stale" },
		func(p *Project) { p.Config.Input = "null" },
		func(p *Project) { p.Config.Previews = true },
		func(p *Project) { p.Config.Entry = "./nebula.ts" },
		func(p *Project) { p.Config.Sources["unknown.js"] = "" },
		func(p *Project) { delete(p.Config.Sources, "shared.ts") },
		func(p *Project) { p.Pipelines["build"].Sources["shared.ts"] = `export const branch = "dev"` },
		func(p *Project) { p.Pipelines["build"].Sources["extra.ts"] = "" },
		func(p *Project) {
			s := p.Pipelines["build"]
			s.Timeout = time.Second
			p.Pipelines["build"] = s
		},
	} {
		var untrusted Project
		if err := json.Unmarshal(data, &untrusted); err != nil {
			t.Fatal(err)
		}
		mutate(&untrusted)
		if _, err := untrusted.Triggers(t.Context()); err == nil {
			t.Errorf("accepted altered project %+v", untrusted)
		}
	}
	p.Config.Digest = ""
	if _, err := p.Triggers(t.Context()); err != nil || p.Config.Digest == "" {
		t.Fatalf("missing pin: %v", err)
	}
	p.Config.Sources["shared.ts"] = `export const branch = "dev"`
	if _, _, err := p.Config.EvaluateTrigger(t.Context(), "hook", json.RawMessage(`{}`)); err == nil || !strings.Contains(err.Error(), "digest") {
		t.Fatalf("changed program evaluated: %v", err)
	}
}

func TestInvalidConfig(t *testing.T) {
	for _, source := range []string{
		`import "node:fs"`, `import "../outside.js"`, `import("./shared.ts")`, `require("fs")`,
		`export default { name:"app",pipelines:{build} }`,
		`export default project({name:"app",pipelines:{build,build}})`,
		`export default project({name:"app",pipelines:{build,other:build}})`,
		`export default project({name:"app",pipelines:{build},triggers:{"bad id":interval("1h",build)}})`,
		`export default project({name:"app",pipelines:{build},triggers:{a:interval("1h",build),a:interval("2h",build)}})`,
		`export default project({name:"app",pipelines:{build},triggers:{a:interval("1h",build,{input:{ref:1}})}})`,
		`export default project({name:"app",pipelines:{build},triggers:{a:webhook(build,{secretEnv:"KEY",secret:"plain"})}})`,
		`import { pipeline } from "@nebula/sdk"; export default project({name:"app",pipelines:{other:pipeline("inline",()=>{})}})`,
	} {
		if _, err := Load(configDir(t, source)); err == nil {
			t.Errorf("accepted %s", source)
		}
	}
	dir := configDir(t, `export default project({name:"app",pipelines:{build}})`)
	p, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	write(t, dir, manifest, `{"name":"app","pipelines":{"build":"jobs/build.ts"}}`)
	if _, err := Load(dir); err == nil || !p.Changed(dir) {
		t.Fatal("ambiguous manifests")
	}
	if err := os.Remove(filepath.Join(dir, "nebula.ts")); err != nil {
		t.Fatal(err)
	}
	p, err = Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if specs, err := p.Triggers(t.Context()); err != nil || specs != nil {
		t.Fatal("unexpected manifest triggers")
	}
	if err := os.Symlink("shared.ts", filepath.Join(dir, "nebula.ts")); err != nil {
		t.Fatal(err)
	}
	if !p.Changed(dir) {
		t.Fatal("missed new config")
	}
	if err := os.Remove(filepath.Join(dir, manifest)); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("expected symlink error: %v", err)
	}
}

func TestProjectDeadlines(t *testing.T) {
	dir := configDir(t, `export default project({name:"app",pipelines:{build},triggers:{
		slow:webhook(build,{secretEnv:"KEY",when(){for(;;){}}})
	}})`)
	p, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if _, _, err := p.Config.EvaluateTrigger(ctx, "slow", json.RawMessage(`{}`)); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("trigger ignored deadline: %v", err)
	}
	p.Config.Sources = map[string]string{"nebula.ts": `throw {toString(){for(;;){}}}; export default null`}
	p.Config.Digest = ""
	ctx, cancel = context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if _, err := p.Triggers(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("config ignored deadline: %v", err)
	}
}

func BenchmarkTriggerMapping(b *testing.B) {
	p, err := Load(filepath.Join("..", "..", "examples", "automation"))
	if err != nil {
		b.Fatal(err)
	}
	event := json.RawMessage(`{"body":{"action":"publish","revision":"123"}}`)
	for b.Loop() {
		if _, matched, err := p.Config.EvaluateTrigger(b.Context(), "publish", event); err != nil || !matched {
			b.Fatal(err)
		}
	}
}
