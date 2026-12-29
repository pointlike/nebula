package orchestration

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"testing/fstest"

	"nebula/internal/engine"
)

func TestCompileFSIdentity(t *testing.T) {
	files := fstest.MapFS{
		"entry/main.ts": {Data: []byte(`
			import { all, pipeline } from "@nebula/sdk"
			import { inspect, tree } from "./index.js"
			import { tree as alias } from "../lib/../lib/tree.ts"
			export default pipeline("main", () => {
				if (tree !== alias) throw Error("duplicate module")
				return all([inspect(tree), inspect(alias)])
			})
		`)},
		"entry/index.js": {Data: []byte(`export { tree, inspect } from "../lib/tree.ts"`)},
		"lib/tree.ts": {Data: []byte(`
			import { snapshot, type Artifact } from "@nebula/sdk/build"
			import { pipeline } from "@nebula/sdk"
			export const tree = snapshot("lib/fixture")
			export const inspect = pipeline("inspect", (tree: Artifact) => tree.digest)
		`)},
	}
	p, err := CompileFS(files, "./entry/main.ts")
	if err != nil {
		t.Fatal(err)
	}
	out, err := p.Run(t.Context(), json.RawMessage("null"), engine.Registry{
		"snapshot": engine.Step(func(_ context.Context, path string) (map[string]string, error) {
			return map[string]string{"digest": path}, nil
		}),
	})
	if err != nil || string(out) != `["lib/fixture","lib/fixture"]` {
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
