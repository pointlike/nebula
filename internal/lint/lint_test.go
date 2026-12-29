package lint

import (
	"encoding/base64"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestTaskCalls(t *testing.T) {
	const source = `import { step as define, pipeline, type Task } from "@nebula/sdk"
import * as steps from "@nebula/sdk/steps"
import { exec as run, snapshot } from "@nebula/sdk/build"

const factory = define
const read = factory<void, string>("test.read")
const child = pipeline("child", () => steps.log("child"))
export default pipeline("main", async (label: string) => {
  const unused: Task<string> = read()
  child()
  await run("build", {input: snapshot("."), argv: ["make"]})
  const { log: print } = steps
  print(label)
  return steps.log(read())
})`
	d, r := AnalyzeWithRequirements("src/main.ts", source)
	want := []Requirement{
		{Handler: "log", Line: 7, Column: 39},
		{Handler: "test.read", Line: 9, Column: 32},
		{Handler: "exec", Line: 11, Column: 9},
		{Handler: "snapshot", Line: 11, Column: 30},
		{Handler: "log", Line: 13, Column: 3},
		{Handler: "log", Line: 14, Column: 10},
		{Handler: "test.read", Line: 14, Column: 20},
	}
	if !slices.Equal(r, want) {
		t.Errorf("requirements: got %+v, want %+v", r, want)
	}
	wantLocations := [][2]int{{9, 32}, {10, 3}, {13, 3}}
	if len(d) != len(wantLocations) {
		t.Fatalf("diagnostics: %+v", d)
	}
	for i, v := range d {
		if v.File != "src/main.ts" || v.Code != "NB1001" || v.Severity != "warning" ||
			[2]int{v.Line, v.Column} != wantLocations[i] || !strings.Contains(v.Hint, "return") {
			t.Errorf("diagnostic %d: %+v", i, v)
		}
	}
}

func TestDiscardedExpressions(t *testing.T) {
	const source = `import * as n from "@nebula/sdk"
import { snapshot as read } from "@nebula/sdk/build"
import { signal } from "@nebula/sdk/events"
import * as build from "@nebula/sdk/build"
const approval = signal("approval", (x: unknown) => x)
export default n.pipeline("main", async (skip: boolean) => {
  if (!skip) n.sleep("1h")
  skip || n.step<string>("log")("ok")
  void build.exec("test", {argv: ["test"]})
  const dropped = n.all([read("src"), read("docs")])
  skip ? build.snapshot(".") : approval({key:"x", timeout:"1s"})
  const check = n.pipeline("check", () => read("src"))
  n.child(check)
  n.settled([n.child(check), read("docs")])
  await n.mapSettled([1], {concurrency: 1}, () => n.child(check))
  return skip ? read("src") : await read(".")
})`
	d := Analyze("tasks.ts", source)
	var lines []int
	for _, v := range d {
		if v.Code != "NB1001" {
			t.Errorf("unexpected diagnostic: %+v", v)
		}
		lines = append(lines, v.Line)
	}
	if !slices.Equal(lines, []int{7, 8, 9, 10, 11, 11, 13, 14}) {
		t.Errorf("diagnostics: %+v", d)
	}
}

func TestSharedAndExportedTasks(t *testing.T) {
	const source = `import { all, pipeline, step, map } from "@nebula/sdk"
const read = step<() => string>("test.read")
const format = step<string, string>("test.format")
export const common = read()
export default pipeline("main", async (skip: boolean) => {
  const left = read(), right = read()
  const t = format(left)
  if (skip) return t
  const select = () => right
  const pair = { t, other: select() }
  await all([pair.t, format(left)])
  await map(["a", "b"], { concurrency: 2 }, s => format(s))
  return format(skip ? right : left)
})`
	if d := Analyze("valid.ts", source); len(d) != 0 {
		t.Errorf("diagnostics: %+v", d)
	}
}

func TestGlobals(t *testing.T) {
	const source = `type Input = { now: number }
export function plan(value: Input) {
  const n: number = Date.now() + Math.random()
  const list = [new Date(0), fetch("host"), process.env.PATH]
  setTimeout(() => console.log(__dirname), 1000)
  return [globalThis["fetch"]("host"), globalThis.Math.random(), Math["random"](), Buffer.from("")]
}`
	d := Analyze("plan.ts", source)
	want := []struct {
		line, col int
		name      string
	}{
		{3, 21, "Date"}, {3, 34, "Math.random"},
		{4, 21, "Date"}, {4, 30, "fetch"}, {4, 45, "process"},
		{5, 3, "setTimeout"}, {5, 20, "console"}, {5, 32, "__dirname"},
		{6, 11, "fetch"}, {6, 40, "Math.random"}, {6, 66, "Math.random"}, {6, 84, "Buffer"},
	}
	if len(d) != len(want) {
		t.Fatalf("diagnostics: %+v", d)
	}
	for i, w := range want {
		v := d[i]
		code := "NB1003"
		if w.name == "Date" || w.name == "Math.random" {
			code = "NB1002"
		}
		if v.Line != w.line || v.Column != w.col || v.Severity != "error" || v.Code != code ||
			!strings.Contains(v.Message, w.name) || v.Hint == "" {
			t.Errorf("want %+v, got %+v", w, v)
		}
	}
}

func TestNoInferenceFromSpelling(t *testing.T) {
	const source = `import { snapshot as read } from "@nebula/sdk/build"
import { fetch, Date } from "./helpers.ts"
import { step } from "./other.ts"
// Date.now() and read()
type Result = {process: string, value: Date}
const text = "read(); process.exit();"
const match = /setTimeout\(\)/
const normal = step("snapshot")
normal(); fetch(); new Date()
function f(read: Function, { Math, process }: Result & any) {
  read(); Math.random(); process.exit()
  const local = { Date, fetch, setTimeout() {}, read() {} }
  local.setTimeout(); local.read()
  try { throw fetch } catch (read) { read() }
  for (const read of [fetch]) read()
  function nested() { console.log(); read() }
  const console = { log: fetch }
  if (typeof Buffer !== "undefined" || typeof globalThis.fetch === "function") return
}
{ const read = fetch; read() }
{ const globalThis = { Date }; globalThis.Date.now() }
function test() { if (true) { var process = 1 }; return process }
`
	if d, r := AnalyzeWithRequirements("names.ts", source); len(d)+len(r) != 0 {
		t.Fatalf("inferred from a spelling: %+v, %+v", d, r)
	}
	if d, r := AnalyzeWithRequirements("names.ts", source+`read("."); process.exit()`); len(d) != 2 || len(r) != 1 {
		t.Fatalf("lost outer bindings: %+v, %+v", d, r)
	}
}

func TestMalformedAndDynamic(t *testing.T) {
	if d := Analyze("broken.ts", `export default pipeline( => Date.now()`); len(d) != 0 {
		t.Fatal(d)
	}
	const source = `import { step } from "@nebula/sdk"
export function plan(name) { return step(name)() }`
	if r := Requirements("dynamic.js", source); len(r) != 0 {
		t.Fatal(r)
	}
}

func TestWorkspaceCallback(t *testing.T) {
	const source = `import {snapshot, workspace as use} from "@nebula/sdk/build"
export const build = () => use(snapshot("."), async ws => {
  ws.exec("make", ["make"])
  await ws.exec("check", ["make", "check"])
  return ws.snapshot(["out"])
})
const unrelated = (ws: any) => { ws.exec("not a task") }
`
	d, r := AnalyzeWithRequirements("build.ts", source)
	if len(d) != 1 || d[0].Code != "NB1001" || d[0].Line != 3 {
		t.Errorf("diagnostics: %+v", d)
	}
	if len(r) < 2 || r[0].Handler != "workspace" || r[1].Handler != "snapshot" {
		t.Errorf("requirements: %+v", r)
	}
}

func TestSourcePositions(t *testing.T) {
	const forged = `{"version":3,"sources":["other.ts"],"names":[],"mappings":"AAAA;AAAA;AAAA"}`
	const source = "import { log as x } from '@nebula/sdk/steps'\r\n" +
		"x('hi'); /* 😀 */ x('é')\r\n" +
		"export const plan = () => `at ${Date.now()}`"
	d := Analyze("app.js", source+"\n//# sourceMappingURL=data:application/json;base64,"+base64.StdEncoding.EncodeToString([]byte(forged)))
	if len(d) != 3 || d[0].Line != 2 || d[0].Column != 1 || d[1].Column != 19 ||
		d[2].Line != 3 || d[2].Column != 33 {
		t.Fatalf("diagnostics: %+v", d)
	}
}

func BenchmarkAnalyzeWithRequirements(b *testing.B) {
	const source = `import { step, pipeline, all } from "@nebula/sdk"
import { log } from "@nebula/sdk/steps"
const read = step<() => string>("test.read"), format = step<string, string>("test.format")
export default pipeline("manifest", async (label: string) => {
  const text = read()
  const [formatted, length] = await all([format(text), step<string, number>("test.size")(text)])
  await log(label + ": " + formatted)
  return { formatted, length }
})`
	b.ReportAllocs()
	for b.Loop() {
		AnalyzeWithRequirements("manifest.ts", source)
	}
}

// A large module with independent scopes and shared SDK imports.
func BenchmarkAnalyzeLarge(b *testing.B) {
	var src strings.Builder
	src.WriteString(`import { all, environment, pipeline, step } from "@nebula/sdk"
import { log } from "@nebula/sdk/steps"
import { exec } from "@nebula/sdk/build"
const read = step<() => string>("test.read"), format = step<string, string>("test.format")
const builder = environment("build", { image: "gcc:15" })
`)
	for i := range 200 {
		fmt.Fprintf(&src, `export const check%d = pipeline("check%d", async (label: string) => {
  const text = read()
  const [a, b] = await all([format(text), format(label)])
  if (a !== b) await log(label + ": " + a)
  return exec("build", { environment: builder, argv: ["make", b] })
})
`, i, i)
	}
	source := src.String()
	b.Run("check", func(b *testing.B) {
		b.SetBytes(int64(len(source)))
		b.ReportAllocs()
		for b.Loop() {
			AnalyzeWithRequirements("project.ts", source)
		}
	})
	b.Run("dev", func(b *testing.B) {
		b.SetBytes(int64(len(source)))
		b.ReportAllocs()
		for b.Loop() {
			Analyze("project.ts", source)
		}
	})
}

func TestFeatureProbes(t *testing.T) {
	const source = `export const check = () => [typeof Date, typeof Math.random, typeof globalThis.fetch, globalThis.fetch?.("url"), Math.random?.()]`
	if d := Analyze("probe.ts", source); len(d) != 0 {
		t.Errorf("diagnostics: %+v", d)
	}
}
