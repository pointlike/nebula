import assert from "node:assert/strict"
import test from "node:test"
import { input, schema, validate } from "../../internal/orchestration/inputs.ts"
import { definition, draft } from "../src/automation/form.ts"
import { enumValue, initialValue, inputName, parseInput } from "../src/pipelineInput.ts"

function form(entries) {
  const data = new FormData()
  for (const [name, value] of Object.entries(entries)) data.set(name, value)
  return data
}

test("launch and static webhook input preserve nested arrays, types and unchecked boxes", () => {
  const fields = schema({
    targets: input.array(input.object({
      region: input.enum(["west", "east"]), copies: input.integer(), ratio: input.number(),
      notify: input.boolean({ default: true }), tags: input.array(input.string()),
    }), { minItems: 1 }),
    matrix: input.array(input.array(input.boolean())),
    note: input.string({ multiline: true }),
  })
  const data = form({
    "arg:targets": 2, "arg:targets/0/region": "west", "arg:targets/0/copies": 0, "arg:targets/0/ratio": .125,
    "arg:targets/0/tags": 2, "arg:targets/0/tags/0": "alpha", "arg:targets/0/tags/1": "alpha",
    "arg:targets/1/region": "east", "arg:targets/1/copies": 3, "arg:targets/1/ratio": 1,
    "arg:targets/1/tags": 0, "arg:targets/1/notify": "on",
    "arg:matrix": 2, "arg:matrix/0": 0, "arg:matrix/1": 2, "arg:matrix/1/1": "on",
    "arg:note": "line 1\nline 2", jobs: 5, "arg:other": "ignored",
  })
  const result = parseInput(data, fields)
  const expected = {
    targets: [
      { region: "west", copies: 0, ratio: .125, notify: false, tags: ["alpha", "alpha"] },
      { region: "east", copies: 3, ratio: 1, notify: true, tags: [] },
    ],
    matrix: [[], [false, true]], note: "line 1\nline 2",
  }
  assert.deepEqual(validate(fields, result), expected)
  const trigger = definition("webhook", { ...draft("app/deploy", "UTC"), override: true }, result)
  assert.deepEqual(JSON.parse(JSON.stringify(trigger)).input, expected)
})

test("reruns prefer recorded values over defaults, including empty lists, false, zero and empty text", () => {
  const fields = schema({
    config: input.object({
      enabled: input.boolean({ default: true }), count: input.integer({ default: 3 }),
      text: input.string({ default: "old" }), tags: input.array(input.string(), { default: ["tag"] }),
      mode: input.enum(["fast", "slow"], { default: "fast" }),
    }, { default: { count: 8 } }),
  })
  const config = fields.config
  const recorded = { config: { enabled: false, count: 0, text: "", tags: [] } }
  const initial = initialValue(recorded, "config", config)
  const entries = Object.entries(config.fields).map(([k, f]) => [k, initialValue(initial, k, f)])
  assert.deepEqual(Object.fromEntries(entries), { ...recorded.config, mode: "fast" })
  assert.equal(initialValue(undefined, "config", config).count, 8)
  assert.equal(initialValue({}, "constructor", input.string({ default: "safe" })), "safe")
})

test("optional groups distinguish omission from explicitly empty values, with scalar omission unchanged", () => {
  const fields = schema({
    config: input.object({ required: input.string(), count: input.integer({ default: 4 }) }, { optional: true }),
    list: input.array(input.string(), { optional: true }), empty: input.object({}, { optional: true }),
    flag: input.boolean({ optional: true }), enabled: input.boolean({ optional: true, default: true }),
    title: input.string({ default: "main" }), other: input.string({ optional: true }),
  })
  const data = form({ "arg:title": "", "arg:flag": "", "arg:other": "" })
  assert.deepEqual(validate(fields, parseInput(data, fields)), { title: "", enabled: false })
  for (const key of ["config", "list", "empty"]) data.set("include:arg:" + key, "on")
  data.set("arg:list", "0")
  data.set("arg:flag", "false")
  assert.throws(() => parseInput(data, fields), /config .* required/)
  data.set("arg:config/required", "value")
  data.set("arg:config/count", "")
  assert.deepEqual(validate(fields, parseInput(data, fields)), {
    title: "", flag: false, enabled: false, list: [], empty: {}, config: { required: "value", count: 4 },
  })
})

