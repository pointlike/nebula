import assert from "node:assert/strict"
import { test } from "node:test"
import { input, pipeline, step, type Task } from "@nebula/sdk"
import { webhook } from "@nebula/sdk/project"
import { mock, simulate, simulateTrigger } from "@nebula/sdk/testing"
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
const target = input.object({
  name: input.string({ pattern: "^[a-z][a-z0-9-]*$", minLength: 2, maxLength: 20, example: "eu-1" }),
  copies: input.integer({ default: 1, min: 1, max: 3 }),
  modes: input.array(input.enum(["fast", "full"]), { minItems: 1, maxItems: 2, default: ["fast"] }),
  note: input.string({ optional: true, multiline: true, minLength: 1, maxLength: 2 }),
}, { example: { name: "eu" } })
const rollout = pipeline("rollout", args => {
  const copies: number = args.targets[0].copies
  const mode: "fast" | "full" = args.targets[0].modes[0]
  const note: string | undefined = args.targets[0].note
  const dryRun: boolean = args.config.dryRun
  // @ts-expect-error a nested optional field can be absent
  const required: string = args.targets[0].note
  return { copies, mode, note, dryRun }
}, {
  inputs: {
    targets: input.array(target, { minItems: 1, label: "Targets", placeholder: "Add targets" }),
    config: input.object({ dryRun: input.boolean({ default: false }) }, { default: {}, optional: true }),
  },
  concurrency: { group: args => args.targets[0].modes.join("-") + args.config.dryRun },
})

test("typed composite inputs normalize recursively in pipeline and trigger simulations", async () => {
  const raw = { targets: [{ name: "eu", note: "✨🚀" }] } as const
  const result = await simulate(rollout(raw))
  assert.equal(result.status, "passed")
  assert.deepEqual(result.output, { copies: 1, mode: "fast", dryRun: false, note: "✨🚀" })
  const trigger = webhook(rollout, { secretEnv: "KEY" })
  const matched = simulateTrigger(trigger, { body: raw })
  assert.equal(matched.status, "matched")
  const copies: number = matched.input.targets[0].copies
  const dryRun: boolean = matched.input.config.dryRun
  assert.deepEqual({ copies, dryRun }, { copies: 1, dryRun: false })
  assert.deepEqual(matched, {
    status: "matched",
    input: { targets: [{ name: "eu", note: "✨🚀", copies: 1, modes: ["fast"] }], config: { dryRun: false } },
  })
  for (const input of [{ targets: [{ name: "eu", copies: undefined }] }, () => ({ targets: [{ name: "eu", copies: undefined }] })]) {
    const trigger = webhook(rollout, { secretEnv: "KEY", input })
    const result = simulateTrigger(trigger)
    assert.equal(result.status, "matched")
    assert.equal(result.input.targets[0].copies, 1)
  }
  for (const [invalid, path] of [
    [[], "targets"], [null, "targets"], [[null], "targets[0]"], [[{}], "targets[0].name"],
    [[{ name: "!" }], "targets[0].name"], [[{ name: "ab!" }], "targets[0].name"],
    [[{ name: "eu", note: "🚀🚀🚀" }], "targets[0].note"], [[{ name: "eu", copies: 1.5 }], "targets[0].copies"],
    [[{ name: "eu", modes: [] }], "targets[0].modes"], [[{ name: "eu", modes: ["fast", "other"] }], "targets[0].modes[1]"],
    [[{ name: "eu" }, { name: "us", extra: true }], "targets[1].extra"],
  ] as const) {
    const body = { targets: invalid }
    const result = await simulate(rollout(body as never))
    assert.equal(result.status, "failed")
    assert.ok(String(result.error).includes(path), String(result.error))
    const event = simulateTrigger(trigger, { body })
    assert.equal(event.status, "invalid")
    assert.ok(event.error.includes(path), event.error)
  }
})

test("mutating defaults, arguments or previous results cannot affect another call", async () => {
  const fallback = [{ name: "eu" }]
  const job = pipeline("job", args => {
    const [item] = args.targets
    item.modes.push("full")
    return item
  }, { inputs: { targets: input.array(target, { default: fallback }) } })
  fallback[0].name = "changed"
  const raw = { targets: [{ name: "eu", modes: ["fast"] }] } as const
  const nested = pipeline("nested", () => job(raw))
  for (const call of [job(), job(), nested(), nested()]) {
    const result = await simulate(call)
    assert.equal(result.status, "passed")
    assert.deepEqual(result.output, { name: "eu", modes: ["fast", "full"], copies: 1 })
  }
  assert.deepEqual(raw.targets[0].modes, ["fast"])
})

test("definition checks reject invalid constraints, unsafe patterns and unbounded schemas", () => {
  const cyclic = { type: "object", fields: {} as Record<string, unknown> }
  cyclic.fields.loop = cyclic
  for (const field of [
    input.integer({ min: 0.1 }), input.integer({ default: Number.MAX_SAFE_INTEGER + 1 }),
    input.string({ minLength: 2, maxLength: 1 }), input.string({ maxLength: -1 }),
    input.array(target, { minItems: 1.1 }), input.array(target, { minItems: 1, default: [] }),
    input.array(target, { example: [{ name: "eu", copies: -2 }] }), input.string({ example: "too long", maxLength: 2 }),
    input.string({ pattern: "^v\\d+\\.\\d+$", default: "v1" }),
    ...["[", "[^]", "^a+a+$", "^a*b{0,1}a*$", "a+$", "(a|aa)+", "(?=x)", "(.)\\1", "^\\p{L}$", "x".repeat(257)].map(pattern => input.string({ pattern })),
    { type: "integer", label: 1 }, { type: "array", items: null }, { type: "object", fields: [] }, cyclic,
  ]) {
    assert.throws(() => pipeline("bad", () => 1, { inputs: { field: field as never } }), /input/i)
  }
})

function verifyCompositeTypes() {
  rollout({ targets: [{ name: "eu" }, { name: "us", copies: 2, modes: ["full"] }], config: {} })
  // @ts-expect-error nested required key
  rollout({ targets: [{}] })
  // @ts-expect-error invalid enum member
  rollout({ targets: [{ name: "eu", modes: ["slow"] }] })
  // @ts-expect-error defaulted fields are optional but still typed
  rollout({ targets: [{ name: "eu", copies: "2" }] })
  // @ts-expect-error missing required top-level array
  rollout()
  // @ts-expect-error examples are typed
  input.integer({ example: "1" })
  // @ts-expect-error example must match the declared enum
  input.array(input.enum(["linux", "mac"]), { example: ["other"] })
  // @ts-expect-error object defaults need required keys
  input.object({ name: input.string() }, { default: {} })
  // @ts-expect-error missing required key in nested default
  input.array(target, { default: [{ copies: 3 }] })
  // @ts-expect-error object example must match the enum
  input.object({ os: input.enum(["linux", "mac"]) }, { example: { os: "other" } })
  // @ts-expect-error no unknown fields in nested pipeline args
  rollout({ targets: [{ name: "eu", other: 1 }] })
}
