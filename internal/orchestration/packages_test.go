package orchestration

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"nebula/internal/engine"
	"nebula/internal/history"
)

type packageTree struct {
	fstest.MapFS
	manifests atomic.Int32
}

func (tree *packageTree) ReadFile(name string) ([]byte, error) {
	if strings.HasSuffix(name, "/package.json") {
		tree.manifests.Add(1)
	}
	return tree.MapFS.ReadFile(name)
}

func TestPackageCaptureAndReplay(t *testing.T) {
	tree := &packageTree{MapFS: fstest.MapFS{
		"jobs/job.ts": {Data: []byte(`
			import { pipeline } from "@nebula/sdk"
			import { twice, token } from "@acme/build"
			import { token as same } from "@acme/build/tools/token"
			import { shared } from "./other.ts"
			export default pipeline("job", () => {
				if (token !== same || token !== shared) throw Error("duplicate module")
				return twice(21)
			})`)},
		"jobs/other.ts": {Data: []byte(`export { token as shared } from "@acme/build/alias"`)},
		"node_modules/@acme/build/package.json": {Data: []byte(`{
			"name":"@acme/build", "token":"private-secret",
			"exports":{
				".":{"default":"./private.js","nebula":"./dist/index.js"},
				"./tools/token":{"nebula":"./token.ts"},
				"./alias":{"nebula":"./token.ts"},
				"./private":{"nebula":"./private.ts"}
			}
		}`)},
		"node_modules/@acme/build/dist/index.js": {Data: []byte(`
			import { pipeline } from "@nebula/sdk"
			import { log } from "@nebula/sdk/steps"
			import { scale } from "units"
			export { token } from "../token.ts"
			export const twice = pipeline("twice", async n => { await log("scale"); return scale(n, 2) })`)},
		"node_modules/@acme/build/token.ts":                        {Data: []byte(`export const token: object = {}`)},
		"node_modules/@acme/build/private.ts":                      {Data: []byte(`throw Error("private")`)},
		"node_modules/@acme/build/node_modules/units/package.json": {Data: []byte(`invalid`)},
		"jobs/node_modules/@acme/build/package.json":               {Data: []byte(`invalid`)},
		"node_modules/units/package.json":                          {Data: []byte(`{"exports":{"nebula":"./math.ts","import":"./private.js"}}`)},
		"node_modules/units/math.ts":                               {Data: []byte(`export const scale = (x: number, y: number) => x*y`)},
	}}
	s, err := CaptureFS(tree, "jobs/job.ts")
	if err != nil {
		t.Fatal(err)
	}
	if tree.manifests.Load() != 2 {
		t.Fatalf("read %d manifests for two packages", tree.manifests.Load())
	}
	wire, err := json.Marshal(s)
	if err != nil || strings.Contains(string(wire), "private") || strings.Contains(string(wire), "package.json") {
		t.Fatalf("unexpected package metadata: %s (%v)", wire, err)
	}
	// Reorder the manifest and drop unrelated fields and conditions. Parallel
	// imports of one package must produce the same closure and fingerprint.
	tree.MapFS["node_modules/@acme/build/package.json"].Data = []byte(`{"exports":{
		"./alias":{"nebula":"./token.ts"},".":{"nebula":"./dist/index.js"},
		"./tools/token":{"nebula":"./token.ts"}}}`)
	for range 3 {
		again, err := CaptureFS(tree, "./jobs/job.ts")
		if err != nil || s.Digest != again.Digest || !maps.Equal(s.Sources, again.Sources) {
			t.Fatalf("nondeterministic package closure: %+v, %v", again, err)
		}
	}
	clear(tree.MapFS)
	var restored Snapshot
	if err := json.Unmarshal(wire, &restored); err != nil {
		t.Fatal(err)
	}
	if meta, err := restored.Pin(t.Context()); err != nil || meta.Name != "job" || restored.Digest != s.Digest {
		t.Fatalf("restored metadata: %+v, %v", meta, err)
	}
	restored.Input, restored.Timeout = "null", time.Minute
	p, err := restored.Compile()
	if err != nil {
		t.Fatal(err)
	}
	steps := engine.Registry{"log": engine.Step(func(_ context.Context, message string) (any, error) {
		if message != "scale" {
			t.Errorf("unexpected log: %s", message)
		}
		return nil, nil
	})}
	if got, err := p.Run(t.Context(), nil, steps); err != nil || string(got) != "42" {
		t.Fatalf("run after reload: %s, %v", got, err)
	}
	for _, change := range []func(map[string]string){
		func(files map[string]string) { delete(files, "node_modules/.exports/units") },
		func(files map[string]string) { delete(files, "node_modules/units/math.ts") },
		func(files map[string]string) { files["node_modules/.exports/units"] = "./../@acme/build/token.ts" },
		func(files map[string]string) { files["node_modules/.exports/units/extra"] = "./math.ts" },
		func(files map[string]string) { files["node_modules/units/math.ts"] += "\n// changed" },
		func(files map[string]string) { files["node_modules/units/unused.ts"] = "" },
	} {
		bad := restored
		bad.Sources = maps.Clone(s.Sources)
		change(bad.Sources)
		if _, err := bad.Compile(); err == nil {
			t.Errorf("accepted changed package graph %+v", bad.Sources)
		}
	}
}

