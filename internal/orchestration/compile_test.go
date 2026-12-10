package orchestration

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"nebula/internal/engine"
	"nebula/internal/history"
)

// A v1 run pins the full bundled program, including the original SDK.
func TestLegacySDKReplay(t *testing.T) {
	const pipeline = `import { all, pipeline, source, exec, step } from "@nebula/sdk"
const log = step<string>("log")
export default pipeline("example", async () => {
  const tree = source()
  await all([exec("check", { input: tree, argv: ["make"] }), log("checking")])
  return tree
})
`
	ctx := t.Context()
	store, err := history.Open(ctx, filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	// Start at a prefix recorded by the original, single-source compiler.
	const digest = "9122c2604a80e050d5ab979483e72a8eb6fae3c2675a3777778df58f44143c67"
	input := json.RawMessage("null")
	def := fmt.Sprintf("sobek-v1:%s:%x:%x", digest, sha256.Sum256(input), sha256.Sum256(nil))
	if err := store.Append(ctx, "legacy", 0, engine.Event{Kind: engine.Started, Definition: def}); err != nil {
		t.Fatal(err)
	}
	p, err := Compile("legacy.ts", pipeline)
	if err != nil {
		t.Fatal(err)
	}
	check := engine.Step(func(context.Context, any) (any, error) { return nil, nil })
	run := engine.Run{ID: "legacy", History: store, Resume: true, Steps: engine.Registry{
		"source": engine.Step(func(context.Context, any) (string, error) { return "fixture", nil }),
		"exec":   check, "log": check,
	}}
	for range 2 {
		out, err := p.Execute(ctx, input, run)
		if err != nil || string(out) != `"fixture"` {
			t.Fatalf("resume: %s, %v", out, err)
		}
		run.Steps = nil
	}
	if _, err := p.Execute(ctx, json.RawMessage("1"), run); !errors.Is(err, engine.ErrDiverged) {
		t.Fatalf("v1 input mismatch: %v", err)
	}
}

func TestResumeSelectsCompilerBeforeCheckingImports(t *testing.T) {
	// This feature check was legal in v1. The v2 bundler rejects unbound
	// require references, even if they are never called.
	const source = `import { step, pipeline } from "@nebula/sdk"
export default pipeline("manifest", async () => {
  const sha256 = step<string, string>("sha256")
  return sha256(typeof require === "undefined" ? "pure" : "no")
})`
	t.Chdir(t.TempDir())
	if err := os.WriteFile("feature.ts", []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	store, err := history.Open(ctx, "run.db")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	// Captured from a pre-module CLI run of feature.ts.
	const digest = "3e608d281337b6df51f8e343865e18540d030fcf8dbe6790f6478e391fae6976"
	input := json.RawMessage("null")
	def := fmt.Sprintf("sobek-v1:%s:%x:%x", digest, sha256.Sum256(input), sha256.Sum256(nil))
	if err := store.Append(ctx, "old", 0, engine.Event{Kind: engine.Started, Definition: def}); err != nil {
		t.Fatal(err)
	}
	run := engine.Run{ID: "old", History: store, Resume: true, Steps: engine.Registry{
		"sha256": engine.Step(func(_ context.Context, s string) (string, error) { return s, nil }),
	}}
	out, err := ExecuteFile(ctx, "feature.ts", "", input, run)
	// esbuild supplied a require shim in v1, so the recorded input was "no".
	if err != nil || string(out) != `"no"` {
		t.Fatalf("v1 feature check: %s, %v", out, err)
	}
}

func TestPreWorkspaceV2Replay(t *testing.T) {
	// Captured before adding workspace. A local with that name must not
	// be renamed by esbuild when the new module is tree-shaken.
	p, err := Compile("cmp1.ts", `import { pipeline } from "@nebula/sdk";export default pipeline("p",async()=>{const workspace = () => 1; return workspace() })`)
	if err != nil {
		t.Fatal(err)
	}
	const recorded = "da88f6d006bbba8305feda0999ca7b3bc908b41569c58e22e8241e02bb32b4c9"
	h := loadedHistory{events: []engine.Event{{Kind: engine.Started, Definition: currentVersion + ":" + recorded + ":"}}}
	if got := fmt.Sprintf("%x", h.compatibleBuild(p).digest); got != recorded {
		t.Fatalf("v2 fingerprint changed: %s", got)
	}

	files := fstest.MapFS{
		"namespace.ts": {Data: []byte(`export { default } from "./list.ts"`)},
		"list.ts":      {Data: []byte(`import * as build from "@nebula/sdk/build"; export default () => Object.keys(build)`)},
	}
	p, err = CompileFS(files, "namespace.ts")
	if err != nil {
		t.Fatal(err)
	}
	delete(files, "list.ts") // replay must use the compiled source graph
	ctx := t.Context()
	store, err := history.Open(ctx, filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	const digest = "dab3068390ae4f1db41b63586e0ab666505b0c0aa664d58176e07f0bfc8218c2"
	input := json.RawMessage("null")
	def := fmt.Sprintf("sobek-v2:%s:%x:%x", digest, sha256.Sum256(input), sha256.Sum256(nil))
	if err := store.Append(ctx, "namespace", 0, engine.Event{Kind: engine.Started, Definition: def}); err != nil {
		t.Fatal(err)
	}
	run := engine.Run{ID: "namespace", History: store, Resume: true}
	out, err := p.Execute(ctx, input, run)
	if err != nil || string(out) != `["exec","snapshot"]` {
		t.Fatalf("v2 namespace: %s, %v", out, err)
	}
}

func TestCompileFSIdentity(t *testing.T) {
	files := fstest.MapFS{
		"entry/main.ts": {Data: []byte(`
			import { all, pipeline, source } from "@nebula/sdk"
			import { snapshot } from "@nebula/sdk/build"
			import { inspect, tree } from "./index.js"
			import { tree as alias } from "../lib/../lib/tree.ts"
			export default pipeline("main", () => {
				if (tree !== alias || source !== snapshot) throw Error("duplicate module")
				return all([inspect(tree), inspect(alias)])
			})
		`)},
		"entry/index.js": {Data: []byte(`export { tree, inspect } from "../lib/tree.ts"`)},
		"lib/tree.ts": {Data: []byte(`
			import { snapshot, type Artifact } from "@nebula/sdk/build"
			import { pipeline } from "@nebula/sdk"
			export const tree = snapshot()
			export const inspect = pipeline("inspect", (tree: Artifact) => tree.digest)
		`)},
	}
	p, err := CompileFS(files, "./entry/main.ts")
	if err != nil {
		t.Fatal(err)
	}
	out, err := p.Run(t.Context(), json.RawMessage("null"), engine.Registry{
		"source": engine.Step(func(context.Context, any) (map[string]string, error) {
			return map[string]string{"digest": "fixture"}, nil
		}),
	})
	if err != nil || string(out) != `["fixture","fixture"]` {
		t.Fatalf("unexpected result: %s, %v", out, err)
	}
	q, err := CompileFS(files, "entry/../entry/main.ts")
	if err != nil || q.digest != p.digest {
		t.Fatalf("inconsistent module identities: %v", err)
	}
}

func TestCompileFSRestrictions(t *testing.T) {
	// Strings and local names are ordinary data, not module requests.
	if _, err := Compile("main.ts", `
		const require = (s: string) => s
		export default () => require("__nebula_unavailable_require__")
	`); err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`import "node:fs"`, `import "@nebula/sdk/testing"`, `import "@nebula/sdk/internal"`,
		`import { unused } from "some-package"`, `export * from "./node_modules/pkg/index.js"`,
		`import "/x.ts"`, `import "file:///x.ts"`, `import "https://example.com/x.ts"`,
		`import "./x"`, `import "./x.json"`, `import "./x.ts?raw"`, `import "./x.ts#fragment"`, `import "./x.ts/"`,
		`import "./..\\x.ts"`, `export * from "../x.ts"`,
		`import("./x.ts")`, `import("@nebula/sdk")`, `import(name)`, `import("./" + name + ".ts")`,
		"import(`./${name}.ts`)", `require("./x.ts")`, `require(name)`, `require.resolve("./x.ts")`,
		`const load = require; load("./x.ts")`, `require("./" + name + ".ts")`,
		`require?.("./x.ts")`, `module.require("./" + name + ".ts")`, `requ\u0069re("./x.ts")`,
		`import /* comment */ ("./" + name + ".ts")`, `import("./x.ts").catch(() => 0)`,
	} {
		t.Run(stmt, func(t *testing.T) {
			files := fstest.MapFS{
				"main.ts":                   {Data: []byte(`import "./module.ts"; export default () => 1`)},
				"module.ts":                 {Data: []byte(stmt)},
				"node_modules/pkg/index.js": {}, "x.ts": {}, "x.json": {}, "x": {},
			}
			if _, err := CompileFS(files, "main.ts"); err == nil {
				t.Fatal("accepted unsupported transitive import")
			} else if !strings.Contains(err.Error(), "module.ts") {
				t.Fatalf("diagnostic missing importer: %v", err)
			}
		})
	}
}