test("unset, empty and escaped enum choices remain distinct, including in array defaults", () => {
  const choices = ["", ":", "::", "full"]
  const fields = schema({
    mode: input.enum(choices, { optional: true }),
    modes: input.array(input.enum(choices), { default: choices }),
    labels: input.array(input.string(), { default: [""] }),
  })
  const data = form({ "arg:mode": "", "arg:modes": choices.length, "arg:labels": 1, "arg:labels/0": "" })
  choices.forEach((v, i) => data.set(`arg:modes/${i}`, enumValue(v)))
  assert.deepEqual(JSON.parse(JSON.stringify(parseInput(data, fields))), validate(fields, {}))
  data.set("arg:mode", enumValue(""))
  assert.equal(parseInput(data, fields).mode, "")
  data.set("arg:modes/0", "")
  assert.throws(() => parseInput(data, fields), /modes \[1\]/)
})

test("paths isolate literal delimiters, indexed rows and prototype names", () => {
  const fields = schema({
    "a/0": input.string(), "a~10": input.string(), a: input.array(input.string()),
    ["__proto__"]: input.object({ constructor: input.string() }),
  })
  const data = form({
    [inputName("", "a/0")]: "literal", [inputName("", "a~10")]: "escaped",
    "arg:a": 1, "arg:a/0": "item", "arg:__proto__/constructor": "value",
  })
  assert.deepEqual(validate(fields, parseInput(data, fields)), {
    "a/0": "literal", "a~10": "escaped", a: ["item"], ["__proto__"]: { constructor: "value" },
  })
})

test("nested errors identify the row and label; invalid numbers never become zero or JSON null", () => {
  const fields = schema({
    rows: input.array(input.object({ n: input.integer({ label: "Copies", min: 0, max: 8 }) }),
      { label: "Targets", minItems: 2, maxItems: 3 }),
  })
  const data = form({ "arg:rows": 1, "arg:rows/0/n": 2 })
  assert.throws(() => parseInput(data, fields), /Targets.*at least 2/)
  data.set("arg:rows", "4")
  assert.throws(() => parseInput(data, fields), /Targets.*at most 3/)
  data.set("arg:rows", "2")
  for (const invalid of ["", "1.5", "9007199254740992", "1e400", "-1", "9"]) {
    data.set("arg:rows/1/n", invalid)
    assert.throws(() => parseInput(data, fields), /Targets \[2\].*Copies/)
  }
})

test("string constraints match SDK code points, multiline patterns, literals and substring matches", () => {
  for (const [pattern, value, valid] of [
    ["^..$", "🍐a", true], ["^..$", "🍐", false], ["^..$", "ab🍐", false], ["^..$", "a\n", false],
    ["^..$", "a\r", false], ["^..$", "a\u2028", false], ["^..$", "a\u2029", false],
    ["[.]", "a.", true], ["\\.", "ab", false], ["b", "ab", true],
  ]) {
    const fields = schema({ note: input.string({ multiline: true, minLength: 2, maxLength: 2, pattern }) })
    const parse = () => parseInput(form({ "arg:note": value }), fields)
    if (valid) assert.deepEqual(validate(fields, parse()), { note: value })
    else {
      assert.throws(() => validate(fields, { note: value }), /note/)
      assert.throws(parse, /note/)
    }
  }
})

test("raw JSON accepts any JSON value and is distinct from a typed empty schema", () => {
  const data = form({ json: "[1, false]" })
  assert.deepEqual(parseInput(data), [1, false])
  assert.deepEqual(Object.keys(parseInput(data, {})), [])
  data.set("json", "null")
  assert.equal(parseInput(data), null)
  data.set("json", "{")
  assert.throws(() => parseInput(data), /Enter valid JSON/)
})