func TestPackageFileResume(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "node_modules", "helpers"), 0700); err != nil {
		t.Fatal(err)
	}
	for path, data := range map[string]string{
		"job.ts":                            `import { done } from "helpers/data"; export default () => done({key:"x", timeout:"1h"})`,
		"node_modules/helpers/package.json": `{"exports":{"./data":{"nebula":"./data.js"}}}`,
		"node_modules/helpers/data.js": `import { signal } from "@nebula/sdk/events"
			export const done = signal("done", value => "original:" + value)`,
	} {
		if err := os.WriteFile(filepath.Join(dir, path), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	store, err := history.Open(t.Context(), filepath.Join(dir, "runs.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	run := engine.Run{ID: "test", History: store, Private: true}
	entry := filepath.Join(dir, "job.ts")
	var waiting *engine.WaitingError
	if _, err := ExecuteFile(t.Context(), entry, dir, nil, run); !errors.As(err, &waiting) {
		t.Fatalf("expected suspension: %v", err)
	}
	if err := os.RemoveAll(filepath.Join(dir, "node_modules")); err != nil {
		t.Fatal(err)
	}
	// A resumed file must still see the store's signal reader and use the
	// original decoder for new work after the recorded prefix.
	_, err = store.SendSignal(t.Context(), history.Signal{
		Run: run.ID, Name: "done", Key: "x", ID: "first", Data: json.RawMessage(`42`),
	})
	if err != nil {
		t.Fatal(err)
	}
	run.Resume = true
	got, err := ExecuteFile(t.Context(), entry, dir, nil, run)
	if err != nil || string(got) != `{"status":"received","data":"original:42"}` {
		t.Fatalf("resume: %s %v", got, err)
	}
}

func TestPackageRequiresExplicitExport(t *testing.T) {
	files := fstest.MapFS{
		"job.ts":                             {Data: []byte(`import "pkg"; export default () => 1`)},
		"node_modules/pkg/index.js":          {},
		"node_modules/pkg/index.node":        {},
		"node_modules/pkg/index.json":        {},
		"node_modules/pkg/index":             {},
		"node_modules/pkg/node_modules/x.js": {},
		"node_modules/other/index.js":        {},
	}
	invalid := []string{
		`{`, `{"name":"other","exports":{".":{"nebula":"./index.js"}}}`,
		`{"main":"./index.js","module":"./index.js","nebula":"./index.js"}`,
		`{"exports":"./index.js"}`, `{"exports":{".":"./index.js"}}`,
		`{"exports":{".":{"node":"./index.js","default":"./index.js","import":"./index.js"}}}`,
		`{"exports":{".":{"Nebula":"./index.js"}}}`,
		`{"exports":{".":{"nebula":["./index.js"]}}}`,
		`{"exports":{".":{"nebula":{"default":"./index.js"}}}}`,
		`{"exports":{".":{"nebula":null,"nebu\u006ca":"./index.js"}}}`,
		`{"exports":{"nebula":"./index.js","./a":{"nebula":"./index.js"}}}`,
		`{"exports":{"./index.js":{"nebula":"./index.js"}}}`,
	}
	for _, path := range []string{
		"index.js", "../other/index.js", "/index.js", "./../other/index.js", "./dist/../index.js",
		"././index.js", ".//index.js", "./index.js/", "./index.js?raw", "./index.js#code",
		"./index", "./index.node", "./index.json", "./node_modules/x.js", "./%2e%2e/index.js",
		`.\index.js`, "file:///index.js", "node:fs", "other",
	} {
		data, _ := json.Marshal(path)
		invalid = append(invalid, `{"exports":{".":{"nebula":`+string(data)+`,"default":"./index.js"}}}`)
	}
	for _, manifest := range invalid {
		files["node_modules/pkg/package.json"] = &fstest.MapFile{Data: []byte(manifest)}
		if _, err := CompileFS(files, "job.ts"); err == nil || !strings.Contains(err.Error(), "job.ts") {
			t.Errorf("expected package error at job.ts for %s: %v", manifest, err)
		}
	}
}

func TestPackageImportRestrictions(t *testing.T) {
	files := fstest.MapFS{
		"job.ts":                                                    {Data: []byte(`import "@acme/helper"; export default () => 1`)},
		"private.js":                                                {},
		"node_modules/@acme/helper/package.json":                    {Data: []byte(`{"exports":{".":{"nebula":"./index.js"}}}`)},
		"node_modules/@acme/helper/private.js":                      {},
		"node_modules/@acme/helper/addon.node":                      {},
		"node_modules/@acme/other/private.js":                       {},
		"node_modules/@acme/helper/node_modules/inner/private.js":   {},
		"node_modules/@acme/helper/node_modules/inner/package.json": {Data: []byte(`{"exports":{"nebula":"./private.js"}}`)},
		"node_modules/other/private.js":                             {Data: []byte(`export default 1`)},
		"node_modules/other/package.json": {Data: []byte(`{"exports":{
			".":{"nebula":"./private.js"},"./*":{"nebula":"./private.js"},
			"./deep":{"default":"./private.js"},"./ok":{"nebula":"./private.js"}}}`)},
	}
	for _, name := range []string{"fs", "path", "child_process", "@nebula/sdk"} {
		files["node_modules/"+name+"/package.json"] = &fstest.MapFile{Data: []byte(`{"exports":{
			".":{"nebula":"./fake.js"},"./promises":{"nebula":"./fake.js"},
			"./internal":{"nebula":"./fake.js"},"./project":{"nebula":"./fake.js"}}}`)}
		files["node_modules/"+name+"/fake.js"] = &fstest.MapFile{}
	}
	for _, stmt := range []string{
		`import "fs"`, `import "fs/promises"`, `import "path"`, `import "child_process"`, `import "node:fs"`,
		`import "@nebula/sdk/internal"`, `import "@nebula/sdk/project"`, `import "npm:other"`,
		`import "other/private.js"`, `import "other/deep"`, `import "other/./ok"`, `import "other//ok"`,
		`import "other/a/../ok"`, `import "other/"`, `import "other/ok?raw"`, `import "other/%6fk"`,
		`import "inner"`, `import "./node_modules/inner/private.js"`, `import "./addon.node"`,
		`import ".//private.js"`, `import "././private.js"`, `import "./node_modules/../private.js"`,
		`import "../other/private.js"`, `import "../../other/private.js"`, `import "../../../private.js"`,
		`import "../helper/private.js"`, `import "/private.js"`, `import "#private"`,
		`import("./private.js")`, `import("other").catch(() => 0)`, `import("./" + name + ".js")`,
		`require("other")`, `module.require("other")`, `require.resolve("other")`,
	} {
		files["node_modules/@acme/helper/index.js"] = &fstest.MapFile{Data: []byte(stmt)}
		if _, err := CompileFS(files, "job.ts"); err == nil || !strings.Contains(err.Error(), "index.js") {
			t.Errorf("expected import error at index.js for %s: %v", stmt, err)
		}
	}
}
