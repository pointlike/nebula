package lint

import (
	"slices"
	"strings"
	"testing"
)

func TestTaskValues(t *testing.T) {
	const source = `import {pipeline, all, map, mapSettled, step} from "@nebula/sdk"
import {log} from "@nebula/sdk/steps"
import {snapshot} from "@nebula/sdk/build"
const read = step<() => string>("ci.read"), save = step("ci.save")
export default pipeline("test", async () => {
  const task = read(), alias = task
  if (alias) await log("empty?")
  const count = read().trim().length
  const {digest} = snapshot(".")
  const [a, b] = all([task, read()])
  await log("value: " + task)
  await log(` + "`input: ${alias}`" + `)
  if (task === "") return
  await [log("a"), log("b")]
  await log
  await save({task})
  const dropped = log("silent")
  void dropped
  const pair = [read(), log("no")]
  map([1], {concurrency: 1}, i => log(String(i)))
  const work = mapSettled([1], {concurrency: 1}, () => read())
  return alias[0]
})`
	ds := Analyze("app.ts", source)
	want := []struct {
		line, col int
		code      string
	}{
		{7, 7, "NB1004"}, {8, 17, "NB1004"}, {9, 20, "NB1004"}, {10, 18, "NB1004"},
		{11, 25, "NB1004"}, {12, 23, "NB1004"}, {13, 7, "NB1004"}, {14, 9, "NB1004"},
		{15, 9, "NB1004"}, {16, 15, "NB1004"}, {17, 19, "NB1001"},
		{19, 17, "NB1001"}, {19, 25, "NB1001"}, {20, 3, "NB1006"}, {21, 16, "NB1006"},
		{22, 10, "NB1004"},
	}
	if len(ds) != len(want) {
		t.Fatalf("diagnostics: %+v", ds)
	}
	for i, w := range want {
		d := ds[i]
		if d.Line != w.line || d.Column != w.col || d.Code != w.code || d.Severity != "warning" || d.Hint == "" {
			t.Errorf("want %+v, got %+v", w, d)
		}
	}
}

func TestNativePromiseJoins(t *testing.T) {
	const source = `import { step, all } from "@nebula/sdk"
const check = step("check")
const tasks = [check(), check()]
const P = Promise
async function job() {
  await Promise.all(tasks)
  await P["allSettled"]([check(), check()])
  await Promise.race([check(), Promise.resolve(false)])
  await Promise.any(tasks)
  await globalThis.Promise.all([...tasks])
  await all(tasks)
  await Promise.all([Promise.resolve(1), 2])
  await Promise.resolve(check())
}
function shadow(Promise) { return Promise.all(tasks) }
function local(globalThis) { return globalThis.Promise.all(tasks) }`
	ds := Analyze("check.ts", source)
	if len(ds) != 5 {
		t.Fatalf("diagnostics: %+v", ds)
	}
	for i, d := range ds {
		if d.Line != 6+i || d.Code != "NB1009" || d.Severity != "warning" || d.Hint == "" {
			t.Errorf("diagnostic %d: %+v", i, d)
		}
	}
}

func TestUnaryStepCallbacks(t *testing.T) {
	const source = `import { map as collect, mapSettled, step, extension } from "@nebula/sdk"
import { snapshot as capture } from "@nebula/sdk/build"
import * as steps from "@nebula/sdk/steps"
const report = steps.log, { log } = steps
const echo = extension("test.echo", { input: x => x, output: x => x })
const items = ["abc"], alias = items
async function job() {
  await collect(items, { concurrency: 1 }, report)
  await mapSettled(items, { concurrency: 2 }, echo)
  items.map(log)
  alias["map"](steps.log)
  ;["abc"].map(steps.log)
  Array.from(items).map(step("log"))
  new Array("abc").map(echo)
  items.map(capture)
}`
	ds := Analyze("callback.ts", source)
	if len(ds) != 8 {
		t.Fatalf("diagnostics: %+v", ds)
	}
	for i, d := range ds {
		if d.Line != 8+i || d.Code != "NB1010" || d.Severity != "warning" ||
			!strings.Contains(d.Message, "index") || strings.Contains(d.Message, "array") != (i >= 2) ||
			!strings.Contains(d.Hint, "=>") {
			t.Errorf("diagnostic %d: %+v", i, d)
		}
	}
	if ds[0].Column != 44 || !strings.Contains(ds[0].Hint, "item => report(item)") {
		t.Errorf("expected a fix at the callback: %+v", ds[0])
	}
	if !strings.Contains(ds[4].Hint, "item => steps.log(item)") {
		t.Errorf("lost namespace: %+v", ds[4])
	}
}

