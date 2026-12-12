package project

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"nebula/internal/orchestration"
)

func TestPackageAdapterWatchAndPublish(t *testing.T) {
	dir := t.TempDir()
	const pkg = "node_modules/@acme/build/"
	const metadata = `{"name":"@acme/build","auth":"private-secret","exports":{
		".":{"nebula":"./dist/index.js","default":"./node.js"},
		"./events":{"nebula":"./events.ts","default":"./events.js"},
		"./unused":{"nebula":"./unrelated.ts"}
	}}`
	const adapter = `
		import { defineWebhookProvider } from "@nebula/sdk/project"
		import { branch } from "./dist/index.js"
		export default defineWebhookProvider({
			name:"Forge", authentication:"hmac", deliveryId:"X-ID",
			normalize: ({body}) => ({type:"push", data:branch(body.ref)})
		})`
	write(t, dir, pkg+"package.json", metadata)
	write(t, dir, pkg+"dist/index.js", `export const branch = ref => "refs/" + ref`)
	write(t, dir, pkg+"events.ts", adapter)
	write(t, dir, "jobs/build.ts", `
		import { pipeline } from "@nebula/sdk"
		import { branch } from "@acme/build"
		export default pipeline("build", () => branch("main"))`)
	write(t, dir, "nebula.ts", `
		import { project } from "@nebula/sdk/project"
		import forge from "@acme/build/events"
		import build from "./jobs/build.ts"
		const repo = forge({secretEnv:"FORGE_KEY"})
		export default project({name:"app",pipelines:{build},sources:{repo},
			triggers:{push:repo.on("push", build, {input:ref => ({ref})})}})`)
	p, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	entry := filepath.Join(dir, "jobs/build.ts")
	if _, err := orchestration.Capture(entry, ""); err == nil {
		t.Fatal("looked above the entry's default module root")
	}
	standalone, err := orchestration.Capture(entry, dir)
	if err != nil || !reflect.DeepEqual(p.Pipelines["build"], standalone) {
		t.Fatalf("pipeline captured config-only package exports: %+v, %v", p.Pipelines["build"], err)
	}
	wire, err := json.Marshal(p)
	if err != nil || strings.Contains(string(wire), "private-secret") || strings.Contains(string(wire), "unrelated") {
		t.Fatalf("unexpected project snapshot %s: %v", wire, err)
	}
	write(t, dir, pkg+"unrelated.ts", `throw Error("unrelated")`)
	write(t, dir, pkg+"node.js", `import "node:fs"`)
	if p.Changed(dir) {
		t.Fatal("unselected package files triggered a reload")
	}
	write(t, dir, pkg+"package.json", metadata+"\n")
	if !p.Changed(dir) {
		t.Fatal("missed package manifest edit")
	}
	reloaded, err := Load(dir)
	if err != nil || reloaded.Changed(dir) || p.Config.Digest != reloaded.Config.Digest {
		t.Fatalf("unrelated manifest edit changed the closure: %v", err)
	}
	write(t, dir, pkg+"events.ts", strings.Replace(adapter, "Forge", "Forge V2", 1))
	if !reloaded.Changed(dir) {
		t.Fatal("missed adapter edit")
	}
	updated, err := Load(dir)
	if err != nil || updated.Config.Digest == p.Config.Digest || updated.Pipelines["build"].Digest != standalone.Digest {
		t.Fatalf("adapter edit should version only the config: %v", err)
	}
	write(t, dir, pkg+"dist/index.js", `export const branch = ref => ref`)
	if !updated.Changed(dir) {
		t.Fatal("missed helper edit")
	}
	if err := os.RemoveAll(filepath.Join(dir, "node_modules")); err != nil {
		t.Fatal(err)
	}
	var published Project
	if err := json.Unmarshal(wire, &published); err != nil {
		t.Fatal(err)
	}
	sources, rules, err := published.Definitions(t.Context())
	if err != nil || len(sources) != 1 || sources[0].Provider != "Forge" || len(rules) != 1 {
		t.Fatalf("offline publication: %+v %+v %v", sources, rules, err)
	}
	raw := json.RawMessage(`{"event":"push","body":{"ref":"main"},"headers":{}}`)
	event, err := published.Config.NormalizeSource(t.Context(), "repo", raw)
	if err != nil {
		t.Fatal(err)
	}
	input, matched, err := published.Config.EvaluateTrigger(t.Context(), "push", event)
	if err != nil || !matched || string(input) != `{"ref":"refs/main"}` {
		t.Fatalf("offline adapter: %s %v %v", input, matched, err)
	}
	published.Config.Sources[pkg+"events.ts"] += "\n// changed"
	if _, err := published.Config.NormalizeSource(t.Context(), "repo", raw); err == nil || !strings.Contains(err.Error(), "digest") {
		t.Fatalf("accepted modified adapter: %v", err)
	}
}

func TestPackageSymlinks(t *testing.T) {
	const pkg = "node_modules/@acme/build"
	for _, name := range []string{
		"node_modules", "node_modules/@acme", pkg, pkg + "/package.json",
		pkg + "/dist", pkg + "/dist/index.js", pkg + "/helper.ts",
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, manifest, `{"name":"app","pipelines":{"job":"job.ts"}}`)
			write(t, dir, "job.ts", `export {default} from "@acme/build"`)
			write(t, dir, pkg+"/package.json", `{"exports":{".":{"nebula":"./dist/index.js"}}}`)
			write(t, dir, pkg+"/dist/index.js", `export {default} from "../helper.ts"`)
			write(t, dir, pkg+"/helper.ts", `export default () => 1`)
			p, err := Load(dir)
			if err != nil {
				t.Fatal(err)
			}
			original := filepath.Join(dir, name)
			if err := os.Rename(original, original+".real"); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Base(original)+".real", original); err != nil {
				t.Fatal(err)
			}
			if !p.Changed(dir) {
				t.Fatal("missed package symlink swap")
			}
			if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), "symlink") {
				t.Fatalf("expected symlink error: %v", err)
			}
		})
	}
}
