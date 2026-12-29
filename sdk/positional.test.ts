import assert from "node:assert/strict"
import { test } from "node:test"
import { setImmediate } from "node:timers/promises"
import { all, pipeline, step, type Task } from "@nebula/sdk"
import { snapshot, type Artifact } from "@nebula/sdk/build"
import { mock, simulate } from "@nebula/sdk/testing"

type Mode = "debug" | "release"
const choose = step<() => Mode>("choose")
const compile = step<(source: Artifact, mode: Mode) => Artifact>("compile")
const build = pipeline("build", (tree: Artifact, mode: Mode) => compile(tree, mode))

test("each position accepts a task; shared handles and positional mocks are isolated by run", async () => {
  const tree = snapshot("apps/api")
  const mode = choose()
  const task = all([build(tree, mode), compile(tree, mode)])
  async function run(tag: Mode) {
    let started = 0
    const result = await simulate(task, {
      overrides: [
        mock(snapshot, async (path, { name }) => {
          started++
          await setImmediate()
          assert.equal(started, 2)
          assert.equal(name, "snapshot")
          assert.equal(path, "apps/api")
          return { kind: "tree", digest: tag, size: 10 }
        }),
        mock(choose, () => {
          started++
          return tag
        }),
        mock(compile, (input, mode, { name, id }) => ({
          ...input, digest: `${name}:${input.digest}:${mode}:${id}`,
        })),
      ],
    })
    assert.equal(result.status, "passed")
    assert.equal(result.calls(snapshot).length, 1)
    assert.equal(result.calls(choose).length, 1)
    assert.deepEqual(result.calls(snapshot)[0].args, ["apps/api"])
    assert.equal(result.calls(snapshot)[0].input, "apps/api")
    assert.equal(result.calls(compile).length, 2)
    for (const call of result.calls(compile)) {
      const args: [Artifact, Mode] = call.args
      assert.equal(args[0].digest, tag)
      assert.equal(args[1], tag)
      assert.deepEqual(call.input, args)
      assert.equal(call.status, "passed")
      assert.equal(call.output.digest, `compile:${tag}:${tag}:${call.id}`)
    }
    const deps = [result.calls(snapshot)[0].id, result.calls(choose)[0].id]
    assert.deepEqual(result.trace.find(row => row.name === "build")?.data, deps)
    assert.deepEqual(result.trace.find(row => row.handler === "compile" && !row.parent)?.data, deps)
  }
  await Promise.all([run("debug"), run("release")])
})

test("snapshot requires one clean relative directory path before a task is created", () => {
  for (const args of [[], [undefined], [null], [1], [{ path: "." }], [["src"]], [choose()], [".", "src"]]) {
    assert.throws(() => Reflect.apply(snapshot, undefined, args), /snapshot.*path.*string/)
  }
  for (const path of ["", "/", "/src", "src/", "./src", "src/.", "a//b", "..", "../a", "a/../b",
    "a\\b", "a\0b", "C:/src", "d:src", "pkg/name:stream", "\ud800"]) {
    assert.throws(() => snapshot(path), /snapshot path.*relative directory/)
  }
})

test("explicit array and tuple pipeline inputs each occupy one argument", async () => {
  const size = pipeline<string[], number>("size", xs => xs.length)
  const item = pipeline<[string, number], string>("item", ([s, n]) => s.repeat(n))
  const format = pipeline<(s: string, n: number) => string>("format", (s, n) => s.repeat(n))
  const result = await simulate(all([size(["abc", "def"]), item(["a", 2]), format("b", 3)]))
  assert.equal(result.status, "passed")
  assert.deepEqual(result.output, [2, "aa", "bbb"])
})

test("one array remains one argument, even when it has the same payload as two arguments", async () => {
  const one = step<(values: number[]) => number>("one")
  const two = step<(first: number, second: number) => number>("two")
  const wrap = pipeline("wrap", (values: number[]) => one(values))
  const result = await simulate(all([wrap([2, 3]), two(2, 3)]), {
    overrides: [
      mock(one, (values, { name }) => {
        assert.equal(name, "one")
        return values.pop()!
      }),
      mock(two, (a, b) => a + b),
    ],
  })
  assert.equal(result.status, "passed")
  assert.deepEqual(result.output, [3, 5])
  assert.deepEqual(result.calls(one)[0].input, result.calls(two)[0].input)
  assert.deepEqual(result.calls(one)[0].args, [[2, 3]])
  assert.deepEqual(result.calls(two)[0].args, [2, 3])
})

test("thenable input is read asynchronously and shared through native promise resolution", async () => {
  const echo = step<unknown, unknown>("echo")
  const seen: string[] = []
  const job = pipeline("job", async () => {
    const shared = echo({
      get then() {
        seen.push("read")
        return (resolve: (value: unknown) => void) => resolve(Promise.resolve("nested"))
      },
    })
    const result = Promise.all([shared, echo("plain"), shared])
    await Promise.resolve()
    seen.push("resumed")
    return result
  })
  const result = await simulate(job(), { overrides: [mock(echo, (value: unknown) => {
    assert.ok(typeof value === "string")
    return value
  })] })
  assert.equal(result.status, "passed")
  assert.deepEqual(seen, ["resumed", "read"])
  assert.deepEqual(result.calls(echo).map(call => call.input), ["plain", "nested"])
  assert.deepEqual(result.output, ["nested", "plain", "nested"])
})

