import assert from "node:assert/strict"
import { test } from "node:test"
import { input, pipeline, step, type Task } from "@nebula/sdk"
import { mock, simulate } from "@nebula/sdk/testing"
import release from "../examples/catalog/release.ts"

const lookup = step<string, string>("lookup")
const build = pipeline("build", async params => {
  const arch: "arm64" | "x86_64" = params.arch
  const debug: boolean = params.debug
  const count: number = params.count
  const label: string | undefined = params.label
  // @ts-expect-error the schema has no other fields
  void params.other
  // @ts-expect-error a defaulted string is not any
  const wrong: number = params.revision
  // @ts-expect-error a label can be absent
  const required: string = params.label
  return { arch, debug, count, label, revision: await lookup(params.revision) }
}, {
  title: "Build",
  inputs: {
    revision: input.string({ default: "main" }),
    arch: input.enum(["x86_64", "arm64"]),
    debug: input.boolean({ default: false }),
    count: input.number({ min: 0, max: 5, default: 0 }),
    label: input.string({ optional: true }),
  },
  concurrency: { group: params => params.revision.toUpperCase() },
})

test("typed inputs apply defaults before a group selector, nested body and handlers", async () => {
  const raw = { arch: "arm64" } as const
  const root = pipeline("root", () => build(raw))
  for (const task of [build(raw), root()]) {
    const result = await simulate(task, { overrides: [mock(lookup, revision => revision.toUpperCase())] })
    assert.equal(result.status, "passed")
    assert.deepEqual(result.output, { revision: "MAIN", arch: "arm64", debug: false, count: 0 })
    assert.equal(result.calls(lookup)[0].input, "main")
    assert.deepEqual(raw, { arch: "arm64" })
  }
})

test("invalid inputs fail before the body, even through JavaScript or task results", async () => {
  const invalid: unknown[] = [null, [], 2, {}, { arch: "bad" }, { arch: "arm64", debug: 0 },
    { arch: "arm64", revision: null }, { arch: "arm64", count: 6 }, { arch: "arm64", count: Infinity },
    { arch: "arm64", label: 1 }, { arch: "arm64", constructor: "unknown" }]
  for (const raw of invalid) {
    const result = await simulate(build(raw as never), { overrides: [mock(lookup, "unexpected")] })
    assert.equal(result.status, "failed")
    assert.match(String(result.error), /input/i)
    assert.equal(result.calls(lookup).length, 0)
  }
  const wrong = pipeline("other", () => ({ arch: "bad" as const }))
  // @ts-expect-error bad is not a valid enum value
  const result = await simulate(build(wrong()))
  assert.equal(result.status, "failed")
  assert.match(String(result.error), /arch/)
})

test("a typed empty schema rejects extra fields; an ordinary pipeline accepts raw JSON", async () => {
  const empty = pipeline("empty", args => args, { inputs: {} })
  const result = await simulate(empty())
  assert.equal(result.status, "passed")
  assert.deepEqual(result.output, {})
  // @ts-expect-error empty schema
  assert.equal((await simulate(empty({ x: true }))).status, "failed")
  const ordinary = pipeline("raw", (args: unknown) => args, { title: "Raw" })
  const raw = await simulate(ordinary([1, 2]))
  assert.equal(raw.status, "passed")
  assert.deepEqual(raw.output, [1, 2])
})

test("definitions validate defaults and snapshot enum choices", async () => {
  const choices = ["one", "two"]
  const job = pipeline("job", args => args, { inputs: { key: input.enum(choices, { default: "one" }) } })
  choices.length = 0
  const result = await simulate(job())
  assert.equal(result.status, "passed")
  assert.deepEqual(result.output, { key: "one" })
  for (const key of [input.enum([]), input.enum(["a", "a"]), input.number({ default: NaN }),
    input.number({ min: 10, max: 1 }), input.number({ min: 1, default: 0 })]) {
    assert.throws(() => pipeline("bad", () => 1, { inputs: { key } }), /input/i)
  }
})

test("the release example works with defaults and accepts overrides", async () => {
  const overrides = [mock("sha256", "1234567890abcdef"), mock("log", undefined)]
  const result = await simulate(release(), { overrides })
  assert.equal(result.status, "passed")
  assert.deepEqual(result.output, {
    tag: "x86_64-1234567890ab", build: { revision: "main", mode: "release", arch: "x86_64" }, rollout: 10,
  })
  const arm = await simulate(release({ arch: "arm64", rollout: 0 }), { overrides })
  assert.equal(arm.status, "passed")
  assert.equal(arm.output.rollout, 0)
})

function verifyTypes() {
  const task: Task<{ arch: "x86_64" | "arm64", revision: string }> = build({ arch: "arm64", debug: true, count: 2 })
  // @ts-expect-error required field
  build()
  // @ts-expect-error missing arch
  build({ label: "nightly" })
  // @ts-expect-error invalid enum member
  build({ arch: "mips" })
  // @ts-expect-error unknown option
  build({ arch: "arm64", unknown: "x" })
  // @ts-expect-error no coercion
  build({ arch: "arm64", debug: 0 })
  // @ts-expect-error invalid default
  input.enum(["a", "b"], { default: "c" })
  // @ts-expect-error invalid default
  input.boolean({ default: 0 })
  const options = { title: "Check", inputs: { key: input.string() } }
  // @ts-expect-error existing untyped overloads cannot override a schema
  pipeline("check", (args: { key: number }) => args.key, options)
  return task
}