func TestCollectionCallbackArityUnknownOrIndexed(t *testing.T) {
	const source = `import { map, mapSettled, step, pipeline } from "@nebula/sdk"
import { log } from "@nebula/sdk/steps"
const indexed = step<(value: string, index: number) => string>("test.indexed")
const unknown = step("test.other")
const sub = pipeline("two", (x, i) => [x, i])
async function job(items, options, other) {
  await map(items, options, indexed)
  await map(items, options, other)
  await mapSettled(items, options, sub)
  await mapSettled(items, options, (x, i) => log(x + i))
  await map(...items, options, log)
  items.map(log)
  ;["a"].map(unknown)
  ;["a"].map(x => log(x))
  ;["a"].map((x, i, a) => log(a[i]))
}
function shadow(map, Array) {
  map(["a"], {}, log)
  Array.of("a").map(log)
}
function local(log) { return ["a"].map(log) }`
	if ds := Analyze("callback.ts", source); len(ds) != 0 {
		t.Fatalf("unexpected diagnostics: %+v", ds)
	}
}

func TestInvalidTaskCalls(t *testing.T) {
	const source = `import * as sdk from "@nebula/sdk"
const read = sdk.step("test.read")
const sub = sdk.pipeline("sub", () => read())
const { child: spawn, all: join } = sdk
export default sdk.pipeline("main", async () => {
  const t = read()
  await spawn(sub())
  await spawn(read)
  await join(t)
  await join(t, read())
  await sdk.settled([read])
  await t()
  await sdk.sleep(t)
})`
	ds := Analyze("invalid.js", source)
	if len(ds) != 7 {
		t.Fatalf("diagnostics: %+v", ds)
	}
	for i, d := range ds {
		if d.Line != 7+i || d.Code != "NB1005" || d.Severity != "error" || d.Hint == "" {
			t.Errorf("diagnostic %d: %+v", i, d)
		}
	}
}

func TestSnapshotArguments(t *testing.T) {
	const source = `import { snapshot as read } from "@nebula/sdk/build"
import * as build from "@nebula/sdk/build"
const capture = read
export async function plan(path, args) {
  await read()
  await build.snapshot(null)
  await capture({path})
  await capture(".", "src")
  await capture("../src")
  await read("src\\lib")
  await read("C:/src")
  await read(".")
  await capture("src/lib")
  await read(path)
  return build.snapshot(...args)
}`
	ds, rs := AnalyzeWithRequirements("build.js", source)
	if len(ds) != 7 || len(rs) != 4 {
		t.Fatalf("diagnostics: %+v, requirements: %+v", ds, rs)
	}
	for i, d := range ds {
		if d.Line != 5+i || d.Code != "NB1005" || d.Severity != "error" ||
			!strings.Contains(d.Message, "snapshot(path)") || !strings.Contains(d.Hint, `snapshot(".")`) {
			t.Errorf("diagnostic %d: %+v", i, d)
		}
	}
	for i, r := range rs {
		if r.Line != 12+i || r.Handler != "snapshot" {
			t.Errorf("requirement %d: %+v", i, r)
		}
	}
}

func TestNamedTaskJoins(t *testing.T) {
	const source = `import { all as join, settled, step } from "@nebula/sdk"
const check = step("check")
async function job(other) {
  const task = check(), alias = check
  await join({task, again: task})
  await settled({one: check(), ...other})
  await join({})
  await join({task, wrong: alias})
  await settled({check})
  await join(task)
}`
	ds := Analyze("joins.ts", source)
	if len(ds) != 3 {
		t.Fatalf("diagnostics: %+v", ds)
	}
	for i, d := range ds {
		if d.Line != 8+i || d.Code != "NB1005" || d.Severity != "error" || d.Hint == "" {
			t.Errorf("diagnostic %d: %+v", i, d)
		}
	}
	if !strings.Contains(ds[2].Message, "array or object") {
		t.Errorf("expected both join forms: %+v", ds[2])
	}
}

func TestDemandFollowsAliases(t *testing.T) {
	const source = `import {log} from "@nebula/sdk/steps"
export function test() {
  const unused = log("silent")
  const alias = unused, another = alias
  const record = {result: log("dropped")}
  const live = log("joined")
  const first = live, second = first
  return () => second
}`
	ds := Analyze("aliases.js", source)
	if len(ds) != 2 || ds[0].Code != "NB1001" || ds[0].Line != 3 || ds[1].Code != "NB1001" || ds[1].Line != 5 {
		t.Fatalf("diagnostics: %+v", ds)
	}
}