test("failure of a later argument blocks both step and pipeline consumers", async () => {
  const mode = choose()
  const tree = snapshot(".")
  const result = await simulate(all([compile(tree, mode), build(tree, mode)]), {
    overrides: [
      mock(snapshot, { kind: "tree", digest: "fixture", size: 1 }),
      mock(choose, new Error("no mode")),
    ],
  })
  assert.equal(result.status, "failed")
  assert.match(String(result.error), /choose: no mode/)
  assert.equal(result.calls(compile).length, 0)
  assert.equal(result.calls(choose).length, 1)
  assert.deepEqual(result.trace.filter(row => row.status === "blocked").map(row => row.name), ["compile", "build"])
})

test("repeating a handle in one tuple keeps both positions and runs it once", async () => {
  const join = step<(first: Mode, label: string, last: Mode) => string>("join")
  const mode = choose()
  const result = await simulate(join(mode, "and", mode), {
    overrides: [mock(choose, "release"), mock("join", (a: Mode, label: string, b: Mode) => `${a} ${label} ${b}`)],
  })
  assert.equal(result.status, "passed")
  assert.equal(result.output, "release and release")
  assert.equal(result.calls(choose).length, 1)
  assert.deepEqual(result.calls(join)[0].args, ["release", "and", "release"])
})

test("a reused invocation copies JSON arguments on both sides of a task", async () => {
  const bump = pipeline("bump", (left: { n: number }, mode: Mode, right: { n: number }) =>
    [++left.n, mode, ++right.n])
  const task = bump({ n: 1 }, choose(), { n: 5 })
  const run = () => simulate(task, { overrides: [mock(choose, "debug")] })
  for (const result of await Promise.all([run(), run()])) {
    assert.equal(result.status, "passed")
    assert.deepEqual(result.output, [2, "debug", 6])
  }
})

async function verifyTypes() {
  const size = pipeline<string[], number>("size", xs => xs.length)
  const item = pipeline<[string, number], string>("item", xs => xs[0])
  const zeroArgs = pipeline("empty", () => 0)
  const passthrough = pipeline("passthrough", data => data)
  size(["a"]) satisfies Task<number>
  item(["a", 2]) satisfies Task<string>
  zeroArgs() satisfies Task<number>
  passthrough("value") satisfies Task<unknown>
  // @ts-expect-error unannotated inputs stay unknown
  passthrough("value") satisfies Task<string>
  // @ts-expect-error array elements are not positional arguments
  size("abc", "def")
  // @ts-expect-error even an empty array must be supplied
  size()
  // @ts-expect-error tuples are single inputs too
  item("a", 2)
  // @ts-expect-error declare positional arguments on the body or via a function signature
  pipeline<[string, number], string>("bad", (s: string, n: number) => s.repeat(n))
  // @ts-expect-error no argument inferred for an empty parameter list
  zeroArgs(1)
  const tree: Task<Artifact> = compile(snapshot("."), choose())
  const binary: Task<Artifact> = build(tree, "debug")
  const result = await simulate(binary)
  const path: string = result.calls(snapshot)[0].input
  const args: [string] = result.calls(snapshot)[0].args
  const mode: Mode = result.calls(compile)[0].args[1]
  const zero: Task<void> = step("zero")()
  const asyncStep = step<(input: string) => Promise<number>>("async")
  const value: Task<number> = asyncStep("test")
  mock(asyncStep, async input => input.length)
  // @ts-expect-error omitted arguments would shift the mock's metadata
  step<(source: Artifact, mode?: Mode) => Artifact>("optional")
  // @ts-expect-error use a single array parameter for variable-length data
  step<(...files: string[]) => Artifact>("variadic")
  // @ts-expect-error a snapshot needs a directory
  snapshot()
  // @ts-expect-error the path must be a plain string, even when a task resolves to a string
  snapshot(choose())
  // @ts-expect-error the path precedes the mock's metadata
  mock(snapshot, ({ name }) => ({ kind: "tree", digest: name, size: 0 }))
  // @ts-expect-error a zero-argument step has no inputs
  choose("debug")
  // @ts-expect-error missing mode
  compile(tree)
  // @ts-expect-error invalid mode
  build(tree, "fast")
  // @ts-expect-error wrong task type in the second position
  compile(tree, tree)
  // @ts-expect-error extra pipeline argument
  build(tree, mode, "extra")
  // @ts-expect-error metadata comes after all business arguments
  mock(compile, (input, { name }) => input)
  // @ts-expect-error wrong output
  mock(compile, () => "not a tree")
  // @ts-expect-error tuple has only two elements
  result.calls(compile)[0].args[2]
  // @ts-expect-error check the inferred element type is not any
  const wrong: number = result.calls(compile)[0].args[1]
  return zero
}
