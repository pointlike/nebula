import type { FixtureStep, Override, StepOverride } from "./testing-mocks.ts"

type JSONValue = null | boolean | number | string | readonly JSONValue[] | { readonly [key: string]: JSONValue }
type Reply =
  | { output: JSONValue, error?: never, missing?: never, timeout?: never }
  | { error: string, output?: never, missing?: never, timeout?: never }
  | { missing: true, output?: never, error?: never, timeout?: never }
type Replies<T> = Readonly<Record<string, T | readonly [T, ...T[]]>>

/** A regression fixture shared with nebula dev. Only steps become SDK overrides. */
export type FixtureFile = {
  input?: JSONValue
  steps?: Replies<Reply | { error: string, exitCode: number, output?: never, missing?: never, timeout?: never }>
  children?: Replies<Reply>
  signals?: Replies<Reply | { timeout: true, output?: never, error?: never, missing?: never }>
}

// Configuration failures must not be handled as simulated command failures.
export class MissingFixture extends Error {}

export function missingReply(step: FixtureStep, index: number, name: string) {
  const reason = index === step.replies.length ? "sequence exhausted" : "missing: true"
  const path = `steps[${JSON.stringify(step.handler)}]` + (step.repeat ? "" : `[${index}]`)
  return new MissingFixture(`Missing fixture for step "${name}" at ${path} (${reason})`)
}

function record(value: unknown): value is Record<string, unknown> {
  if (!value || typeof value !== "object") return false
  const prototype = Object.getPrototypeOf(value)
  return prototype === Object.prototype || prototype === null
}

function json(value: unknown): value is JSONValue {
  if (value === null || typeof value === "boolean" || typeof value === "string" || Number.isFinite(value)) return true
  if (Array.isArray(value)) return value.every(json)
  return record(value) && Object.values(value).every(json)
}

function reply(value: unknown, path: string): StepOverride["run"] | undefined {
  if (record(value) && Object.hasOwn(value, "exitCode")) {
    const { error, exitCode } = value
    if (Object.keys(value).length !== 2 || typeof error !== "string" || !error ||
        typeof exitCode !== "number" || !Number.isInteger(exitCode) || exitCode < 1 || exitCode > 255) {
      throw new TypeError(`${path}: expected an error and an integer exitCode from 1 to 255`)
    }
    return () => { throw Object.assign(new Error(error), { exitCode }) }
  }
  if (record(value) && Object.keys(value).length === 1) {
    const { output, error } = value
    if (Object.hasOwn(value, "output") && json(output)) return () => output
    if (Object.hasOwn(value, "error") && typeof error === "string" && error) return () => { throw new Error(error) }
    if (Object.hasOwn(value, "missing") && value.missing === true) return undefined
  }
  throw new TypeError(`${path}: expected exactly one of {output: JSON}, {error: nonempty string} or {missing: true}`)
}

/** Read the steps of an already parsed fixture file. A single reply repeats;
 * a nonempty array is consumed once, in dispatch order, per run. */
export function fixtureMocks(data: unknown): Override[] {
  if (!record(data) || (data.steps !== undefined && !record(data.steps))) {
    throw new TypeError("Expected a fixture object with an optional steps object")
  }
  for (const key of Object.keys(data)) {
    if (!["input", "steps", "signals", "children"].includes(key)) throw new TypeError(`Unknown fixture field "${key}"`)
  }
  return Object.entries(data.steps ?? {}).map(([handler, value]) => {
    const path = `steps[${JSON.stringify(handler)}]`
    if (!handler.trim()) throw new TypeError(`${path}: expected a step name`)
    if (!Array.isArray(value)) return { handler, replies: [reply(value, path)], repeat: true }
    if (!value.length) throw new TypeError(`${path}: expected a nonempty reply sequence`)
    return { handler, replies: value.map((item, i) => reply(item, `${path}[${i}]`)), repeat: false }
  })
}