func TestValidTaskUses(t *testing.T) {
	const source = `import {pipeline, child, map, all, step} from "@nebula/sdk"
import * as steps from "@nebula/sdk/steps"
const read = step<() => string>("test.read")
import {exec} from "@nebula/sdk/build"
const sub = pipeline("sub", (value: string) => steps.log(value))
const custom = step("child")
const relay = pipeline("relay", value => value.task)
export default pipeline("main", async params => {
  const t = read(), alias = t
  if (t !== alias || typeof t.then !== "function") return
  const {then} = alias
  await t.then(s => steps.log(s))
  await alias["then"](s => steps.log(s))
  const tasks = [t, read()]
  await all(tasks)
  await child(sub, t)
  await custom(t)
  await relay({ task: t })
  const value = (await read()).trim()
  await map([value], {concurrency: 2}, text => sub(text))
  await exec("build", {input: params.tree, argv: ["make"]})
  const tag = (strings, handle) => handle
  await tag` + "`${alias}`" + `
  function other(read, child, map) {
    if (read()) child(read())
    map([1], x => x)
    return read().length
  }
  return steps.log(alias)
})`
	if ds := Analyze("valid.ts", source); len(ds) != 0 {
		t.Fatalf("unexpected diagnostics: %+v", ds)
	}
}

func TestInvalidBindingAndPlacement(t *testing.T) {
	const source = `import {pipeline, secret, resource, environment, step} from "@nebula/sdk"
import {exec, snapshot, workspace} from "@nebula/sdk/build"
import {log} from "@nebula/sdk/steps"
const token = secret("token")
const registry = resource("cache", "container.registry/v2")
const builder = environment("build", {image:"gcc:15"})
export default pipeline("test", async () => {
  secret("bad name")
  resource("registry", "missing-version")
  await log(token)
  await exec("wrong", {argv: ["x"], secretFiles: {TOKEN: registry}})
  await exec("reserved", {argv: ["x"], resourceFiles: {Path: registry}})
  await exec("env", {argv: ["x"], env: {TOKEN: token}})
  await exec("duplicate", {argv: ["x"], env: {TOKEN: "x"}, secretFiles: {TOKEN: token}})
  await exec("raw", {argv: ["x"], bindings: []})
  await exec("image", {argv: ["x"], environment: "gcc:15"})
  const op = step("ext.action", {environment: builder})
  await workspace(snapshot("."), async ws => {
    await ws.exec("x", ["x"], {environment: builder})
    return ws.snapshot(["out"])
  }, {secretFiles: {TOKEN: token}})
  await exec("leak", {argv:["use", token]})
  const builtin = step("log", {secretFiles: {TOKEN: token}})
})`
	ds, rs := AnalyzeWithRequirements("options.ts", source)
	want := []int{8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 19, 21, 22, 23}
	if len(ds) != len(want) {
		t.Fatalf("diagnostics: %+v", ds)
	}
	for i, d := range ds {
		code := "NB1007"
		if d.Line >= 16 && d.Line <= 21 {
			code = "NB1008"
		}
		if d.Line != want[i] || d.Code != code || d.Severity != "error" || d.Hint == "" {
			t.Errorf("diagnostic %d: %+v", i, d)
		}
	}
	if slices.ContainsFunc(rs, func(r Requirement) bool { return r.Line == 8 || r.Line == 9 }) {
		t.Errorf("asked for an invalid binding: %+v", rs)
	}
}

func TestDynamicAndValidOptions(t *testing.T) {
	const source = `import {pipeline, secret, resource, environment} from "@nebula/sdk"
import * as b from "@nebula/sdk/build"
import {other} from "./options"
const TOKEN = secret("token"), REG = resource("r", "repo/v1")
const builder = environment("tools", {image: "alpine", network: "bridge"})
const alias = builder
export default pipeline("run", async options => {
  await b.exec("one", {argv:["test"], environment:alias, secretFiles:{TOKEN}, resourceFiles:{REG}})
  await b.exec("two", {argv:["test"], ...options})
  await b.exec("three", {argv:["test"], environment:other, secretFiles: {TOKEN: options.secret}})
  await b.exec("four", {argv:["test"]})
  await b.workspace(b.snapshot("."), ws => ws.snapshot(["out"]), {environment: builder})
})`
	ds, rs := AnalyzeWithRequirements("valid.ts", source)
	if len(ds) > 0 {
		t.Fatalf("diagnostics: %+v", ds)
	}
	var calls []string
	for _, r := range rs {
		if r.Handler != "exec" && r.Handler != "workspace" {
			continue
		}
		target := r.Environment
		if r.Bridge {
			target += "+bridge"
		}
		if r.Dynamic {
			target = "?"
		}
		calls = append(calls, r.Handler+":"+target)
	}
	if strings.Join(calls, ",") != "exec:tools+bridge,exec:?,exec:?,exec:,workspace:tools+bridge" {
		t.Fatalf("requirements: %+v", rs)
	}
}
