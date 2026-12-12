package orchestration_test

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"nebula/internal/engine"
	"nebula/internal/orchestration"
)

func checkDiagnostic(t *testing.T, err error, file string, line, column int, message string) {
	t.Helper()
	var d *orchestration.DiagnosticError
	if !errors.As(err, &d) || d.File != file || d.Line != line || d.Column != column || !strings.Contains(d.Message, message) {
		t.Fatalf("want %s:%d:%d containing %q, got %v", file, line, column, message, err)
	}
	if !strings.Contains(d.Error(), fmt.Sprintf("%s:%d:%d", file, line, column)) ||
		strings.Contains(d.Message, "\n") || strings.Contains(d.Message, file+":") {
		t.Fatalf("unexpected diagnostic: message %q, error %q", d.Message, d.Error())
	}
	for _, private := range []string{"sdk:", "pipeline:", "project:", "__entry", "throw new", "sourceMappingURL"} {
		if strings.Contains(d.Error(), private) {
			t.Fatalf("unexpected %q in diagnostic: %v", private, d)
		}
	}
}

func TestDiagnosticCompile(t *testing.T) {
	for _, tc := range []struct {
		source, message string
		column          int
	}{
		{`const x = "😃"; const a: number = ;`, "Unexpected", 35},
		{`import "node:fs"`, "node:fs", 8},
		{`import "./missing.ts"`, "missing.ts", 8},
		{`import {missing} from "./data.ts"; missing()`, `"lib/data.ts"`, 9},
		{`const x = "require"; require("fs")`, "static import", 22},
		{`const v: string = require.resolve("x")`, "static import", 19},
	} {
		_, err := orchestration.CompileFS(fstest.MapFS{
			"main.ts":     {Data: []byte(`export * from "./lib/util.ts"`)},
			"lib/util.ts": {Data: []byte("// helper\r\n" + tc.source)},
			"lib/data.ts": {Data: []byte(`export const good = 1`)},
		}, "main.ts")
		checkDiagnostic(t, err, "lib/util.ts", 2, tc.column, tc.message)
	}
}

func TestDiagnosticAsyncReplay(t *testing.T) {
	const entry = `import {pipeline} from "@nebula/sdk"
import {boom} from "../lib/fail.ts"
export default pipeline("demo", async () => {
    return await boom()
})`
	const helper = `import {step} from "@nebula/sdk"
export async function boom(): Promise<never> {
  await step("tick")()
  const marker = "😃"; throw new Error("boom")
}`
	var history benchmarkHistory
	calls := 0
	run := engine.Run{ID: "test", History: &history, Steps: engine.Registry{
		"tick": engine.Step(func(context.Context, any) (int, error) {
			calls++
			return 1, nil
		}),
	}}
	for extra := range 2 {
		p, err := orchestration.CompileFS(fstest.MapFS{
			"jobs/main.ts": {Data: []byte(entry)},
			"lib/fail.ts":  {Data: []byte(strings.Repeat("\n", extra) + helper)},
		}, "jobs/main.ts")
		if err != nil {
			t.Fatal(err)
		}
		_, err = p.Execute(t.Context(), nil, run)
		checkDiagnostic(t, err, "lib/fail.ts", 4+extra, 30, "pipeline failed: Error: boom")
		if !strings.Contains(err.Error(), "jobs/main.ts:4:18") {
			t.Fatalf("missing async caller: %v", err)
		}
		if calls != 1 || history[len(history)-1].Failure != "pipeline failed: Error: boom" {
			t.Fatalf("diagnostic affected replay: %d calls, history %+v", calls, history)
		}
		run.Resume = true
	}
}

func TestDiagnosticDefinition(t *testing.T) {
	s := orchestration.Snapshot{Entry: "main.ts", Sources: map[string]string{
		"main.ts": `export {default} from "./jobs/invalid.ts"`,
		"jobs/invalid.ts": `import {pipeline} from "@nebula/sdk"
export default pipeline("", () => 1)`,
	}}
	_, err := s.Describe(t.Context())
	checkDiagnostic(t, err, "jobs/invalid.ts", 2, 16, "pipeline name")

	// Discovery serializes the descriptor without invoking the entry.
	s.Sources = map[string]string{"main.ts": `const job = () => {}
Object.defineProperty(job, "__nebulaMetadata", {value: {
  toJSON() {
    throw new Error("descriptor")
  }
}})
export default job`}
	_, err = s.Describe(t.Context())
	checkDiagnostic(t, err, "main.ts", 4, 11, "descriptor")

	p := compile(t, `type Marker = number
throw new Error("init")
export default () => 1`)
	_, err = p.Run(t.Context(), nil, nil)
	checkDiagnostic(t, err, "test.ts", 2, 7, "init")
}

func TestDiagnosticUnicodeRegexp(t *testing.T) {
	p := compile(t, `export default async () => { throw (/😃😃😃😃😃😃😃😃😃/.test("y") ? null : new Error("bad")) }`)
	_, err := p.Run(t.Context(), nil, nil)
	checkDiagnostic(t, err, "test.ts", 1, 77, "Error: bad")
}

func TestDiagnosticProject(t *testing.T) {
	s := orchestration.Snapshot{Entry: "nebula.ts", Sources: map[string]string{
		"nebula.ts": `import {project, webhook} from "@nebula/sdk/project"
import job from "./job.ts"
import {filter} from "./lib/filter.ts"
export default project({name:"demo", pipelines:{job}, triggers:{
  hook: webhook(job, {secretEnv:"SECRET", when: filter})
}})`,
		"job.ts": `import {pipeline} from "@nebula/sdk"; export default pipeline("job", () => 1)`,
		"lib/filter.ts": `export function filter(event: unknown) {
  throw new Error("not allowed")
}`,
	}}
	if _, err := s.PinProject(t.Context()); err != nil {
		t.Fatal(err)
	}
	_, _, err := s.EvaluateTrigger(t.Context(), "hook", []byte(`{"body":{}}`))
	checkDiagnostic(t, err, "lib/filter.ts", 2, 9, "not allowed")
	s.Digest = ""
	s.Sources["nebula.ts"] = `import {project} from "@nebula/sdk/project"
export default project({name:"demo", pipelines:{}})`
	delete(s.Sources, "lib/filter.ts")
	delete(s.Sources, "job.ts")
	_, err = s.PinProject(t.Context())
	checkDiagnostic(t, err, "nebula.ts", 2, 16, "at least one pipeline")

	s.Sources["nebula.ts"] = `// import job from "./missing.ts"
import job from "./missing.ts"
export default job`
	_, err = s.PinProject(t.Context())
	checkDiagnostic(t, err, "nebula.ts", 2, 17, "missing.ts")
}

func TestDiagnosticIgnoresUserMapsAndStack(t *testing.T) {
	const forged = `{"version":3,"sources":["pipeline:forged.ts"],"names":[],"mappings":"AAAA;AAAA;AAAA;AAAA;AAAA;AAAA;AAAA"}`
	path := filepath.Join(t.TempDir(), "forged.map")
	if err := os.WriteFile(path, []byte(forged), 0600); err != nil {
		t.Fatal(err)
	}
	for _, directive := range []string{
		"//# sourceMappingURL=" + (&url.URL{Scheme: "file", Path: path}).String(),
		"/*@ sourceMappingURL=data:application/json;base64," + base64.StdEncoding.EncodeToString([]byte(forged)) + " */",
	} {
		p, err := orchestration.Compile(filepath.Join(t.TempDir(), "real.ts"), `export default async () => {
  if ("//# sourceMappingURL=keep" !== "//# source" + "MappingURL=keep") throw Error("changed string")
  const error = new Error("real")
  Object.defineProperty(error, "stack", {get() { throw Error("forged") }})
  throw error
}
`+directive)
		if err != nil {
			t.Fatal(err)
		}
		_, err = p.Run(t.Context(), nil, nil)
		checkDiagnostic(t, err, "real.ts", 3, 17, "Error: real")
		if strings.Contains(err.Error(), "forged") || strings.Contains(err.Error(), filepath.Dir(path)) {
			t.Fatalf("untrusted location: %v", err)
		}
	}
}

func TestDiagnosticUnhandledRejections(t *testing.T) {
	p := compile(t, `export default () => {
  Promise.reject(new Error("handled")).catch(() => {})
  Promise.reject(new Error("first"))
  Promise.reject(new Error("second"))
}`)
	for i := range 4 {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			t.Parallel()
			_, err := p.Run(t.Context(), nil, nil)
			checkDiagnostic(t, err, "test.ts", 3, 18, "unhandled promise rejection in pipeline")
		})
	}
}
